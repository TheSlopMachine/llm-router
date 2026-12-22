local plugin = require("plugin")
local anthropic = require("anthropic")

plugin.manifest {
  id = "test/anthropic-kit",
  name = "Anthropic kit",
  version = "1.0.0",
  api = "3.0",
  hosts = { "api.anthropic.com" },
}

plugin.provider("messages", anthropic.provider { beta = { "one", "two" } })
