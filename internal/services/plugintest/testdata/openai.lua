local plugin = require("plugin")
local openai = require("openai")
local errors = require("errors")

plugin.manifest {
  id = "test/openai-kit",
  name = "OpenAI kit",
  version = "1.0.0",
  api = "3.0",
  hosts = { "api.acme.example", "api.custom.example" },
}

plugin.provider("acme", openai.provider {
  base_url = "https://api.acme.example/v1/",
  serves = { "chat", "embeddings", "transcriptions", "speech", "images", "moderations" },
  max_tokens_field = "max_tokens",
  rate_limit_meters = true,
})

plugin.provider("vendor", openai.provider {
  base_url = "https://api.custom.example",
  serves = { "chat", "responses" },
  authentication = { header = "x-key" },
  cooldown = "model",
  reported_cost = true,
  policy = { [418] = function(response, try) return try:fail(errors.model_not_found("no such model")) end },
  request = function(body)
    body.vendor = "yes"
    return body
  end,
  chunk = function(chunk)
    if chunk.noise then return nil end
    return chunk
  end,
  response = function(body)
    body.choices[1].message.content = string.upper(body.choices[1].message.content)
    return body
  end,
  models = function(ctx, cards)
    cards[#cards + 1] = { name = "extra" }
    return cards
  end,
})
