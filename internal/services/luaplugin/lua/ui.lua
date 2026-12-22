-- Ready-made views of the ui module. The router runs this file once per
-- state when a plugin first requires "ui".
return function(ui)
  local t = ui.t
  local json = require("json")
  local errors = require("errors")

  -- Secret binds of a field list, so settings views know what to encrypt.
  local function secret_binds(fields)
    local binds = {}
    local function visit(node)
      if type(node) ~= "table" then return end
      if node.type == "secret" and node.bind then binds[#binds + 1] = node.bind end
      for _, child in ipairs(node.children or {}) do visit(child) end
    end
    for _, field in ipairs(fields) do visit(field) end
    return binds
  end

  -- A plugin may declare the same ready-made view for several providers, but
  -- view ids are unique per plugin: every repeat gets a number. The numbers
  -- follow the declaration order, so each state names the views alike.
  local taken = {}
  local function view_id(id)
    local candidate, number = id, 1
    while taken[candidate] do
      number = number + 1
      candidate = id .. "." .. number
    end
    taken[candidate] = true
    return candidate
  end

  local function fields_of(declaration)
    local fields = {}
    for _, field in ipairs(declaration) do fields[#fields + 1] = field end
    return fields
  end

  function ui.credential_form(declaration)
    local id = declaration.id
    if type(id) ~= "string" then error("ui.credential_form: id is required") end
    local fields = fields_of(declaration)
    local view = ui.view(view_id("credential." .. id), {
      secrets = secret_binds(fields),
      init = function(ctx, props)
        return {}
      end,
      render = function(view)
        return ui.vstack {
          gap = "group",
          fields,
          ui.hstack { justify = "end",
            ui.button { t"router.save", style = "primary", on_click = "save", busy = true } },
        }
      end,
      actions = {
        save = function(view)
          view:save_credential(view.state)
        end,
      },
    })
    return { id = id, label = declaration.label or t"router.api_key", view = view, reauth = declaration.reauth }
  end

  -- Every changed field runs the action.
  local function run_on_change(fields, action)
    for _, node in ipairs(fields) do
      if type(node) == "table" then
        if node.bind then node.on_change = action end
        run_on_change(node.children or {}, action)
      end
    end
  end

  function ui.settings_form(declaration)
    local fields = fields_of(declaration)
    run_on_change(fields, "save")
    return ui.view(view_id("settings"), {
      secrets = secret_binds(fields),
      init = function(ctx, props)
        return props.settings or {}
      end,
      render = function(view)
        return ui.vstack { gap = "group", fields }
      end,
      actions = {
        save = function(view)
          view:save_settings(view.state)
        end,
      },
    })
  end

  function ui.device_login(declaration)
    local id = declaration.id
    if type(id) ~= "string" then error("ui.device_login: id is required") end
    if type(declaration.start) ~= "function" or type(declaration.poll) ~= "function" then
      error("ui.device_login: start and poll functions are required")
    end
    local start, poll = declaration.start, declaration.poll
    local view = ui.view(view_id("device." .. id), {
      init = function(ctx, props)
        return { step = "idle" }
      end,
      render = function(view)
        local state = view.state
        if state.step == "idle" then
          return ui.vstack {
            gap = "group",
            ui.when(state.notice, ui.banner { state.notice and t(state.notice) or "", tint = "warning" }),
            ui.button { t"router.sign_in", style = "primary", on_click = "start", busy = true },
          }
        end
        local url = state.url_complete or state.url
        return ui.vstack {
          gap = "group",
          ui.hstack { gap = "section", align = "center",
            ui.qr { value = url, size = 144 },
            ui.vstack { gap = "group",
              ui.code { state.user_code, label = t"router.device_code", copy = true },
              ui.link { t"router.open_link", url = url, style = "button" },
            },
          },
          ui.progress { t("router.waiting", { seconds = state.interval }) },
          ui.interval { key = "poll", every = state.interval, on_tick = "poll" },
          ui.timeout { key = "expiry", at = state.expires_at, on_fire = "expired" },
          ui.button { t"router.start_over", style = "plain", on_click = "restart" },
        }
      end,
      actions = {
        start = function(view, ctx)
          local started = start(ctx, view.state)
          if type(started) ~= "table" or not started.user_code or not (started.url or started.url_complete) then
            error("ui.device_login: start must return user_code and url")
          end
          for key, value in pairs(started) do view.state[key] = value end
          view.state.interval = math.max(1, tonumber(started.interval) or declaration.interval or 5)
          view.state.expires_at = require("time").now() + (tonumber(started.expires_in) or 600)
          view.state.step = "waiting"
          view.state.notice = nil
        end,
        poll = function(view, ctx)
          local data = poll(ctx, view.state)
          if data == nil then return end
          view:save_credential(data)
        end,
        expired = function(view)
          view:reset { notice = "router.expired" }
        end,
        restart = function(view)
          view:reset()
        end,
      },
    })
    return { id = id, label = declaration.label or t"router.sign_in", view = view, reauth = declaration.reauth ~= false }
  end

  ui.raw_json_form = {
    id = "raw_json",
    label = t"router.raw_json",
    view = ui.view(view_id("credential.raw_json"), {
      init = function()
        return { json = "" }
      end,
      render = function(view)
        return ui.vstack {
          gap = "group",
          ui.input { bind = "json", label = t"router.raw_json", hint = t"router.raw_json_hint", multiline = true, rows = 8, max_length = 65536 },
          ui.hstack { justify = "end",
            ui.button { t"router.save", style = "primary", on_click = "save", busy = true } },
        }
      end,
      actions = {
        save = function(view)
          local ok, data = pcall(json.decode, view.state.json or "")
          if not ok or type(data) ~= "table" then
            error(errors.invalid_request("the text is not a JSON object"))
          end
          view:save_credential(data)
        end,
      },
    }),
  }
end
