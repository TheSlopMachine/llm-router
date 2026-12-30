-- The gemini kit: the generateContent API in the shape of the openai kit.
local ui = require("ui")
local errors = require("errors")
local json = require("json")
local text = require("text")
local jwt = require("jwt")
local time = require("time")
local openai = require("openai")
local t = ui.t

local gemini = {}

local DEFAULT_BASE_URL = "https://generativelanguage.googleapis.com/v1beta"
local TOKEN_URL = "https://oauth2.googleapis.com/token"
local SCOPE = "https://www.googleapis.com/auth/generative-language https://www.googleapis.com/auth/cloud-platform"
local EFFORT_BUDGETS = { minimal = 512, low = 1024, medium = 8192, high = 24576 }

local KIT_OPTIONS = {
  base_url = true, authentication = true, serves = true, cooldown = true, policy = true,
  proxies = true, rate_limit_meters = true, reported_cost = true, request = true,
  response = true, chunk = true, models = true, safety = true,
}

local FINISH_REASONS = {
  STOP = "stop", MAX_TOKENS = "length", SAFETY = "content_filter", RECITATION = "content_filter",
  BLOCKLIST = "content_filter", PROHIBITED_CONTENT = "content_filter", SPII = "content_filter",
}

local SAFETY_CATEGORIES = {
  "HARM_CATEGORY_HARASSMENT", "HARM_CATEGORY_HATE_SPEECH",
  "HARM_CATEGORY_SEXUALLY_EXPLICIT", "HARM_CATEGORY_DANGEROUS_CONTENT", "HARM_CATEGORY_CIVIC_INTEGRITY",
}

