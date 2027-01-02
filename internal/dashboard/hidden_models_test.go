package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

func TestProviderModelSetOverrideHiddenPreservesDisabledAndStaysAvailable(t *testing.T) {
	parameters := buildWiredParams(t)
	handler, err := New(parameters)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	createdProvider, err := parameters.ProviderSvc.Create(ctx, provider.CreateOptions{
		Name:    "Test Provider",
		TypeKey: provider.TypeCustom,
		Config:  map[string]any{"base_url": "https://example.com"},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if err := parameters.ModelInfoSvc.PutSnapshot(ctx, createdProvider.ID, []models.ModelInfo{
		{Name: "m1", Endpoints: []string{models.EndpointChatCompletions}},
	}, time.Now()); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	putOverride := func(body string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPut, "/api/llm-router/dashboard/providers/"+createdProvider.ID+"/models/m1", bytes.NewBufferString(body))
		request.SetPathValue("id", createdProvider.ID)
		request.SetPathValue("model", "m1")
		request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
		recorder := httptest.NewRecorder()
		handler.apiProviderModelSetOverride(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("PUT override %s: got %d (%s), want 200", body, recorder.Code, recorder.Body.String())
		}
	}

	putOverride(`{"hidden":true}`)
	override, err := parameters.ModelInfoSvc.GetOverride(ctx, createdProvider.ID, "m1")
	if err != nil || !override.Hidden || override.Disabled {
		t.Fatalf("after hide: override=%+v err=%v", override, err)
	}

	putOverride(`{"disabled":true}`)
	override, err = parameters.ModelInfoSvc.GetOverride(ctx, createdProvider.ID, "m1")
	if err != nil || !override.Hidden || !override.Disabled {
		t.Fatalf("after disable: must preserve hidden, got override=%+v err=%v", override, err)
	}

	putOverride(`{"disabled":false}`)
	override, err = parameters.ModelInfoSvc.GetOverride(ctx, createdProvider.ID, "m1")
	if err != nil || !override.Hidden || override.Disabled {
		t.Fatalf("after enable: must preserve hidden, got override=%+v err=%v", override, err)
	}

	availableRequest := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/models/available", nil)
	availableRecorder := httptest.NewRecorder()
	handler.apiAvailableModels(availableRecorder, availableRequest)
	if availableRecorder.Code != http.StatusOK {
		t.Fatalf("GET available models: got %d (%s), want 200", availableRecorder.Code, availableRecorder.Body.String())
	}
	var available []availableModelView
	if err := json.Unmarshal(availableRecorder.Body.Bytes(), &available); err != nil {
		t.Fatalf("decode available: %v", err)
	}
	if len(available) != 1 || available[0].ModelName != "m1" || !available[0].Hidden || available[0].Disabled {
		t.Fatalf("available models must keep hidden model marked hidden: %+v", available)
	}
}
