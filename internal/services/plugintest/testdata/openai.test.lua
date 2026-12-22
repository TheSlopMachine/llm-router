local test = require("test")
local encoding = require("encoding")
local json = require("json")

local BASE = "https://api.acme.example/v1"
local CUSTOM = "https://api.custom.example"

local function key(t, provider)
  t:credentials { { id = "a", provider = provider or "acme", data = { api_key = "key-a" } } }
end

local function hello(model)
  return { model = model or "acme-1", messages = { { role = "user", content = "hi" } } }
end

local function answer(text, usage)
  return { json = {
    id = "chatcmpl-1", object = "chat.completion", created = 1, model = "acme-1",
    choices = { { index = 0, finish_reason = "stop", message = { role = "assistant", content = text } } },
    usage = usage or { prompt_tokens = 3, completion_tokens = 1, total_tokens = 4 },
  } }
end

local function streamed(chunks)
  local text, finish, usage = "", nil, nil
  for _, chunk in ipairs(chunks) do
    local choice = chunk.choices and chunk.choices[1]
    if choice then
      text = text .. ((choice.delta or {}).content or "")
      finish = choice.finish_reason or finish
    end
    usage = chunk.usage or usage
  end
  return text, finish, usage
end

test.case("chat maps the token limit, passes extra fields and hides the reported cost", function(t)
  key(t)
  t.http:on("POST", BASE .. "/chat/completions")
    :reply(200, answer("hello", { prompt_tokens = 3, completion_tokens = 1, total_tokens = 4, cost = 0.5 }))
  local request = hello()
  request.max_completion_tokens = 7
  request.reasoning = { max_tokens = 5 }

  local result = t:chat("acme", request)

  t:equal(result.choices[1].message.content, "hello")
  local call = t.http.calls[1]
  t:equal(call.headers.authorization, "Bearer key-a")
  t:equal(call.json.model, "acme-1")
  t:equal(call.json.max_tokens, 7)
  t:equal(call.json.max_completion_tokens, nil)
  t:equal(call.json.reasoning, { max_tokens = 5 })
  t:equal(call.json.stream, nil)
  t:equal(t:request_record().usage.prompt_tokens, 3)
  t:equal(t:request_record().cost, nil)
end)

test.case("a stream asks for usage and ends with it", function(t)
  key(t)
  t.http:on("POST", BASE .. "/chat/completions"):reply(200, { events = {
    { data = { choices = { { index = 0, delta = { role = "assistant", content = "he" } } } } },
    { data = { choices = { { index = 0, delta = { content = "llo" }, finish_reason = "stop" } } } },
    { data = { choices = json.array {}, usage = { prompt_tokens = 5, completion_tokens = 2, total_tokens = 7 } } },
    { data = "[DONE]" },
  } })

  local text, finish = streamed(t:chat("acme", hello(), { stream = true }))

  t:equal(text, "hello")
  t:equal(finish, "stop")
  t:equal(t.http.calls[1].json.stream_options.include_usage, true)
  t:equal(t:request_record().usage.completion_tokens, 2)
end)

test.case("an error frame fails the request with its message", function(t)
  key(t)
  t.http:on("POST", BASE .. "/chat/completions")
    :reply(200, { events = { { data = { error = { message = "engine crashed" } } } } })

  local failure = t:raises("upstream_error", function() t:chat("acme", hello(), { stream = true }) end)

  t:contains(failure.message, "engine crashed")
end)

test.case("rate limit headers fill the meters", function(t)
  key(t)
  local reply = answer("ok")
  reply.headers = {
    ["x-ratelimit-limit-requests"] = "100", ["x-ratelimit-remaining-requests"] = "40", ["x-ratelimit-reset-requests"] = "1h",
    ["x-ratelimit-limit-tokens"] = "6000", ["x-ratelimit-remaining-tokens"] = "0", ["x-ratelimit-reset-tokens"] = "20s",
  }
  t.http:on("POST", BASE .. "/chat/completions"):reply(200, reply)

  t:chat("acme", hello())

  local requests = t:meter("requests", { provider = "acme", credential = "a", model = "acme-1" })
  t:equal(requests.limit, 100)
  t:truthy(requests.remaining <= 40)
  t:equal(t:meter("tokens", { provider = "acme", credential = "a", model = "acme-1" }).exhausted, true)
end)

test.case("a 429 closes the key for the time the upstream names", function(t)
  key(t)
  t.http:on("POST", BASE .. "/chat/completions"):reply(429, { json = { error = { message = "Please try again in 7.5s." } } })

  t:raises("rate_limit", function() t:chat("acme", hello()) end)

  t:equal(t:credential("a"):blocked().reason, "rate limited")
end)

