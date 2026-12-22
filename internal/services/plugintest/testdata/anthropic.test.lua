local test = require("test")

local BASE = "https://api.anthropic.com/v1"

local function key(t)
  t:credentials { { id = "a", data = { api_key = "key-a" } } }
end

local function hello()
  return { model = "claude-1", messages = { { role = "user", content = "hi" } } }
end

local function message(content, stop_reason)
  return { json = {
    id = "msg_1", type = "message", role = "assistant", content = content, stop_reason = stop_reason or "end_turn",
    usage = { input_tokens = 10, cache_read_input_tokens = 5, cache_creation_input_tokens = 3, output_tokens = 4 },
  } }
end

local TOOLS = { { type = "function", ["function"] = { name = "lookup", description = "Find", parameters = { type = "object" } } } }

test.case("a conversation becomes a Messages body", function(t)
  key(t)
  t.http:on("POST", BASE .. "/messages"):reply(200, message({ { type = "text", text = "done" } }))

  t:chat("messages", {
    model = "claude-1", max_tokens = 100, stop = "END", temperature = 0.5, tools = TOOLS, tool_choice = "required",
    messages = {
      { role = "system", content = "be brief" },
      { role = "user", content = { { type = "text", text = "look" }, { type = "image_url", image_url = { url = "data:image/png;base64,QUJD" } } } },
      { role = "assistant", tool_calls = { { id = "call_1", type = "function", ["function"] = { name = "lookup", arguments = '{"q":"x"}' } } } },
      { role = "tool", tool_call_id = "call_1", content = "found" },
      { role = "user", content = "and now" },
    },
  })

  local call = t.http.calls[1]
  t:equal(call.headers["x-api-key"], "key-a")
  t:equal(call.headers["anthropic-version"], "2023-06-01")
  t:equal(call.headers["anthropic-beta"], "one,two")
  local body = call.json
  t:equal(body.system[1].text, "be brief")
  t:equal(body.system[1].cache_control.type, "ephemeral")
  t:equal(#body.messages, 3)
  t:equal(body.messages[1].content[2].source, { type = "base64", media_type = "image/png", data = "QUJD" })
  t:equal(body.messages[2].content[1], { type = "tool_use", id = "call_1", name = "lookup", input = { q = "x" } })
  t:equal(body.messages[3].content[1].tool_use_id, "call_1")
  t:equal(body.messages[3].content[2].text, "and now")
  t:equal(body.messages[3].content[2].cache_control.type, "ephemeral")
  t:equal(body.stop_sequences, { "END" })
  t:equal(body.tool_choice, { type = "any" })
  t:equal(body.tools[1].name, "lookup")
  t:equal(body.max_tokens, 100)
end)

test.case("reasoning effort sets a budget below the token limit", function(t)
  key(t)
  t.http:on("POST", BASE .. "/messages"):reply(200, message({ { type = "text", text = "ok" } }))
  local request = hello()
  request.reasoning_effort = "high"
  request.temperature = 0.5
  request.max_tokens = 100

  t:chat("messages", request)

  local body = t.http.calls[1].json
  t:equal(body.thinking.budget_tokens, 24576)
  t:truthy(body.max_tokens > body.thinking.budget_tokens)
  t:equal(body.temperature, nil)
end)

test.case("an answer keeps thinking, tool calls and cache usage", function(t)
  key(t)
  t.http:on("POST", BASE .. "/messages"):reply(200, message({
    { type = "thinking", thinking = "hm", signature = "sig" },
    { type = "text", text = "text" },
    { type = "tool_use", id = "call_1", name = "lookup", input = { q = "x" } },
  }, "tool_use"))

  local choice = t:chat("messages", hello()).choices[1]

  t:equal(choice.finish_reason, "tool_calls")
  t:equal(choice.message.content, "text")
  t:equal(choice.message.reasoning_content, "hm")
  t:equal(choice.message.reasoning_signature, "sig")
  t:equal(choice.message.tool_calls[1]["function"].arguments, '{"q":"x"}')
  local usage = t:request_record().usage
  t:equal(usage.prompt_tokens, 18)
  t:equal(usage.prompt_tokens_details.cached_tokens, 5)
  t:equal(usage.completion_tokens, 4)
end)

test.case("a stream joins text and tool arguments", function(t)
  key(t)
  t.http:on("POST", BASE .. "/messages"):reply(200, { events = {
    { event = "message_start", data = { type = "message_start", message = { usage = { input_tokens = 7, output_tokens = 1 } } } },
    { event = "content_block_start", data = { type = "content_block_start", index = 0, content_block = { type = "text", text = "" } } },
    { event = "content_block_delta", data = { type = "content_block_delta", index = 0, delta = { type = "text_delta", text = "he" } } },
    { event = "content_block_delta", data = { type = "content_block_delta", index = 0, delta = { type = "text_delta", text = "llo" } } },
    { event = "content_block_start", data = { type = "content_block_start", index = 1, content_block = { type = "tool_use", id = "call_1", name = "lookup" } } },
    { event = "content_block_delta", data = { type = "content_block_delta", index = 1, delta = { type = "input_json_delta", partial_json = '{"q":' } } },
    { event = "content_block_delta", data = { type = "content_block_delta", index = 1, delta = { type = "input_json_delta", partial_json = '"x"}' } } },
    { event = "message_delta", data = { type = "message_delta", delta = { stop_reason = "tool_use" }, usage = { output_tokens = 9 } } },
    { event = "message_stop", data = { type = "message_stop" } },
  } })

  local text, arguments, finish = "", "", nil
  for _, chunk in ipairs(t:chat("messages", hello(), { stream = true })) do
    local choice = chunk.choices and chunk.choices[1]
    if choice then
      text = text .. ((choice.delta or {}).content or "")
      for _, call in ipairs((choice.delta or {}).tool_calls or {}) do
        arguments = arguments .. (call["function"].arguments or "")
      end
      finish = choice.finish_reason or finish
    end
  end

  t:equal(text, "hello")
  t:equal(arguments, '{"q":"x"}')
  t:equal(finish, "tool_calls")
  t:equal(t:request_record().usage.prompt_tokens, 7)
  t:equal(t:request_record().usage.completion_tokens, 9)
end)

test.case("an overloaded upstream is no fault of the key", function(t)
  key(t)
  t.http:on("POST", BASE .. "/messages"):reply(529, { json = { type = "error", error = { type = "overloaded_error", message = "Overloaded" } } })

  local ok = pcall(function() t:chat("messages", hello()) end)

  t:equal(ok, false)
  t:equal(t:credential("a"):blocked(), nil)
end)

test.case("audio input is refused before any request", function(t)
  key(t)
  local request = hello()
  request.messages[1].content = { { type = "input_audio", input_audio = { data = "QUJD", format = "wav" } } }

  t:raises("invalid_request_error", function() t:chat("messages", request) end)

  t:equal(#t.http.calls, 0)
end)

test.case("the catalog and the probes use the Messages API", function(t)
  key(t)
  t.http:on("GET", BASE .. "/models")
    :reply(200, { json = { data = { { id = "claude-1", display_name = "Claude One" } } } })
    :reply(401, { json = { error = { message = "bad key" } } })
  t.http:on("POST", BASE .. "/messages"):reply(200, message({ { type = "text", text = "OK" } }))

  local models = t:models("messages")
  t:equal(models[1].display_name, "Claude One")
  t:equal(models[1].reasoning.supports_max_tokens, true)
  local probe = t:test_model("messages", "claude-1")
  t:equal(probe.status, "healthy")
  t:equal(probe.sample, "OK")
  t:equal(t:test_credential("a").status, "unhealthy")
end)
