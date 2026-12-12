--- @plugin E2E Mock
--- @author llm-router
--- @version 2.2.0
--- @plugin_api 2.3.0
--- @allow_host example.com
--- @description Deterministic multi-capability mock plugin for E2E tests. No network use.

local CREATED_AT = 1700000000

local function usage_block()
  return { prompt_tokens = 4, completion_tokens = 4, total_tokens = 8 }
end

local function extract_text(message)
  if type(message.content) == "string" then
    return message.content
  end
  if type(message.content) == "table" then
    local parts = {}
    for _, part in ipairs(message.content) do
      if type(part) == "table" and type(part.text) == "string" then
        table.insert(parts, part.text)
      end
    end
    return table.concat(parts, " ")
  end
  return ""
end

local function has_image_part(messages)
  for _, message in ipairs(messages) do
    local list = message.content_parts
    if type(list) ~= "table" and type(message.content) == "table" then
      list = message.content
    end
    if type(list) == "table" then
      for _, part in ipairs(list) do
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
  if type(tools) ~= "table" or #tools == 0 then
    return nil
  end
  local first = tools[1]
  if type(first) ~= "table" then
    return nil
  end
  if type(first["function"]) == "table" and type(first["function"].name) == "string" then
    return first["function"].name
  end
  if type(first.name) == "string" then
    return first.name
  end
  return nil
end

