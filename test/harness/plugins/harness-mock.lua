local plugin = require("plugin")
local ui = require("ui")
local errors = require("errors")
local json = require("json")

plugin.manifest {
  id = "llm-router/harness-mock",
  name = "Harness Mock",
  version = "3.0.0",
  api = "3.0",
  description = "Deterministic multi-scenario mock plugin for CI harness validation. No network use.",
  hosts = { "example.com" },
}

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

local function failure(ctx, run, phase_number, reason, request)
  local messages = request.messages or {}
  ctx.log:error("Harness phase validation fails", {
    run = run,
    phase = tostring(phase_number),
    reason = reason,
    messages = tostring(#messages),
  })
  return nil, errors.upstream("harness-mock phase " .. tostring(phase_number) .. " failed: " .. reason, { status = 500 })
end

local function register_call(ctx, request, phase_number)
  local counter_key = "calls-" .. tostring(ctx.session.cache_key) .. "-" .. tostring(phase_number)
  local count = (ctx.storage(STORAGE_SCOPE):get(counter_key) or 0) + 1
  ctx.storage(STORAGE_SCOPE):set(counter_key, count, CALL_COUNTER_TTL_SECONDS)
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

local function decide_scenario(ctx, request, scenario, phase_number, run, profile, tool_name)
  local messages = request.messages or {}
  local last = messages[#messages]

  if scenario == "fatal-error" then
    return nil, errors.context_length("context length exceeded")
  end

  if scenario == "retry-429" then
    local retry_key = "retry429-" .. tostring(run)
    local attempts = (ctx.storage(STORAGE_SCOPE):get(retry_key) or 0) + 1
    ctx.storage(STORAGE_SCOPE):set(retry_key, attempts, CALL_COUNTER_TTL_SECONDS)
    if attempts == 1 then
      return nil, errors.rate_limit("rate limited", { retry_after = "1s" })
    end
    return { kind = "text", text = "RETRY-429-OK" }, nil
  end

  if scenario == "image-input" then
    if not has_image_part(messages) then
      return failure(ctx, run, phase_number, "image_missing", request)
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
        ctx.log:info("Harness phase completes", {
          run = run, phase = tostring(phase_number), step = "complete",
          messages = tostring(#messages), tools = tostring(#request.tools),
        })
        return { kind = "text", text = "PARALLEL-TOOLS-OK" }, nil
      end
      return failure(ctx, run, phase_number, "parallel_output_missing", request)
    end
    ctx.log:info("Harness phase issues tool call", {
      run = run, phase = tostring(phase_number), step = "call",
      messages = tostring(#messages), tools = tostring(#request.tools),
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
        ctx.log:info("Harness phase completes", {
          run = run, phase = tostring(phase_number), step = "complete",
          messages = tostring(#messages), tools = tostring(#request.tools),
        })
        return { kind = "text", text = "CHAINED-TOOLS-OK" }, nil
      end
      return failure(ctx, run, phase_number, "chained_output_missing", request)
    end
    local out_1 = results[prefix .. "1"]
    if out_1 ~= nil then
      if string.find(out_1, "chain-1", 1, true) == nil then
        return failure(ctx, run, phase_number, "chained_step1_missing", request)
      end
      return {
        kind = "tool",
        id = prefix .. "2",
        name = tool_name,
        arguments = json.encode(profile.arguments(tool_name, "cat chain-1.txt && printf 'chain-2\\n' > chain-2.txt && cat chain-2.txt")),
      }, nil
    end
    ctx.log:info("Harness phase issues tool call", {
      run = run, phase = tostring(phase_number), step = "call",
      messages = tostring(#messages), tools = tostring(#request.tools),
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
      return failure(ctx, run, phase_number, "recovery_output_missing", request)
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
      return failure(ctx, run, phase_number, "thinking_output_missing", request)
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

local function decide(ctx, request)
  if request.model == "limited" then
    return nil, errors.quota("quota exceeded on limited model")
  end
  local messages = request.messages or {}
  if #(request.tools or {}) == 0 then
    return { kind = "text", text = "harness-mock auxiliary" }
  end
  local phase_number, run, scenario = latest_prompt_meta(messages)
  if phase_number == nil then
    return { kind = "text", text = "harness-mock auxiliary" }
  end
  local profile = SHELL_PROFILES[request.model]
  if profile == nil then
    return failure(ctx, run, phase_number, "unknown_model", request)
  end
  local tool_name = advertised_tool(request, profile.tool_candidates)
  if tool_name == nil then
    return failure(ctx, run, phase_number, "shell_tool_missing", request)
  end
  local last = messages[#messages]
  if last == nil then
    return failure(ctx, run, phase_number, "empty_history", request)
  end

  if scenario ~= "default" then
    local turn, terminal = decide_scenario(ctx, request, scenario, phase_number, run, profile, tool_name)
    if turn ~= nil or terminal ~= nil then
      return turn, terminal
    end
  end

  local phase = PHASES[phase_number]
  if phase == nil then
    return failure(ctx, run, phase_number, "unknown_phase", request)
  end

  if last.role == "user" then
    local reply = completed_reply(messages, phase_number, phase)
    if reply ~= nil then
      ctx.log:info("Harness phase completes", {
        run = run,
        phase = tostring(phase_number),
        step = "complete",
        messages = tostring(#messages),
        tools = tostring(#request.tools),
      })
      return { kind = "text", text = reply }
    end
    local count = register_call(ctx, request, phase_number)
    if count > MAX_CALLS_PER_PHASE then
      return failure(ctx, run, phase_number, "tool_call_repeated", request)
    end
    ctx.log:info("Harness phase issues tool call", {
      run = run,
      phase = tostring(phase_number),
      step = "call",
      messages = tostring(#messages),
      tools = tostring(#request.tools),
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
      return failure(ctx, run, phase_number, "tool_result_phase_mismatch", request)
    end
    local output = text_of(last)
    if not phase_output_valid(output, phase) then
      return failure(ctx, run, phase_number, "expected_output_missing", request)
    end
    ctx.log:info("Harness phase completes", {
      run = run,
      phase = tostring(phase_number),
      step = "complete",
      messages = tostring(#messages),
      tools = tostring(#request.tools),
    })
    return { kind = "text", text = phase.reply }
  end

  return failure(ctx, run, phase_number, "unexpected_last_role", request)
end

local function emit_tool_call(reply, turn)
  if not turn.fragmented then
    reply:tool_call { id = turn.id, name = turn.name, arguments = turn.arguments }
    return
  end
  local half = math.floor(#turn.arguments / 2)
  local index = reply:tool_call { id = turn.id, name = turn.name, arguments = string.sub(turn.arguments, 1, half) }
  reply:tool_arguments(index, string.sub(turn.arguments, half + 1))
end

local function chat(ctx, request, reply)
  local turn, terminal = decide(ctx, request)
  if terminal ~= nil then
    error(terminal)
  end

  if turn.reasoning then
    reply:reasoning(turn.reasoning)
  end
  if turn.kind == "text" then
    reply:text(turn.text)
  elseif turn.kind == "multi_tool" then
    for _, call in ipairs(turn.calls) do
      emit_tool_call(reply, call)
    end
  else
    emit_tool_call(reply, turn)
  end
  reply:usage { input_tokens = 1, output_tokens = 1 }
  reply:finish(turn.kind == "text" and "stop" or "tool_calls")
end

local function harness_model(name, display_name)
  return {
    name = name,
    display_name = display_name,
    parameters = { "tools" },
    reasoning = { efforts = { "high", "low" } },
    input_modalities = { "text", "image" },
  }
end

plugin.provider("harness-mock", {
  credentials = { ui.raw_json_form },

  models = {
    harness_model("claude-sonnet-4-5", "Harness Mock Claude"),
    harness_model("codex-harness", "Harness Mock Codex"),
    harness_model("opencode-harness", "Harness Mock OpenCode"),
    harness_model("antigravity-harness", "Harness Mock Antigravity"),
    { name = "limited", display_name = "Harness Mock Limited", parameters = { "tools" } },
  },

  chat = chat,

  test_credential = function(ctx, credential)
    return "healthy"
  end,

  test_model = function(ctx, model)
    if model.name == "limited" then
      return "limited", "quota exceeded on limited model"
    end
    return "healthy"
  end,
})
