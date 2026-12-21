-- The anthropic kit: the Messages API in the shape of the openai kit.
local ui = require("ui")
local errors = require("errors")
local json = require("json")
local text = require("text")
local openai = require("openai")
local t = ui.t

local anthropic = {}

local DEFAULT_BASE_URL = "https://api.anthropic.com/v1"
local DEFAULT_VERSION = "2023-06-01"
local DEFAULT_MAX_TOKENS = 8192
local EFFORT_BUDGETS = { minimal = 1024, low = 2048, medium = 8192, high = 24576, xhigh = 32768 }

local KIT_OPTIONS = {
  base_url = true, authentication = true, serves = true, cooldown = true, policy = true,
  proxies = true, rate_limit_meters = true, reported_cost = true, request = true,
  response = true, chunk = true, models = true, version = true, beta = true, thinking = true, cache = true,
}

local STOP_REASONS = {
  end_turn = "stop", stop_sequence = "stop", max_tokens = "length", tool_use = "tool_calls",
  refusal = "content_filter", pause_turn = "stop",
}

local function copy(source)
  local result = {}
  for key, value in pairs(source or {}) do result[key] = value end
  return result
end

-- media turns a data URL or a remote URL into a source block.
local function media_source(url)
  local media_type, data = string.match(url or "", "^data:([^;]+);base64,(.*)$")
  if media_type then
    return { type = "base64", media_type = media_type, data = data }
  end
  return { type = "url", url = url }
end

