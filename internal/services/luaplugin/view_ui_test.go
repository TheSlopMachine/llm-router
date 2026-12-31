package luaplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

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

func TestViewBroadcastUnlocksActionAndKeepsSingleSubscription(t *testing.T) {
	source := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/view-events", name = "View Events", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
local watcher = ui.view("watcher", {
  init = function() return { count = 0, watch = true } end,
  render = function(view)
    return ui.vstack {
      ui.text { "count " .. view.state.count },
      ui.when(view.state.watch, ui.subscribe { topic = "ping", on_event = "ping" }),
      ui.button { "Stop", on_click = "stop" },
    }
  end,
  actions = {
    ping = function(view) view.state.count = view.state.count + 1 end,
    stop = function(view) view.state.watch = false end,
  },
})
plugin.page("watch", { title = "Watch", view = watcher })
plugin.provider("viewevents", { chat = function(ctx, request, reply) reply:finish("stop") end })
`
	service, record := installViewPlugin(t, source)
	render, err := service.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: record.ID, Page: "watch", View: "watcher",
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	session, err := service.views.get("login", render.Session)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	messages, leave, err := service.ViewStream("login", render.Session)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer leave()

	waitForText := func(want string) *ViewRender {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case message := <-messages:
				encoded, err := json.Marshal(message.Data)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(encoded), want) {
					if !session.action.TryLock() {
						t.Fatalf("session.action still locked when %q arrived on ViewStream", want)
					}
					session.action.Unlock()
					rendered, _ := message.Data.(*ViewRender)
					return rendered
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %q", want)
			}
		}
	}

	waitForText("count 0")
	for step := 1; step <= 10; step++ {
		service.topics.publish(topicEvent{PluginID: record.ID, Topic: "ping", Payload: []byte("{}")})
		render = waitForText(fmt.Sprintf("count %d", step))
		service.topics.mutex.Lock()
		subscribers := len(service.topics.subscribers)
		service.topics.mutex.Unlock()
		if subscribers != 1 {
			t.Fatalf("step %d: got %d hub subscribers, want 1", step, subscribers)
		}
	}

	stop := findClick(render.Tree, "Stop")
	if _, err := service.ViewEvent(context.Background(), "login", render.Session, render.Revision, stop, nil, nil, ""); err != nil {
		t.Fatalf("stop: %v", err)
	}
	service.topics.mutex.Lock()
	subscribers := len(service.topics.subscribers)
	service.topics.mutex.Unlock()
	if subscribers != 0 {
		t.Fatalf("after removing subscribe node: got %d hub subscribers, want 0", subscribers)
	}
}

func TestViewBroadcastRenderDropsStaleSequenceAndKeepsCrash(t *testing.T) {
	session := &viewSession{id: "view_test", listeners: map[int]chan ViewMessage{}}
	listener := make(chan ViewMessage, 4)
	session.listeners[1] = listener

	session.mutex.Lock()
	first := session.nextRenderSequence()
	second := session.nextRenderSequence()
	crash := session.nextRenderSequence()
	session.mutex.Unlock()

	session.broadcastRender(&ViewRender{Session: session.id, Revision: 2}, second)
	session.broadcastRender(&ViewRender{Session: session.id, Revision: 1}, first)
	session.broadcastRender(&ViewRender{Session: session.id, Revision: 2, Crashed: true}, crash)

	if len(listener) != 2 {
		t.Fatalf("got %d messages, want 2 (latest render and crash)", len(listener))
	}
	gotFirst := (<-listener).Data.(*ViewRender)
	gotSecond := (<-listener).Data.(*ViewRender)
	if gotFirst.Revision != 2 || gotFirst.Crashed {
		t.Fatalf("first message: %+v", gotFirst)
	}
	if gotSecond.Revision != 2 || !gotSecond.Crashed {
		t.Fatalf("second message: %+v", gotSecond)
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

func TestViewActionPerActionTimeouts(t *testing.T) {
	source := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/view-timeout", name = "View Timeout", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
local page = ui.view("main", {
  init = function() return { ran = false } end,
  render = function(view)
    return ui.vstack {
      ui.text { view.state.ran and "done" or "idle" },
      ui.button { "Quick", on_click = "quick" },
      ui.button { "Slow", on_click = "slow" },
      ui.button { "Short", on_click = "short" },
    }
  end,
  actions = {
    quick = function(view) view.state.ran = true end,
    slow = {
      timeout = "2m",
      run = function(view) view.state.ran = true end,
    },
    short = {
      timeout = "1s",
      run = function()
        while true do end
      end,
    },
  },
})
plugin.page("main", { title = "Main", view = page })
plugin.provider("viewtimeout", { chat = function(ctx, request, reply) reply:finish("stop") end })
`
	service, record := installViewPlugin(t, source)
	render, err := service.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: record.ID, Page: "main", View: "main",
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	session, err := service.views.get("login", render.Session)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if got := session.actionTimeout("quick"); got != viewTimeout {
		t.Fatalf("quick timeout = %s, want %s", got, viewTimeout)
	}
	if got := session.actionTimeout("slow"); got != 2*time.Minute {
		t.Fatalf("slow timeout = %s, want 2m", got)
	}
	if got := session.actionTimeout("short"); got != time.Second {
		t.Fatalf("short timeout = %s, want 1s", got)
	}

	slowHandle := findClick(render.Tree, "Slow")
	updated, err := service.ViewEvent(context.Background(), "login", render.Session, render.Revision, slowHandle, nil, nil, "")
	if err != nil {
		t.Fatalf("slow event: %v", err)
	}
	if !strings.Contains(fmt.Sprint(updated.Tree), "done") {
		t.Fatalf("slow action did not update state: %+v", updated.Tree)
	}

	shortHandle := findClick(updated.Tree, "Short")
	started := time.Now()
	_, err = service.ViewEvent(context.Background(), "login", updated.Session, updated.Revision, shortHandle, nil, nil, "")
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("expected short action to time out")
	}
	if elapsed > 4*time.Second {
		t.Fatalf("short action ran for %s, want ~1s timeout", elapsed)
	}

	for name, badAction := range map[string]string{
		"missing run":       `{ timeout = "2m" }`,
		"timeout too small": `{ timeout = "500ms", run = function() end }`,
		"timeout too large": `{ timeout = "20m", run = function() end }`,
		"bad timeout":       `{ timeout = "later", run = function() end }`,
		"wrong type":        `"nope"`,
	} {
		bad := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/bad-timeout", name = "Bad", version = "1.0.0", api = "3.0" }
ui.view("main", { render = function() return ui.text { "ok" } end, actions = { go = ` + badAction + ` } })
`
		if _, err := service.Install(context.Background(), InstallRequest{Source: []byte(bad)}); err == nil {
			t.Errorf("%s: expected install error", name)
		}
	}
}

func TestViewHandlesStayStableForUnchangedActions(t *testing.T) {
	source := `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest { id = "test/stable-handles", name = "Stable Handles", version = "1.0.0", api = "3.0", hosts = { "example.com" } }
local page = ui.view("main", {
  init = function() return { count = 1, show = true } end,
  render = function(view)
    return ui.vstack {
      ui.when(view.state.show, ui.button { "Save", on_click = { "save", id = view.state.count } }),
      ui.button { "Bump", on_click = "bump" },
      ui.button { "Toggle", on_click = "toggle" },
    }
  end,
  actions = {
    save = function() end,
    bump = function(view) view.state.count = view.state.count + 1 end,
    toggle = function(view) view.state.show = not view.state.show end,
  },
})
plugin.page("main", { title = "Main", view = page })
plugin.provider("stablehandles", { chat = function(ctx, request, reply) reply:finish("stop") end })
`
	service, record := installViewPlugin(t, source)
	render, err := service.OpenView(context.Background(), ViewOpen{
		Login: "login", Slot: SlotPluginPage, PluginID: record.ID, Page: "main", View: "main",
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	save1 := findClick(render.Tree, "Save")
	bump1 := findClick(render.Tree, "Bump")
	toggle1 := findClick(render.Tree, "Toggle")

	// Empty-handle values sync must preserve handles of unchanged actions.
	synced, err := service.ViewEvent(context.Background(), "login", render.Session, render.Revision, "", nil, nil, "")
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got := findClick(synced.Tree, "Save"); got != save1 {
		t.Fatalf("Save handle changed on unchanged render: %s -> %s", save1, got)
	}
	if got := findClick(synced.Tree, "Bump"); got != bump1 {
		t.Fatalf("Bump handle changed on unchanged render: %s -> %s", bump1, got)
	}

	// Changing action args must rotate that action's handle while keeping others stable.
	bumped, err := service.ViewEvent(context.Background(), "login", synced.Session, synced.Revision, bump1, nil, nil, "")
	if err != nil {
		t.Fatalf("bump: %v", err)
	}
	if got := findClick(bumped.Tree, "Save"); got == save1 {
		t.Fatalf("Save handle stayed %s after args changed", save1)
	}
	if got := findClick(bumped.Tree, "Bump"); got != bump1 {
		t.Fatalf("Bump handle changed unexpectedly: %s -> %s", bump1, got)
	}
	save2 := findClick(bumped.Tree, "Save")

	// Hiding the button for two renders must still invalidate its old handle.
	hidden, err := service.ViewEvent(context.Background(), "login", bumped.Session, bumped.Revision, toggle1, nil, nil, "")
	if err != nil {
		t.Fatalf("hide: %v", err)
	}
	if _, err := service.ViewEvent(context.Background(), "login", hidden.Session, hidden.Revision, "", nil, nil, ""); err != nil {
		t.Fatalf("sync while hidden: %v", err)
	}
	if _, err := service.ViewEvent(context.Background(), "login", hidden.Session, hidden.Revision+1, save2, nil, nil, ""); !errors.Is(err, ErrViewStale) {
		t.Fatalf("expected ErrViewStale for removed button handle, got %v", err)
	}
}
