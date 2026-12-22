local plugin = require("plugin")
local gemini = require("gemini")
local ui = require("ui")

plugin.manifest {
  id = "test/gemini-kit",
  name = "Gemini kit",
  version = "1.0.0",
  api = "3.0",
  hosts = { "generativelanguage.googleapis.com", "oauth2.googleapis.com" },
}

plugin.provider("gemini", gemini.provider { serves = { "chat", "embeddings" } })

plugin.provider("account", gemini.provider {
  authentication = "service_account",
  credentials = { ui.raw_json_form },
})
