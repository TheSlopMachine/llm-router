package v1

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/httpkit"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

func TestExtractToken(t *testing.T) {
	bearer := httptest.NewRequest("GET", "/v1/models", nil)
	bearer.Header.Set("Authorization", "Bearer llmr_a")
	if got := extractToken(bearer); got != "llmr_a" {
		t.Fatalf("bearer: %q", got)
	}
	alias := httptest.NewRequest("GET", "/v1/models", nil)
	alias.Header.Set("x-api-key", "llmr_b")
	if got := extractToken(alias); got != "llmr_b" {
		t.Fatalf("x-api-key: %q", got)
	}
	both := httptest.NewRequest("GET", "/v1/models", nil)
	both.Header.Set("Authorization", "Bearer llmr_a")
	both.Header.Set("x-api-key", "llmr_b")
	if got := extractToken(both); got != "llmr_a" {
		t.Fatalf("precedence: %q", got)
	}
	none := httptest.NewRequest("GET", "/v1/models", nil)
	if got := extractToken(none); got != "" {
		t.Fatalf("empty: %q", got)
	}
	if isAnthropicStyle(none) {
		t.Fatal("plain request must not be anthropic style")
	}
	versioned := httptest.NewRequest("GET", "/v1/models", nil)
	versioned.Header.Set("anthropic-version", "2023-06-01")
	if !isAnthropicStyle(versioned) {
		t.Fatal("versioned request must be anthropic style")
	}
}

func TestWriteCompatError_Envelopes(t *testing.T) {
	h := &Handler{}
	open := httptest.NewRequest("GET", "/v1/models", nil)
	recorder := httptest.NewRecorder()
	h.writeCompatError(recorder, open, 404, "not_found", "missing", nil)
	var openBody models.OpenAIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &openBody); err != nil {
		t.Fatalf("openai envelope: %v", err)
	}
	anthropic := httptest.NewRequest("GET", "/v1/models", nil)
	anthropic.Header.Set("anthropic-version", "2023-06-01")
	anthropicRecorder := httptest.NewRecorder()
	h.writeCompatError(anthropicRecorder, anthropic, 404, "not_found", "missing", nil)
	var anthBody struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(anthropicRecorder.Body.Bytes(), &anthBody); err != nil {
		t.Fatalf("anthropic envelope: %v", err)
	}
	if anthBody.Type != "error" || anthBody.Error.Type != "invalid_request_error" || anthBody.Error.Message != "missing" {
		t.Fatalf("envelope: %+v", anthBody)
	}
	rate := httptest.NewRecorder()
	h.writeCompatError(rate, anthropic, 502, "rate_limit", "slow", nil)
	if rate.Code != 429 {
		t.Fatalf("rate status: %d", rate.Code)
	}
}

func TestFilterModelsByToken(t *testing.T) {
	token := &models.Grant{Subject: models.GrantSubjectToken, Rules: models.AccessRules{
		AllowAllProviders: true,
		AllowedModels:     []models.ModelId{"a/m1"},
	}}
	entries := []models.ModelEntry{{ID: "a/m1"}, {ID: "a/m2"}}
	kept := filterModelsByGrant(token, entries)
	if len(kept) != 1 || kept[0].ID != "a/m1" {
		t.Fatalf("kept: %+v", kept)
	}
	if got := filterModelsByGrant(token, nil); len(got) != 0 {
		t.Fatalf("nil must stay empty: %+v", got)
	}
}

func TestAnthropicModelList(t *testing.T) {
	output := anthropicModelList([]models.ModelEntry{{ID: "a/m", Object: "model", Created: 1700000000, Name: "M"}})
	if len(output.Data) != 1 || output.Data[0].Type != "model" || output.Data[0].CreatedAt == "" {
		t.Fatalf("list: %+v", output)
	}
	if output.FirstID == nil || *output.FirstID != "a/m" {
		t.Fatalf("first: %+v", output.FirstID)
	}
	empty := anthropicModelList(nil)
	if len(empty.Data) != 0 || empty.FirstID != nil {
		t.Fatalf("empty: %+v", empty)
	}
}

