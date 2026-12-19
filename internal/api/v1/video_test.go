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
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

func TestValidateVideoRequest(t *testing.T) {
	valid := &models.VideoGenerationRequest{Model: "mock/veo", Prompt: "a cat", Duration: 8}
	if err := validateVideoRequest(valid); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	imageOnly := &models.VideoGenerationRequest{
		Model:       "mock/veo",
		FrameImages: []models.VideoFrameImage{{Type: "image_url", ImageURL: &models.VideoReferenceURL{URL: "https://example.com/a.png"}, FrameType: "first_frame"}},
	}
	if err := validateVideoRequest(imageOnly); err != nil {
		t.Fatalf("image-only request rejected: %v", err)
	}
	cases := []struct {
		name    string
		request *models.VideoGenerationRequest
	}{
		{"missing model", &models.VideoGenerationRequest{Prompt: "a cat"}},
		{"missing prompt", &models.VideoGenerationRequest{Model: "mock/veo"}},
		{"negative duration", &models.VideoGenerationRequest{Model: "mock/veo", Prompt: "a cat", Duration: -1}},
		{"bad size", &models.VideoGenerationRequest{Model: "mock/veo", Prompt: "a cat", Size: "720p"}},
		{"bad frame type", &models.VideoGenerationRequest{Model: "mock/veo", FrameImages: []models.VideoFrameImage{{FrameType: "middle"}}}},
		{"frame without url", &models.VideoGenerationRequest{Model: "mock/veo", FrameImages: []models.VideoFrameImage{{FrameType: "first_frame"}}}},
		{"bad reference type", &models.VideoGenerationRequest{Model: "mock/veo", Prompt: "a cat", InputReferences: []models.VideoInputReference{{Type: "file"}}}},
		{"http callback", &models.VideoGenerationRequest{Model: "mock/veo", Prompt: "a cat", CallbackURL: "http://example.com/hook"}},
	}
	for _, testCase := range cases {
		if err := validateVideoRequest(testCase.request); err == nil {
			t.Fatalf("%s: expected rejection", testCase.name)
		}
	}
}

func TestListVideoModelsFiltersByGrant(t *testing.T) {
	database := testutil.SetupTestSQLite(t)
	providerService := provider.NewGorm(database)
	providerService.RegisterGoAdapter(&generic.Adapter{})
	credentialService := credential.NewGorm(database, providerService)
	modelInfoService := modelinfo.NewGorm(database, providerService, credentialService, time.Hour)
	ctx := context.Background()

	allowedProvider, err := providerService.Create(ctx, provider.CreateOptions{
		Name: "Allowed Video", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://example.com"},
	})
	if err != nil {
		t.Fatalf("create allowed provider: %v", err)
	}
	deniedProvider, err := providerService.Create(ctx, provider.CreateOptions{
		Name: "Denied Video", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://example.com"},
	})
	if err != nil {
		t.Fatalf("create denied provider: %v", err)
	}
	if err := modelInfoService.SetOverride(ctx, models.ModelOverride{
		ProviderID: allowedProvider.ID, Name: "veo-ok", Custom: true,
	}); err != nil {
		t.Fatalf("set allowed override: %v", err)
	}
	if err := modelInfoService.SetOverride(ctx, models.ModelOverride{
		ProviderID: deniedProvider.ID, Name: "veo-secret", Custom: true,
	}); err != nil {
		t.Fatalf("set denied override: %v", err)
	}
	if err := modelInfoService.PutSnapshot(ctx, allowedProvider.ID, []models.ModelInfo{
		{Name: "veo-ok", Endpoints: []string{models.EndpointVideos}},
	}, time.Now()); err != nil {
		t.Fatalf("seed allowed models: %v", err)
	}
	if err := modelInfoService.PutSnapshot(ctx, deniedProvider.ID, []models.ModelInfo{
		{Name: "veo-secret", Endpoints: []string{models.EndpointVideos}},
	}, time.Now()); err != nil {
		t.Fatalf("seed denied models: %v", err)
	}

	handler := &Handler{providerSvc: providerService, modelInfoSvc: modelInfoService}
	allRequest := httptest.NewRequest(http.MethodGet, "/v1/videos/models", nil)
	allRecorder := httptest.NewRecorder()
	handler.listVideoModels(allRecorder, allRequest, nil)
	var allResponse models.VideoModelsListResponse
	if err := json.Unmarshal(allRecorder.Body.Bytes(), &allResponse); err != nil {
		t.Fatalf("decode all: %v", err)
	}
	if len(allResponse.Data) != 2 {
		t.Fatalf("unfiltered fixture got %d models (%+v), want 2", len(allResponse.Data), allResponse.Data)
	}

	grant := &models.Grant{
		Subject:   models.GrantSubjectToken,
		SubjectID: "tok_video",
		Rules: models.AccessRules{
			AllowedProviders: []string{allowedProvider.ID},
			AllowAllModels:   true,
		},
	}
	request := httptest.NewRequest(http.MethodGet, "/v1/videos/models", nil)
	recorder := httptest.NewRecorder()
	handler.listVideoModels(recorder, request, grant)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", recorder.Code, recorder.Body.String())
	}
	var response models.VideoModelsListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(response.Data) != 1 || response.Data[0].ID != allowedProvider.ID+"/veo-ok" {
		t.Fatalf("got models %+v, want only %s/veo-ok", response.Data, allowedProvider.ID)
	}
}