local function default_safety()
  local settings = {}
  for _, category in ipairs(SAFETY_CATEGORIES) do
    settings[#settings + 1] = { category = category, threshold = "OFF" }
  end
  return settings
end

local function copy(source)
  local result = {}
  for key, value in pairs(source or {}) do result[key] = value end
  return result
end

local function inline(url)
  local mime, data = string.match(url or "", "^data:([^;]+);base64,(.*)$")
  if mime then return { inlineData = { mimeType = mime, data = data } } end
  return { fileData = { fileUri = url } }
end

local function parts_of(content)
  if type(content) == "string" then
    if content == "" then return {} end
    return { { text = content } }
  end
  local parts = {}
  for _, part in ipairs(content or {}) do
    if part.type == "text" then
      parts[#parts + 1] = { text = part.text }
    elseif part.type == "image_url" then
      parts[#parts + 1] = inline(part.image_url and part.image_url.url)
    elseif part.type == "input_audio" then
      local audio = part.input_audio or {}
      parts[#parts + 1] = { inlineData = { mimeType = "audio/" .. (audio.format or "wav"), data = audio.data } }
    elseif part.type == "file" then
      parts[#parts + 1] = inline(part.file and part.file.file_data)
    end
  end
  return parts
end

local function budget_of(request)
  local effort = request.reasoning_effort
  if effort == nil then return nil end
  if effort == "none" then return 0 end
  return EFFORT_BUDGETS[effort] or EFFORT_BUDGETS.medium
end

-- body builds a generateContent body from an OpenAI request.
function gemini.body(request, options)
  options = options or {}
  local contents = {}
  local system = {}
  local names = {}
  local function append(role, parts)
    if #parts == 0 then return end
    local last = contents[#contents]
    if last and last.role == role then
      for _, part in ipairs(parts) do last.parts[#last.parts + 1] = part end
    else
      contents[#contents + 1] = { role = role, parts = parts }
    end
  end
  for _, message in ipairs(request.messages or {}) do
    if message.role == "system" or message.role == "developer" then
      for _, part in ipairs(parts_of(message.content)) do system[#system + 1] = part end
    elseif message.role == "assistant" then
      local parts = parts_of(message.content)
      for _, call in ipairs(message.tool_calls or {}) do
        names[call.id] = call["function"].name
        local ok, arguments = pcall(json.decode, call["function"].arguments or "{}")
        local part = { functionCall = { name = call["function"].name, args = ok and arguments or json.object() } }
        if message.reasoning_signature then part.thoughtSignature = message.reasoning_signature end
        parts[#parts + 1] = part
      end
      append("model", parts)
    elseif message.role == "tool" then
      local response = message.content
      if type(response) == "string" then
        local ok, decoded = pcall(json.decode, response)
        response = (ok and type(decoded) == "table") and decoded or { result = response }
      end
      append("user", { { functionResponse = { name = names[message.tool_call_id] or message.name or "tool", response = response } } })
    else
      append("user", parts_of(message.content))
    end
  end
  local generation = {
    temperature = request.temperature,
    topP = request.top_p,
    maxOutputTokens = request.max_completion_tokens or request.max_tokens,
    candidateCount = request.n,
    seed = request.seed,
    presencePenalty = request.presence_penalty,
    frequencyPenalty = request.frequency_penalty,
  }
  if request.stop then
    generation.stopSequences = type(request.stop) == "string" and { request.stop } or request.stop
  end
  local format = request.response_format
  if type(format) == "table" then
    if format.type == "json_object" then
      generation.responseMimeType = "application/json"
    elseif format.type == "json_schema" and format.json_schema then
      generation.responseMimeType = "application/json"
      generation.responseJsonSchema = format.json_schema.schema
    end
  end
  local budget = budget_of(request)
  if budget then
    generation.thinkingConfig = { thinkingBudget = budget, includeThoughts = budget > 0 }
  end
  local body = { contents = contents, generationConfig = generation, safetySettings = options.safety or default_safety() }
  if #system > 0 then body.systemInstruction = { parts = system } end
  if request.tools then
    local declarations = {}
    for _, tool in ipairs(request.tools) do
      local definition = tool["function"] or tool
      declarations[#declarations + 1] = { name = definition.name, description = definition.description, parameters = definition.parameters }
    end
    body.tools = { { functionDeclarations = declarations } }
    local choice = request.tool_choice
    if choice == "required" then
      body.toolConfig = { functionCallingConfig = { mode = "ANY" } }
    elseif choice == "none" then
      body.toolConfig = { functionCallingConfig = { mode = "NONE" } }
    elseif type(choice) == "table" and choice["function"] then
      body.toolConfig = { functionCallingConfig = { mode = "ANY", allowedFunctionNames = { choice["function"].name } } }
    end
  end
  for key, value in pairs(request.extra or {}) do
    if body[key] == nil then body[key] = value end
  end
  return body
end

local function write_candidate(reply, candidate)
  for _, part in ipairs(candidate.content and candidate.content.parts or {}) do
    if part.thought and part.text then
      reply:reasoning(part.text, { signature = part.thoughtSignature })
    elseif part.text then
      reply:text(part.text)
    elseif part.functionCall then
      reply:tool_call { name = part.functionCall.name, arguments = part.functionCall.args or json.object() }
      if part.thoughtSignature then reply:reasoning("", { signature = part.thoughtSignature }) end
    elseif part.inlineData and string.find(part.inlineData.mimeType or "", "^image/") then
      reply:image { data = require("encoding").base64.decode(part.inlineData.data), content_type = part.inlineData.mimeType }
    end
  end
  for _, source in ipairs(candidate.groundingMetadata and candidate.groundingMetadata.groundingChunks or {}) do
    if source.web and source.web.uri then
      reply:annotation { type = "url_citation", url = source.web.uri, title = source.web.title }
    end
  end
end

local function write_usage(reply, usage)
  if type(usage) ~= "table" then return end
  reply:usage {
    input_tokens = usage.promptTokenCount or 0,
    output_tokens = (usage.candidatesTokenCount or 0) + (usage.thoughtsTokenCount or 0),
    cached_tokens = usage.cachedContentTokenCount or 0,
    reasoning_tokens = usage.thoughtsTokenCount or 0,
  }
end

local function check_block(body)
  local feedback = body.promptFeedback
  if feedback and feedback.blockReason then
    error(errors.invalid_request("the prompt was blocked: " .. tostring(feedback.blockReason)))
  end
end

-- read writes a streamed or unary generateContent answer to reply.
function gemini.read(response, reply)
  local content_type = response:header("content-type") or ""
  local finish = nil
  local usage = nil
  if string.find(content_type, "text/event-stream", 1, true) then
    for event in response:events("sse") do
      if event.data ~= "" then
        local body = event:json()
        check_block(body)
        local candidate = body.candidates and body.candidates[1]
        if candidate then
          write_candidate(reply, candidate)
          if candidate.finishReason then finish = candidate.finishReason end
        end
        if body.usageMetadata then usage = body.usageMetadata end
      end
    end
  else
    local body = response:json()
    check_block(body)
    local candidate = body.candidates and body.candidates[1]
    if candidate then
      write_candidate(reply, candidate)
      finish = candidate.finishReason
    end
    usage = body.usageMetadata
  end
  write_usage(reply, usage)
  if finish then reply:finish(FINISH_REASONS[finish] or "stop") end
end

-- cards turns a models listing into model cards.
function gemini.cards(listing)
  local cards = {}
  for _, entry in ipairs(type(listing) == "table" and (listing.models or {}) or {}) do
    local name = string.gsub(entry.name or "", "^models/", "")
    if name ~= "" then
      local serves = {}
      for _, method in ipairs(entry.supportedGenerationMethods or {}) do
        if method == "generateContent" then serves[#serves + 1] = "chat" end
        if method == "embedContent" then serves[#serves + 1] = "embeddings" end
      end
      if #serves > 0 then
        local card = {
          name = name,
          display_name = entry.displayName,
          description = entry.description,
          serves = serves,
          context_window = entry.inputTokenLimit,
          max_output_tokens = entry.outputTokenLimit,
        }
        if serves[1] == "chat" then
          card.input_modalities = { "text", "image", "audio", "file", "video" }
          card.output_modalities = { "text" }
          card.parameters = { "tools", "tool_choice", "response_format", "max_tokens", "temperature", "top_p", "stop", "seed" }
          if entry.thinking then
            card.reasoning = { efforts = { "high", "medium", "low" }, budget_tokens = true }
          end
        elseif serves[1] == "embeddings" then
          card.input_modalities = { "text" }
          card.output_modalities = { "embedding" }
        end
        cards[#cards + 1] = card
      end
    end
  end
  return cards
end

local function retry_delay(response)
  local body = errors.try(function() return response:json() end)
  local failure = type(body) == "table" and body.error or nil
  for _, detail in ipairs(type(failure) == "table" and failure.details or {}) do
    if detail.retryDelay then
      local seconds = time.duration(detail.retryDelay)
      if seconds then return math.max(1, seconds) end
    end
  end
  return openai.wait(response) or 60
end

gemini.policy = {
  [429] = function(response, try)
    local wait = retry_delay(response)
    return try:cool(wait, { reason = "rate limited", error = errors.rate_limit(errors.from_response(response).message, { retry_after = wait }) })
  end,
}

-- access_token returns a bearer token for a service account credential,
-- cached until shortly before it expires.
local function service_account_token(ctx, credential)
  local account = credential.data.service_account
  if type(account) == "string" then account = json.decode(account) end
  if type(account) ~= "table" or not account.private_key or not account.client_email then
    error(errors.authentication("the service account JSON needs private_key and client_email"))
  end
  return ctx.cache:remember("gemini.token." .. credential.id, "50m", function()
    local now = time.now()
    local assertion = jwt.sign({
      iss = account.client_email, scope = SCOPE, aud = account.token_uri or TOKEN_URL,
      iat = math.floor(now), exp = math.floor(now) + 3600,
    }, { algorithm = "rs256", key = account.private_key, key_id = account.private_key_id })
    local response = ctx.http:post(account.token_uri or TOKEN_URL, { form = {
      grant_type = "urn:ietf:params:oauth:grant-type:jwt-bearer", assertion = assertion,
    } })
    if not response.ok then error(errors.authentication(errors.from_response(response).message)) end
    return response:json().access_token
  end)
end

local function headers_of(ctx, options, credential)
  if credential == nil then return {} end
  local authentication = options.authentication or "api_key"
  if authentication == "api_key" then
    return { ["x-goog-api-key"] = tostring(credential.data.api_key) }
  elseif authentication == "oauth" then
    return { authorization = "Bearer " .. tostring(credential.data.access_token) }
  elseif authentication == "service_account" then
    return { authorization = "Bearer " .. service_account_token(ctx, credential) }
  elseif type(authentication) == "function" then
    return authentication(credential) or {}
  end
  error("gemini: authentication must be api_key, oauth, service_account or a function")
end

local function endpoint(options, path)
  return string.gsub(options.base_url or DEFAULT_BASE_URL, "/+$", "") .. path
end

local function merged_policy(options)
  local policy = copy(gemini.policy)
  for key, value in pairs(options.policy or {}) do policy[key] = value end
  return policy
end

local function attempt(ctx, options, path, body, stream, read)
  return ctx:attempt {
    cooldown = options.cooldown,
    policy = merged_policy(options),
    proxies = options.proxies,
    credentials = ctx.credentials == nil and false or nil,
    send = function(try)
      return try.http:post(endpoint(options, path), {
        headers = headers_of(ctx, options, try.credential),
        json = body,
        stream = stream,
        timeout = "15m",
      })
    end,
    read = read,
  }
end

function gemini.chat(ctx, request, reply, options)
  options = options or {}
  local body = gemini.body(request, { safety = options.safety })
  if options.request then body = options.request(body, request, ctx) or body end
  local path = "/models/" .. request.model .. (request.stream and ":streamGenerateContent?alt=sse" or ":generateContent")
  return attempt(ctx, options, path, body, request.stream == true, function(response) gemini.read(response, reply) end)
end

local function embeddings(ctx, request, options)
  local requests = {}
  for _, input in ipairs(request.input) do
    requests[#requests + 1] = { model = "models/" .. request.model, content = { parts = { { text = input } } }, outputDimensionality = request.dimensions }
  end
  local body = attempt(ctx, options, "/models/" .. request.model .. ":batchEmbedContents", { requests = requests }, false, function(response) return response:json() end)
  local vectors = {}
  for index, item in ipairs(body.embeddings or {}) do vectors[index] = item.values end
  return { vectors = vectors }
end

local function list_models(ctx, options)
  local credential = nil
  if ctx.credentials then
    credential = ctx.credentials:usable()[1]
    if credential == nil then return {} end
  end
  local cards = {}
  local token = nil
  repeat
    local response = ctx.http:get(endpoint(options, "/models"), { headers = headers_of(ctx, options, credential), query = { pageSize = "1000", pageToken = token } })
    if not response.ok then error(errors.from_response(response)) end
    local body = response:json()
    for _, card in ipairs(gemini.cards(body)) do cards[#cards + 1] = card end
    token = body.nextPageToken
  until token == nil or token == ""
  return cards
end

function gemini.provider(options)
  options = options or {}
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
  for _, handler in ipairs(serves) do
    if declaration[handler] == nil then
      if handler == "chat" then
        declaration.chat = function(ctx, request, reply) return gemini.chat(ctx, request, reply, options) end
      elseif handler == "embeddings" then
        declaration.embeddings = function(ctx, request) return embeddings(ctx, request, options) end
      else
        error("gemini.provider: the kit cannot serve " .. tostring(handler))
      end
    end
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
      local response = ctx.http:get(endpoint(options, "/models"), { headers = headers_of(ctx, options, credential), query = { pageSize = "1" } })
      if response.ok then return "healthy" end
      if response.status == 400 or response.status == 401 or response.status == 403 then return "unhealthy", errors.from_response(response).message end
      if response.status == 429 then return "limited", errors.from_response(response).message, retry_delay(response) end
      return "unknown", "status " .. tostring(response.status)
    end
  end
  if declaration.test_model == nil then
    declaration.test_model = function(ctx, model)
      if model.family == "embeddings" then
        local result = embeddings(ctx, { model = model.name, input = { "ok" } }, options)
        if result.vectors[1] and #result.vectors[1] > 0 then return "healthy" end
        return "unhealthy", "empty embedding"
      end
      if model.family ~= "chat" then return "unknown", "no probe for " .. tostring(model.family) end
      local body = gemini.body({ model = model.name, messages = { { role = "user", content = "Reply with OK." } }, max_tokens = 16 }, options)
      local answer = attempt(ctx, options, "/models/" .. model.name .. ":generateContent", body, false, function(response) return response:json() end)
      local candidate = answer.candidates and answer.candidates[1]
      local parts = candidate and candidate.content and candidate.content.parts or {}
      local collected = text.buffer()
      for _, part in ipairs(parts) do
        if part.text then collected:add(part.text) end
      end
      if collected:length() > 0 then return "healthy", nil, text.truncate(collected:result(), 80) end
      return "unhealthy", "the answer has no content"
    end
  end
  return declaration
end

return gemini