func TestCompletionFromOpenAI_Echo(t *testing.T) {
	echo := true
	request := &models.CompletionRequest{Prompt: []string{"say "}, Suffix: "hi", Echo: &echo}
	response := &models.ChatCompletionResponse{
		ID: "c1", Object: "chat.completion", Created: 1, Model: "mock/m",
		Choices: []models.ChatCompletionChoice{{Message: models.ChatMessage{Role: "assistant", Content: "yo"}, FinishReason: "stop"}},
	}
	output := completionFromOpenAI(response, request)
	if output.Object != "text_completion" || len(output.Choices) != 1 {
		t.Fatalf("response: %+v", output)
	}
	if output.Choices[0].Text != "say hi"+"yo" {
		t.Fatalf("echo text: %q", output.Choices[0].Text)
	}
}

func TestCompleteFromOpenAI(t *testing.T) {
	response := &models.ChatCompletionResponse{
		ID: "r1",
		Choices: []models.ChatCompletionChoice{{
			Message:      models.ChatMessage{Role: "assistant", Content: "done"},
			FinishReason: "length",
		}},
	}
	output := completeFromOpenAI(response, "mock/m")
	if output.Type != "completion" || output.Completion != "done" || output.StopReason != "max_tokens" {
		t.Fatalf("completion: %+v", output)
	}
}

