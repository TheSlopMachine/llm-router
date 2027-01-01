package dashboard

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
	"github.com/TheSlopMachine/llm-router/internal/services/videojobs"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const perAccountPlugin = `
local plugin = require("plugin")
plugin.manifest { id = "test/per-account", name = "PerAccount", version = "1.0.0", api = "3.0", hosts = { "api.per-account.example" } }
plugin.provider("peracc", {
  credentials = { require("ui").raw_json_form },
  models_per_credential = true,
  models = function(ctx, credential)
    if credential.label == "one" then
      return { { name = "model-a" }, { name = "model-b" } }
    end
    return { { name = "model-a" }, { name = "model-c" } }
  end,
  chat = function() end,
  test_model = function(ctx, model)
    local usable = ctx.credentials:usable { model = model.name }
    if #usable == 0 then return "unknown", "no usable credential" end
    local state = usable[1].data[model.name]
    if state == "ok" then return "healthy", nil, "ok" end
    if state == "dead" then return "unhealthy", "model unavailable here" end
    return "unknown", "inconclusive"
  end,
})
`

type perAccountFixture struct {
	handler    *Handler
	providerID string
	credOne    *models.Credential
	credTwo    *models.Credential
}

func newPerAccountFixture(t *testing.T, disableFailed bool) *perAccountFixture {
	t.Helper()
	ctx := context.Background()
	database := testutil.SetupTestSQLite(t)
	providerService := provider.NewGorm(database)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("new lua service: %v", err)
	}
	providerService.SetLuaService(luaService)
	if _, err := luaService.InstallSQLite(ctx, []byte(perAccountPlugin), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	instance, err := providerService.Create(ctx, provider.CreateOptions{
		Name: "PerAcc", TypeKey: "peracc",
		Config: map[string]any{"disable_failed_models": disableFailed},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	credentialService := credential.NewGorm(database, providerService)
	metersService := meters.New(database, func(context.Context, string) ([]luaplugin.MeterDescriptor, error) {
		return nil, nil
	}, nil, nil)
	luaService.SetUsageRecorder(metersService)
	credOne, err := credentialService.Add(ctx, credential.AddOptions{
		ProviderID: instance.ID, Label: "one",
		Data: map[string]any{"model-a": "dead", "model-b": "dead"},
	})
	if err != nil {
		t.Fatalf("add cred one: %v", err)
	}
	credTwo, err := credentialService.Add(ctx, credential.AddOptions{
		ProviderID: instance.ID, Label: "two",
		Data: map[string]any{"model-a": "ok", "model-c": "ok"},
	})
	if err != nil {
		t.Fatalf("add cred two: %v", err)
	}
	modelInfoService := modelinfo.NewGorm(database, providerService, credentialService, time.Hour)
	if err := modelInfoService.SetOverride(ctx, models.ModelOverride{ProviderID: instance.ID, Name: "custom-x", Custom: true}); err != nil {
		t.Fatalf("add custom model: %v", err)
	}
	if _, err := modelInfoService.GetModelInfos(ctx, instance.ID); err != nil {
		t.Fatalf("warm catalog: %v", err)
	}
	return &perAccountFixture{
		providerID: instance.ID,
		credOne:    credOne,
		credTwo:    credTwo,
		handler: &Handler{
			luaService:            luaService,
			gormProviderService:   providerService,
			gormCredentialService: credentialService,
			gormModelInfoService:  modelInfoService,
			metersService:         metersService,
			routerService:         router.New(providerService, credentialService, modelInfoService, videojobs.New(database), nil, nil, slog.Default()),
		},
	}
}

func (fixture *perAccountFixture) listModels(t *testing.T, query string) []providerModelView {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/providers/"+fixture.providerID+"/models"+query, nil)
	request.SetPathValue("id", fixture.providerID)
	recorder := httptest.NewRecorder()
	fixture.handler.apiProviderModels(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("list models %q: got %d (%s)", query, recorder.Code, recorder.Body.String())
	}
	var views []providerModelView
	if err := json.Unmarshal(recorder.Body.Bytes(), &views); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	return views
}

func (fixture *perAccountFixture) testModel(t *testing.T, modelName, credentialID string) map[string]any {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{
		"model_id":      fixture.providerID + "/" + modelName,
		"endpoint":      "chat",
		"credential_id": credentialID,
	})
	request := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/models/test", strings.NewReader(string(payload)))
	recorder := httptest.NewRecorder()
	fixture.handler.apiModelTest(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("test model: got %d (%s)", recorder.Code, recorder.Body.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode test result: %v", err)
	}
	return decoded
}

func modelNames(views []providerModelView) []string {
	names := make([]string, len(views))
	for i, view := range views {
		names[i] = view.Name
	}
	return names
}

func findView(views []providerModelView, name string) providerModelView {
	for _, view := range views {
		if view.Name == name {
			return view
		}
	}
	return providerModelView{}
}

func TestPerAccountModelUnionAndAggregation(t *testing.T) {
	fixture := newPerAccountFixture(t, true)

	// Union shows A, B, C, and custom-x in All accounts.
	all := fixture.listModels(t, "?peek=1")
	names := modelNames(all)
	for _, want := range []string{"model-a", "model-b", "model-c", "custom-x"} {
		if !slices.Contains(names, want) {
			t.Fatalf("all accounts models = %v, missing %q", names, want)
		}
	}
	// Single-account views exclude custom models and models owned only by another account.
	oneNames := modelNames(fixture.listModels(t, "?peek=1&credential_id="+fixture.credOne.ID))
	if len(oneNames) != 2 || !slices.Contains(oneNames, "model-a") || !slices.Contains(oneNames, "model-b") {
		t.Fatalf("cred one models = %v, want [model-a model-b]", oneNames)
	}
	twoNames := modelNames(fixture.listModels(t, "?peek=1&credential_id="+fixture.credTwo.ID))
	if len(twoNames) != 2 || !slices.Contains(twoNames, "model-a") || !slices.Contains(twoNames, "model-c") {
		t.Fatalf("cred two models = %v, want [model-a model-c]", twoNames)
	}

	// model-b belongs only to cred one: failing there marks it unavailable in All accounts and auto-disables it.
	resultB := fixture.testModel(t, "model-b", fixture.credOne.ID)
	if resultB["disabled"] != true {
		t.Fatalf("expected sole-owner model-b to auto-disable: %+v", resultB)
	}
	all = fixture.listModels(t, "?peek=1")
	if status := findView(all, "model-b").Status; status.State != modelStatusUnavailable || status.TotalAccounts != 1 || status.UnavailableAccounts != 1 {
		t.Fatalf("model-b aggregate status = %+v", status)
	}

	// model-a fails on cred one, works on cred two: stays enabled and healthy (1/2) in All accounts.
	resultAOne := fixture.testModel(t, "model-a", fixture.credOne.ID)
	if resultAOne["disabled"] == true {
		t.Fatalf("model-a must not auto-disable when cred two is still healthy: %+v", resultAOne)
	}
	fixture.testModel(t, "model-a", fixture.credTwo.ID)
	all = fixture.listModels(t, "?peek=1")
	if status := findView(all, "model-a").Status; status.State != modelStatusHealthy || status.AvailableAccounts != 1 || status.TotalAccounts != 2 || status.UnavailableAccounts != 1 {
		t.Fatalf("model-a aggregate status = %+v", status)
	}
	one := fixture.listModels(t, "?peek=1&credential_id="+fixture.credOne.ID)
	if status := findView(one, "model-a").Status; status.State != modelStatusUnavailable {
		t.Fatalf("model-a status on cred one = %+v, want unavailable", status)
	}

	// A whole-account terminal block makes that account's models unavailable, and a healthy re-test clears model blocks.
	fixture.handler.metersService.Block(luaplugin.BlockScope{ProviderID: fixture.providerID, CredentialID: fixture.credTwo.ID}, "account suspended", "authentication_error", time.Hour)
	all = fixture.listModels(t, "?peek=1")
	if status := findView(all, "model-a").Status; status.State != modelStatusUnavailable || status.UnavailableAccounts != 2 {
		t.Fatalf("model-a status with cred two blocked = %+v, want unavailable on both", status)
	}
	fixture.handler.metersService.Unblock(fixture.providerID, fixture.credTwo.ID)
	fixture.handler.metersService.Block(luaplugin.BlockScope{ProviderID: fixture.providerID, CredentialID: fixture.credTwo.ID, Model: "model-c"}, "gone", "model_not_found", time.Hour)
	retest := fixture.testModel(t, "model-c", fixture.credTwo.ID)
	if retest["ok"] != true {
		t.Fatalf("expected manual retest of blocked model-c to succeed: %+v", retest)
	}
	if blocks := fixture.handler.metersService.Blocks(fixture.providerID, fixture.credTwo.ID); len(blocks) != 0 {
		t.Fatalf("expected healthy retest to unblock model-c: %+v", blocks)
	}

	// A provider-level healthy check with zero individual checks must not report "0/N accounts".
	if err := fixture.handler.gormModelInfoService.ForgetModelChecksForCredentials(context.Background(), []string{fixture.credOne.ID, fixture.credTwo.ID}); err != nil {
		t.Fatalf("forget credential checks: %v", err)
	}
	if err := fixture.handler.gormModelInfoService.SaveModelCheck(context.Background(), modelinfo.ModelCheckRecord{
		ProviderID: fixture.providerID, ModelName: "model-a", CredentialID: "", OK: true, LatencyMs: 55,
	}); err != nil {
		t.Fatalf("save provider-level check: %v", err)
	}
	all = fixture.listModels(t, "?peek=1")
	if status := findView(all, "model-a").Status; status.State != modelStatusHealthy || status.TotalAccounts != 0 || status.AvailableAccounts != 0 {
		t.Fatalf("model-a provider-level healthy status = %+v, want healthy without 0/N counts", status)
	}
}

func TestModelStatusSkippedState(t *testing.T) {
	inputs := modelStatusInputs{
		enabledCredentials: []string{"cred-1", "cred-2"},
		credentialSet:      map[string]bool{"cred-1": true, "cred-2": true},
		checksByKey: map[modelCheckKey]modelinfo.ModelCheckRecord{
			{modelName: "video-1", credentialID: "cred-1"}: {Code: "skipped", Summary: "health check skipped", Error: "no probe for videos"},
			{modelName: "video-1", credentialID: "cred-2"}: {Code: "unsupported", Summary: "health check not supported", Error: "unsupported"},
		},
	}
	if status := inputs.statusForCredential("video-1", "", "cred-1"); status.State != modelStatusSkipped {
		t.Fatalf("cred-1 skipped status = %+v, want skipped", status)
	}
	if status := inputs.aggregateStatus("video-1", ""); status.State != modelStatusSkipped || status.TotalAccounts != 2 {
		t.Fatalf("aggregate skipped status = %+v, want skipped across 2 accounts", status)
	}
}
