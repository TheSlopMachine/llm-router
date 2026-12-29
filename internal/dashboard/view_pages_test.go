package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

const viewPagesSource = `
local plugin = require("plugin")
local ui = require("ui")

plugin.manifest { id = "tester/view-pages", name = "View Pages", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

local store = ui.view("store", {
  init = function() return {} end,
  render = function() return ui.text("store") end,
})

local detail = ui.view("detail", {
  init = function(ctx, props) return { id = props.id } end,
  render = function(view) return ui.text(view.props.id) end,
})

local plugin_page = ui.view("plugin_page", {
  init = function() return {} end,
  render = function() return ui.text("plugin page") end,
})

plugin.page("store", { title = "Store", view = plugin_page })
plugin.provider("viewpages", {
  settings = {
    view = store,
    pages = {
      { id = "model", title = "Model", view = detail, params = { "id" } },
    },
  },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

func seedViewPagesDashboard(t *testing.T) (*Handler, string, string) {
	t.Helper()
	h, providerService, database := newProvidersUIHandler(t)
	ctx := context.Background()
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("lua service: %v", err)
	}
	record, err := luaService.InstallSQLite(ctx, []byte(viewPagesSource), luaplugin.PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	providerService.SetLuaService(luaService)
	h.luaService = luaService
	h.gormCredentialService = credential.NewGorm(database, providerService)
	if err := providerService.EnsureSeeded(ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	instances, err := providerService.GetByType(ctx, "viewpages")
	if err != nil || len(instances) != 1 {
		t.Fatalf("viewpages provider missing: %v %v", instances, err)
	}
	return h, instances[0].ID, record.ID
}

func TestSettingsPageSlotOpensWithParams(t *testing.T) {
	h, identifier, _ := seedViewPagesDashboard(t)
	recorder := httptest.NewRecorder()
	h.apiViewOpen(recorder, privateRequest(http.MethodPost, "/api/llm-router/dashboard/views",
		`{"slot":"settings_page","provider_id":"`+identifier+`","page":"model","view":"detail","params":{"id":"org/name"}}`))
	if recorder.Code != http.StatusOK {
		t.Fatalf("open: got %d, body %s", recorder.Code, recorder.Body.String())
	}
	var render luaplugin.ViewRender
	if err := json.Unmarshal(recorder.Body.Bytes(), &render); err != nil {
		t.Fatalf("decode: %v", err)
	}
	encoded, _ := json.Marshal(render.Tree)
	if render.Crashed || !strings.Contains(string(encoded), "org/name") {
		t.Fatalf("settings page render: crashed=%v tree=%s", render.Crashed, encoded)
	}
}

func TestUnknownSettingsPageFailsClosed(t *testing.T) {
	h, identifier, _ := seedViewPagesDashboard(t)
	recorder := httptest.NewRecorder()
	h.apiViewOpen(recorder, privateRequest(http.MethodPost, "/api/llm-router/dashboard/views",
		`{"slot":"settings_page","provider_id":"`+identifier+`","page":"missing","view":"detail","params":{"id":"tiny"}}`))
	if recorder.Code != http.StatusBadRequest || responseErrorCode(t, recorder) != errorCodeViewSlot {
		t.Fatalf("unknown page: got %d, body %s", recorder.Code, recorder.Body.String())
	}
}

func TestPluginPageOpensBySlot(t *testing.T) {
	h, _, pluginID := seedViewPagesDashboard(t)
	recorder := httptest.NewRecorder()
	h.apiViewOpen(recorder, privateRequest(http.MethodPost, "/api/llm-router/dashboard/views",
		`{"slot":"plugin_page","plugin_id":"`+pluginID+`","page":"store","view":"plugin_page"}`))
	if recorder.Code != http.StatusOK {
		t.Fatalf("open: got %d, body %s", recorder.Code, recorder.Body.String())
	}
}

func TestProviderSurfaceListsSettingsPages(t *testing.T) {
	h, identifier, _ := seedViewPagesDashboard(t)
	request := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/providers/"+identifier+"/surface", nil)
	request.SetPathValue("id", identifier)
	recorder := httptest.NewRecorder()
	h.apiProviderSurface(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("surface: got %d, body %s", recorder.Code, recorder.Body.String())
	}
	var surface providerSurface
	if err := json.Unmarshal(recorder.Body.Bytes(), &surface); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(surface.SettingsPages) != 1 || surface.SettingsPages[0].ID != "model" || surface.SettingsPages[0].View != "detail" {
		t.Fatalf("settings pages: %+v", surface.SettingsPages)
	}
	if len(surface.SettingsPages[0].Params) != 1 || surface.SettingsPages[0].Params[0] != "id" {
		t.Fatalf("settings page params: %+v", surface.SettingsPages[0].Params)
	}
}
