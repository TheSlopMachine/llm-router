--- @plugin Harness Mock
--- @author llm-router
--- @version 2.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com
--- @description Deterministic multi-scenario mock plugin for CI harness validation. No network use.
--
-- Every harness selects one model of this plugin. Prompts carry:
--   PHASE <n> run=<nonce> [SCENARIO=<name>]
-- Default scenario runs the three-phase resumed shell flow. Additional scenarios
-- exercise parallel tool calls, chained tool calls, tool error recovery,
-- streaming reasoning/fragmented arguments, 429 retry recovery, fatal 400
-- errors, image inputs, and virtual-model failover via the "limited" model.
--
-- The router runs this file on Lua 5.1 (gopher-lua). Keep to 5.1 syntax and library.

local PROTOCOL_PREFIX = "harness_p"
local STORAGE_SCOPE = "harness-mock"
local CALL_COUNTER_TTL_SECONDS = 3600
local MAX_CALLS_PER_PHASE = 2
local CREATED_AT = 1700000000

local SHELL_PROFILES = {
  ["claude-sonnet-4-5"] = {
    tool_candidates = { "Bash" },
    arguments = function(tool_name, command)
      return { command = command }
    end,
  },
  ["codex-harness"] = {
    tool_candidates = { "exec_command", "shell_command", "shell" },
    arguments = function(tool_name, command)
      if tool_name == "shell" then
        return { command = { "bash", "-lc", command } }
      end
      return { cmd = command }
    end,
  },
  ["opencode-harness"] = {
    tool_candidates = { "bash" },
    arguments = function(tool_name, command)
      return { command = command }
    end,
  },
  ["antigravity-harness"] = {
    tool_candidates = { "run_command" },
    arguments = function(tool_name, command)
      return {
        CommandLine = command,
        WaitMsBeforeAsync = 10000,
        toolSummary = "Run harness phase command",
      }
    end,
  },
}

local PHASES = {
  [1] = {
    command = "printf 'phase-1 ok\\n' > phase1.txt && cat phase1.txt",
    expected = { "phase-1 ok" },
    reply = "PHASE 1 COMPLETE",
  },
  [2] = {
    command = "cat phase1.txt && printf 'phase-2 ok\\n' > phase2.txt && cat phase2.txt",
    expected = { "phase-1 ok", "phase-2 ok" },
    reply = "PHASE 2 COMPLETE",
  },
  [3] = {
    command = "cat phase1.txt phase2.txt",
    expected = { "phase-1 ok", "phase-2 ok" },
    reply = "HARNESS-MOCK-OK",
  },
}

local function usage_block()
  return { prompt_tokens = 1, completion_tokens = 1, total_tokens = 2 }
end

local function text_of(message)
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

local function tool_name_of(tool)
  if type(tool) ~= "table" then
    return nil
  end
  if type(tool["function"]) == "table" and type(tool["function"].name) == "string" then
    return tool["function"].name
  end
  if type(tool.name) == "string" then
    return tool.name
  end
  return nil
end

local function advertised_tool(request, candidates)
  local offered = {}
  for _, tool in ipairs(request.tools or {}) do
    local name = tool_name_of(tool)
    if name ~= nil then
      offered[name] = true
    end
  end
  for _, candidate in ipairs(candidates) do
    if offered[candidate] then
      return candidate
    end
  end
  return nil
end

local function latest_prompt_meta(messages)
  for index = #messages, 1, -1 do
    local message = messages[index]
    if message.role == "user" then
      local text = text_of(message)
      local number = string.match(text, "PHASE (%d+)")
      local scenario = string.match(text, "SCENARIO=([%w%-_]+)") or "default"
      if number ~= nil then
        return tonumber(number), string.match(text, "run=([%w%-_]+)") or "none", scenario
      end
    end
  end
  return nil, nil, "default"
end

