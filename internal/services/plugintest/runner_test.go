package plugintest

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const rotatePlugin = `
local plugin = require("plugin")
local ui = require("ui")

plugin.manifest { id = "test/acme", name = "Acme", version = "1.0.0", api = "3.0", hosts = { "api.acme.example" } }

plugin.provider("acme", {
  credentials = { ui.credential_form { id = "api_key", label = "API key", ui.secret { bind = "api_key", label = "API key" } } },
  models = { { name = "acme-1" } },
  chat = function(ctx, request, reply)
    local response = ctx:attempt {
      cooldown = "model",
      send = function(try)
        return try.http:post("https://api.acme.example/v1/chat", { bearer = try.credential.data.api_key, json = { model = request.model } })
      end,
    }
    reply:text(response:json().text)
    reply:finish("stop")
  end,
  test_credential = function(ctx, credential)
    local response = ctx.http:get("https://api.acme.example/v1/me", { bearer = credential.data.api_key })
    if response.status == 401 then return "unhealthy", "bad key" end
    return "healthy"
  end,
})
`

const rotateTests = `
local test = require("test")

test.case("rotates a rate-limited key", function(t)
  t:credentials { { id = "a", data = { api_key = "k1" } }, { id = "b", data = { api_key = "k2" } } }
  t.http:on("POST", "https://api.acme.example/v1/chat")
    :reply(429, { headers = { ["retry-after"] = "30" } })
    :reply(200, { json = { text = "hi" } })

  local result = t:chat("acme", { model = "acme-1", messages = { { role = "user", content = "hi" } } })

  t:equal(result.choices[1].message.content, "hi")
  t:equal(#t.http.calls, 2)
  local first = t.http.calls[1].headers.authorization == "Bearer k1" and "a" or "b"
  local second = first == "a" and "b" or "a"
  local block = t:credential(first):blocked("acme-1")
  t:equal(block.reason, "rate limited")
  t:equal(t:credential(first):blocked("acme-2"), nil)
  t:equal(t:credential(second):blocked(), nil)
  t:equal(t.http.calls[2].headers.authorization, second == "a" and "Bearer k1" or "Bearer k2")
  t.http:expect_done()
end)

test.case("streams chunks", function(t)
  t:credentials { { id = "a", data = { api_key = "k1" } } }
  t.http:on("POST", "https://api.acme.example/v1/chat"):reply(200, { json = { text = "yo" } })
  local chunks = t:chat("acme", { model = "acme-1", messages = { { role = "user", content = "hi" } } }, { stream = true })
  local text = ""
  for _, chunk in ipairs(chunks) do
    local delta = chunk.choices and chunk.choices[1] and chunk.choices[1].delta
    if delta and delta.content then text = text .. delta.content end
  end
  t:equal(text, "yo")
end)

test.case("reports a credential test", function(t)
  t:credentials { { id = "a", data = { api_key = "bad" } } }
  t.http:on("GET", "https://api.acme.example/v1/me"):reply(401, { json = {} })
  local result = t:test_credential("a")
  t:equal(result.status, "unhealthy")
  t:equal(result.message, "bad key")
end)

test.case("raises typed errors", function(t)
  t:credentials { { id = "a", data = { api_key = "k1" } } }
  t.http:on("POST", "https://api.acme.example/v1/chat"):fail("connection_refused")
  local failure = t:raises("upstream_error", function()
    t:chat("acme", { model = "acme-1", messages = { { role = "user", content = "hi" } } })
  end)
  t:truthy(failure.message)
end)

test.case("fails on a wrong value", function(t)
  t:equal(1, 2, "numbers")
end)

test.case("fails on a request without a mock", function(t)
  t:credentials { { id = "a", data = { api_key = "k1" } } }
  t:test_credential("a")
end)
`

