package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

func TestManagedVirtualModelUpdatePreservesAutoSort(t *testing.T) {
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
	created := &models.VirtualModel{
		ID:          "managed-vm",
		Name:        "Managed VM",
		Description: "Managed",
		ManagedBy:   "provider:" + createdProvider.ID + ":chat",
		AutoSort:    true,
		Models:      []models.VirtualModelEntry{{ModelID: models.ModelId(createdProvider.ID + "/m1")}},
	}
	if err := parameters.VirtualSvc.Create(ctx, created); err != nil {
		t.Fatalf("create managed virtual model: %v", err)
	}
	payload, err := json.Marshal(models.VirtualModel{
		ID:          created.ID,
		Name:        created.Name,
		Description: created.Description,
		Models:      created.Models,
		Disabled:    true,
		AutoSort:    false,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	request := httptest.NewRequest(http.MethodPut, "/api/llm-router/dashboard/virtual-models/"+created.ID, bytes.NewReader(payload))
	request.SetPathValue("id", created.ID)
	request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
	recorder := httptest.NewRecorder()
	handler.apiVirtualModelsUpdate(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", recorder.Code, recorder.Body.String())
	}
	updated, err := parameters.VirtualSvc.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("get updated: %v", err)
	}
	if !updated.Disabled {
		t.Fatal("disabled toggle was not persisted")
	}
	if !updated.AutoSort {
		t.Fatal("managed virtual model AutoSort was overwritten by toggle-only update")
	}
}