local function build_turn(request)
  local messages = request.messages or {}
  local user_turns = {}
  local saw_unsafe = false
  local saw_tool_trigger = false
  local saw_image_check = false

  for _, message in ipairs(messages) do
    local text = extract_text(message)
    if string.find(text, "E2E_UNSAFE_TRIGGER", 1, true) ~= nil then
      saw_unsafe = true
    end
    if string.find(text, "E2E_USE_TOOL", 1, true) ~= nil then
      saw_tool_trigger = true
    end
    if string.find(text, "E2E_CHECK_IMAGE", 1, true) ~= nil then
      saw_image_check = true
    end
    if message.role == "user" then
      table.insert(user_turns, text)
    end
  end

  if saw_unsafe then
    return { kind = "content_filter" }, nil
  end

  if saw_image_check then
    if not has_image_part(messages) then
      return nil, { message = "missing inline png image attachment", code = "invalid_request_error", status = 400 }
    end
    return { kind = "text", text = "IMAGE-VERIFIED" }, nil
  end

  if saw_tool_trigger and not has_tool_result(messages) then
    local tool_name = first_tool_name(request.tools)
    if tool_name ~= nil then
      return { kind = "tool", id = "call_e2e_1", name = tool_name, arguments = "{}" }, nil
    end
  end

  local last_role = "none"
  if #messages > 0 and type(messages[#messages].role) == "string" then
    last_role = messages[#messages].role
  end
  local summary = "E2E-OK count=" .. tostring(#messages) .. " last_role=" .. last_role .. " users=" .. table.concat(user_turns, " | ")
  return { kind = "text", text = summary }, nil
end

llm_router.register("e2e-mock", {
  validate_credentials = function(data)
    return true
  end,

  check_health = function(ctx, credential)
    return { status = "healthy" }
  end,

  check_model = function(ctx, model_ref)
    return { status = "healthy", response = "e2e-mock ok" }
  end,

  complete = function(ctx, request)
    local turn, terminal = build_turn(request)
    if terminal ~= nil then
      return nil, terminal
    end
    local response = {
      id = "chatcmpl-e2e-mock",
      object = "chat.completion",
      created = CREATED_AT,
      model = request.model,
      usage = usage_block(),
    }
    if turn.kind == "content_filter" then
      response.choices = {
        { index = 0, message = { role = "assistant", content = "" }, finish_reason = "content_filter" },
      }
      return response
    end
    if turn.kind == "tool" then
      response.choices = {
        {
          index = 0,
          message = {
            role = "assistant",
            tool_calls = {
              { id = turn.id, type = "function", ["function"] = { name = turn.name, arguments = turn.arguments } },
            },
          },
          finish_reason = "tool_calls",
        },
      }
      return response
    end
    response.choices = {
      { index = 0, message = { role = "assistant", content = turn.text }, finish_reason = "stop" },
    }
    return response
  end,

  complete_stream = function(ctx, request, emit)
    local turn, terminal = build_turn(request)
    if terminal ~= nil then
      return nil, terminal
    end
    local function emit_chunk(delta, finish_reason)
      local chunk = {
        id = "chatcmpl-e2e-mock",
        object = "chat.completion.chunk",
        created = CREATED_AT,
        model = request.model,
        choices = { { index = 0, delta = delta, finish_reason = finish_reason } },
      }
      if finish_reason ~= nil then
        chunk.usage = usage_block()
      end
      emit(chunk)
    end

    if turn.kind == "content_filter" then
      emit_chunk({ role = "assistant", content = "" }, "content_filter")
      return
    end
    if turn.kind == "tool" then
      emit_chunk({
        role = "assistant",
        tool_calls = {
          { id = turn.id, type = "function", ["function"] = { name = turn.name, arguments = turn.arguments } },
        },
      }, nil)
      emit_chunk({}, "tool_calls")
      return
    end
    emit_chunk({ role = "assistant", content = turn.text }, nil)
    emit_chunk({}, "stop")
  end,

  transcribe = function(ctx, request)
    return {
      text = "e2e transcription ok",
      language = "en",
      duration = 1.0,
      segments = {
        { id = 0, start = 0.0, ["end"] = 1.0, text = "e2e transcription ok" },
      },
    }
  end,

  speech = function(ctx, request)
    return {
      audio_b64 = "UklGRiQAAABXQVZFZm10IBAAAAABAAEAgD4AAAB9AAACABAAZGF0YQAAAAA=",
      format = "wav",
    }
  end,

  generate_image = function(ctx, request)
    return {
      created = CREATED_AT,
      data = {
        { b64_json = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==" },
      },
    }
  end,

  embed = function(ctx, request)
    local inputs = request.input or {}
    local data = {}
    for index = 1, #inputs do
      table.insert(data, { index = index - 1, embedding = { 0.1, 0.2, 0.3, 0.4 } })
    end
    if #data == 0 then
      table.insert(data, { index = 0, embedding = { 0.1, 0.2, 0.3, 0.4 } })
    end
    return {
      object = "list",
      data = data,
      model = request.model,
      usage = { prompt_tokens = #data, total_tokens = #data },
    }
  end,

  moderate = function(ctx, request)
    return {
      id = "modr-e2e-mock",
      model = request.model,
      results = {
        { flagged = false, categories = {}, category_scores = {} },
      },
    }
  end,

  generate_video = function(ctx, request)
    return { id = "upstream-vid-1", polling_url = "/v1/videos/upstream-vid-1", status = "completed" }
  end,

  poll_video = function(ctx, request)
    return {
      id = request.job_id,
      polling_url = "/v1/videos/" .. request.job_id,
      status = "completed",
      generation_id = request.job_id,
    }
  end,

  video_content = function(ctx, request)
    return {
      video_b64 = "AAAAGGZ0eXBtcDQyAAAAAG1wNDJpc29t",
      content_type = "video/mp4",
    }
  end,

  get_model_infos = function(ctx)
    return {
      { name = "e2e-chat", display_name = "E2E Chat", endpoints = { "chat/completions" }, capabilities = { "tools", "reasoning" }, input_modalities = { "text", "image" } },
      { name = "e2e-transcribe", display_name = "E2E Transcribe", endpoints = { "audio/transcriptions", "audio/translations" } },
      { name = "e2e-speech", display_name = "E2E Speech", endpoints = { "audio/speech" } },
      { name = "e2e-image", display_name = "E2E Image", endpoints = { "images/generations" } },
      { name = "e2e-embed", display_name = "E2E Embed", endpoints = { "embeddings" } },
      { name = "e2e-video", display_name = "E2E Video", endpoints = { "videos" } },
      { name = "e2e-classifier", display_name = "E2E Classifier", endpoints = { "chat/completions" }, streaming = false, max_messages = 1 },
    }
  end,
})
