-- Covers the services of ctx: storage, cache, locks, credentials, jobs,
-- lifecycle, migrations and events. chat runs the command in the message.
local plugin = require("plugin")
local ui = require("ui")
local errors = require("errors")
local json = require("json")
local time = require("time")

local BASE = "https://api.acme.example"

plugin.manifest {
  id = "test/runtime",
  name = "Runtime",
  version = "2.1.0",
  api = "3.0",
  hosts = { "api.acme.example" },
}

plugin.migrations {
  {
    version = "2.0.0",
    credentials = function(ctx, data)
      if data.token == "broken" then error("unreadable token") end
      if data.token == nil then return nil end
      return { access_token = data.token }
    end,
    settings = function(ctx, settings)
      settings.token, settings.old_token = settings.old_token, json.null
      return settings
    end,
    storage = function(ctx) ctx.storage("log"):increment("storage_step", 1) end,
  },
  {
    version = "2.1.0",
    settings = function(ctx, settings)
      settings.mode, settings.old_mode = settings.old_mode, json.null
      return settings
    end,
    storage = function(ctx) ctx.storage("log"):increment("storage_step", 1) end,
    run = function(ctx) ctx.storage("log"):set("run_mode", ctx.provider.settings.mode) end,
  },
}

local commands = {}

function commands.storage(ctx)
  local store = ctx.storage("values")
  store:set("b", { n = 1 })
  store:set("a", "text")
  store:set("other", true, "1m")
  store:update("b", function(old) return { n = old.n + 1 } end)
  store:update("gone", function(old) return old end)
  store:increment("count", 2)
  store:increment("count", 3)
  local page = store:list { limit = 2 }
  store:delete("a")
  local result = { b = store:get("b"), a = store:get("a"), other = store:get("other"), count = store:get("count"), page = #page.items, more = page.cursor ~= nil }
  store:clear()
  result.cleared = store:get("b") == nil and store:get("other") == nil
  return result
end

function commands.expiring(ctx)
  local store = ctx.storage("short")
  local seen = store:get("key")
  if seen == nil then store:set("key", "kept", "10s") end
  return { seen = seen }
end

function commands.cache(ctx)
  local function count()
    return ctx.cache:remember("count", "1m", function() return ctx.storage("cache"):increment("computed", 1) end)
  end
  local first, second = count(), count()
  local failed = pcall(function()
    ctx.cache:remember("failing", "1m", function() error("no value") end)
  end)
  local recovered = ctx.cache:remember("failing", "1m", function() return "value" end)
  return { first = first, second = second, failed = not failed, recovered = recovered }
end

function commands.forget(ctx)
  ctx.cache:forget("count")
  return commands.cache(ctx)
end

function commands.lock(ctx)
  local held = ctx:lock("name", "1s", function() return "held" end)
  pcall(function() ctx:lock("name", "1s", function() error("inside") end) end)
  return { held = held, again = ctx:lock("name", "1s", function() return "free" end) }
end

function commands.publish(ctx)
  ctx.events:publish("custom", { text = "from chat" })
  return {}
end

function commands.log(ctx)
  local result = {}
  for _, row in ipairs(ctx.storage("log"):list({}).items) do result[row.key] = row.value end
  return result
end

function commands.settings(ctx) return ctx.provider.settings end

local watcher = ui.view("watcher", {
  init = function() return { credentials = 0, meters = 0, custom = "" } end,
  render = function(view)
    return ui.vstack {
      ui.text { "credentials " .. view.state.credentials .. " meters " .. view.state.meters .. " custom " .. view.state.custom },
      ui.subscribe { topic = "credentials", on_event = "credentials" },
      ui.subscribe { topic = "meters", on_event = "meters" },
      ui.subscribe { topic = "custom", on_event = "custom" },
    }
  end,
  actions = {
    credentials = function(view) view.state.credentials = view.state.credentials + 1 end,
    meters = function(view) view.state.meters = view.state.meters + 1 end,
    custom = function(view, ctx, args) view.state.custom = args.payload.text end,
  },
})

plugin.provider("runtime", {
  credentials = {
    ui.credential_form { id = "token", label = "Token", ui.secret { bind = "access_token", label = "Token" } },
    ui.raw_json_form,
    validate = function(ctx, data)
      if data.access_token == "" then error(errors.invalid_request("a token is needed")) end
      return data
    end,
    refresh = function(ctx, credential)
      local response = ctx.http:post(BASE .. "/token", { json = { token = credential.data.refresh_token } })
      if response.status == 401 then error(errors.authentication("the session ended")) end
      return { access_token = response:json().access_token }, time.now() + 3600
    end,
  },
  settings = {
    view = ui.settings_form { ui.input { bind = "mode", label = "Mode" }, ui.secret { bind = "token", label = "Token" } },
    defaults = { mode = "plain", token = "" },
  },
  pages = { { id = "watch", title = "Watch", icon = "eye", view = watcher } },
  meters = { requests = { title = "Requests", unit = "requests", scope = "credential", window = "1d" } },
  models = { { name = "command" }, { name = "upstream" } },
  jobs = {
    count = { every = "1h", run = function(ctx)
      if ctx.event.reason == "manual" then ctx.storage("log"):increment("job_" .. ctx.event.job, 1) else error("only by hand") end
    end },
  },
  lifecycle = {
    install = function(ctx) ctx.storage("log"):increment("install", 1) end,
    update = function(ctx) ctx.storage("log"):set("updated_from", ctx.event.from_version) end,
    start = function(ctx) ctx.storage("log"):set("started", ctx.event.reason) end,
    stop = function(ctx) ctx.storage("log"):set("stopped", ctx.event.reason) end,
  },
  chat = function(ctx, request, reply)
    if request.model == "command" then
      reply:text(json.encode(commands[request.messages[1].content](ctx)))
    else
      local response = ctx:attempt {
        send = function(try)
          return try.http:post(BASE .. "/chat", { bearer = try.credential.data.access_token, json = {} })
        end,
      }
      reply:text(response:json().text)
    end
    reply:finish("stop")
  end,
})
