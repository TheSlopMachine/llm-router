-- The openai kit: a provider declaration and the building blocks for
-- OpenAI-compatible upstreams.
local ui = require("ui")
local errors = require("errors")
local encoding = require("encoding")
local text = require("text")
local time = require("time")
local t = ui.t

local openai = {}

-- Options the kit reads. Every other provider field passes through.
local KIT_OPTIONS = {
  base_url = true, authentication = true, serves = true, cooldown = true, policy = true,
  proxies = true, rate_limit_meters = true, reported_cost = true, request = true,
  max_tokens_field = true, response = true, chunk = true, models = true,
}

local function copy(source)
  local result = {}
  for key, value in pairs(source or {}) do result[key] = value end
  return result
end

local function contains(list, value)
  for _, item in ipairs(list or {}) do
    if item == value then return true end
  end
  return false
end

-- headers returns the authentication headers of a credential.
function openai.headers(authentication, credential)
  authentication = authentication or "bearer"
  if credential == nil then return {} end
  if type(authentication) == "function" then
    return authentication(credential) or {}
  end
  local key = credential.data.api_key
  if authentication == "bearer" then
    return { authorization = "Bearer " .. tostring(key) }
  end
  if type(authentication) == "table" and authentication.header then
    return { [authentication.header] = tostring(key) }
  end
  error("openai: authentication must be \"bearer\", { header = name } or a function")
end

-- body builds the upstream chat body from a request.
function openai.body(request, options)
  options = options or {}
  local body = {}
  for key, value in pairs(request) do
    if key ~= "extra" then body[key] = value end
  end
  for key, value in pairs(request.extra or {}) do
    if body[key] == nil then body[key] = value end
  end
  local field = options.max_tokens_field or "max_completion_tokens"
  local limit = request.max_completion_tokens
  if limit == nil then limit = request.max_tokens end
  body.max_tokens, body.max_completion_tokens = nil, nil
  if limit ~= nil then body[field] = limit end
  for old, new in pairs(options.rename or {}) do
    if body[old] ~= nil then
      body[new], body[old] = body[old], nil
    end
  end
  for _, name in ipairs(options.drop or {}) do body[name] = nil end
  return body
end

-- responses_body builds the upstream Responses body from a request.
function openai.responses_body(request, options)
  options = options or {}
  local body = {}
  for key, value in pairs(request) do
    if key ~= "extra" then body[key] = value end
  end
  for key, value in pairs(request.extra or {}) do
    if body[key] == nil then body[key] = value end
  end
  for _, name in ipairs(options.drop or {}) do body[name] = nil end
  return body
end

-- wait returns the seconds an upstream asks to wait, or nil.
function openai.wait(response)
  local retry = response:header("retry-after")
  if retry then
    local seconds = tonumber(retry)
    if seconds then return math.max(1, seconds) end
    local parsed, at = pcall(time.parse, retry, "http")
    if parsed then return math.max(1, at - time.now()) end
  end
  for _, name in ipairs({ "x-ratelimit-reset-requests", "x-ratelimit-reset-tokens", "x-ratelimit-reset" }) do
    local value = response:header(name)
    if value then
      local seconds = tonumber(value)
      if seconds then return math.max(1, seconds) end
      local duration = time.duration(value)
      if duration then return math.max(1, duration) end
    end
  end
  local body = response.body or ""
  local amount, unit = string.match(body, "[Tt]ry again in ([%d%.]+)%s*(m?s)")
  if amount then
    local seconds = tonumber(amount)
    if unit == "ms" then seconds = seconds / 1000 end
    return math.max(1, seconds)
  end
  return nil
end

local DEFAULT_LIMIT_HEADERS = {
  requests = { limit = "x-ratelimit-limit-requests", remaining = "x-ratelimit-remaining-requests", reset = "x-ratelimit-reset-requests" },
  tokens = { limit = "x-ratelimit-limit-tokens", remaining = "x-ratelimit-remaining-tokens", reset = "x-ratelimit-reset-tokens" },
}

-- observe_rate_limits records the x-ratelimit-* headers as meter readings.
function openai.observe_rate_limits(response, try, names)
  names = type(names) == "table" and names or DEFAULT_LIMIT_HEADERS
  for meter, headers in pairs(names) do
    local limit = tonumber(response:header(headers.limit) or "")
    local remaining = tonumber(response:header(headers.remaining) or "")
    if limit or remaining then
      local observation = { limit = limit, remaining = remaining }
      local reset = response:header(headers.reset)
      if reset then observation.resets_in = reset end
      try:observe(meter, observation)
    end
  end
