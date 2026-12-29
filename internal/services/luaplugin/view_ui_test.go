package luaplugin

import (
	"context"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/testutil"
)

const pluginPageUIPlugin = `
local plugin = require("plugin")
local ui = require("ui")

plugin.manifest { id = "test/view-ui", name = "View UI", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

local store = ui.view("store", {
  init = function() return { open = false } end,
  render = function(view)
    return ui.vstack {
      ui.button { icon = "play_arrow", tooltip = "Load", style = "plain", on_click = "load" },
      ui.button { "Configure", on_click = "configure" },
      ui.when(view.state.open, ui.modal {
        title = "Configure",
        size = "lg",
        on_close = "close_configure",
        ui.button { "Save", style = "primary", on_click = "save" },
      }),
    }
  end,
  actions = {
    load = function() end,
    configure = function(view) view.state.open = true end,
    close_configure = function(view) view.state.open = false end,
    save = function(view) view.state.open = false end,
  },
})

plugin.page("store", { title = "Store", view = store })
plugin.provider("viewui", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

const iconOnlyPlugin = `
local plugin = require("plugin")
local ui = require("ui")

plugin.manifest { id = "test/icon-only", name = "Icon Only", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

local store = ui.view("store", {
  init = function() return {} end,
  render = function()
    return ui.button { icon = "play_arrow", on_click = "load" }
  end,
  actions = { load = function() end },
})

plugin.page("store", { title = "Store", view = store })
plugin.provider("icononly", {
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

func installViewPlugin(t *testing.T, source string) (*Service, *PluginRecord) {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	service, err := New(database, nil)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	record, err := service.InstallSQLite(context.Background(), []byte(source), PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	return service, record
}

func TestPluginPageOpensBySlot(t *testing.T) {
	service, record := installViewPlugin(t, pluginPageUIPlugin)
	render, err := service.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: record.ID, Page: "store", View: "store",
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if render.Crashed {
		t.Fatalf("plugin page crashed: %s", render.Error)
	}
	if findNode(render.Tree, "button", "tooltip", "Load") == nil {
		t.Fatalf("icon button missing: %+v", render.Tree)
	}
}

func TestIconOnlyButtonWithoutTooltipIsRejected(t *testing.T) {
	service, record := installViewPlugin(t, iconOnlyPlugin)
	render, err := service.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: record.ID, Page: "store", View: "store",
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !render.Crashed || !strings.Contains(render.Error, "icon-only") {
		t.Fatalf("icon-only button without a name: crashed=%v error=%q", render.Crashed, render.Error)
	}

	whitespace := strings.Replace(iconOnlyPlugin, `icon = "play_arrow", on_click = "load"`, `icon = "play_arrow", tooltip = "   ", on_click = "load"`, 1)
	whitespace = strings.Replace(whitespace, `test/icon-only`, `test/icon-space`, 1)
	wsService, wsRecord := installViewPlugin(t, whitespace)
	wsRender, err := wsService.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: wsRecord.ID, Page: "store", View: "store",
	})
	if err != nil {
		t.Fatalf("open whitespace: %v", err)
	}
	if !wsRender.Crashed || !strings.Contains(wsRender.Error, "icon-only") {
		t.Fatalf("whitespace tooltip accepted: crashed=%v error=%q", wsRender.Crashed, wsRender.Error)
	}
}

func TestSettingsPageRejectsReservedParamsAndCollectsSecrets(t *testing.T) {
	reserved := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/reserved-param", name = "Reserved", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
local detail = ui.view("detail", { init = function() return {} end, render = function() return ui.text("x") end })
plugin.provider("reserved", {
  settings = { pages = { { id = "detail", title = "Detail", view = detail, params = { "provider" } } } },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`
	database := testutil.SetupTestSQLite(t)
	service, err := New(database, nil)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	if _, err := service.InstallSQLite(context.Background(), []byte(reserved), PluginOrigin{Manual: true}); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("reserved param accepted: %v", err)
	}

	secretPage := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/secret-page", name = "Secret Page", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
local detail = ui.view("detail", {
  secrets = { "api_token" },
  init = function() return {} end,
  render = function() return ui.secret { bind = "api_token", label = "Token" } end,
})
plugin.provider("secretpage", {
  settings = { pages = { { id = "detail", title = "Detail", view = detail } } },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`
	record, err := service.InstallSQLite(context.Background(), []byte(secretPage), PluginOrigin{Manual: true})
	if err != nil {
		t.Fatalf("install secret page: %v", err)
	}
	provider := record.Provider("secretpage")
	if provider == nil || provider.Settings == nil || len(provider.Settings.Secrets) != 1 || provider.Settings.Secrets[0] != "api_token" {
		t.Fatalf("settings page secrets not collected: %+v", provider)
	}
}

func TestModalOnCloseClearsTheModal(t *testing.T) {
	service, record := installViewPlugin(t, pluginPageUIPlugin)
	render, err := service.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: record.ID, Page: "store", View: "store",
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	configure := findClick(render.Tree, "Configure")
	render, err = service.ViewEvent(context.Background(), "login", render.Session, render.Revision, configure, nil, nil, "")
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	modal := findNode(render.Tree, "modal", "title", "Configure")
	if modal == nil {
		t.Fatalf("modal missing: %+v", render.Tree)
	}
	closeHandle, _ := modal["on_close"].(string)
	if closeHandle == "" {
		t.Fatal("modal has no on_close handle")
	}
	render, err = service.ViewEvent(context.Background(), "login", render.Session, render.Revision, closeHandle, nil, nil, "")
	if err != nil {
		t.Fatalf("on_close: %v", err)
	}
	if findNode(render.Tree, "modal", "title", "Configure") != nil {
		t.Fatalf("modal stayed after on_close: %+v", render.Tree)
	}
}

func TestWizardModalAndDropzoneUploadValidation(t *testing.T) {
	validPlugin := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/wizard", name = "Wizard", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
local store = ui.view("store", {
  init = function() return {} end,
  render = function()
    return ui.modal {
      title = "Add model",
      subtitle = "Choose source",
      size = "md",
      stepper = { current = 1, labels = { "Choose source", "Upload file" } },
      on_close = "close",
      ui.upload {
        bind = "file", style = "dropzone", placeholder = "Drop files",
        accept = ".gguf", max_size = "1GiB",
        target = { container = "app", port = 8080, path = "/uploads" },
        on_complete = "done",
      },
    }
  end,
  actions = { close = function() end, done = function() end },
})
plugin.page("store", { title = "Store", view = store })
plugin.provider("wizard", { chat = function(ctx, request, reply) reply:finish("stop") end })
`
	service, record := installViewPlugin(t, validPlugin)
	render, err := service.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: record.ID, Page: "store", View: "store",
	})
	if err != nil {
		t.Fatalf("open valid: %v", err)
	}
	if render.Crashed {
		t.Fatalf("valid wizard crashed: %s", render.Error)
	}
	modal := findNode(render.Tree, "modal", "subtitle", "Choose source")
	if modal == nil {
		t.Fatalf("modal subtitle missing: %+v", render.Tree)
	}
	if findNode(render.Tree, "upload", "style", "dropzone") == nil {
		t.Fatalf("dropzone upload missing: %+v", render.Tree)
	}

	invalidStepperPlugin := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/bad-stepper", name = "Bad", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
local store = ui.view("store", {
  init = function() return {} end,
  render = function()
    return ui.modal {
      title = "Bad",
      stepper = { current = 3, labels = { "One", "Two" } },
      on_close = "close",
    }
  end,
  actions = { close = function() end },
})
plugin.page("store", { title = "Store", view = store })
plugin.provider("badstep", { chat = function(ctx, request, reply) reply:finish("stop") end })
`
	badService, badRecord := installViewPlugin(t, invalidStepperPlugin)
	badRender, err := badService.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: badRecord.ID, Page: "store", View: "store",
	})
	if err != nil {
		t.Fatalf("open bad stepper: %v", err)
	}
	if !badRender.Crashed || !strings.Contains(badRender.Error, "stepper") {
		t.Fatalf("invalid stepper not rejected: crashed=%v error=%q", badRender.Crashed, badRender.Error)
	}

	invalidUploadStylePlugin := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/bad-upload-style", name = "Bad", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
local store = ui.view("store", {
  init = function() return {} end,
  render = function()
    return ui.upload {
      bind = "file", style = "fancy", accept = ".gguf", max_size = "1GiB",
      target = { container = "app", port = 8080, path = "/uploads" },
      on_complete = "done",
    }
  end,
  actions = { done = function() end },
})
plugin.page("store", { title = "Store", view = store })
plugin.provider("badup", { chat = function(ctx, request, reply) reply:finish("stop") end })
`
	styleService, styleRecord := installViewPlugin(t, invalidUploadStylePlugin)
	styleRender, err := styleService.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: styleRecord.ID, Page: "store", View: "store",
	})
	if err != nil {
		t.Fatalf("open bad upload style: %v", err)
	}
	if !styleRender.Crashed || !strings.Contains(styleRender.Error, "style") {
		t.Fatalf("invalid upload style not rejected: crashed=%v error=%q", styleRender.Crashed, styleRender.Error)
	}
}

func TestModalitiesWidgetRendersInputAndOutput(t *testing.T) {
	source := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/mods", name = "Mods", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
local store = ui.view("store", {
  init = function() return {} end,
  render = function()
    return ui.modalities { key = "m", input = { "text", "image" }, output = { "text" } }
  end,
})
plugin.page("store", { title = "Store", view = store })
plugin.provider("mods", { chat = function(ctx, request, reply) reply:finish("stop") end })
`
	service, record := installViewPlugin(t, source)
	render, err := service.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: record.ID, Page: "store", View: "store",
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if render.Crashed {
		t.Fatalf("modalities view crashed: %s", render.Error)
	}
	if findNode(render.Tree, "modalities", "key", "m") == nil {
		t.Fatalf("modalities node missing: %+v", render.Tree)
	}
}

func findNode(nodes []any, kind, field, value string) map[string]any {
	for _, item := range nodes {
		node, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if node["type"] == kind && node[field] == value {
			return node
		}
		if children, ok := node["children"].([]any); ok {
			if found := findNode(children, kind, field, value); found != nil {
				return found
			}
		}
	}
	return nil
}
