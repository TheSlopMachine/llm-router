local test = require("test")
local encoding = require("encoding")

local BASE = "https://generativelanguage.googleapis.com/v1beta"
local CHAT = BASE .. "/models/gemini-1:generateContent"
-- The Go test puts a key generated for the run here.
local PRIVATE_KEY = [[@PRIVATE_KEY@]]

local function key(t)
  t:credentials { { id = "a", provider = "gemini", data = { api_key = "key-a" } } }
end

local function hello()
  return { model = "gemini-1", messages = { { role = "user", content = "hi" } } }
end

local function answer(parts, finish)
  return {
    candidates = { { content = { role = "model", parts = parts }, finishReason = finish or "STOP" } },
    usageMetadata = { promptTokenCount = 6, candidatesTokenCount = 2, thoughtsTokenCount = 3, cachedContentTokenCount = 1 },
  }
end

test.case("a conversation becomes a generateContent body", function(t)
  key(t)
  t.http:on("POST", CHAT):reply(200, { json = answer({ { text = "done" } }) })

  t:chat("gemini", {
    model = "gemini-1", max_tokens = 50, stop = { "END" }, reasoning_effort = "low",
    response_format = { type = "json_schema", json_schema = { name = "x", schema = { type = "object" } } },
    tools = { { type = "function", ["function"] = { name = "lookup", parameters = { type = "object" } } } },
    tool_choice = { type = "function", ["function"] = { name = "lookup" } },
    messages = {
      { role = "system", content = "be brief" },
      { role = "user", content = { { type = "text", text = "look" }, { type = "image_url", image_url = { url = "data:image/png;base64,QUJD" } } } },
      { role = "assistant", tool_calls = { { id = "call_1", type = "function", ["function"] = { name = "lookup", arguments = '{"q":"x"}' } } } },
      { role = "tool", tool_call_id = "call_1", content = "found" },
    },
  })

  local call = t.http.calls[1]
  t:equal(call.headers["x-goog-api-key"], "key-a")
  local body = call.json
  t:equal(body.systemInstruction.parts[1].text, "be brief")
  t:equal(body.contents[1].parts[2].inlineData, { mimeType = "image/png", data = "QUJD" })
  t:equal(body.contents[2].role, "model")
  t:equal(body.contents[2].parts[1].functionCall, { name = "lookup", args = { q = "x" } })
  t:equal(body.contents[3].parts[1].functionResponse, { name = "lookup", response = { result = "found" } })
  t:equal(body.generationConfig.maxOutputTokens, 50)
  t:equal(body.generationConfig.stopSequences, { "END" })
  t:equal(body.generationConfig.responseJsonSchema, { type = "object" })
  t:equal(body.generationConfig.thinkingConfig, { thinkingBudget = 1024, includeThoughts = true })
  t:equal(body.toolConfig.functionCallingConfig.allowedFunctionNames, { "lookup" })
  t:equal(#body.safetySettings, 5)
end)

test.case("an answer keeps thoughts, calls and usage", function(t)
  key(t)
  t.http:on("POST", CHAT):reply(200, { json = answer({
    { text = "hm", thought = true }, { text = "text" }, { functionCall = { name = "lookup", args = { q = "x" } } },
  }) })

  local choice = t:chat("gemini", hello()).choices[1]

  t:equal(choice.message.content, "text")
  t:equal(choice.message.reasoning_content, "hm")
  t:equal(choice.message.tool_calls[1]["function"].name, "lookup")
  local usage = t:request_record().usage
  t:equal(usage.prompt_tokens, 6)
  t:equal(usage.completion_tokens, 5)
  t:equal(usage.completion_tokens_details.reasoning_tokens, 3)
  t:equal(usage.prompt_tokens_details.cached_tokens, 1)
end)

test.case("a stream uses its own method and ends with the last reason", function(t)
  key(t)
  t.http:on("POST", BASE .. "/models/gemini-1:streamGenerateContent"):reply(200, { events = {
    { data = { candidates = { { content = { parts = { { text = "he" } } } } } } },
    { data = answer({ { text = "llo" } }, "MAX_TOKENS") },
  } })

  local text, finish = "", nil
  for _, chunk in ipairs(t:chat("gemini", hello(), { stream = true })) do
    local choice = chunk.choices and chunk.choices[1]
    if choice then
      text = text .. ((choice.delta or {}).content or "")
      finish = choice.finish_reason or finish
    end
  end

  t:equal(text, "hello")
  t:equal(finish, "length")
  t:contains(t.http.calls[1].url, "alt=sse")
end)

test.case("a blocked prompt is a client error", function(t)
  key(t)
  t.http:on("POST", CHAT):reply(200, { json = { promptFeedback = { blockReason = "SAFETY" } } })

  local failure = t:raises("invalid_request_error", function() t:chat("gemini", hello()) end)

  t:contains(failure.message, "SAFETY")
  t:equal(t:credential("a"):blocked(), nil)
end)

test.case("a 429 waits for the delay in its details", function(t)
  key(t)
  t.http:on("POST", CHAT):reply(429, { json = { error = { message = "quota", details = { { retryDelay = "20s" } } } } })

  local failure = t:raises("rate_limit", function() t:chat("gemini", hello()) end)

  t:equal(failure.retry_after, 20)
  t:equal(t:credential("a"):blocked().reason, "rate limited")
end)

test.case("embeddings go out as one batch", function(t)
  key(t)
  t.http:on("POST", BASE .. "/models/embed-1:batchEmbedContents"):reply(200, { json = { embeddings = { { values = { 0.25 } }, { values = { 0.5 } } } } })

  local result = t:embeddings("gemini", { model = "embed-1", input = { "x", "y" } })

  t:equal(result.data[2].embedding[1], 0.5)
  t:equal(#t.http.calls[1].json.requests, 2)
end)

test.case("the catalog follows its pages", function(t)
  key(t)
  t.http:on("GET", BASE .. "/models")
    :reply(200, { json = { nextPageToken = "next", models = {
      { name = "models/gemini-1", displayName = "Gemini One", inputTokenLimit = 1000, outputTokenLimit = 100, supportedGenerationMethods = { "generateContent" } },
      { name = "models/other", supportedGenerationMethods = { "countTokens" } },
    } } })
    :reply(200, { json = { models = { { name = "models/embed-1", supportedGenerationMethods = { "embedContent" } } } } })

  local models = {}
  for _, model in ipairs(t:models("gemini")) do models[model.name] = model end

  t:equal(models["gemini-1"].display_name, "Gemini One")
  t:equal(models["gemini-1"].context_window, 1000)
  t:contains(models["embed-1"].endpoints, "embeddings")
  t:equal(models.other, nil)
  t:contains(t.http.calls[2].url, "pageToken=next")
end)

test.case("a service account signs in once for many requests", function(t)
  t:credentials { { id = "s", provider = "account", data = { service_account = { client_email = "robot@acme.example", private_key = PRIVATE_KEY } } } }
  t.http:on("POST", "https://oauth2.googleapis.com/token"):reply(200, { json = { access_token = "token-1" } }):reply(200, { json = { access_token = "token-2" } })
  t.http:on("POST", CHAT):reply(200, { json = answer({ { text = "one" } }) }):reply(200, { json = answer({ { text = "two" } }) }):reply(200, { json = answer({ { text = "three" } }) })

  t:chat("account", hello())
  t:chat("account", hello())
  t:equal(#t.http.calls, 3)
  t:contains(t.http.calls[1].body, "jwt-bearer")
  t:equal(t.http.calls[3].headers.authorization, "Bearer token-1")

  t:advance("51m")
  t:chat("account", hello())
  t:equal(t.http.calls[5].headers.authorization, "Bearer token-2")
  t.http:expect_done()
end)

test.case("an image part comes back as an image", function(t)
  key(t)
  t.http:on("POST", CHAT):reply(200, { json = answer({ { inlineData = { mimeType = "image/png", data = encoding.base64.encode("png") } } }) })

  local message = t:chat("gemini", hello()).choices[1].message

  t:contains(message.images[1].image_url.url, encoding.base64.encode("png"))
end)
