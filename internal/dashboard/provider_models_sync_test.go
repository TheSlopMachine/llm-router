package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/virtual"
)

// TestProviderModelsGetRebuildsManagedVirtuals proves viewing the provider
// models page heals missing managed virtual models: the view warms the
// cache from the upstream, then the warmed list rebuilds the managed rows.
// Before the fix the rebuild ran only on toggle, refresh, or explicit sync,
// so fresh providers showed no virtual models until an enable/disable flip.
func TestProviderModelsGetRebuildsManagedVirtuals(t *testing.T) {
	parameters := buildWiredParams(t)
	handler, err := New(parameters)
	if err != nil {
		t.Fatalf("New with wired params: %v", err)
	}
	ctx := context.Background()

	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/models" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		fmt.Fprint(writer, `{"object":"list","data":[{"id":"chat-model"}]}`)
	}))
	defer upstream.Close()

	created, err := parameters.ProviderSvc.Create(ctx, provider.CreateOptions{
		Name:    "Demo",
		TypeKey: "custom",
		Config:  map[string]any{"base_url": upstream.URL},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	// managed virtual models are off by default; the cache is still cold, so this creates none
	if _, err := parameters.VirtualSvc.SetProviderVirtualModelsEnabled(ctx, created.ID, true); err != nil {
		t.Fatalf("switch on virtual models: %v", err)
	}

	getModels := func() int {
		request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/providers/"+created.ID+"/models", nil)
		request.SetPathValue("id", created.ID)
		recorder := httptest.NewRecorder()
		handler.apiProviderModels(recorder, request)
		return recorder.Code
	}

	if code := getModels(); code != http.StatusOK {
		t.Fatalf("first models view status: got %d, want %d", code, http.StatusOK)
	}

	managed, err := parameters.VirtualSvc.List(ctx)
	if err != nil {
		t.Fatalf("list virtual models: %v", err)
	}
	wantMarker := virtual.ProviderMarker(created.ID, "chat")
	found := false
	for _, virtualModel := range managed {
		if virtualModel.ManagedBy == wantMarker {
			found = true
			if len(virtualModel.Models) != 1 || string(virtualModel.Models[0].ModelID) != created.ID+"/chat-model" {
				t.Fatalf("managed members: got %+v, want one %s/chat-model entry", virtualModel.Models, created.ID)
			}
		}
	}
	if !found {
		t.Fatalf("managed virtual model %q missing after viewing provider models", wantMarker)
	}

	if code := getModels(); code != http.StatusOK {
		t.Fatalf("second models view status: got %d, want %d (sync must be idempotent)", code, http.StatusOK)
	}
}

func TestAutoSyncOffPreservesCacheAndVirtualsAndRefreshesManually(t *testing.T) {
	parameters := buildWiredParams(t)
	handler, err := New(parameters)
	if err != nil {
		t.Fatalf("New with wired params: %v", err)
	}
	ctx := context.Background()

	parameters.ProviderSvc.SetOnChanged(func(change provider.Change) {
		if change.DiscoveryChanged {
			_ = parameters.ModelInfoSvc.InvalidateProvider(ctx, change.ProviderID)
		}
	})

	var upstreamCalls atomic.Int32
	var responseBody atomic.Value
	responseBody.Store(`{"object":"list","data":[{"id":"initial-model"}]}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/models" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		upstreamCalls.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		fmt.Fprint(writer, responseBody.Load().(string))
	}))
	defer upstream.Close()

	created, err := parameters.ProviderSvc.Create(ctx, provider.CreateOptions{
		Name:    "Demo",
		TypeKey: "custom",
		Config:  map[string]any{"base_url": upstream.URL},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if _, err := parameters.VirtualSvc.SetProviderVirtualModelsEnabled(ctx, created.ID, true); err != nil {
		t.Fatalf("enable virtual models: %v", err)
	}

	getModels := func() []map[string]any {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/providers/"+created.ID+"/models", nil)
		request.SetPathValue("id", created.ID)
		recorder := httptest.NewRecorder()
		handler.apiProviderModels(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET models status: %d (%s)", recorder.Code, recorder.Body.String())
		}
		var out []map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode models: %v", err)
		}
		return out
	}

	initial := getModels()
	if len(initial) != 1 || initial[0]["name"] != "initial-model" || upstreamCalls.Load() != 1 {
		t.Fatalf("initial models = %+v (calls=%d)", initial, upstreamCalls.Load())
	}

	// Toggle models_auto_sync off via dashboard PUT.
	updateBody := fmt.Sprintf(`{"name":"Demo","config":{"base_url":%q,"models_auto_sync":false,"test_imported_models":false,"disable_failed_models":false}}`, upstream.URL)
	updateReq := httptest.NewRequest(http.MethodPut, "/api/llm-router/dashboard/providers/"+created.ID, strings.NewReader(updateBody))
	updateReq.SetPathValue("id", created.ID)
	updateRec := httptest.NewRecorder()
	handler.apiProvidersUpdate(updateRec, updateReq)
	if updateRec.Code != http.StatusOK {
		t.Fatalf("PUT provider status: %d (%s)", updateRec.Code, updateRec.Body.String())
	}

	// Managed virtual models must remain intact after toggling off.
	managed, err := parameters.VirtualSvc.List(ctx)
	if err != nil {
		t.Fatalf("list virtual models: %v", err)
	}
	wantMarker := virtual.ProviderMarker(created.ID, "chat")
	foundManaged := false
	for _, vm := range managed {
		if vm.ManagedBy == wantMarker && len(vm.Models) == 1 {
			foundManaged = true
		}
	}
	if !foundManaged {
		t.Fatalf("managed virtual model %q disappeared after toggling auto sync off", wantMarker)
	}

	// Upstream catalog changes, but GET models must keep serving cached list with zero upstream calls.
	responseBody.Store(`{"object":"list","data":[{"id":"initial-model"},{"id":"new-model"}]}`)
	afterToggle := getModels()
	if len(afterToggle) != 1 || afterToggle[0]["name"] != "initial-model" || upstreamCalls.Load() != 1 {
		t.Fatalf("expected retained initial-model with 1 call, got %+v (calls=%d)", afterToggle, upstreamCalls.Load())
	}

	// Manual import refreshes from upstream.
	refreshReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/providers/"+created.ID+"/models/refresh", nil)
	refreshReq.SetPathValue("id", created.ID)
	refreshRec := httptest.NewRecorder()
	handler.apiProviderModelsRefresh(refreshRec, refreshReq)
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("POST refresh status: %d (%s)", refreshRec.Code, refreshRec.Body.String())
	}
	if upstreamCalls.Load() != 2 {
		t.Fatalf("expected manual refresh to call upstream, got %d calls", upstreamCalls.Load())
	}
	afterRefresh := getModels()
	if len(afterRefresh) != 2 {
		t.Fatalf("expected 2 models after manual refresh, got %+v", afterRefresh)
	}
}
