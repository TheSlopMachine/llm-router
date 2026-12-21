-- The oauth module: PKCE, authorization URLs, token requests and the
-- device flow. Requests go through the client the caller passes, so they
-- keep the plugin's hosts and proxy rules.
local crypto = require("crypto")
local encoding = require("encoding")
local errors = require("errors")

local oauth = {}

function oauth.pkce()
  local verifier = crypto.random(48, "base64url")
  return {
    verifier = verifier,
    challenge = crypto.sha256(verifier, "base64url"),
    method = "S256",
  }
end

function oauth.authorization_url(base, options)
  if type(base) ~= "string" or base == "" then error("oauth.authorization_url: base is required") end
  options = options or {}
  if not options.client_id then error("oauth.authorization_url: client_id is required") end
  local parts = {
    "response_type=code",
    "client_id=" .. encoding.url.encode(options.client_id),
  }
  local function add(name, value)
    if value ~= nil and value ~= "" then
      parts[#parts + 1] = name .. "=" .. encoding.url.encode(tostring(value))
    end
  end
  add("redirect_uri", options.redirect_uri)
  if type(options.scope) == "table" then
    add("scope", table.concat(options.scope, " "))
  else
    add("scope", options.scope)
  end
  add("state", options.state)
  if options.pkce then
    add("code_challenge", options.pkce.challenge)
    add("code_challenge_method", options.pkce.method or "S256")
  end
  if options.extra then
    local names = {}
    for name in pairs(options.extra) do names[#names + 1] = name end
    table.sort(names)
    for _, name in ipairs(names) do add(name, options.extra[name]) end
  end
  local separator = string.find(base, "?", 1, true) and "&" or "?"
  return base .. separator .. table.concat(parts, "&")
end

-- token_error raises the upstream OAuth error as errors.authentication.
local function token_error(response, body)
  local message = "token request answers " .. tostring(response.status)
  if type(body) == "table" then
    message = body.error_description or body.error or message
  end
  error(errors.authentication(message, { status = response.status >= 400 and response.status < 600 and response.status or nil }))
end

local function decode(response)
  local body = errors.try(function() return response:json() end)
  return body
end

function oauth.token(http, url, parameters, options)
  options = options or {}
  local form = {}
  for name, value in pairs(parameters or {}) do form[name] = value end
  local request = { form = form, headers = { accept = "application/json" } }
  local auth = options.auth or "body"
  if auth == "basic" then
    request.basic = { user = options.client_id or form.client_id, password = options.client_secret or "" }
  elseif auth == "body" then
    form.client_id = form.client_id or options.client_id
    form.client_secret = form.client_secret or options.client_secret
  else
    error("oauth.token: auth must be \"body\" or \"basic\"")
  end
  local response = http:post(url, request)
  local body = decode(response)
  if not response.ok or type(body) ~= "table" or body.error then
    token_error(response, body)
  end
  return body
end

function oauth.refresh(http, url, options)
  options = options or {}
  if not options.refresh_token then error("oauth.refresh: refresh_token is required") end
  return oauth.token(http, url, {
    grant_type = "refresh_token",
    refresh_token = options.refresh_token,
    scope = options.scope,
  }, { client_id = options.client_id, client_secret = options.client_secret, auth = options.auth })
end

function oauth.device_start(http, url, options)
  options = options or {}
  if not options.client_id then error("oauth.device_start: client_id is required") end
  local form = { client_id = options.client_id }
  if type(options.scope) == "table" then
    form.scope = table.concat(options.scope, " ")
  else
    form.scope = options.scope
  end
  for name, value in pairs(options.extra or {}) do form[name] = value end
  local response = http:post(url, { form = form, headers = { accept = "application/json" } })
  local body = decode(response)
  if not response.ok or type(body) ~= "table" or body.error then
    token_error(response, body)
  end
  return {
    user_code = body.user_code,
    url = body.verification_uri or body.verification_url,
    url_complete = body.verification_uri_complete,
    device_code = body.device_code,
    interval = tonumber(body.interval) or 5,
    expires_in = tonumber(body.expires_in) or 600,
  }
end

function oauth.device_poll(http, url, options)
  options = options or {}
  if not options.device_code then error("oauth.device_poll: device_code is required") end
  local form = {
    grant_type = "urn:ietf:params:oauth:grant-type:device_code",
    device_code = options.device_code,
    client_id = options.client_id,
    client_secret = options.client_secret,
  }
  local response = http:post(url, { form = form, headers = { accept = "application/json" } })
  local body = decode(response)
  if type(body) == "table" and body.error == "authorization_pending" then
    return nil
  end
  if type(body) == "table" and body.error == "slow_down" then
    if type(options.state) == "table" then
      options.state.interval = (tonumber(options.state.interval) or 5) + 5
    end
    return nil
  end
  if not response.ok or type(body) ~= "table" or body.error then
    token_error(response, body)
  end
  return body
end

return oauth
