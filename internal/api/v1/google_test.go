package v1

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/metrics"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
	"github.com/TheSlopMachine/llm-router/internal/services/token"
	"github.com/TheSlopMachine/llm-router/internal/services/videojobs"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/TheSlopMachine/llm-router/internal/testutil/mockplugin"
)

func setupGoogleHandlerWithToken(t *testing.T, fixture mockplugin.Fixture, rules models.AccessRules) (*Handler, string, string) {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	ctx := context.Background()
	logger := slog.Default()

	luaService, err := luaplugin.New(database, logger)
	if err != nil {
		t.Fatalf("new plugin service: %v", err)
	}
	providerService := provider.NewGorm(database)
	providerService.SetLuaService(luaService)
	if _, err := luaService.InstallSQLite(ctx, []byte(fixture.Source), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install %s: %v", fixture.TypeKey, err)
	}
	instance, err := providerService.Create(ctx, provider.CreateOptions{Name: "MockGoogle", TypeKey: fixture.TypeKey})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	credentialService := credential.NewGorm(database, providerService)
	if _, err := credentialService.Add(ctx, credential.AddOptions{
		ProviderID: instance.ID,
		Label:      "Mock",
		Data:       map[string]any{"api_key": "test-key"},
	}); err != nil {
		t.Fatalf("add credential: %v", err)
	}
	modelInfoService := modelinfo.NewGorm(database, providerService, credentialService, 1*time.Hour)
	metricsService := metrics.New(database, logger)
	routerService := router.New(providerService, credentialService, modelInfoService, videojobs.New(database), nil, nil, logger)
	tokenService := token.NewGorm(database)
	createdToken, err := tokenService.Create(ctx, token.CreateOptions{Name: "google-test", Rules: rules})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	handler := &Handler{
		tokens:       tokenService,
		router:       routerService,
		accounting:   testAccounting(modelInfoService, metricsService, logger),
		providerSvc:  providerService,
		modelInfoSvc: modelInfoService,
		logger:       logger,
	}
	return handler, instance.ID, createdToken.Token
}

func TestParseGoogleModelAction(t *testing.T) {
	cases := []struct {
		rawPath    string
		wantModel  models.ModelId
		wantAction string
		wantOK     bool
	}{
		{"google/gemini-2.5-flash:generateContent", "google/gemini-2.5-flash", "generateContent", true},
		{"models/google/gemini-2.5-flash:streamGenerateContent", "google/gemini-2.5-flash", "streamGenerateContent", true},
		{"ollama/llama3:8b:generateContent", "ollama/llama3:8b", "generateContent", true},
		{"openai/text-embedding-3-small:embedContent", "openai/text-embedding-3-small", "embedContent", true},
		{"openai/text-embedding-3-small:batchEmbedContents", "openai/text-embedding-3-small", "batchEmbedContents", true},
		{"google/gemini-2.5-flash:countTokens", "google/gemini-2.5-flash", "countTokens", true},
		{":generateContent", "", "", false},
		{"google/gemini-2.5-flash:unknown", "", "", false},
	}
	for _, testCase := range cases {
		model, action, ok := parseGoogleModelAction(testCase.rawPath)
		if ok != testCase.wantOK || model != testCase.wantModel || action != testCase.wantAction {
			t.Errorf("parseGoogleModelAction(%q) = (%q, %q, %v), want (%q, %q, %v)",
				testCase.rawPath, model, action, ok, testCase.wantModel, testCase.wantAction, testCase.wantOK)
		}
	}
}

func TestExtractTokenGoogleSources(t *testing.T) {
	headerRequest := httptest.NewRequest(http.MethodPost, "/v1beta/models/a/b:generateContent?key=query-key", nil)
	headerRequest.Header.Set("x-goog-api-key", "header-key")
	if got := extractToken(headerRequest); got != "header-key" {
		t.Fatalf("x-goog-api-key = %q, want header-key", got)
	}
	queryRequest := httptest.NewRequest(http.MethodPost, "/v1beta/models/a/b:generateContent?key=query-key", nil)
	if got := extractToken(queryRequest); got != "query-key" {
		t.Fatalf("query key = %q, want query-key", got)
	}
	headerRequest.Header.Set("Authorization", "Bearer bearer-key")
	if got := extractToken(headerRequest); got != "bearer-key" {
		t.Fatalf("bearer = %q, want bearer-key", got)
	}
}