test.case("embeddings come back in input order", function(t)
  key(t)
  t.http:on("POST", BASE .. "/embeddings"):reply(200, { json = {
    data = { { index = 1, embedding = { 0.5 } }, { index = 0, embedding = { 0.25 } } }, usage = { prompt_tokens = 2 },
  } })

  local result = t:embeddings("acme", { model = "embed-1", input = { "x", "y" } })

  t:equal(result.data[1].embedding[1], 0.25)
  t:equal(result.data[2].embedding[1], 0.5)
  t:equal(t.http.calls[1].json.encoding_format, "float")
end)

test.case("audio goes both ways", function(t)
  key(t)
  t.http:on("POST", BASE .. "/audio/transcriptions"):reply(200, { json = { text = "spoken", language = "en" } })
  t.http:on("POST", BASE .. "/audio/speech"):reply(200, { body = "mp3-bytes", headers = { ["content-type"] = "audio/mpeg" } })

  local transcript = t:transcriptions("acme", { model = "whisper-1", file = "RIFFdata", language = "en" })
  local speech = t:speech("acme", { model = "tts-1", input = "read me", voice = "alloy" })

  t:equal(transcript.text, "spoken")
  t:contains(t.http.calls[1].body, "RIFFdata")
  t:contains(t.http.calls[1].headers["content-type"], "multipart/form-data")
  t:equal(speech.audio, "mp3-bytes")
  t:equal(speech.format, "mp3")
  t:equal(t.http.calls[2].json.response_format, "mp3")
end)

test.case("images decode and an empty answer fails", function(t)
  key(t)
  t.http:on("POST", BASE .. "/images/generations")
    :reply(200, { json = { data = { { b64_json = encoding.base64.encode("png"), revised_prompt = "a cat" } } } })
    :reply(200, { json = { data = {} } })

  local result = t:images("acme", { model = "gpt-image-1", prompt = "cat" })
  t:equal(result.data[1].b64_json, encoding.base64.encode("png"))
  t:equal(result.data[1].revised_prompt, "a cat")

  local failure = t:raises("upstream_error", function() t:images("acme", { model = "gpt-image-1", prompt = "cat" }) end)
  t:contains(failure.message, "no image")
end)

test.case("moderations keep their categories", function(t)
  key(t)
  t.http:on("POST", BASE .. "/moderations"):reply(200, { json = {
    results = { { flagged = true, categories = { hate = true }, category_scores = { hate = 0.9 } } },
  } })

  local result = t:moderations("acme", { model = "moderation-1", input = { "x" } })

  t:equal(result.results[1].flagged, true)
  t:equal(result.results[1].category_scores.hate, 0.9)
end)

test.case("the catalog reads capabilities and prices", function(t)
  key(t)
  t.http:on("GET", BASE .. "/models"):reply(200, { json = { data = {
    { id = "acme-1", name = "Acme One", context_length = 8192, top_provider = { max_completion_tokens = 1024 },
      supported_parameters = { "tools", "reasoning" }, architecture = { input_modalities = { "text", "image", "smell" } },
      pricing = { prompt = "0.000001", completion = "0.000002" } },
    { id = "text-embedding-3" },
  } } })

  local models = {}
  for _, model in ipairs(t:models("acme")) do models[model.name] = model end

  t:equal(models["acme-1"].display_name, "Acme One")
  t:equal(models["acme-1"].context_window, 8192)
  t:equal(models["acme-1"].max_tokens, 1024)
  t:equal(models["acme-1"].input_modalities, { "text", "image" })
  t:equal(models["acme-1"].reasoning.supported_efforts, { "high", "medium", "low" })
  t:contains(models["text-embedding-3"].endpoints, "embeddings")
end)

test.case("credential tests name the state of the key", function(t)
  key(t)
  t.http:on("GET", BASE .. "/models")
    :reply(200, { json = { data = {} } })
    :reply(401, { json = { error = { message = "bad key" } } })
    :reply(429, { headers = { ["retry-after"] = "30" }, json = { error = { message = "slow" } } })
    :reply(500, { json = {} })

  t:equal(t:test_credential("a").status, "healthy")
  local rejected = t:test_credential("a")
  t:equal(rejected.status, "unhealthy")
  t:contains(rejected.message, "bad key")
  local limited = t:test_credential("a")
  t:equal(limited.status, "limited")
  t:equal(limited.retry_after, 30)
  t:equal(t:test_credential("a").status, "unknown")
end)