func TestRunReportsEveryCase(t *testing.T) {
	report, err := Run(context.Background(), Options{Source: []byte(rotatePlugin), Tests: []byte(rotateTests), TestName: "acme.test.lua"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"rotates a rate-limited key":        "",
		"streams chunks":                    "",
		"reports a credential test":         "",
		"raises typed errors":               "",
		"fails on a wrong value":            "numbers: expected 2, got 1",
		"fails on a request without a mock": "requests without a mock: GET https://api.acme.example/v1/me",
	}
	if len(report.Cases) != len(want) {
		t.Fatalf("cases = %+v", report.Cases)
	}
	for _, result := range report.Cases {
		expected := want[result.Name]
		if expected == "" && result.Failure != "" {
			t.Errorf("%s failed: %s", result.Name, result.Failure)
		}
		if expected != "" && !strings.Contains(result.Failure, expected) {
			t.Errorf("%s: failure %q, want it to contain %q", result.Name, result.Failure, expected)
		}
	}
	if report.Failed() != 2 {
		t.Errorf("failed = %d, want 2", report.Failed())
	}
}

const devicePlugin = `
local plugin = require("plugin")
local ui = require("ui")

plugin.manifest { id = "test/device", name = "Device", version = "1.0.0", api = "3.0", hosts = { "auth.acme.example" } }

local device = ui.view("device", {
  init = function(ctx, props) return { step = "start", name = "" } end,
  render = function(view)
    if view.state.step == "start" then
      return ui.vstack {
        ui.input { bind = "name", label = "Name" },
        ui.button { "Start", on_click = "start" },
      }
    end
    return ui.vstack {
      ui.text { "Waiting for " .. view.state.name },
      ui.interval { every = "5s", on_tick = "poll" },
    }
  end,
  actions = {
    start = function(view, ctx) view.state.step = "wait" end,
    poll = function(view, ctx)
      local response = ctx.http:post("https://auth.acme.example/token", { json = {} })
      if response.status ~= 200 then return end
      view:save_credential({ token = response:json().token, name = view.state.name })
    end,
  },
})

plugin.provider("acme", {
  credentials = { { id = "device", label = "Device", view = device } },
  models = { { name = "acme-1" } },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

const deviceTests = `
local test = require("test")

test.case("device login saves a credential", function(t)
  local view = t:open_view("acme", "device")
  view:set("name", "desk")
  view:click("start")
  t:contains(view:text(), "Waiting for desk")
  t.http:on("POST", "https://auth.acme.example/token"):reply(400, { json = { error = "authorization_pending" } })
  t:advance("5s")
  t:equal(view.saved_credential, nil)
  t.http:on("POST", "https://auth.acme.example/token"):reply(200, { json = { token = "secret" } })
  t:advance("5s")
  t:equal(view.saved_credential.token, "secret")
  t:equal(view.saved_credential.name, "desk")
  t.http:expect_done()
end)
`

func TestRunDrivesViews(t *testing.T) {
	report, err := Run(context.Background(), Options{Source: []byte(devicePlugin), Tests: []byte(deviceTests)})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range report.Cases {
		if result.Failure != "" {
			t.Errorf("%s failed: %s", result.Name, result.Failure)
		}
	}
}

const menuPlugin = `
local plugin = require("plugin")
local ui = require("ui")

plugin.manifest { id = "test/menu", name = "Menu", version = "1.0.0", api = "3.0", hosts = { "api.acme.example" } }

local page = ui.view("accounts", {
  init = function(ctx, props) return { disabled = "none" } end,
  render = function(view)
    return ui.vstack {
      ui.text { "Disabled: " .. view.state.disabled },
      ui.menu { icon = "more_vert",
        { "Disable", on_click = { "disable", id = "a1" } },
        ui.divider(),
        { text = "Remove", on_click = { "disable", id = "removed" }, tint = "danger" },
      },
    }
  end,
  actions = {
    disable = function(view, ctx, args) view.state.disabled = args.id end,
  },
})

plugin.provider("menu", {
  pages = { { id = "accounts", title = "Accounts", view = page } },
  models = { { name = "menu-1" } },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

const menuTests = `
local test = require("test")

test.case("menu items keep their text and arguments", function(t)
  local view = t:open_view("menu", "accounts")
  view:click("Disable")
  t:contains(view:text(), "Disabled: a1")
  view:click("Remove")
  t:contains(view:text(), "Disabled: removed")
end)
`

func TestRunClicksMenuItems(t *testing.T) {
	report, err := Run(context.Background(), Options{Source: []byte(menuPlugin), Tests: []byte(menuTests)})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range report.Cases {
		if result.Failure != "" {
			t.Errorf("%s failed: %s", result.Name, result.Failure)
		}
	}
}

const settingsPlugin = `
local plugin = require("plugin")
local ui = require("ui")
local errors = require("errors")

plugin.manifest { id = "test/settings", name = "Settings", version = "1.0.0", api = "3.0", hosts = { "api.acme.example" } }

plugin.provider("settings", {
  settings = {
    view = ui.settings_form {
      ui.switch { bind = "loud", label = "Loud" },
      ui.vstack { ui.input { bind = "greeting", label = "Greeting" } },
    },
    defaults = { loud = false, greeting = "hello" },
    validate = function(ctx, values)
      if values.greeting == "" then error(errors.invalid_request("a greeting is needed")) end
      return values
    end,
  },
  models = { { name = "echo" } },
  chat = function(ctx, request, reply)
    local settings = ctx.provider.settings
    reply:text(settings.greeting .. (settings.loud and "!" or ""))
    reply:finish("stop")
  end,
})
`

const settingsTests = `
local test = require("test")

test.case("a changed field saves at once", function(t)
  local view = t:open_view("settings", "settings")
  local function answer()
    return t:chat("settings", { model = "echo", messages = { { role = "user", content = "hi" } } }).choices[1].message.content
  end
  view:set("loud", true)
  t:equal(answer(), "hello!")
  view:set("greeting", "hey")
  t:equal(answer(), "hey!")
  view:set("greeting", "")
  t:contains(view.error, "a greeting is needed")
  t:equal(answer(), "hey!")
end)
`

func TestSettingsFormSavesEveryChange(t *testing.T) {
	report, err := Run(context.Background(), Options{Source: []byte(settingsPlugin), Tests: []byte(settingsTests)})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range report.Cases {
		if result.Failure != "" {
			t.Errorf("%s failed: %s", result.Name, result.Failure)
		}
	}
}

func TestRunFilters(t *testing.T) {
	report, err := Run(context.Background(), Options{Source: []byte(rotatePlugin), Tests: []byte(rotateTests), Filter: "streams"})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Cases) != 1 || report.Cases[0].Failure != "" {
		t.Fatalf("cases = %+v", report.Cases)
	}
	if _, err := Run(context.Background(), Options{Source: []byte(rotatePlugin), Tests: []byte(rotateTests), Filter: "nothing"}); !errors.Is(err, ErrNoCases) {
		t.Fatalf("err = %v", err)
	}
}

const dockerPlugin = `
local plugin = require("plugin")
local errors = require("errors")
plugin.manifest {
  id = "acme/box", name = "Box", version = "1.0.0", api = "3.0",
  hosts = { "api.acme.example" },
  docker = {
    images = { box = "ghcr.io/acme/box@sha256:0000000000000000000000000000000000000000000000000000000000000000" },
    limits = { memory = "256MiB", cpu = 1, containers = 1 },
  },
}
plugin.provider("box", {
  chat = function(ctx, request, reply)
    local container = ctx.docker:container("bridge", { image = "box", ports = { 8080 } })
    local response, failure = errors.try(function()
      return container:http(8080):post("/chat", { json = request })
    end)
    if failure then
      if not (errors.is(failure, "docker") and (failure.reason == "not_found" or failure.reason == "not_running")) then
        error(failure)
      end
      container:up { port = 8080, timeout = "30s" }
      response = container:http(8080):post("/chat", { json = request })
    end
    reply:response(response:json())
  end,
  models = function(ctx)
    local container = ctx.docker:container("bridge", { image = "box", ports = { 8080 } })
    local status = container:up { port = 8080, timeout = "30s" }
    local exec = container:exec { "true" }
    if status.state ~= "running" or exec.exit_code ~= 0 then
      error("container not ready")
    end
    return container:http(8080):get("/models"):json()
  end,
})
`

const dockerTests = `
local test = require("test")
test.case("starts missing container and routes http through mocks", function(t)
  t.http:on("POST", "http://bridge:8080/chat"):reply(200, { json = { choices = { { message = { role = "assistant", content = "ok" } } } } })
  local reply = t:chat("box", { model = "m", messages = { { role = "user", content = "hi" } } })
  t:equal(reply.choices[1].message.content, "ok")
  t.http:expect_done()
end)
test.case("exec works after container starts", function(t)
  t.http:on("GET", "http://bridge:8080/models"):reply(200, { json = { { name = "m" } } })
  local models = t:models("box")
  t:equal(models[1].name, "m")
  t.http:expect_done()
end)
`

func TestRunUsesFakeDocker(t *testing.T) {
	report, err := Run(context.Background(), Options{Source: []byte(dockerPlugin), Tests: []byte(dockerTests)})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range report.Cases {
		if result.Failure != "" {
			t.Errorf("%s failed: %s", result.Name, result.Failure)
		}
	}
}

const uploadPlugin = `
local plugin = require("plugin")
local ui = require("ui")
plugin.manifest {
  id = "acme/upload", name = "Upload", version = "1.0.0", api = "3.0",
  hosts = { "api.acme.example" },
  docker = {
    images = { box = "ghcr.io/acme/box@sha256:0000000000000000000000000000000000000000000000000000000000000000" },
    limits = { memory = "256MiB", cpu = 1, containers = 1 },
  },
}
local store = ui.view("store", {
  init = function() return {} end,
  render = function(view)
    return ui.vstack {
      ui.button { "Start", on_click = "start" },
      ui.upload {
        bind = "model_file", max_size = "1MiB",
        target = { container = "manager", port = 8090, path = "/uploads", authorization = { env = "UPLOAD_TOKEN" } },
        on_complete = "done",
      },
      ui.text(view.state.done or ""),
    }
  end,
  actions = {
    start = function(view, ctx)
      ctx.docker:container("manager", {
        image = "box", ports = { 8090 },
        environment = { UPLOAD_TOKEN = "manager-secret" },
      }):up { port = 8090, timeout = "5s" }
    end,
    done = function(view, ctx, args) view.state.done = args.upload_id or args.name end,
  },
})
plugin.provider("upload", {
  pages = { { id = "store", title = "Store", view = store } },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

const uploadTests = `
local test = require("test")
test.case("view upload streams to the container with the manager token", function(t)
  t.http:on("POST", "http://manager:8090/uploads"):reply(200, { json = { upload_id = "u1" } })
  local view = t:open_view("upload", "store")
  view:click("Start")
  view:upload("model_file", { name = "tiny.gguf", data = "GGUF" })
  t:equal(view:text():find("u1") ~= nil, true)
  t:equal(t.http.calls[1].headers.authorization, "Bearer manager-secret")
  t.http:expect_done()
end)
`

func TestRunUploadsViewFile(t *testing.T) {
	report, err := Run(context.Background(), Options{Source: []byte(uploadPlugin), Tests: []byte(uploadTests)})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range report.Cases {
		if result.Failure != "" {
			t.Errorf("%s failed: %s", result.Name, result.Failure)
		}
	}
}

const settingsPagePlugin = `
local plugin = require("plugin")
local ui = require("ui")

plugin.manifest { id = "test/settings-page", name = "Settings Page", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

local store = ui.view("store", {
  init = function() return { open = false } end,
  render = function(view)
    return ui.vstack {
      ui.button { "Open model", on_click = "open_model" },
      ui.button { "Configure", on_click = "configure" },
      ui.when(view.state.open, ui.modal {
        title = "Configure",
        on_close = "close_configure",
        ui.input { bind = "name", label = "Name" },
        ui.button { "Save", style = "primary", on_click = "save" },
      }),
    }
  end,
  actions = {
    open_model = function(view) view:open_page("model", { id = "org/name" }) end,
    configure = function(view) view.state.open = true end,
    close_configure = function(view) view.state.open = false end,
    save = function(view) view.state.open = false end,
  },
})

local detail = ui.view("detail", {
  init = function(ctx, props) return { id = props.id } end,
  render = function(view) return ui.text(view.props.id) end,
})

plugin.provider("settingspage", {
  settings = {
    view = store,
    pages = {
      { id = "model", title = "Model", view = detail, params = { "id" } },
    },
  },
  models = { { name = "echo" } },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

const settingsPageTests = `
local test = require("test")

test.case("open_page emits navigate with params", function(t)
  local view = t:open_view("settingspage", "store")
  view:click("open_model")
  t:equal(view.effects[#view.effects].kind, "navigate")
  t:equal(view.effects[#view.effects].page, "model")
  t:equal(view.effects[#view.effects].params.id, "org/name")
end)

test.case("settings page props carry the path params", function(t)
  local view = t:open_view("settingspage", "detail", { params = { id = "org/name" } })
  t:contains(view:text(), "org/name")
end)

test.case("configure modal closes through on_close", function(t)
  local view = t:open_view("settingspage", "store")
  view:click("Configure")
  t:contains(view:text(), "Configure")
  view:close_modal()
  t:equal(view:text():find("Save"), nil)
end)
`

func TestRunSettingsPagesAndModals(t *testing.T) {
	report, err := Run(context.Background(), Options{Source: []byte(settingsPagePlugin), Tests: []byte(settingsPageTests)})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range report.Cases {
		if result.Failure != "" {
			t.Errorf("%s failed: %s", result.Name, result.Failure)
		}
	}
}
