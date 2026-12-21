package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

const viewDashboardSource = `local plugin = require("plugin")
local ui = require("ui")
local t = ui.t

plugin.manifest { id = "tester/view-dashboard", name = "View Dashboard", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

plugin.locales {
  en = { ["view.key"] = "Secret key", ["view.usage"] = "Usage" },
  ru = { ["view.key"] = "Секретный ключ", ["view.usage"] = "Расход" },
}

local usage_page = ui.view("usage_page", {
  render = function(view) return ui.text(t"view.usage") end,
})

plugin.provider("viewdash", {
  credentials = {
    ui.credential_form { id = "key", label = t"view.key",
      ui.secret { bind = "api_key", label = t"view.key", required = true } },
  },
  pages = { { id = "usage", title = t"view.usage", view = usage_page } },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

// seedViewDashboard installs the view plugin and returns a handler with the
// services the view routes need plus the provider id.
func seedViewDashboard(t *testing.T) (*Handler, *credential.GormService, string) {
	t.Helper()
	h, providerService, database := newProvidersUIHandler(t)
	ctx := context.Background()
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	if _, err := luaService.InstallSQLite(ctx, []byte(viewDashboardSource), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	providerService.SetLuaService(luaService)
	credentialService := credential.NewGorm(database, providerService)
	h.luaService = luaService
	h.gormCredentialService = credentialService
	if err := providerService.EnsureSeeded(ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	instances, err := providerService.GetByType(ctx, "viewdash")
	if err != nil || len(instances) != 1 {
		t.Fatalf("viewdash provider missing: %v %v", instances, err)
	}
	return h, credentialService, instances[0].ID
}

func privateRequest(method, target, body string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	return request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
}

func TestProviderSurfaceTranslatesLabels(t *testing.T) {
	h, _, identifier := seedViewDashboard(t)
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/providers/"+identifier+"/surface?locale=ru", nil),
		func() *http.Request {
			request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/providers/"+identifier+"/surface", nil)
			request.Header.Set("Accept-Language", "ru-RU,ru;q=0.9")
			return request
		}(),
	} {
		request.SetPathValue("id", identifier)
		recorder := httptest.NewRecorder()
		h.apiProviderSurface(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status: got %d, body %s", recorder.Code, recorder.Body.String())
		}
		var surface providerSurface
		if err := json.Unmarshal(recorder.Body.Bytes(), &surface); err != nil {
			t.Fatalf("decode surface: %v", err)
		}
		if !surface.CredentialsEnabled || len(surface.CredentialMethods) != 1 || surface.CredentialMethods[0].Label != "Секретный ключ" {
			t.Fatalf("credential methods wrong: %+v", surface)
		}
		if len(surface.Pages) != 1 || surface.Pages[0].Title != "Расход" || surface.Pages[0].View != "usage_page" {
			t.Fatalf("pages wrong: %+v", surface.Pages)
		}
		if surface.Meters == nil || surface.Status != nil || surface.PendingDeleteHooks != 0 {
			t.Fatalf("surface state wrong: %+v", surface)
		}
	}
}

// findHandle returns the on_click handle of the first node that has one.
func findHandle(nodes []any) string {
	for _, node := range nodes {
		mapped, ok := node.(map[string]any)
		if !ok {
			continue
		}
		if handle, ok := mapped["on_click"].(string); ok {
			return handle
		}
		if children, ok := mapped["children"].([]any); ok {
			if handle := findHandle(children); handle != "" {
				return handle
			}
		}
	}
	return ""
}

func TestCredentialViewSavesACredential(t *testing.T) {
	h, credentialService, identifier := seedViewDashboard(t)
	recorder := httptest.NewRecorder()
	h.apiViewOpen(recorder, privateRequest(http.MethodPost, "/api/llm-router/dashboard/views?locale=ru",
		`{"slot":"credential","provider_id":"`+identifier+`","view":"credential.key"}`))
	if recorder.Code != http.StatusOK {
		t.Fatalf("open: got %d, body %s", recorder.Code, recorder.Body.String())
	}
	var render luaplugin.ViewRender
	if err := json.Unmarshal(recorder.Body.Bytes(), &render); err != nil {
		t.Fatalf("decode render: %v", err)
	}
	if !strings.Contains(recorder.Body.String(), "Секретный ключ") {
		t.Fatalf("render must use the request locale: %s", recorder.Body.String())
	}
	handle := findHandle(render.Tree)
	if handle == "" {
		t.Fatalf("render has no button handle: %s", recorder.Body.String())
	}

	event := privateRequest(http.MethodPost, "/api/llm-router/dashboard/views/"+render.Session+"/events",
		`{"revision":`+jsonNumber(render.Revision)+`,"handle":"`+handle+`","values":{"api_key":"secret-key-value"}}`)
	event.SetPathValue("session", render.Session)
	recorder = httptest.NewRecorder()
	h.apiViewEvent(recorder, event)
	if recorder.Code != http.StatusOK {
		t.Fatalf("event: got %d, body %s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "secret-key-value") {
		t.Fatalf("a render must never echo a secret: %s", recorder.Body.String())
	}
	credentials, err := credentialService.ListByProvider(context.Background(), identifier)
	if err != nil || len(credentials) != 1 || credentials[0].Data["api_key"] != "secret-key-value" {
		t.Fatalf("credential not saved: %+v %v", credentials, err)
	}

	closing := privateRequest(http.MethodDelete, "/api/llm-router/dashboard/views/"+render.Session, "")
	closing.SetPathValue("session", render.Session)
	recorder = httptest.NewRecorder()
	h.apiViewClose(recorder, closing)
	if recorder.Code != http.StatusOK && recorder.Code != http.StatusNotFound {
		t.Fatalf("close: got %d, body %s", recorder.Code, recorder.Body.String())
	}
}

func TestViewRoutesAnswerTheirErrorCodes(t *testing.T) {
	h, _, identifier := seedViewDashboard(t)
	recorder := httptest.NewRecorder()
	h.apiViewOpen(recorder, privateRequest(http.MethodPost, "/api/llm-router/dashboard/views",
		`{"slot":"settings","provider_id":"`+identifier+`","view":"credential.key"}`))
	if recorder.Code != http.StatusBadRequest || responseErrorCode(t, recorder) != errorCodeViewSlot {
		t.Fatalf("wrong slot: got %d, body %s", recorder.Code, recorder.Body.String())
	}

	missing := privateRequest(http.MethodPost, "/api/llm-router/dashboard/views/view_missing/events", `{"handle":""}`)
	missing.SetPathValue("session", "view_missing")
	recorder = httptest.NewRecorder()
	h.apiViewEvent(recorder, missing)
	if recorder.Code != http.StatusNotFound || responseErrorCode(t, recorder) != errorCodeViewSessionMissing {
		t.Fatalf("missing session: got %d, body %s", recorder.Code, recorder.Body.String())
	}

	public := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/views", strings.NewReader(`{}`))
	recorder = httptest.NewRecorder()
	h.apiViewOpen(recorder, public)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("no session cookie: got %d", recorder.Code)
	}
}

func jsonNumber(value int) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