func TestGoogleAuthAndErrorEnvelopes(t *testing.T) {
	handler, providerID, rawKey := setupGoogleHandlerWithToken(t, mockplugin.Chat(), models.AccessRules{
		AllowAllProviders: true,
		AllowedModels:     []models.ModelId{models.ModelId("mockplugin-chat/other")},
	})
	mux := http.NewServeMux()
	handler.Register(mux)

	missingRequest := httptest.NewRequest(http.MethodPost, "/v1beta/models/"+providerID+"/chat:generateContent",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	missingRecorder := httptest.NewRecorder()
	mux.ServeHTTP(missingRecorder, missingRequest)
	if missingRecorder.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401, body=%s", missingRecorder.Code, missingRecorder.Body.String())
	}
	var missingError struct {
		Error struct {
			Code   int    `json:"code"`
			Status string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(missingRecorder.Body.Bytes(), &missingError); err != nil {
		t.Fatal(err)
	}
	if missingError.Error.Code != 401 || missingError.Error.Status != "UNAUTHENTICATED" {
		t.Fatalf("missing error = %+v", missingError)
	}

	deniedRequest := httptest.NewRequest(http.MethodPost, "/v1beta/models/"+providerID+"/chat:generateContent?key="+rawKey,
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	deniedRecorder := httptest.NewRecorder()
	mux.ServeHTTP(deniedRecorder, deniedRequest)
	if deniedRecorder.Code != http.StatusForbidden {
		t.Fatalf("denied status = %d, want 403, body=%s", deniedRecorder.Code, deniedRecorder.Body.String())
	}
	if !strings.Contains(deniedRecorder.Body.String(), `"status":"PERMISSION_DENIED"`) {
		t.Fatalf("denied body = %s", deniedRecorder.Body.String())
	}
}

func TestGoogleGenerateContentAndInternalEndToEnd(t *testing.T) {
	handler, providerID, rawKey := setupGoogleHandlerWithToken(t, mockplugin.Chat(), models.AccessRules{
		AllowAllProviders: true,
		AllowAllModels:    true, AllowAllCredentials: true,
	})
	mux := http.NewServeMux()
	handler.Register(mux)

	for _, path := range []string{
		"/v1beta/models/" + providerID + "/chat:generateContent",
		"/v1/models/" + providerID + "/chat:generateContent",
	} {
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`))
		request.Header.Set("x-goog-api-key", rawKey)
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body = %s", path, recorder.Code, recorder.Body.String())
		}
		var response models.GoogleGenerateContentResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("%s decode: %v", path, err)
		}
		if len(response.Candidates) != 1 || response.Candidates[0].Content.Parts[0].Text != "mockplugin ok" {
			t.Fatalf("%s response = %+v", path, response)
		}
	}

	internalRequest := httptest.NewRequest(http.MethodPost, "/v1internal:generateContent",
		strings.NewReader(`{"model":"models/`+providerID+`/chat","request":{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}}`))
	internalRequest.Header.Set("Authorization", "Bearer "+rawKey)
	internalRecorder := httptest.NewRecorder()
	mux.ServeHTTP(internalRecorder, internalRequest)
	if internalRecorder.Code != http.StatusOK {
		t.Fatalf("v1internal status = %d, body = %s", internalRecorder.Code, internalRecorder.Body.String())
	}
	var internalResponse models.GoogleInternalResponse
	if err := json.Unmarshal(internalRecorder.Body.Bytes(), &internalResponse); err != nil {
		t.Fatal(err)
	}
	if internalResponse.Response == nil || len(internalResponse.Response.Candidates) != 1 || internalResponse.Response.Candidates[0].Content.Parts[0].Text != "mockplugin ok" {
		t.Fatalf("v1internal response = %+v", internalResponse)
	}
}

func TestGoogleStreamGenerateContentEndToEnd(t *testing.T) {
	handler, providerID, rawKey := setupGoogleHandlerWithToken(t, mockplugin.Stream(), models.AccessRules{
		AllowAllProviders: true,
		AllowAllModels:    true, AllowAllCredentials: true,
	})
	mux := http.NewServeMux()
	handler.Register(mux)

	sseRequest := httptest.NewRequest(http.MethodPost, "/v1beta/models/"+providerID+"/stream:streamGenerateContent?alt=sse",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	sseRequest.Header.Set("x-goog-api-key", rawKey)
	sseRecorder := httptest.NewRecorder()
	mux.ServeHTTP(sseRecorder, sseRequest)
	if sseRecorder.Code != http.StatusOK {
		t.Fatalf("sse status = %d, body = %s", sseRecorder.Code, sseRecorder.Body.String())
	}
	if !strings.HasPrefix(sseRecorder.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("sse Content-Type = %q", sseRecorder.Header().Get("Content-Type"))
	}
	if !strings.Contains(sseRecorder.Body.String(), `"text":"mockplugin "`) {
		t.Fatalf("sse body missing streamed text: %s", sseRecorder.Body.String())
	}

	internalStreamRequest := httptest.NewRequest(http.MethodPost, "/v1internal:streamGenerateContent?alt=sse",
		strings.NewReader(`{"model":"`+providerID+`/stream","request":{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}}`))
	internalStreamRequest.Header.Set("Authorization", "Bearer "+rawKey)
	internalStreamRecorder := httptest.NewRecorder()
	mux.ServeHTTP(internalStreamRecorder, internalStreamRequest)
	if internalStreamRecorder.Code != http.StatusOK {
		t.Fatalf("v1internal stream status = %d, body = %s", internalStreamRecorder.Code, internalStreamRecorder.Body.String())
	}
	if !strings.Contains(internalStreamRecorder.Body.String(), `"response":`) {
		t.Fatalf("v1internal stream missing response wrapper: %s", internalStreamRecorder.Body.String())
	}
}

func TestGoogleCountTokensModelsAndCodeAssist(t *testing.T) {
	handler, providerID, rawKey := setupGoogleHandlerWithToken(t, mockplugin.Chat(), models.AccessRules{
		AllowAllProviders: true,
		AllowAllModels:    true, AllowAllCredentials: true,
	})
	mux := http.NewServeMux()
	handler.Register(mux)

	countRequest := httptest.NewRequest(http.MethodPost, "/v1beta/models/"+providerID+"/chat:countTokens?key="+rawKey,
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hello world test"}]}]}`))
	countRecorder := httptest.NewRecorder()
	mux.ServeHTTP(countRecorder, countRequest)
	if countRecorder.Code != http.StatusOK {
		t.Fatalf("countTokens status = %d, body = %s", countRecorder.Code, countRecorder.Body.String())
	}
	var countResponse models.GoogleCountTokensResponse
	if err := json.Unmarshal(countRecorder.Body.Bytes(), &countResponse); err != nil || countResponse.TotalTokens <= 0 {
		t.Fatalf("countTokens response = %+v, err = %v", countResponse, err)
	}

	internalCountRequest := httptest.NewRequest(http.MethodPost, "/v1internal:countTokens",
		strings.NewReader(`{"model":"`+providerID+`/chat","request":{"contents":[{"role":"user","parts":[{"text":"hello world test"}]}]}}`))
	internalCountRequest.Header.Set("x-goog-api-key", rawKey)
	internalCountRecorder := httptest.NewRecorder()
	mux.ServeHTTP(internalCountRecorder, internalCountRequest)
	if internalCountRecorder.Code != http.StatusOK {
		t.Fatalf("v1internal countTokens status = %d, body = %s", internalCountRecorder.Code, internalCountRecorder.Body.String())
	}

	listRequest := httptest.NewRequest(http.MethodGet, "/v1beta/models?key="+rawKey, nil)
	listRecorder := httptest.NewRecorder()
	mux.ServeHTTP(listRecorder, listRequest)
	if listRecorder.Code != http.StatusOK {
		t.Fatalf("listModels status = %d, body = %s", listRecorder.Code, listRecorder.Body.String())
	}
	var listResponse models.GoogleModelListResponse
	if err := json.Unmarshal(listRecorder.Body.Bytes(), &listResponse); err != nil {
		t.Fatal(err)
	}
	if len(listResponse.Models) != 1 || listResponse.Models[0].Name != "models/"+providerID+"/chat" {
		t.Fatalf("listModels = %+v", listResponse)
	}

	retrieveRequest := httptest.NewRequest(http.MethodGet, "/v1beta/models/"+providerID+"/chat?key="+rawKey, nil)
	retrieveRecorder := httptest.NewRecorder()
	mux.ServeHTTP(retrieveRecorder, retrieveRequest)
	if retrieveRecorder.Code != http.StatusOK {
		t.Fatalf("retrieveModel status = %d, body = %s", retrieveRecorder.Code, retrieveRecorder.Body.String())
	}

	loadRequest := httptest.NewRequest(http.MethodPost, "/v1internal:loadCodeAssist", strings.NewReader(`{}`))
	loadRequest.Header.Set("x-goog-api-key", rawKey)
	loadRecorder := httptest.NewRecorder()
	mux.ServeHTTP(loadRecorder, loadRequest)
	if loadRecorder.Code != http.StatusOK || !strings.Contains(loadRecorder.Body.String(), `"cloudaicompanionProject"`) {
		t.Fatalf("loadCodeAssist status = %d, body = %s", loadRecorder.Code, loadRecorder.Body.String())
	}

	availableRequest := httptest.NewRequest(http.MethodPost, "/v1internal:fetchAvailableModels", strings.NewReader(`{}`))
	availableRequest.Header.Set("x-goog-api-key", rawKey)
	availableRecorder := httptest.NewRecorder()
	mux.ServeHTTP(availableRecorder, availableRequest)
	if availableRecorder.Code != http.StatusOK {
		t.Fatalf("fetchAvailableModels status = %d, body = %s", availableRecorder.Code, availableRecorder.Body.String())
	}
	var availableResponse models.GoogleInternalAvailableModelsResponse
	if err := json.Unmarshal(availableRecorder.Body.Bytes(), &availableResponse); err != nil {
		t.Fatal(err)
	}
	if _, ok := availableResponse.Models[providerID+"/chat"]; !ok {
		t.Fatalf("fetchAvailableModels missing %s/chat: %+v", providerID, availableResponse)
	}
}

func TestGoogleEmbeddingsEndToEnd(t *testing.T) {
	handler, providerID, rawKey := setupGoogleHandlerWithToken(t, mockplugin.Embeddings(), models.AccessRules{
		AllowAllProviders: true,
		AllowAllModels:    true, AllowAllCredentials: true,
	})
	mux := http.NewServeMux()
	handler.Register(mux)

	embedRequest := httptest.NewRequest(http.MethodPost, "/v1beta/models/"+providerID+"/embeddings:embedContent",
		strings.NewReader(`{"content":{"parts":[{"text":"hello"}]}}`))
	embedRequest.Header.Set("x-goog-api-key", rawKey)
	embedRecorder := httptest.NewRecorder()
	mux.ServeHTTP(embedRecorder, embedRequest)
	if embedRecorder.Code != http.StatusOK {
		t.Fatalf("embedContent status = %d, body = %s", embedRecorder.Code, embedRecorder.Body.String())
	}
	var embedResponse models.GoogleEmbedContentResponse
	if err := json.Unmarshal(embedRecorder.Body.Bytes(), &embedResponse); err != nil || len(embedResponse.Embedding.Values) != 3 {
		t.Fatalf("embedResponse = %+v, err = %v", embedResponse, err)
	}

	batchRequest := httptest.NewRequest(http.MethodPost, "/v1beta/models/"+providerID+"/embeddings:batchEmbedContents",
		strings.NewReader(`{"requests":[{"model":"models/`+providerID+`/embeddings","content":{"parts":[{"text":"a"}]}}]}`))
	batchRequest.Header.Set("x-goog-api-key", rawKey)
	batchRecorder := httptest.NewRecorder()
	mux.ServeHTTP(batchRecorder, batchRequest)
	if batchRecorder.Code != http.StatusOK {
		t.Fatalf("batchEmbedContents status = %d, body = %s", batchRecorder.Code, batchRecorder.Body.String())
	}
	var batchResponse models.GoogleBatchEmbedContentsResponse
	if err := json.Unmarshal(batchRecorder.Body.Bytes(), &batchResponse); err != nil || len(batchResponse.Embeddings) != 1 || len(batchResponse.Embeddings[0].Values) != 3 {
		t.Fatalf("batchResponse = %+v, err = %v", batchResponse, err)
	}
}

func TestGoogleStreamWriter_RespectsExplicitToolCallIndex(t *testing.T) {
	var out strings.Builder
	writer := newGoogleStreamWriter(&out, nil, "test/model", true, false)
	indexZero := 0
	indexOne := 1
	finish := "tool_calls"
	chunks := []models.StreamChunk{
		{
			ID: "c1", Object: "chat.completion.chunk", Model: "test/model",
			Choices: []models.StreamChunkChoice{{
				Delta: models.ChatMessage{
					Role: "assistant",
					ToolCalls: []models.ChatToolCall{
						{Index: &indexZero, ID: "call_0", Type: "function", Function: models.ChatToolFunction{Name: "tool_a", Arguments: `{"a":`}},
						{Index: &indexOne, ID: "call_1", Type: "function", Function: models.ChatToolFunction{Name: "tool_b", Arguments: `{"b":`}},
					},
				},
			}},
		},
		{
			ID: "c2", Object: "chat.completion.chunk", Model: "test/model",
			Choices: []models.StreamChunkChoice{{
				Delta: models.ChatMessage{
					ToolCalls: []models.ChatToolCall{
						{Index: &indexOne, Function: models.ChatToolFunction{Arguments: `2}`}},
						{Index: &indexZero, Function: models.ChatToolFunction{Arguments: `1}`}},
					},
				},
				FinishReason: &finish,
			}},
		},
	}
	for _, chunk := range chunks {
		encoded, err := json.Marshal(chunk)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte("data: " + string(encoded) + "\n\n")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := writer.Write([]byte("data: [DONE]\n\n")); err != nil {
		t.Fatal(err)
	}
	result := out.String()
	if !strings.Contains(result, `"name":"tool_a","args":{"a":1}`) || !strings.Contains(result, `"name":"tool_b","args":{"b":2}`) {
		t.Fatalf("reassembled tool arguments mismatch: %s", result)
	}
}
