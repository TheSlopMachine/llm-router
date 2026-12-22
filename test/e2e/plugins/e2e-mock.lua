-- Deterministic multi-capability mock plugin for E2E tests. No network use.
local plugin = require("plugin")
local ui = require("ui")
local errors = require("errors")
local encoding = require("encoding")

plugin.manifest {
  id = "llm-router/e2e-mock",
  name = "E2E Mock",
  version = "3.0.0",
  api = "3.0",
  description = "Deterministic multi-capability mock plugin for E2E tests. No network use.",
  hosts = { "example.com" },
}

local function extract_text(message)
  if type(message.content) == "string" then
    return message.content
  end
  if type(message.content) == "table" then
    local parts = {}
    for _, part in ipairs(message.content) do
      if type(part) == "table" and type(part.text) == "string" then
        parts[#parts + 1] = part.text
      end
    end
    return table.concat(parts, " ")
  end
  return ""
end

local function has_image_part(messages)
  for _, message in ipairs(messages) do
    if type(message.content) == "table" then
      for _, part in ipairs(message.content) do
        if type(part) == "table" and part.type == "image_url" and type(part.image_url) == "table" then
          local url = part.image_url.url or ""
          if string.sub(url, 1, 22) == "data:image/png;base64," then
            return true
          end
        end
      end
    end
  end
  return false
end

local function has_tool_result(messages)
  for _, message in ipairs(messages) do
    if message.role == "tool" then
      return true
    end
  end
  return false
end

local function first_tool_name(tools)
  local first = type(tools) == "table" and tools[1] or nil
  if type(first) == "table" and type(first["function"]) == "table" and type(first["function"].name) == "string" then
    return first["function"].name
  end
  return nil
end

-- The metered model spends its meter or reports a cost on demand. The meter
-- refills after three seconds.
local function meter_request(ctx, request, reply)
  local usable = ctx.credentials:usable { model = request.model }
  if #usable == 0 then
    error(errors.quota("the e2e meter is spent", { retry_after = "3s" }))
  end
  local text = extract_text(request.messages[#request.messages])
  if string.find(text, "E2E_SPEND_METER", 1, true) then
    usable[1]:observe("spendable", { limit = 100, remaining = 0, resets_in = "3s" })
  end
  if string.find(text, "E2E_REPORT_COST", 1, true) then
    reply:usage { input_tokens = 4, output_tokens = 4, cost = 0.25 }
  end
end

local function chat(ctx, request, reply)
  local messages = request.messages or {}
  local user_turns = {}
  local saw_unsafe, saw_tool_trigger, saw_image_check = false, false, false
  for _, message in ipairs(messages) do
    local text = extract_text(message)
    if string.find(text, "E2E_UNSAFE_TRIGGER", 1, true) then saw_unsafe = true end
    if string.find(text, "E2E_USE_TOOL", 1, true) then saw_tool_trigger = true end
    if string.find(text, "E2E_CHECK_IMAGE", 1, true) then saw_image_check = true end
    if message.role == "user" then
      user_turns[#user_turns + 1] = text
    end
  end
  reply:usage { input_tokens = 4, output_tokens = 4 }
  if request.model == "e2e-metered" then
    meter_request(ctx, request, reply)
  end

  if saw_unsafe then
    reply:finish("content_filter")
    return
  end
  if saw_image_check then
    if not has_image_part(messages) then
      error(errors.invalid_request("missing inline png image attachment"))
    end
    reply:text("IMAGE-VERIFIED")
    reply:finish("stop")
    return
  end
  if saw_tool_trigger and not has_tool_result(messages) then
    local tool_name = first_tool_name(request.tools)
    if tool_name ~= nil then
      reply:tool_call { id = "call_e2e_1", name = tool_name, arguments = "{}" }
      reply:finish("tool_calls")
      return
    end
  end
  local last_role = "none"
  if #messages > 0 and type(messages[#messages].role) == "string" then
    last_role = messages[#messages].role
  end
  reply:text("E2E-OK count=" .. tostring(#messages) .. " last_role=" .. last_role .. " users=" .. table.concat(user_turns, " | "))
  reply:finish("stop")
end

local SPEECH_WAV = encoding.base64.decode("UklGRiQAAABXQVZFZm10IBAAAAABAAEAgD4AAAB9AAACABAAZGF0YQAAAAA=")
local IMAGE_PNG = encoding.base64.decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
local VIDEO_MP4 = encoding.base64.decode("AAAAGGZ0eXBtcDQyAAAAAG1wNDJpc29t")

plugin.provider("e2e-mock", {
  credentials = { ui.raw_json_form },

  meters = {
    spendable = { title = "E2E requests", unit = "requests", scope = "credential_model", window = "1d" },
  },

  models = {
    { name = "e2e-metered", display_name = "E2E Metered" },
    { name = "e2e-chat", display_name = "E2E Chat", parameters = { "tools" }, reasoning = { efforts = { "high", "low" } }, input_modalities = { "text", "image" } },
    { name = "e2e-transcribe", display_name = "E2E Transcribe", serves = { "transcriptions", "translations" } },
    { name = "e2e-speech", display_name = "E2E Speech", serves = { "speech" } },
    { name = "e2e-image", display_name = "E2E Image", serves = { "images" } },
    { name = "e2e-embed", display_name = "E2E Embed", serves = { "embeddings" } },
    { name = "e2e-video", display_name = "E2E Video", serves = { "videos" } },
    { name = "e2e-classifier", display_name = "E2E Classifier", serves = { "chat", "moderations" }, stream = false, max_messages = 1 },
  },

  chat = chat,

  transcriptions = function(ctx, request)
    return {
      text = "e2e transcription ok",
      language = "en",
      duration = 1.0,
      segments = { { id = 0, start = 0.0, ["end"] = 1.0, text = "e2e transcription ok" } },
    }
  end,

  speech = function(ctx, request)
    return { audio = SPEECH_WAV, format = "wav" }
  end,

  images = function(ctx, request)
    return { images = { { data = IMAGE_PNG, content_type = "image/png" } } }
  end,

  embeddings = function(ctx, request)
    local vectors = {}
    for _ in ipairs(request.input or {}) do
      vectors[#vectors + 1] = { 0.1, 0.2, 0.3, 0.4 }
    end
    return { vectors = vectors, usage = { input_tokens = #vectors } }
  end,

  moderations = function(ctx, request)
    local results = {}
    for _ in ipairs(request.input or {}) do
      results[#results + 1] = { flagged = false, categories = {}, category_scores = {} }
    end
    return { results = results }
  end,

  videos = {
    create = function(ctx, request)
      return { id = "upstream-vid-1", status = "completed", generation_id = "upstream-vid-1" }
    end,
    poll = function(ctx, request)
      return { id = request.job_id, status = "completed", generation_id = request.job_id }
    end,
    content = function(ctx, request)
      return { data = VIDEO_MP4, content_type = "video/mp4" }
    end,
  },

  test_credential = function(ctx, credential)
    return "healthy"
  end,

  test_model = function(ctx, model)
    return "healthy", nil, "e2e-mock ok"
  end,
})
