package dashboard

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
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
	"github.com/TheSlopMachine/llm-router/internal/services/videojobs"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const closingPlugin = `
local plugin = require("plugin")
plugin.manifest { id = "test/closing", name = "Closing", version = "1.0.0", api = "3.0", hosts = { "api.closing.example" } }
plugin.provider("closing", {
  credentials = { require("ui").raw_json_form },
  meters = { credits = { title = "Credits", unit = "credits", scope = "credential", window = "month" } },
  models = { { name = "closing-1" } },
  chat = function() end,
  test_credential = function(ctx, credential)
    if credential.data.api_key == "refused" then return "limited", "slow down" end
    return "healthy"
  end,
})
`

func decodeOK(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return decoded
}

type closingFixture struct {
	handler    *Handler
	credential *models.Credential
}

func newClosingFixture(t *testing.T) *closingFixture {
	t.Helper()
	ctx := context.Background()
	database := testutil.SetupTestSQLite(t)
	providerService := provider.NewGorm(database)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("new plugin service: %v", err)
	}
	providerService.SetLuaService(luaService)
	if _, err := luaService.InstallSQLite(ctx, []byte(closingPlugin), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	instance, err := providerService.Create(ctx, provider.CreateOptions{Name: "Closing", TypeKey: "closing"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	credentialService := credential.NewGorm(database, providerService)
	metersService := meters.New(database, func(context.Context, string) ([]luaplugin.MeterDescriptor, error) {
		return []luaplugin.MeterDescriptor{{Key: "credits", Unit: "credits", Scope: "credential", Window: "month", Exhaust: "skip"}}, nil
	}, nil, nil)
	luaService.SetUsageRecorder(metersService)
	stored, err := credentialService.Add(ctx, credential.AddOptions{ProviderID: instance.ID, Label: "k", Data: map[string]any{"api_key": "fine"}})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	modelInfoService := modelinfo.NewGorm(database, providerService, credentialService, time.Hour)
	return &closingFixture{credential: stored, handler: &Handler{
		gormProviderService: providerService, gormCredentialService: credentialService, metersService: metersService,
		routerService: router.New(providerService, credentialService, modelInfoService, videojobs.New(database), nil, nil, slog.Default()),
	}}
}

// close blocks the key and spends its meter.
func (fixture *closingFixture) close(t *testing.T) {
	t.Helper()
	scope := luaplugin.MeterScope{ProviderID: fixture.credential.ProviderID, CredentialID: fixture.credential.ID, Meter: "credits"}
	if err := fixture.handler.metersService.Observe(context.Background(), scope, luaplugin.MeterObservation{Exhausted: true}); err != nil {
		t.Fatalf("observe: %v", err)
	}
	fixture.handler.metersService.Block(luaplugin.BlockScope{ProviderID: scope.ProviderID, CredentialID: scope.CredentialID}, "rejected", "authentication_error", time.Hour)
}

func (fixture *closingFixture) call(t *testing.T, handle http.HandlerFunc, body string) map[string]any {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	request.SetPathValue("id", fixture.credential.ID)
	recorder := httptest.NewRecorder()
	handle(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("got %d (%s)", recorder.Code, recorder.Body.String())
	}
	return decodeOK(t, recorder)
}

func (fixture *closingFixture) closure() *luaplugin.Closure {
	return fixture.handler.metersService.Closed(fixture.credential.ProviderID, fixture.credential.ID, "", "")
}

func TestCredentialListShowsOnlyTerminalAccountBlocks(t *testing.T) {
	fixture := newClosingFixture(t)
	fixture.handler.metersService.Block(luaplugin.BlockScope{ProviderID: fixture.credential.ProviderID, CredentialID: fixture.credential.ID, Model: "llama"}, "model no longer available", "model_not_found", time.Hour)
	fixture.handler.metersService.Block(luaplugin.BlockScope{ProviderID: fixture.credential.ProviderID, CredentialID: fixture.credential.ID, Group: "free"}, "free rpm", "rate_limit", time.Hour)
	fixture.handler.metersService.Block(luaplugin.BlockScope{ProviderID: fixture.credential.ProviderID, CredentialID: fixture.credential.ID}, "rate limited", "rate_limit", 2*time.Minute)
	recorder := httptest.NewRecorder()
	fixture.handler.apiCredentialsList(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	var rows []credentialView
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(rows) != 1 || len(rows[0].Blocks) != 0 {
		t.Fatalf("non-terminal or scoped blocks leaked into credentials list: %+v", rows)
	}

	fixture.close(t)
	recorder = httptest.NewRecorder()
	fixture.handler.apiCredentialsList(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(rows) != 1 || len(rows[0].Blocks) != 1 || rows[0].Blocks[0].Reason != "rejected" || rows[0].Blocks[0].Code != "authentication_error" || rows[0].Blocks[0].Until.IsZero() {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestPersonReopensACredential(t *testing.T) {
	for _, test := range []struct {
		name, body string
		probe      bool
		// meter is what still closes the key: the limit of the same account.
		meter string
	}{
		{name: "healthy test", probe: true, meter: "credits"},
		{name: "switched on", body: `{"disabled": false}`, meter: "credits"},
		{name: "other data", body: `{"data": {"api_key": "other"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newClosingFixture(t)
			fixture.close(t)
			handle := fixture.handler.apiCredentialsUpdate
			if test.probe {
				handle = fixture.handler.apiCredentialsTest
			}
			fixture.call(t, handle, test.body)
			if closure := fixture.closure(); (closure == nil) != (test.meter == "") || closure != nil && closure.Meter != test.meter {
				t.Fatalf("closure = %+v, want %q", closure, test.meter)
			}
		})
	}
	t.Run("a rename changes nothing", func(t *testing.T) {
		fixture := newClosingFixture(t)
		fixture.close(t)
		fixture.call(t, fixture.handler.apiCredentialsUpdate, `{"label": "renamed"}`)
		if closure := fixture.closure(); closure == nil || closure.Reason != "rejected" {
			t.Fatalf("closure = %+v", closure)
		}
	})
}

func TestLimitedTestWithoutAReadingBlocks(t *testing.T) {
	fixture := newClosingFixture(t)
	fixture.call(t, fixture.handler.apiCredentialsUpdate, `{"data": {"api_key": "refused"}}`)
	fixture.call(t, fixture.handler.apiCredentialsTest, "")
	if closure := fixture.closure(); closure == nil || closure.Meter != "" || closure.Reason != "slow down" || time.Until(closure.Until) > time.Minute {
		t.Fatalf("closure = %+v, want the first pause", closure)
	}
}
