package v1

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/adapters/generic"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestHiddenModelsOmittedFromAPIListingsButPreservedForVirtualMetadata(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	providerService := provider.NewGorm(database)
	providerService.RegisterGoAdapter(&generic.Adapter{})
	credentialService := credential.NewGorm(database, providerService)
	modelInfoService := modelinfo.NewGorm(database, providerService, credentialService, time.Hour)
	virtualService := virtual.NewGorm(database, providerService, modelInfoService)
	ctx := context.Background()

	instance, err := providerService.Create(ctx, provider.CreateOptions{
		Name: "Demo", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://example.com"},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if err := modelInfoService.PutSnapshot(ctx, instance.ID, []models.ModelInfo{
		{
			Name:             "visible-chat",
			DisplayName:      "Visible Chat",
			ContextWindow:    64000,
			MaxTokens:        4096,
			InputModalities:  []string{"text"},
			OutputModalities: []string{"text"},
			Endpoints:        []string{models.EndpointChatCompletions},
		},
		{
			Name:             "hidden-chat",
			DisplayName:      "Hidden Chat",
			ContextWindow:    200000,
			MaxTokens:        8192,
			Capabilities:     []string{"tools"},
			InputModalities:  []string{"text", "image"},
			OutputModalities: []string{"text"},
			Endpoints:        []string{models.EndpointChatCompletions},
		},
		{
			Name:        "hidden-video",
			DisplayName: "Hidden Video",
			Endpoints:   []string{models.EndpointVideos},
		},
	}, time.Now()); err != nil {
		t.Fatalf("put snapshot: %v", err)
	}
	for _, name := range []string{"hidden-chat", "hidden-video"} {
		if err := modelInfoService.SetOverride(ctx, models.ModelOverride{ProviderID: instance.ID, Name: name, Hidden: true}); err != nil {
			t.Fatalf("hide %s: %v", name, err)
		}
	}
	visibleChatVM := &models.VirtualModel{
		Name:   "Public Chat",
		Models: []models.VirtualModelEntry{{ModelID: models.ModelId(instance.ID + "/hidden-chat")}},
	}
	if err := virtualService.Create(ctx, visibleChatVM); err != nil {
		t.Fatalf("create visible chat vm: %v", err)
	}
	hiddenVM := &models.VirtualModel{
		Name:   "Secret Chat",
		Hidden: true,
		Models: []models.VirtualModelEntry{{ModelID: models.ModelId(instance.ID + "/visible-chat")}},
	}
	if err := virtualService.Create(ctx, hiddenVM); err != nil {
		t.Fatalf("create hidden vm: %v", err)
	}
	visibleVideoVM := &models.VirtualModel{
		Name:   "Public Video",
		Models: []models.VirtualModelEntry{{ModelID: models.ModelId(instance.ID + "/hidden-video")}},
	}
	if err := virtualService.Create(ctx, visibleVideoVM); err != nil {
		t.Fatalf("create visible video vm: %v", err)
	}

	handler := &Handler{providerSvc: providerService, modelInfoSvc: modelInfoService, virtualSvc: virtualService}

	// OpenAI /v1/models
	openAIRecorder := httptest.NewRecorder()
	handler.listModels(openAIRecorder, httptest.NewRequest(http.MethodGet, "/v1/models", nil), nil)
	if openAIRecorder.Code != http.StatusOK {
		t.Fatalf("GET /v1/models status = %d (%s)", openAIRecorder.Code, openAIRecorder.Body.String())
	}
	var openAIResp models.ModelListResponse
	if err := json.Unmarshal(openAIRecorder.Body.Bytes(), &openAIResp); err != nil {
		t.Fatalf("decode /v1/models: %v", err)
	}
	byID := map[string]models.ModelEntry{}
	for _, entry := range openAIResp.Data {
		byID[entry.ID] = entry
	}
	for _, omitted := range []string{instance.ID + "/hidden-chat", instance.ID + "/hidden-video", "virtual/" + hiddenVM.ID} {
		if _, found := byID[omitted]; found {
			t.Fatalf("hidden model %q leaked in GET /v1/models: %+v", omitted, openAIResp.Data)
		}
	}
	if _, found := byID[instance.ID+"/visible-chat"]; !found {
		t.Fatalf("visible-chat missing from GET /v1/models: %+v", openAIResp.Data)
	}
	chatVM, found := byID["virtual/"+visibleChatVM.ID]
	if !found {
		t.Fatalf("visible virtual model backed by hidden member vanished: %+v", openAIResp.Data)
	}
	if chatVM.ContextLength != 200000 || chatVM.MaxCompletionTokens != 8192 {
		t.Fatalf("visible virtual model lost folded metadata from hidden member: %+v", chatVM)
	}
	if chatVM.Architecture == nil || chatVM.Architecture.Modality != "image+text->text" {
		t.Fatalf("visible virtual model lost architecture from hidden member: %+v", chatVM.Architecture)
	}

	// Anthropic /v1/models
	anthropicReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	anthropicReq.Header.Set("anthropic-version", "2023-06-01")
	anthropicRec := httptest.NewRecorder()
	handler.listModels(anthropicRec, anthropicReq, nil)
	var anthropicResp models.AnthropicModelListResponse
	if err := json.Unmarshal(anthropicRec.Body.Bytes(), &anthropicResp); err != nil {
		t.Fatalf("decode anthropic /v1/models: %v", err)
	}
	for _, entry := range anthropicResp.Data {
		if entry.ID == instance.ID+"/hidden-chat" || entry.ID == "virtual/"+hiddenVM.ID {
			t.Fatalf("hidden model %q leaked in Anthropic /v1/models", entry.ID)
		}
	}

	// Google /v1beta/models
	googleRec := httptest.NewRecorder()
	handler.googleListModels(googleRec, httptest.NewRequest(http.MethodGet, "/v1beta/models", nil), nil)
	var googleResp models.GoogleModelListResponse
	if err := json.Unmarshal(googleRec.Body.Bytes(), &googleResp); err != nil {
		t.Fatalf("decode /v1beta/models: %v", err)
	}
	for _, entry := range googleResp.Models {
		if entry.Name == "models/"+instance.ID+"/hidden-chat" || entry.Name == "models/virtual/"+hiddenVM.ID {
			t.Fatalf("hidden model %q leaked in /v1beta/models", entry.Name)
		}
	}

	// Google internal fetchAvailableModels
	internalRec := httptest.NewRecorder()
	handler.googleInternalFetchAvailableModels(internalRec, httptest.NewRequest(http.MethodPost, "/v1internal:fetchAvailableModels", nil), nil)
	var internalResp models.GoogleInternalAvailableModelsResponse
	if err := json.Unmarshal(internalRec.Body.Bytes(), &internalResp); err != nil {
		t.Fatalf("decode internal models: %v", err)
	}
	if _, found := internalResp.Models[instance.ID+"/hidden-chat"]; found {
		t.Fatal("hidden-chat leaked in googleInternalFetchAvailableModels")
	}
	if _, found := internalResp.Models["virtual/"+hiddenVM.ID]; found {
		t.Fatal("hidden virtual model leaked in googleInternalFetchAvailableModels")
	}

	// Video /v1/videos/models
	videoRec := httptest.NewRecorder()
	handler.listVideoModels(videoRec, httptest.NewRequest(http.MethodGet, "/v1/videos/models", nil), nil)
	var videoResp models.VideoModelsListResponse
	if err := json.Unmarshal(videoRec.Body.Bytes(), &videoResp); err != nil {
		t.Fatalf("decode /v1/videos/models: %v", err)
	}
	if len(videoResp.Data) != 1 || videoResp.Data[0].ID != "virtual/"+visibleVideoVM.ID {
		t.Fatalf("/v1/videos/models got %+v, want only virtual/%s", videoResp.Data, visibleVideoVM.ID)
	}

	// Retrieve endpoints: hidden models return 404; visible virtual model with hidden member returns 200.
	for _, path := range []string{
		"/v1/models/" + instance.ID + "/hidden-chat",
		"/v1/models/virtual/" + hiddenVM.ID,
	} {
		rec := httptest.NewRecorder()
		handler.retrieveModel(rec, httptest.NewRequest(http.MethodGet, path, nil), nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d (%s), want 404", path, rec.Code, rec.Body.String())
		}
	}
	googleRetrieveReq := httptest.NewRequest(http.MethodGet, "/v1beta/models/"+instance.ID+"/hidden-chat", nil)
	googleRetrieveReq.SetPathValue("path", instance.ID+"/hidden-chat")
	googleRetrieveRec := httptest.NewRecorder()
	handler.googleRetrieveModel(googleRetrieveRec, googleRetrieveReq, nil)
	if googleRetrieveRec.Code != http.StatusNotFound {
		t.Fatalf("GET /v1beta/models/hidden-chat status = %d (%s), want 404", googleRetrieveRec.Code, googleRetrieveRec.Body.String())
	}

	vmRetrieveRec := httptest.NewRecorder()
	handler.retrieveModel(vmRetrieveRec, httptest.NewRequest(http.MethodGet, "/v1/models/virtual/"+visibleChatVM.ID, nil), nil)
	if vmRetrieveRec.Code != http.StatusOK {
		t.Fatalf("GET visible virtual model backed by hidden member status = %d (%s), want 200", vmRetrieveRec.Code, vmRetrieveRec.Body.String())
	}
	var retrieved map[string]any
	if err := json.Unmarshal(vmRetrieveRec.Body.Bytes(), &retrieved); err != nil {
		t.Fatalf("decode retrieved vm: %v", err)
	}
	if retrieved["context_length"] != float64(200000) {
		t.Fatalf("retrieved virtual model context_length = %v, want 200000", retrieved["context_length"])
	}
}