local function failure(run, phase_number, reason, request)
  local messages = request.messages or {}
  llm_router.log("error", "Harness phase validation fails", {
    run = run,
    phase = tostring(phase_number),
    reason = reason,
    messages = tostring(#messages),
    model = request.model,
  })
  return nil, { message = "harness-mock phase " .. tostring(phase_number) .. " failed: " .. reason, code = "server_error", status = 500 }
end

local function register_call(request, phase_number)
  local counter_key = "calls-" .. tostring(request.cache_key) .. "-" .. tostring(phase_number)
  local count = (llm_router.storage.get(STORAGE_SCOPE, counter_key) or 0) + 1
  llm_router.storage.set(STORAGE_SCOPE, counter_key, count, { ttl = CALL_COUNTER_TTL_SECONDS })
  return count
end

local function phase_output_valid(output, phase)
  for _, expected in ipairs(phase.expected) do
    if string.find(output, expected, 1, true) == nil then
      return false
    end
  end
  return true
end

local function completed_reply(messages, phase_number, phase)
  local prefix = PROTOCOL_PREFIX .. tostring(phase_number) .. "_"
  for _, message in ipairs(messages) do
    if message.role == "tool" then
      local call_id = message.tool_call_id or ""
      if string.sub(call_id, 1, #prefix) == prefix and phase_output_valid(text_of(message), phase) then
        return phase.reply
      end
    end
  end
  return nil
end

local function collect_tool_results(messages, prefix)
  local results = {}
  for _, message in ipairs(messages) do
    if message.role == "tool" then
      local call_id = message.tool_call_id or ""
      if string.sub(call_id, 1, #prefix) == prefix then
        results[call_id] = text_of(message)
      end
    end
  end
  return results
end

local function decide_scenario(request, scenario, phase_number, run, profile, tool_name)
  local messages = request.messages or {}
  local last = messages[#messages]

  if scenario == "fatal-error" then
    return nil, { message = "context length exceeded", code = "context_length_exceeded", status = 400 }
  end

  if scenario == "retry-429" then
    local retry_key = "retry429-" .. tostring(run)
    local attempts = (llm_router.storage.get(STORAGE_SCOPE, retry_key) or 0) + 1
    llm_router.storage.set(STORAGE_SCOPE, retry_key, attempts, { ttl = CALL_COUNTER_TTL_SECONDS })
    if attempts == 1 then
      return nil, { message = "rate limited", code = "rate_limit", status = 429, headers = { ["Retry-After"] = "1" } }
    end
    return { kind = "text", text = "RETRY-429-OK" }, nil
  end

  if scenario == "image-input" then
    if not has_image_part(messages) then
      return failure(run, phase_number, "image_missing", request)
    end
    return { kind = "text", text = "IMAGE-INPUT-OK" }, nil
  end

  if scenario == "parallel-tools" then
    local prefix = "harness_par_"
    local results = collect_tool_results(messages, prefix)
    local out_a = results[prefix .. "a"]
    local out_b = results[prefix .. "b"]
    if out_a ~= nil and out_b ~= nil then
      if string.find(out_a, "par-a", 1, true) ~= nil and string.find(out_b, "par-b", 1, true) ~= nil then
        llm_router.log("info", "Harness phase completes", {
          run = run, phase = tostring(phase_number), step = "complete",
          messages = tostring(#messages), tools = tostring(#request.tools), model = request.model,
        })
        return { kind = "text", text = "PARALLEL-TOOLS-OK" }, nil
      end
      return failure(run, phase_number, "parallel_output_missing", request)
    end
    llm_router.log("info", "Harness phase issues tool call", {
      run = run, phase = tostring(phase_number), step = "call",
      messages = tostring(#messages), tools = tostring(#request.tools), model = request.model,
    })
    return {
      kind = "multi_tool",
      calls = {
        { id = prefix .. "a", name = tool_name, arguments = json.encode(profile.arguments(tool_name, "printf 'par-a\\n' > parallel-a.txt && cat parallel-a.txt")) },
        { id = prefix .. "b", name = tool_name, arguments = json.encode(profile.arguments(tool_name, "printf 'par-b\\n' > parallel-b.txt && cat parallel-b.txt")) },
      },
    }, nil
  end

  if scenario == "chained-tools" then
    local prefix = "harness_chain_"
    local results = collect_tool_results(messages, prefix)
    local out_2 = results[prefix .. "2"]
    if out_2 ~= nil then
      if string.find(out_2, "chain-2", 1, true) ~= nil then
        llm_router.log("info", "Harness phase completes", {
          run = run, phase = tostring(phase_number), step = "complete",
          messages = tostring(#messages), tools = tostring(#request.tools), model = request.model,
        })
        return { kind = "text", text = "CHAINED-TOOLS-OK" }, nil
      end
      return failure(run, phase_number, "chained_output_missing", request)
    end
    local out_1 = results[prefix .. "1"]
    if out_1 ~= nil then
      if string.find(out_1, "chain-1", 1, true) == nil then
        return failure(run, phase_number, "chained_step1_missing", request)
      end
      return {
        kind = "tool",
        id = prefix .. "2",
        name = tool_name,
        arguments = json.encode(profile.arguments(tool_name, "cat chain-1.txt && printf 'chain-2\\n' > chain-2.txt && cat chain-2.txt")),
      }, nil
    end
    llm_router.log("info", "Harness phase issues tool call", {
      run = run, phase = tostring(phase_number), step = "call",
      messages = tostring(#messages), tools = tostring(#request.tools), model = request.model,
    })
    return {
      kind = "tool",
      id = prefix .. "1",
      name = tool_name,
      arguments = json.encode(profile.arguments(tool_name, "printf 'chain-1\\n' > chain-1.txt && cat chain-1.txt")),
    }, nil
  end

  if scenario == "tool-error" then
    local prefix = "harness_err_"
    local results = collect_tool_results(messages, prefix)
    if results[prefix .. "recover"] ~= nil then
      if string.find(results[prefix .. "recover"], "recovered", 1, true) ~= nil then
        return { kind = "text", text = "TOOL-ERROR-OK" }, nil
      end
      return failure(run, phase_number, "recovery_output_missing", request)
    end
    if results[prefix .. "fail"] ~= nil then
      return {
        kind = "tool",
        id = prefix .. "recover",
        name = tool_name,
        arguments = json.encode(profile.arguments(tool_name, "printf 'recovered\\n' > recovered.txt && cat recovered.txt")),
      }, nil
    end
    return {
      kind = "tool",
      id = prefix .. "fail",
      name = tool_name,
      arguments = json.encode(profile.arguments(tool_name, "cat nonexistent-harness-file.txt")),
    }, nil
  end

  if scenario == "thinking-stream" then
    local prefix = "harness_think_"
    local results = collect_tool_results(messages, prefix)
    if results[prefix .. "1"] ~= nil then
      if string.find(results[prefix .. "1"], "think-ok", 1, true) ~= nil then
        return { kind = "text", text = "THINKING-STREAM-OK", reasoning = "Verification complete." }, nil
      end
      return failure(run, phase_number, "thinking_output_missing", request)
    end
    return {
      kind = "tool",
      id = prefix .. "1",
      name = tool_name,
      arguments = json.encode(profile.arguments(tool_name, "printf 'think-ok\\n' > think.txt && cat think.txt")),
      reasoning = "Need to write think.txt first.",
      fragmented = true,
    }, nil
  end

  return nil, nil
end

local function decide(request)
  if request.model_name == "limited" then
    return nil, { message = "quota exceeded on limited model", code = "quota_exceeded", status = 429 }
  end
  local messages = request.messages or {}
  if #(request.tools or {}) == 0 then
    return { kind = "text", text = "harness-mock auxiliary" }
  end
  local phase_number, run, scenario = latest_prompt_meta(messages)
  if phase_number == nil then
    return { kind = "text", text = "harness-mock auxiliary" }
  end
  local profile = SHELL_PROFILES[request.model_name]
  if profile == nil then
    return failure(run, phase_number, "unknown_model", request)
  end
  local tool_name = advertised_tool(request, profile.tool_candidates)
  if tool_name == nil then
    return failure(run, phase_number, "shell_tool_missing", request)
  end
  local last = messages[#messages]
  if last == nil then
    return failure(run, phase_number, "empty_history", request)
  end

  if scenario ~= "default" then
    local turn, terminal = decide_scenario(request, scenario, phase_number, run, profile, tool_name)
    if turn ~= nil or terminal ~= nil then
      return turn, terminal
    end
  end

  local phase = PHASES[phase_number]
  if phase == nil then
    return failure(run, phase_number, "unknown_phase", request)
  end

  if last.role == "user" then
    local reply = completed_reply(messages, phase_number, phase)
    if reply ~= nil then
      llm_router.log("info", "Harness phase completes", {
        run = run,
        phase = tostring(phase_number),
        step = "complete",
        messages = tostring(#messages),
        tools = tostring(#request.tools),
        model = request.model,
      })
      return { kind = "text", text = reply }
    end
    local count = register_call(request, phase_number)
    if count > MAX_CALLS_PER_PHASE then
      return failure(run, phase_number, "tool_call_repeated", request)
    end
    llm_router.log("info", "Harness phase issues tool call", {
      run = run,
      phase = tostring(phase_number),
      step = "call",
      messages = tostring(#messages),
      tools = tostring(#request.tools),
      model = request.model,
    })
    return {
      kind = "tool",
      id = PROTOCOL_PREFIX .. tostring(phase_number) .. "_m" .. tostring(#messages),
      name = tool_name,
      arguments = json.encode(profile.arguments(tool_name, phase.command)),
    }
  end

  if last.role == "tool" then
    local prefix = PROTOCOL_PREFIX .. tostring(phase_number) .. "_"
    local call_id = last.tool_call_id or ""
    if string.sub(call_id, 1, #prefix) ~= prefix then
      return failure(run, phase_number, "tool_result_phase_mismatch", request)
    end
    local output = text_of(last)
    if not phase_output_valid(output, phase) then
      return failure(run, phase_number, "expected_output_missing", request)
    end
    llm_router.log("info", "Harness phase completes", {
      run = run,
      phase = tostring(phase_number),
      step = "complete",
      messages = tostring(#messages),
      tools = tostring(#request.tools),
      model = request.model,
    })
    return { kind = "text", text = phase.reply }
  end

  return failure(run, phase_number, "unexpected_last_role", request)
end

local function tool_call_of(turn)
  return {
    id = turn.id,
    type = "function",
    ["function"] = { name = turn.name, arguments = turn.arguments },
  }
end

local function completion_of(request, turn)
  local base = {
    id = "chatcmpl-harness-mock",
    object = "chat.completion",
    created = CREATED_AT,
    model = request.model,
    usage = usage_block(),
  }
  if turn.kind == "multi_tool" then
    local calls = {}
    for _, call in ipairs(turn.calls) do
      table.insert(calls, tool_call_of(call))
    end
    base.choices = {
      { index = 0, message = { role = "assistant", tool_calls = calls }, finish_reason = "tool_calls" },
    }
    return base
  end
  if turn.kind == "tool" then
    local msg = { role = "assistant", tool_calls = { tool_call_of(turn) } }
    if turn.reasoning ~= nil then
      msg.reasoning_content = turn.reasoning
    end
    base.choices = {
      { index = 0, message = msg, finish_reason = "tool_calls" },
    }
    return base
  end
  local msg = { role = "assistant", content = turn.text }
  if turn.reasoning ~= nil then
    msg.reasoning_content = turn.reasoning
  end
  base.choices = {
    { index = 0, message = msg, finish_reason = "stop" },
  }
  return base
end

local function chunk_of(request, delta, finish_reason)
  local body = {
    id = "chatcmpl-harness-mock",
    object = "chat.completion.chunk",
    created = CREATED_AT,
    model = request.model,
    choices = { { index = 0, delta = delta, finish_reason = finish_reason } },
  }
  if finish_reason ~= nil then
    body.usage = usage_block()
  end
  return body
end

llm_router.register("harness-mock", {
  complete = function(ctx, request)
    local turn, terminal = decide(request)
    if terminal ~= nil then
      return nil, terminal
    end
    return completion_of(request, turn)
  end,

  complete_stream = function(ctx, request, emit)
    local turn, terminal = decide(request)
    if terminal ~= nil then
      return nil, terminal
    end
    if turn.reasoning ~= nil then
      emit(chunk_of(request, { role = "assistant", reasoning_content = turn.reasoning }, nil))
    end
    if turn.kind == "multi_tool" then
      local deltas = {}
      for index, call in ipairs(turn.calls) do
        table.insert(deltas, { index = index - 1, id = call.id, type = "function", ["function"] = { name = call.name, arguments = call.arguments } })
      end
      emit(chunk_of(request, { role = "assistant", tool_calls = deltas }, nil))
      emit(chunk_of(request, {}, "tool_calls"))
      return
    end
    if turn.kind == "tool" then
      if turn.fragmented then
        local split_at = math.floor(#turn.arguments / 2)
        local part_one = string.sub(turn.arguments, 1, split_at)
        local part_two = string.sub(turn.arguments, split_at + 1)
        emit(chunk_of(request, {
          role = "assistant",
          tool_calls = { { index = 0, id = turn.id, type = "function", ["function"] = { name = turn.name, arguments = part_one } } },
        }, nil))
        emit(chunk_of(request, {
          tool_calls = { { index = 0, ["function"] = { arguments = part_two } } },
        }, nil))
      else
        emit(chunk_of(request, {
          role = "assistant",
          tool_calls = { { id = turn.id, type = "function", ["function"] = { name = turn.name, arguments = turn.arguments } } },
        }, nil))
      end
      emit(chunk_of(request, {}, "tool_calls"))
      return
    end
    emit(chunk_of(request, { role = "assistant", content = turn.text }, nil))
    emit(chunk_of(request, {}, "stop"))
  end,

  get_model_infos = function(ctx)
    return {
      { name = "claude-sonnet-4-5", display_name = "Harness Mock Claude", endpoints = { "chat/completions" }, capabilities = { "tools", "vision", "reasoning" } },
      { name = "codex-harness", display_name = "Harness Mock Codex", endpoints = { "chat/completions" }, capabilities = { "tools", "vision", "reasoning" } },
      { name = "opencode-harness", display_name = "Harness Mock OpenCode", endpoints = { "chat/completions" }, capabilities = { "tools", "vision", "reasoning" } },
      { name = "antigravity-harness", display_name = "Harness Mock Antigravity", endpoints = { "chat/completions" }, capabilities = { "tools", "vision", "reasoning" } },
      { name = "limited", display_name = "Harness Mock Limited", endpoints = { "chat/completions" }, capabilities = { "tools" } },
    }
  end,
})
