package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/adapters/generic"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/network"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	networkadapter "github.com/TheSlopMachine/llm-router/providers/network"
)

func setupNetworkDashboardHandler(t *testing.T) (*Handler, *provider.GormService, *credential.GormService, *network.Service) {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	providers := provider.NewGorm(database)
	providers.RegisterGoAdapter(&generic.Adapter{})
	credentials := credential.NewGorm(database, providers)
	modelInfo := modelinfo.NewGorm(database, providers, credentials, time.Hour)
	networkService := network.New(network.Dependencies{
		Database:      database,
		Providers:     providers,
		Credentials:   credentials,
		ModelInfo:     modelInfo,
		RouterVersion: "test",
	})
	if err := networkService.Start(context.Background()); err != nil {
		t.Fatalf("start network service: %v", err)
	}
	t.Cleanup(networkService.Stop)
	providers.RegisterGoAdapter(networkadapter.New())

	handler := &Handler{
		gormProviderService: providers,
		networkService:      networkService,
	}
	return handler, providers, credentials, networkService
}

func TestNetworkReadyAndDecodeErrors(t *testing.T) {
	emptyHandler := &Handler{}
	routes := []struct {
		name    string
		call    func(http.ResponseWriter, *http.Request)
		method  string
		target  string
		pathVal map[string]string
	}{
		{"list", emptyHandler.apiNetworksList, http.MethodGet, "/api/llm-router/dashboard/networks", nil},
		{"create", emptyHandler.apiNetworksCreate, http.MethodPost, "/api/llm-router/dashboard/networks", nil},
		{"preview", emptyHandler.apiNetworksPreview, http.MethodPost, "/api/llm-router/dashboard/networks/preview", nil},
		{"join", emptyHandler.apiNetworksJoin, http.MethodPost, "/api/llm-router/dashboard/networks/join", nil},
		{"get", emptyHandler.apiNetworksGet, http.MethodGet, "/api/llm-router/dashboard/networks/n1", map[string]string{"id": "n1"}},
		{"update", emptyHandler.apiNetworksUpdate, http.MethodPatch, "/api/llm-router/dashboard/networks/n1", map[string]string{"id": "n1"}},
		{"leave", emptyHandler.apiNetworksLeave, http.MethodDelete, "/api/llm-router/dashboard/networks/n1", map[string]string{"id": "n1"}},
		{"reachability", emptyHandler.apiNetworksReachability, http.MethodPost, "/api/llm-router/dashboard/networks/n1/reachability", map[string]string{"id": "n1"}},
		{"invite_create", emptyHandler.apiNetworksInviteCreate, http.MethodPost, "/api/llm-router/dashboard/networks/n1/invites", map[string]string{"id": "n1"}},
		{"invite_revoke", emptyHandler.apiNetworksInviteRevoke, http.MethodDelete, "/api/llm-router/dashboard/networks/n1/invites/i1", map[string]string{"id": "n1", "inviteId": "i1"}},
		{"member_remove", emptyHandler.apiNetworksMemberRemove, http.MethodDelete, "/api/llm-router/dashboard/networks/n1/members/m1", map[string]string{"id": "n1", "nodeId": "m1"}},
		{"share_create", emptyHandler.apiNetworksShareCreate, http.MethodPost, "/api/llm-router/dashboard/networks/n1/shares", map[string]string{"id": "n1"}},
		{"share_update", emptyHandler.apiNetworksShareUpdate, http.MethodPut, "/api/llm-router/dashboard/networks/n1/shares/s1", map[string]string{"id": "n1", "shareId": "s1"}},
		{"share_delete", emptyHandler.apiNetworksShareDelete, http.MethodDelete, "/api/llm-router/dashboard/networks/n1/shares/s1", map[string]string{"id": "n1", "shareId": "s1"}},
	}
	for _, route := range routes {
		request := httptest.NewRequest(route.method, route.target, strings.NewReader(`{}`))
		for key, value := range route.pathVal {
			request.SetPathValue(key, value)
		}
		recorder := httptest.NewRecorder()
		route.call(recorder, request)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("%s with nil service: status = %d, want 503", route.name, recorder.Code)
		}
	}

	handler, _, _, _ := setupNetworkDashboardHandler(t)
	badJSON := []struct {
		name string
		call func(http.ResponseWriter, *http.Request)
	}{
		{"create", handler.apiNetworksCreate},
		{"preview", handler.apiNetworksPreview},
		{"join", handler.apiNetworksJoin},
		{"update", handler.apiNetworksUpdate},
		{"share_create", handler.apiNetworksShareCreate},
		{"share_update", handler.apiNetworksShareUpdate},
	}
	for _, tc := range badJSON {
		request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{invalid`))
		recorder := httptest.NewRecorder()
		tc.call(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s invalid JSON: status = %d, want 400", tc.name, recorder.Code)
		}
	}
}

func TestNetworkFailureMapping(t *testing.T) {
	handler := &Handler{}
	for _, mapping := range networkErrorCodes {
		recorder := httptest.NewRecorder()
		handler.networkFailure(recorder, "op", fmt.Errorf("wrapped: %w", mapping.sentinel))
		if recorder.Code != mapping.status {
			t.Errorf("sentinel %v: status = %d, want %d", mapping.code, recorder.Code, mapping.status)
		}
		var body models.ErrorResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Code != mapping.code {
			t.Errorf("sentinel %v: body = %+v, err=%v", mapping.code, body, err)
		}
	}

	genericCases := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"not_found", apierrors.ErrNotFound, http.StatusNotFound},
		{"invalid_input", apierrors.ErrInvalidInput, http.StatusBadRequest},
		{"already_exists", apierrors.ErrAlreadyExists, http.StatusConflict},
		{"unknown", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, tc := range genericCases {
		recorder := httptest.NewRecorder()
		handler.networkFailure(recorder, tc.name, tc.err)
		if recorder.Code != tc.wantStatus {
			t.Errorf("%s: status = %d, want %d", tc.name, recorder.Code, tc.wantStatus)
		}
	}
}

func TestNetworkDashboardRoutesHappyAndErrorPaths(t *testing.T) {
	handler, providers, _, _ := setupNetworkDashboardHandler(t)
	ctx := context.Background()

	// Create network.
	rec := httptest.NewRecorder()
	handler.apiNetworksCreate(rec, httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks", strings.NewReader(`{"name":"Lab"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created models.NetworkView
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}

	// Create error (empty name).
	rec = httptest.NewRecorder()
	handler.apiNetworksCreate(rec, httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks", strings.NewReader(`{"name":""}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create empty name status=%d", rec.Code)
	}

	// List networks.
	rec = httptest.NewRecorder()
	handler.apiNetworksList(rec, httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/networks", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list status=%d", rec.Code)
	}

	// Get network (happy + 404).
	getReq := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/networks/"+created.ID, nil)
	getReq.SetPathValue("id", created.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksGet(rec, getReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status=%d", rec.Code)
	}
	missingReq := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/networks/missing", nil)
	missingReq.SetPathValue("id", "missing")
	rec = httptest.NewRecorder()
	handler.apiNetworksGet(rec, missingReq)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get missing status=%d", rec.Code)
	}

	// Update network (happy + error).
	updateReq := httptest.NewRequest(http.MethodPatch, "/api/llm-router/dashboard/networks/"+created.ID, strings.NewReader(`{"public_address":"https://alpha.example"}`))
	updateReq.SetPathValue("id", created.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksUpdate(rec, updateReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", rec.Code, rec.Body.String())
	}
	badUpdateReq := httptest.NewRequest(http.MethodPatch, "/api/llm-router/dashboard/networks/"+created.ID, strings.NewReader(`{"public_address":"ftp://bad"}`))
	badUpdateReq.SetPathValue("id", created.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksUpdate(rec, badUpdateReq)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad update status=%d", rec.Code)
	}

	// Reachability (happy response with Reachable:false + missing network 404).
	reachReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks/"+created.ID+"/reachability", nil)
	reachReq.SetPathValue("id", created.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksReachability(rec, reachReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("reachability status=%d", rec.Code)
	}
	reachMissing := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks/missing/reachability", nil)
	reachMissing.SetPathValue("id", "missing")
	rec = httptest.NewRecorder()
	handler.apiNetworksReachability(rec, reachMissing)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("reachability missing status=%d", rec.Code)
	}

	// Invite create, preview, join error, revoke.
	invReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks/"+created.ID+"/invites", nil)
	invReq.SetPathValue("id", created.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksInviteCreate(rec, invReq)
	if rec.Code != http.StatusCreated {
		t.Fatalf("invite create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var inv models.NetworkInviteCreated
	_ = json.Unmarshal(rec.Body.Bytes(), &inv)

	invMissing := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks/missing/invites", nil)
	invMissing.SetPathValue("id", "missing")
	rec = httptest.NewRecorder()
	handler.apiNetworksInviteCreate(rec, invMissing)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("invite create missing status=%d", rec.Code)
	}

	prevBody, _ := json.Marshal(models.NetworkJoinInput{Invite: inv.Code})
	rec = httptest.NewRecorder()
	handler.apiNetworksPreview(rec, httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks/preview", strings.NewReader(string(prevBody))))
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.apiNetworksPreview(rec, httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks/preview", strings.NewReader(`{"invite":"bad"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("preview bad status=%d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.apiNetworksJoin(rec, httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks/join", strings.NewReader(string(prevBody))))
	if rec.Code != http.StatusConflict {
		t.Fatalf("join already joined status=%d", rec.Code)
	}

	revReq := httptest.NewRequest(http.MethodDelete, "/api/llm-router/dashboard/networks/"+created.ID+"/invites/"+inv.ID, nil)
	revReq.SetPathValue("id", created.ID)
	revReq.SetPathValue("inviteId", inv.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksInviteRevoke(rec, revReq)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.apiNetworksInviteRevoke(rec, revReq)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("revoke missing status=%d", rec.Code)
	}

	// Remove member error.
	remReq := httptest.NewRequest(http.MethodDelete, "/api/llm-router/dashboard/networks/"+created.ID+"/members/missing", nil)
	remReq.SetPathValue("id", created.ID)
	remReq.SetPathValue("nodeId", "missing")
	rec = httptest.NewRecorder()
	handler.apiNetworksMemberRemove(rec, remReq)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("remove missing status=%d", rec.Code)
	}

	// Share create, update, delete.
	instance, err := providers.Create(ctx, provider.CreateOptions{Name: "pool", TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://upstream.example/v1"}})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	shareBody, _ := json.Marshal(models.NetworkShareInput{ProviderID: instance.ID, AllModels: true, AllCredentials: true})
	shareReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks/"+created.ID+"/shares", strings.NewReader(string(shareBody)))
	shareReq.SetPathValue("id", created.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksShareCreate(rec, shareReq)
	if rec.Code != http.StatusCreated {
		t.Fatalf("share create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var createdShare models.NetworkShare
	_ = json.Unmarshal(rec.Body.Bytes(), &createdShare)

	dupShareReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/networks/"+created.ID+"/shares", strings.NewReader(string(shareBody)))
	dupShareReq.SetPathValue("id", created.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksShareCreate(rec, dupShareReq)
	if rec.Code != http.StatusConflict {
		t.Fatalf("share duplicate status=%d", rec.Code)
	}

	putShareReq := httptest.NewRequest(http.MethodPut, "/api/llm-router/dashboard/networks/"+created.ID+"/shares/"+createdShare.ID, strings.NewReader(`{"all_models":true,"all_credentials":true,"max_concurrent":3}`))
	putShareReq.SetPathValue("id", created.ID)
	putShareReq.SetPathValue("shareId", createdShare.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksShareUpdate(rec, putShareReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("share update status=%d body=%s", rec.Code, rec.Body.String())
	}
	putShareMissing := httptest.NewRequest(http.MethodPut, "/api/llm-router/dashboard/networks/"+created.ID+"/shares/missing", strings.NewReader(`{"all_models":true,"all_credentials":true,"max_concurrent":3}`))
	putShareMissing.SetPathValue("id", created.ID)
	putShareMissing.SetPathValue("shareId", "missing")
	rec = httptest.NewRecorder()
	handler.apiNetworksShareUpdate(rec, putShareMissing)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("share update missing status=%d", rec.Code)
	}

	delShareReq := httptest.NewRequest(http.MethodDelete, "/api/llm-router/dashboard/networks/"+created.ID+"/shares/"+createdShare.ID, nil)
	delShareReq.SetPathValue("id", created.ID)
	delShareReq.SetPathValue("shareId", createdShare.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksShareDelete(rec, delShareReq)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("share delete status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.apiNetworksShareDelete(rec, delShareReq)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("share delete missing status=%d", rec.Code)
	}

	// apiProvidersUpdate pins the model automation of network-backed rows.
	if err := providers.EnsureNetworkBacked(ctx, "kiro", "Kiro"); err != nil {
		t.Fatalf("network-backed row: %v", err)
	}
	provUpdateReq := httptest.NewRequest(http.MethodPut, "/api/llm-router/dashboard/providers/kiro", strings.NewReader(`{"config":{"test_imported_models":true,"disable_failed_models":true,"models_auto_sync":true}}`))
	provUpdateReq.SetPathValue("id", "kiro")
	rec = httptest.NewRecorder()
	handler.apiProvidersUpdate(rec, provUpdateReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("provider update status=%d body=%s", rec.Code, rec.Body.String())
	}
	updatedProvider, err := providers.Get(ctx, "kiro")
	if err != nil {
		t.Fatalf("get updated provider: %v", err)
	}
	if updatedProvider.Config["test_imported_models"] != false || updatedProvider.Config["disable_failed_models"] != false || updatedProvider.Config["models_auto_sync"] != false {
		t.Fatalf("network-backed settings not pinned: %+v", updatedProvider.Config)
	}

	// A network-backed row no peer offers can be deleted from the dashboard.
	deleteReq := httptest.NewRequest(http.MethodDelete, "/api/llm-router/dashboard/providers/kiro", nil)
	deleteReq.SetPathValue("id", "kiro")
	rec = httptest.NewRecorder()
	handler.apiProvidersDelete(rec, deleteReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("network-backed delete status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Leave network (happy + 404).
	leaveReq := httptest.NewRequest(http.MethodDelete, "/api/llm-router/dashboard/networks/"+created.ID, nil)
	leaveReq.SetPathValue("id", created.ID)
	rec = httptest.NewRecorder()
	handler.apiNetworksLeave(rec, leaveReq)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("leave status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.apiNetworksLeave(rec, leaveReq)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("leave missing status=%d", rec.Code)
	}
}