local function content_blocks(content)
  if type(content) == "string" then
    if content == "" then return {} end
    return { { type = "text", text = content } }
  end
  local blocks = {}
  for _, part in ipairs(content or {}) do
    if part.type == "text" then
      blocks[#blocks + 1] = { type = "text", text = part.text }
    elseif part.type == "image_url" then
      blocks[#blocks + 1] = { type = "image", source = media_source(part.image_url and part.image_url.url) }
    elseif part.type == "file" then
      local file = part.file or {}
      blocks[#blocks + 1] = { type = "document", source = media_source(file.file_data), title = file.filename }
    elseif part.type == "input_audio" then
      error(errors.invalid_request("the Messages API takes no audio input", { param = "messages" }))
    end
  end
  return blocks
end

local function decode_arguments(arguments)
  if type(arguments) ~= "string" or arguments == "" then return json.object() end
  local ok, decoded = pcall(json.decode, arguments)
  if ok and type(decoded) == "table" then return decoded end
  return json.object()
end

local function budget_of(request, options)
  if options.thinking then return options.thinking(request) end
  local effort = request.reasoning_effort
  if effort == nil or effort == "none" then return nil end
  return EFFORT_BUDGETS[effort] or EFFORT_BUDGETS.medium
end

local function tool_choice(choice)
  if choice == nil then return nil end
  if choice == "auto" then return { type = "auto" } end
  if choice == "required" then return { type = "any" } end
  if choice == "none" then return { type = "none" } end
  if type(choice) == "table" and choice["function"] then
    return { type = "tool", name = choice["function"].name }
  end
  return nil
end

-- body builds a Messages body from an OpenAI request.
function anthropic.body(request, options)
  options = options or {}
  local system = {}
  local messages = {}
  local function append(role, blocks)
    if #blocks == 0 then return end
    local last = messages[#messages]
    if last and last.role == role then
      for _, block in ipairs(blocks) do last.content[#last.content + 1] = block end
    else
      messages[#messages + 1] = { role = role, content = blocks }
    end
  end
  for _, message in ipairs(request.messages or {}) do
    if message.role == "system" or message.role == "developer" then
      for _, block in ipairs(content_blocks(message.content)) do system[#system + 1] = block end
    elseif message.role == "tool" then
      local result = message.content
      if type(result) ~= "string" then result = content_blocks(result) end
      append("user", { { type = "tool_result", tool_use_id = message.tool_call_id, content = result } })
    elseif message.role == "assistant" then
      local blocks = {}
      if message.reasoning_content and message.reasoning_content ~= "" and message.reasoning_signature then
        blocks[#blocks + 1] = { type = "thinking", thinking = message.reasoning_content, signature = message.reasoning_signature }
      end
      for _, block in ipairs(content_blocks(message.content)) do blocks[#blocks + 1] = block end
      for _, call in ipairs(message.tool_calls or {}) do
        blocks[#blocks + 1] = { type = "tool_use", id = call.id, name = call["function"].name, input = decode_arguments(call["function"].arguments) }
      end
      append("assistant", blocks)
    else
      append("user", content_blocks(message.content))
    end
  end
  local body = {
    model = request.model,
    messages = messages,
    max_tokens = request.max_completion_tokens or request.max_tokens or DEFAULT_MAX_TOKENS,
    temperature = request.temperature,
    top_p = request.top_p,
    stream = request.stream and true or nil,
  }
  if #system > 0 then body.system = system end
  if request.stop then
    body.stop_sequences = type(request.stop) == "string" and { request.stop } or request.stop
  end
  if request.user then body.metadata = { user_id = request.user } end
  if request.tools then
    local tools = {}
    for _, tool in ipairs(request.tools) do
      local definition = tool["function"] or tool
      tools[#tools + 1] = { name = definition.name, description = definition.description, input_schema = definition.parameters or { type = "object" } }
    end
    body.tools = tools
    body.tool_choice = tool_choice(request.tool_choice)
  end
  local budget = budget_of(request, options)
  if budget then
    body.thinking = { type = "enabled", budget_tokens = budget }
    if body.max_tokens <= budget then body.max_tokens = budget + DEFAULT_MAX_TOKENS end
    body.temperature, body.top_p = nil, nil
  end
  if options.cache ~= false then
    local function mark(blocks)
      local last = blocks and blocks[#blocks]
      if last then last.cache_control = { type = "ephemeral" } end
    end
    mark(body.system)
    for index = #messages, 1, -1 do
      if messages[index].role == "user" then
        mark(messages[index].content)
        break
      end
    end
  end
  for key, value in pairs(request.extra or {}) do
    if body[key] == nil then body[key] = value end
  end
  return body
end

local function usage_of(usage, state)
  if type(usage) ~= "table" then return end
  state.input = (usage.input_tokens or state.input or 0)
  state.cached = usage.cache_read_input_tokens or state.cached or 0
  state.written = usage.cache_creation_input_tokens or state.written or 0
  if usage.output_tokens then state.output = usage.output_tokens end
end

local function write_usage(reply, state)
  reply:usage {
    input_tokens = (state.input or 0) + (state.cached or 0) + (state.written or 0),
    output_tokens = state.output or 0,
    cached_tokens = state.cached or 0,
    cache_write_tokens = state.written or 0,
  }
end

-- read writes a Messages response to reply, streamed or unary.
function anthropic.read(response, reply)
  local usage = {}
  local content_type = response:header("content-type") or ""
  if string.find(content_type, "text/event-stream", 1, true) then
    local blocks = {}
    for event in response:events("sse") do
      if event.data ~= "" then
        local data = event:json()
        local kind = data.type
        if kind == "message_start" then
          usage_of(data.message and data.message.usage, usage)
        elseif kind == "content_block_start" then
          local block = data.content_block or {}
          if block.type == "tool_use" then
            blocks[data.index] = reply:tool_call { id = block.id, name = block.name, arguments = "" }
          elseif block.type == "text" and block.text and block.text ~= "" then
            reply:text(block.text)
          end
        elseif kind == "content_block_delta" then
          local delta = data.delta or {}
          if delta.type == "text_delta" then
            reply:text(delta.text)
          elseif delta.type == "thinking_delta" then
            reply:reasoning(delta.thinking)
          elseif delta.type == "signature_delta" then
            reply:reasoning("", { signature = delta.signature })
          elseif delta.type == "input_json_delta" and blocks[data.index] then
            reply:tool_arguments(blocks[data.index], delta.partial_json)
          elseif delta.type == "citations_delta" and delta.citation and delta.citation.url then
            reply:annotation { type = "url_citation", url = delta.citation.url, title = delta.citation.title }
          end
        elseif kind == "message_delta" then
          usage_of(data.usage, usage)
          if data.delta and data.delta.stop_reason then
            write_usage(reply, usage)
            reply:finish(STOP_REASONS[data.delta.stop_reason] or "stop")
          end
        elseif kind == "error" then
          local failure = data.error or {}
          if failure.type == "overloaded_error" then error(errors.overloaded(failure.message or "overloaded")) end
          error(errors.upstream(failure.message or "the upstream stream failed"))
        end
      end
    end
    return
  end
  local body = response:json()
  for _, block in ipairs(body.content or {}) do
    if block.type == "text" then
      reply:text(block.text)
    elseif block.type == "thinking" then
      reply:reasoning(block.thinking or "", { signature = block.signature })
    elseif block.type == "tool_use" then
      reply:tool_call { id = block.id, name = block.name, arguments = block.input or json.object() }
    end
  end
  usage_of(body.usage, usage)
  write_usage(reply, usage)
  reply:finish(STOP_REASONS[body.stop_reason] or "stop")
end

-- cards turns a /v1/models listing into model cards.
function anthropic.cards(listing)
  local cards = {}
  for _, entry in ipairs(type(listing) == "table" and (listing.data or {}) or {}) do
    if type(entry.id) == "string" then
      cards[#cards + 1] = {
        name = entry.id,
        display_name = entry.display_name,
        serves = { "chat" },
        input_modalities = { "text", "image", "file" },
        output_modalities = { "text" },
        parameters = { "tools", "tool_choice", "max_tokens", "temperature", "top_p", "stop", "reasoning" },
        reasoning = { efforts = { "high", "medium", "low" }, budget_tokens = true },
      }
    end
  end
  return cards
end

anthropic.policy = {
  [529] = "upstream_fault",
}

local function headers_of(options, credential)
  local headers = { ["anthropic-version"] = options.version or DEFAULT_VERSION }
  if options.beta then headers["anthropic-beta"] = table.concat(options.beta, ",") end
  local authentication = options.authentication or { header = "x-api-key" }
  for name, value in pairs(openai.headers(authentication, credential)) do headers[name] = value end
  return headers
end

local function endpoint(options, path)
  return string.gsub(options.base_url or DEFAULT_BASE_URL, "/+$", "") .. path
end

local function merged_policy(options)
  local policy = copy(anthropic.policy)
  for key, value in pairs(options.policy or {}) do policy[key] = value end
  return policy
end

local function attempt(ctx, options, body, read)
  return ctx:attempt {
    cooldown = options.cooldown,
    policy = merged_policy(options),
    proxies = options.proxies,
    credentials = ctx.credentials == nil and false or nil,
    send = function(try)
      return try.http:post(endpoint(options, "/messages"), {
        headers = headers_of(options, try.credential),
        json = body,
        stream = body.stream == true,
        timeout = "15m",
      })
    end,
    read = read,
  }
end

function anthropic.chat(ctx, request, reply, options)
  options = options or {}
  local body = anthropic.body(request, { thinking = options.thinking, cache = options.cache })
  if options.request then body = options.request(body, request, ctx) or body end
  return attempt(ctx, options, body, function(response) anthropic.read(response, reply) end)
end

local function list_models(ctx, options)
  local credential = nil
  if ctx.credentials then
    credential = ctx.credentials:usable()[1]
    if credential == nil then return {} end
  end
  local response = ctx.http:get(endpoint(options, "/models"), { headers = headers_of(options, credential), query = { limit = "1000" } })
  if not response.ok then error(errors.from_response(response)) end
  return anthropic.cards(response:json())
end

function anthropic.provider(options)
  options = options or {}
  local declaration = {}
  for key, value in pairs(options) do
    if not KIT_OPTIONS[key] then declaration[key] = value end
  end
  if declaration.credentials == nil then
    declaration.credentials = {
      ui.credential_form { id = "api_key", label = t"router.api_key",
        ui.secret { bind = "api_key", label = t"router.api_key", required = true } },
    }
  end
  if declaration.chat == nil then
    declaration.chat = function(ctx, request, reply) return anthropic.chat(ctx, request, reply, options) end
  end
  if declaration.models == nil then
    local models = options.models
    if models == nil or models == true then
      declaration.models = function(ctx) return list_models(ctx, options) end
    elseif type(models) == "function" then
      declaration.models = function(ctx) return models(ctx, list_models(ctx, options)) end
    elseif type(models) == "table" then
      declaration.models = models
    end
  end
  if declaration.test_credential == nil then
    declaration.test_credential = function(ctx, credential)
      local response = ctx.http:get(endpoint(options, "/models"), { headers = headers_of(options, credential) })
      if response.ok then return "healthy" end
      if response.status == 401 or response.status == 403 then return "unhealthy", errors.from_response(response).message end
      if response.status == 429 then return "limited", errors.from_response(response).message, openai.wait(response) end
      return "unknown", "status " .. tostring(response.status)
    end
  end
  if declaration.test_model == nil then
    declaration.test_model = function(ctx, model)
      if model.family ~= "chat" then return "unknown", "no probe for " .. tostring(model.family) end
      local collected = text.buffer()
      local probe = {
        text = function(_, value) collected:add(value) end,
        reasoning = function() end, tool_call = function() return 0 end, tool_arguments = function() end,
        annotation = function() end, usage = function() end, finish = function() end,
      }
      local body = anthropic.body({ model = model.name, messages = { { role = "user", content = "Reply with OK." } }, max_tokens = 16 }, { cache = false })
      attempt(ctx, options, body, function(response) anthropic.read(response, probe) end)
      local answer = collected:result()
      if answer ~= "" then return "healthy", nil, text.truncate(answer, 80) end
      return "unhealthy", "the answer has no content"
    end
  end
  return declaration
end

return anthropic