end

local SERVE_PATTERNS = {
  { "embed", "embeddings" },
  { "whisper", "transcriptions" },
  { "transcribe", "transcriptions" },
  { "tts", "speech" },
  { "dall%-e", "images" },
  { "gpt%-image", "images" },
  { "moderation", "moderations" },
}

local function guess_serves(name)
  local lowered = string.lower(name)
  for _, pattern in ipairs(SERVE_PATTERNS) do
    if string.find(lowered, pattern[1]) then return { pattern[2] } end
  end
  return { "chat" }
end

local MODALITIES = { text = true, image = true, audio = true, file = true, video = true, embedding = true }

local function modalities(list)
  if type(list) ~= "table" then return nil end
  local result = {}
  for _, item in ipairs(list) do
    if MODALITIES[item] then result[#result + 1] = item end
  end
  if #result == 0 then return nil end
  return result
end

local function per_million(value)
  local number = tonumber(value)
  if number == nil or number < 0 then return nil end
  return number * 1000000
end

-- cards turns a /models listing into model cards.
function openai.cards(listing)
  local cards = {}
  for _, entry in ipairs(type(listing) == "table" and (listing.data or listing) or {}) do
    if type(entry) == "table" and type(entry.id) == "string" then
      local card = { name = entry.id, serves = guess_serves(entry.id) }
      if type(entry.name) == "string" and entry.name ~= entry.id then card.display_name = entry.name end
      if type(entry.description) == "string" then card.description = entry.description end
      local context = tonumber(entry.context_length or entry.context_window)
      if context and context > 0 then card.context_window = math.floor(context) end
      local top = type(entry.top_provider) == "table" and entry.top_provider or {}
      local output = tonumber(top.max_completion_tokens or entry.max_completion_tokens or entry.max_output_tokens)
      if output and output > 0 then card.max_output_tokens = math.floor(output) end
      local architecture = type(entry.architecture) == "table" and entry.architecture or {}
      card.input_modalities = modalities(architecture.input_modalities)
      card.output_modalities = modalities(architecture.output_modalities)
      if type(entry.supported_parameters) == "table" then
        card.parameters = entry.supported_parameters
        if contains(entry.supported_parameters, "reasoning") or contains(entry.supported_parameters, "reasoning_effort") then
          card.reasoning = { efforts = { "high", "medium", "low" } }
        end
      end
      if type(entry.pricing) == "table" then
        local input, output_price = per_million(entry.pricing.prompt), per_million(entry.pricing.completion)
        if input and output_price then
          card.pricing = { input = input, output = output_price }
          local cached = per_million(entry.pricing.input_cache_read)
          if cached then card.pricing.cached_input = cached end
          local written = per_million(entry.pricing.input_cache_write)
          if written then card.pricing.cache_write = written end
          local request = tonumber(entry.pricing.request)
          if request and request > 0 then card.pricing.request = request end
        end
      end
      cards[#cards + 1] = card
    end
  end
  return cards
end

-- embeddings_result turns an OpenAI embeddings body into the canonical
-- result.
function openai.embeddings_result(body, options)
  local entries = {}
  for _, item in ipairs(body.data or {}) do entries[#entries + 1] = item end
  table.sort(entries, function(left, right) return (left.index or 0) < (right.index or 0) end)
  local vectors = {}
  for index, item in ipairs(entries) do
    if type(item.embedding) ~= "table" then
      error(errors.upstream("an embedding is not a float array: request encoding_format = \"float\""))
    end
    vectors[index] = item.embedding
  end
  local usage = nil
  if type(body.usage) == "table" then
    usage = { input_tokens = body.usage.prompt_tokens or body.usage.total_tokens or 0 }
    if options and options.reported_cost and tonumber(body.usage.cost) then
      usage.cost = tonumber(body.usage.cost)
    end
  end
  return { vectors = vectors, usage = usage }
end

-- policy_of merges the kit's rate limit observation into a policy.
local function policy_of(options)
  local policy = copy(options.policy)
  if options.rate_limit_meters and policy[200] == nil and policy["2xx"] == nil then
    local names = type(options.rate_limit_meters) == "table" and options.rate_limit_meters or nil
    policy["2xx"] = function(response, try)
      openai.observe_rate_limits(response, try, names)
      return try:ok()
    end
  end
  return policy
end

local function credentials_option(ctx)
  if ctx.credentials == nil then return false end
  return nil
end

-- endpoint joins the base url and a path. base_url may be a function of the
-- credential, for upstreams whose host depends on the key's region.
local function endpoint(options, path, credential)
  local base = options.base_url
  if type(base) == "function" then base = base(credential) end
  if type(base) ~= "string" then error("openai: base_url must return a string") end
  return (string.gsub(base, "/+$", "")) .. path
end

local function send_json(options, ctx, path, body, stream)
  return function(try)
    return try.http:post(endpoint(options, path, try.credential), {
      headers = openai.headers(options.authentication, try.credential),
      json = body,
      stream = stream,
      timeout = "15m",
    })
  end
end

local function strip_cost(chunk, options)
  if not options.reported_cost and type(chunk) == "table" and type(chunk.usage) == "table" then
    chunk.usage.cost = nil
  end
  return chunk
end

-- read_chat writes a streamed or unary chat answer.
local function read_chat(ctx, request, reply, options, response)
  local content_type = response:header("content-type") or ""
  if string.find(content_type, "text/event-stream", 1, true) then
    for event in response:events("sse") do
      if event.data == "[DONE]" then break end
      if event.data ~= "" then
        local chunk = event:json()
        if type(chunk) == "table" and chunk.error then
          error(errors.upstream(type(chunk.error) == "table" and chunk.error.message or tostring(chunk.error)))
        end
        if options.chunk then chunk = options.chunk(chunk, request, ctx) end
        if chunk ~= nil then reply:chunk(strip_cost(chunk, options)) end
      end
    end
    return
  end
  local body = response:json()
  if options.response then body = options.response(body, request, ctx) or body end
  reply:response(strip_cost(body, options))
end

function openai.chat(ctx, request, reply, options)
  local body = openai.body(request, { max_tokens_field = options.max_tokens_field })
  if request.stream then
    body.stream = true
    local stream_options = copy(body.stream_options)
    stream_options.include_usage = true
    body.stream_options = stream_options
  else
    body.stream = nil
    body.stream_options = nil
  end
  if options.request then body = options.request(body, request, ctx) or body end
  return ctx:attempt {
    cooldown = options.cooldown,
    policy = policy_of(options),
    proxies = options.proxies,
    credentials = credentials_option(ctx),
    send = send_json(options, ctx, "/chat/completions", body, body.stream == true),
    read = function(response) read_chat(ctx, request, reply, options, response) end,
  }
end

-- read_responses writes a streamed or unary Responses answer.
function openai.read_responses(response, reply)
  local content_type = response:header("content-type") or ""
  if string.find(content_type, "text/event-stream", 1, true) then
    for event in response:events("sse") do
      if event.data == "[DONE]" then break end
      if event.data ~= "" then reply:event(event:json()) end
    end
    return
  end
  reply:result(response:json())
end

function openai.responses(ctx, request, reply, options)
  local body = openai.responses_body(request)
  body.stream = request.stream and true or nil
  if options.request then body = options.request(body, request, ctx) or body end
  return ctx:attempt {
    cooldown = options.cooldown,
    policy = policy_of(options),
    proxies = options.proxies,
    credentials = credentials_option(ctx),
    send = send_json(options, ctx, "/responses", body, body.stream == true),
    read = function(response) openai.read_responses(response, reply) end,
  }
end

local function attempt_json(ctx, options, path, body)
  return ctx:attempt {
    cooldown = options.cooldown,
    policy = policy_of(options),
    proxies = options.proxies,
    credentials = credentials_option(ctx),
    send = send_json(options, ctx, path, body, false),
    read = function(response) return response:json() end,
  }
end

local function attempt_multipart(ctx, options, path, parts)
  return ctx:attempt {
    cooldown = options.cooldown,
    policy = policy_of(options),
    proxies = options.proxies,
    credentials = credentials_option(ctx),
    send = function(try)
      return try.http:post(endpoint(options, path, try.credential), {
        headers = openai.headers(options.authentication, try.credential),
        multipart = parts,
        timeout = "15m",
      })
    end,
    read = function(response) return response:json() end,
  }
end

local function embeddings(ctx, request, options)
  local body = { model = request.model, input = request.input, encoding_format = "float", dimensions = request.dimensions, user = request.user }
  return openai.embeddings_result(attempt_json(ctx, options, "/embeddings", body), options)
end

local function transcriptions(ctx, request, options)
  local path = request.task == "translate" and "/audio/translations" or "/audio/transcriptions"
  local parts = {
    { name = "file", data = request.file, filename = request.file_name or "audio", content_type = request.content_type or "application/octet-stream" },
    { name = "model", value = request.model },
    { name = "response_format", value = request.needs_segments and "verbose_json" or "json" },
  }
  if request.language and request.task ~= "translate" then parts[#parts + 1] = { name = "language", value = request.language } end
  if request.prompt then parts[#parts + 1] = { name = "prompt", value = request.prompt } end
  if request.temperature then parts[#parts + 1] = { name = "temperature", value = tostring(request.temperature) } end
  for _, granularity in ipairs(request.timestamp_granularities or {}) do
    parts[#parts + 1] = { name = "timestamp_granularities[]", value = granularity }
  end
  local body = attempt_multipart(ctx, options, path, parts)
  return { text = body.text or "", language = body.language, duration = body.duration, segments = body.segments, words = body.words }
end

local function speech(ctx, request, options)
  local format = request.format or "mp3"
  local body = { model = request.model, input = request.input, voice = request.voice, instructions = request.instructions, speed = request.speed, response_format = format }
  local response = ctx:attempt {
    cooldown = options.cooldown,
    policy = policy_of(options),
    proxies = options.proxies,
    credentials = credentials_option(ctx),
    send = send_json(options, ctx, "/audio/speech", body, true),
  }
  return { response = response, format = format }
end

local function images(ctx, request, options)
  local body
  if request.operation == "generate" or request.operation == nil then
    body = attempt_json(ctx, options, "/images/generations", {
      model = request.model, prompt = request.prompt, n = request.n, size = request.size, quality = request.quality,
      style = request.style, background = request.background, output_format = request.output_format, user = request.user,
    })
  else
    local path = request.operation == "edit" and "/images/edits" or "/images/variations"
    local parts = {
      { name = "model", value = request.model },
      { name = "image", data = request.image, filename = request.image_name or "image.png", content_type = "image/png" },
    }
    if request.prompt then parts[#parts + 1] = { name = "prompt", value = request.prompt } end
    if request.mask then parts[#parts + 1] = { name = "mask", data = request.mask, filename = "mask.png", content_type = "image/png" } end
    if request.n then parts[#parts + 1] = { name = "n", value = tostring(request.n) } end
    if request.size then parts[#parts + 1] = { name = "size", value = request.size } end
    body = attempt_multipart(ctx, options, path, parts)
  end
  local result = { images = {} }
  for _, item in ipairs(body.data or {}) do
    if item.b64_json then
      result.images[#result.images + 1] = { data = encoding.base64.decode(item.b64_json), revised_prompt = item.revised_prompt }
    elseif item.url then
      result.images[#result.images + 1] = { url = item.url, revised_prompt = item.revised_prompt }
    end
  end
  if #result.images == 0 then error(errors.upstream("the upstream returned no image")) end
  if type(body.usage) == "table" then
    result.usage = { input_tokens = body.usage.input_tokens, output_tokens = body.usage.output_tokens }
    if options.reported_cost and tonumber(body.usage.cost) then
      result.usage.cost = tonumber(body.usage.cost)
    end
  end
  return result
end

local function moderations(ctx, request, options)
  local body = attempt_json(ctx, options, "/moderations", { model = request.model, input = request.input })
  local results = {}
  for _, item in ipairs(body.results or {}) do
    results[#results + 1] = { flagged = item.flagged == true, categories = item.categories or {}, category_scores = item.category_scores or {} }
  end
  return { results = results }
end

local function list_models(ctx, options)
  local credential = nil
  if ctx.credentials then
    credential = ctx.credentials:usable()[1]
    if credential == nil then return {} end
  end
  local response = ctx.http:get(endpoint(options, "/models", credential), { headers = openai.headers(options.authentication, credential) })
  if not response.ok then error(errors.from_response(response)) end
  return openai.cards(response:json())
end

local function default_test_credential(options)
  return function(ctx, credential)
    local response = ctx.http:get(endpoint(options, "/models", credential), { headers = openai.headers(options.authentication, credential) })
    if response.ok then return "healthy" end
    if response.status == 401 or response.status == 403 then
      return "unhealthy", errors.from_response(response).message
    end
    if response.status == 429 or response.status == 402 then
      return "limited", errors.from_response(response).message, openai.wait(response)
    end
    return "unknown", "status " .. tostring(response.status)
  end
end

local function probe_usage(raw, options)
  if type(raw) ~= "table" then return nil end
  local usage = {
    input_tokens = tonumber(raw.prompt_tokens or raw.input_tokens) or 0,
    output_tokens = tonumber(raw.completion_tokens or raw.output_tokens) or 0,
  }
  if type(raw.prompt_tokens_details) == "table" and tonumber(raw.prompt_tokens_details.cached_tokens) then
    usage.cached_tokens = tonumber(raw.prompt_tokens_details.cached_tokens)
  end
  if type(raw.completion_tokens_details) == "table" and tonumber(raw.completion_tokens_details.reasoning_tokens) then
    usage.reasoning_tokens = tonumber(raw.completion_tokens_details.reasoning_tokens)
  end
  if options and options.reported_cost and tonumber(raw.cost) then
    usage.cost = tonumber(raw.cost)
  end
  return usage
end

local function default_test_model(options)
  return function(ctx, model)
    if model.family == "embeddings" then
      local result = embeddings(ctx, { model = model.name, input = { "ok" } }, options)
      if result.vectors[1] and #result.vectors[1] > 0 then return "healthy", nil, nil, result.usage end
      return "unhealthy", "empty embedding", nil, result.usage
    end
    if model.family ~= "chat" then return "unknown", "no probe for " .. tostring(model.family) end
    local content = "Reply with OK."
    if model.input == "image" then
      content = {
        { type = "text", text = "What color is this image? One word." },
        { type = "image_url", image_url = { url = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==" } },
      }
    end
    local body = attempt_json(ctx, options, "/chat/completions", {
      model = model.name,
      messages = { { role = "user", content = content } },
      [options.max_tokens_field or "max_completion_tokens"] = 16,
    })
    local usage = probe_usage(body.usage, options)
    local choice = body.choices and body.choices[1]
    local answer = choice and choice.message and (choice.message.content or choice.message.reasoning_content)
    if type(answer) == "string" then return "healthy", nil, text.truncate(answer, 80), usage end
    return "unhealthy", "the answer has no content", nil, usage
  end
end

-- provider returns a provider declaration. Fields the caller sets win.
function openai.provider(options)
  if type(options) ~= "table" or (type(options.base_url) ~= "string" and type(options.base_url) ~= "function") then
    error("openai.provider: base_url is required")
  end
  local serves = options.serves or { "chat" }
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
  local handlers = {
    chat = function(ctx, request, reply) return openai.chat(ctx, request, reply, options) end,
    responses = function(ctx, request, reply) return openai.responses(ctx, request, reply, options) end,
    embeddings = function(ctx, request) return embeddings(ctx, request, options) end,
    transcriptions = function(ctx, request) return transcriptions(ctx, request, options) end,
    speech = function(ctx, request) return speech(ctx, request, options) end,
    images = function(ctx, request) return images(ctx, request, options) end,
    moderations = function(ctx, request) return moderations(ctx, request, options) end,
  }
  for _, handler in ipairs(serves) do
    if handlers[handler] == nil then error("openai.provider: the kit cannot serve " .. tostring(handler)) end
    if declaration[handler] == nil then declaration[handler] = handlers[handler] end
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
  if declaration.test_credential == nil and declaration.credentials ~= false then
    declaration.test_credential = default_test_credential(options)
  end
  if declaration.test_model == nil then
    declaration.test_model = default_test_model(options)
  end
  if options.rate_limit_meters then
    local meters = copy(declaration.meters)
    if meters.requests == nil then
      meters.requests = { title = t"router.meter.requests", unit = "requests", scope = "credential_model", window = "1d" }
    end
    if meters.tokens == nil then
      meters.tokens = { title = t"router.meter.tokens", unit = "tokens", scope = "credential_model", window = "1m", hidden = true }
    end
    declaration.meters = meters
  end
  if declaration.credentials == false then declaration.credentials = nil end
  return declaration
end

return openai