func TestCompletionStreamWriter_Translates(t *testing.T) {
	var builder strings.Builder
	translatedWriter := &completionStreamWriter{w: &builder}
	chunk := `{"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`
	if _, err := translatedWriter.Write([]byte("data: " + chunk + "\n\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := translatedWriter.Write([]byte("data: [DONE]\n\n")); err != nil {
		t.Fatal(err)
	}
	got := builder.String()
	if !strings.Contains(got, `"object":"text_completion"`) || !strings.Contains(got, `"text":"hi"`) {
		t.Fatalf("translated: %q", got)
	}
	if !strings.Contains(got, "data: [DONE]") {
		t.Fatalf("done passthrough: %q", got)
	}
}

func TestCompletionStreamWriter_TranslatesRewrittenCRLFFrames(t *testing.T) {
	var builder strings.Builder
	translatedWriter := &completionStreamWriter{w: &builder}
	chunk := `{"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`
	if _, err := translatedWriter.Write([]byte("data: " + chunk + "\n\r\ndata: [DONE]\n\r\n")); err != nil {
		t.Fatal(err)
	}
	got := builder.String()
	if !strings.Contains(got, `"text":"hi"`) || !strings.HasSuffix(got, "data: [DONE]\n\n") {
		t.Fatalf("translated: %q", got)
	}
}

func TestCompletionStreamWriter_FailsOnOversizedFrame(t *testing.T) {
	translatedWriter := &completionStreamWriter{w: io.Discard}
	if _, err := translatedWriter.Write([]byte("data: " + strings.Repeat("x", httpkit.MaxSSEFrame))); err == nil {
		t.Fatal("a frame over the cap must fail the stream")
	}
}

func TestParseImageEditRequest(t *testing.T) {
	contentType, body := imageMultipart(t, map[string]string{"model": "mock/m", "prompt": "edit it", "n": "2"})
	request := httptest.NewRequest("POST", "/v1/images/edits", body)
	request.Header.Set("Content-Type", contentType)
	parsed, err := parseImageEditRequest(request, true)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.Model != "mock/m" || parsed.ImageB64 == "" || parsed.N != 2 {
		t.Fatalf("parsed: %+v", parsed.Model)
	}
	missingPromptContentType, missingPromptBody := imageMultipart(t, map[string]string{"model": "mock/m"})
	noprompt := httptest.NewRequest("POST", "/v1/images/edits", missingPromptBody)
	noprompt.Header.Set("Content-Type", missingPromptContentType)
	if _, err := parseImageEditRequest(noprompt, true); err == nil {
		t.Fatal("missing prompt must fail for edits")
	}
	variationContentType, variationBody := imageMultipart(t, map[string]string{"model": "mock/m"})
	variation := httptest.NewRequest("POST", "/v1/images/variations", variationBody)
	variation.Header.Set("Content-Type", variationContentType)
	vparsed, err := parseImageEditRequest(variation, false)
	if err != nil {
		t.Fatalf("variations allow empty prompt: %v", err)
	}
	if vparsed.ImageB64 == "" {
		t.Fatal("variation image missing")
	}
}

func imageMultipart(t *testing.T, fields map[string]string) (string, *strings.Reader) {
	t.Helper()
	boundary := "testboundary"
	var builder strings.Builder
	for key, value := range fields {
		builder.WriteString("--" + boundary + "\r\n")
		builder.WriteString(`Content-Disposition: form-data; name="` + key + "\"\r\n\r\n")
		builder.WriteString(value + "\r\n")
	}
	builder.WriteString("--" + boundary + "\r\n")
	builder.WriteString("Content-Disposition: form-data; name=\"image\"; filename=\"in.png\"\r\n")
	builder.WriteString("Content-Type: image/png\r\n\r\n")
	builder.WriteString("FAKEPNG\r\n")
	builder.WriteString("--" + boundary + "--\r\n")
	return "multipart/form-data; boundary=" + boundary, strings.NewReader(builder.String())
}

func TestParseJSONTranscriptionRequest(t *testing.T) {
	audio := base64.StdEncoding.EncodeToString([]byte("FAKEAUDIO"))
	body := `{"model":"mock/m","language":"en","input_audio":{"data":"` + audio + `","format":"wav"}}`
	request := httptest.NewRequest("POST", "/v1/audio/transcriptions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	parsed, loader, err := parseJSONTranscriptionRequest(request)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if loader != nil {
		t.Fatal("inline audio must not defer a download")
	}
	if string(parsed.File) != "FAKEAUDIO" || parsed.FileName != "clip.wav" {
		t.Fatalf("file: %+v", parsed)
	}
	bad := httptest.NewRequest("POST", "/v1/audio/transcriptions", strings.NewReader(`{"model":"mock/m"}`))
	bad.Header.Set("Content-Type", "application/json")
	if _, _, err := parseJSONTranscriptionRequest(bad); err == nil {
		t.Fatal("missing input_audio must fail")
	}
}

func TestJSONTranscriptionURLDefersAndBlocksPrivateTargets(t *testing.T) {
	fetched := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetched = true
		_, _ = w.Write([]byte("AUDIO"))
	}))
	defer upstream.Close()
	body := `{"model":"mock/m","input_audio":{"data":"` + upstream.URL + `/clip.wav","format":"wav"}}`
	request := httptest.NewRequest("POST", "/v1/audio/transcriptions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	parsed, loader, err := parseJSONTranscriptionRequest(request)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if loader == nil || fetched || parsed.File != nil {
		t.Fatal("URL audio must stay unfetched until the loader runs")
	}
	err = loader(request)
	if !errors.Is(err, errAudioDownload) {
		t.Fatalf("loopback URL must fail with the generic download error, got %v", err)
	}
	if fetched {
		t.Fatal("loopback URL must never be fetched")
	}
}

func TestTranscriptionDeniedModelNeverDownloads(t *testing.T) {
	fetched := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetched = true
	}))
	defer upstream.Close()
	body := `{"model":"other/m","input_audio":{"data":"` + upstream.URL + `/clip.wav"}}`
	request := httptest.NewRequest("POST", "/v1/audio/transcriptions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	token := &models.Grant{Subject: models.GrantSubjectToken, Rules: models.AccessRules{AllowedProviders: []string{"mock"}, AllowAllModels: true}}
	handler := &Handler{}
	if _, ok := handler.readTranscriptionRequest(recorder, request, token); ok {
		t.Fatal("denied model must stop the request")
	}
	if recorder.Code != http.StatusForbidden || fetched {
		t.Fatalf("want 403 without download, got %d fetched=%v", recorder.Code, fetched)
	}
}