test.case("model probes cover chat and embeddings", function(t)
  key(t)
  t.http:on("POST", BASE .. "/chat/completions"):reply(200, answer("OK"))
  t.http:on("POST", BASE .. "/embeddings"):reply(200, { json = { data = { { index = 0, embedding = { 1 } } } } })

  local chat = t:test_model("acme", "acme-1")
  t:equal(chat.status, "healthy")
  t:equal(chat.sample, "OK")
  t:equal(t.http.calls[1].json.max_tokens, 16)
  t:equal(t:test_model("acme", "embed-1", "embeddings").status, "healthy")
end)

test.case("the options of a provider change the call", function(t)
  key(t, "vendor")
  t.http:on("POST", CUSTOM .. "/chat/completions")
    :reply(200, answer("loud", { prompt_tokens = 1, completion_tokens = 1, total_tokens = 2, cost = 0.25 }))
    :reply(200, { events = {
      { data = { noise = true } },
      { data = { choices = { { index = 0, delta = { content = "quiet" }, finish_reason = "stop" } } } },
      { data = "[DONE]" },
    } })
    :reply(418, { json = { error = { message = "teapot" } } })

  t:equal(t:chat("vendor", hello()).choices[1].message.content, "LOUD")
  t:equal(t.http.calls[1].headers["x-key"], "key-a")
  t:equal(t.http.calls[1].headers.authorization, nil)
  t:equal(t.http.calls[1].json.vendor, "yes")
  t:truthy(t:request_record().cost)

  t:equal((streamed(t:chat("vendor", hello(), { stream = true }))), "quiet")

  t:raises("model_not_found", function() t:chat("vendor", hello()) end)
end)

test.case("a catalog function gets the listed cards", function(t)
  key(t, "vendor")
  t.http:on("GET", CUSTOM .. "/models"):reply(200, { json = { data = { { id = "listed" } } } })

  local names = {}
  for _, model in ipairs(t:models("vendor")) do names[#names + 1] = model.name end

  t:contains(names, "listed")
  t:contains(names, "extra")
end)

test.case("native responses pass through, unary and streamed", function(t)
  key(t, "vendor")
  local response = {
    id = "resp_1", object = "response", status = "completed", model = "acme-1",
    output = { { type = "message", id = "msg_1", role = "assistant", status = "completed", content = { { type = "output_text", text = "native" } } } },
    usage = { input_tokens = 2, output_tokens = 1, total_tokens = 3 },
  }
  t.http:on("POST", CUSTOM .. "/responses")
    :reply(200, { json = response })
    :reply(200, { events = {
      { event = "response.created", data = { type = "response.created", response = { id = "resp_1" } } },
      { event = "response.output_text.delta", data = { type = "response.output_text.delta", item_id = "msg_1", output_index = 0, content_index = 0, delta = "native" } },
      { event = "response.completed", data = { type = "response.completed", response = response } },
    } })

  local unary = t:responses("vendor", { model = "acme-1", input = "hi" })
  t:equal(unary.output[1].content[1].text, "native")

  local text, last = "", nil
  for _, item in ipairs(t:responses("vendor", { model = "acme-1", input = "hi" }, { stream = true })) do
    if item.event == "response.output_text.delta" then text = text .. item.data.delta end
    last = item.event
  end
  t:equal(text, "native")
  t:equal(last, "response.completed")
end)

test.case("a chat provider answers responses through the conversion", function(t)
  key(t)
  t.http:on("POST", BASE .. "/chat/completions"):reply(200, answer("converted")):reply(200, answer("again"))

  local unary = t:responses("acme", { model = "acme-1", input = "hi" })
  t:equal(unary.output[1].content[1].text, "converted")
  t:equal(t.http.calls[1].json.messages[1].role, "user")

  local names = {}
  for _, item in ipairs(t:responses("acme", { model = "acme-1", input = "hi" }, { stream = true })) do names[#names + 1] = item.event end
  t:contains(names, "response.output_text.delta")
  t:equal(names[#names], "response.completed")
end)

test.case("two kit providers of one plugin each save their key", function(t)
  local first = t:open_view("acme", "credential.api_key")
  first:set("api_key", "one")
  first:click("save")
  t:equal(first.saved_credential.api_key, "one")

  local second = t:open_view("vendor", "credential.api_key.2")
  second:set("api_key", "two")
  second:click("save")
  t:equal(second.saved_credential.api_key, "two")
end)
