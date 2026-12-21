-- Deterministic quota and unavailable mock plugin for E2E failover tests.
-- No network use.
local plugin = require("plugin")
local ui = require("ui")
local errors = require("errors")

plugin.manifest {
  id = "llm-router/e2e-limited",
  name = "E2E Limited",
  version = "3.0.0",
  api = "3.0",
  description = "Deterministic quota and unavailable mock plugin for E2E failover tests. No network use.",
  hosts = { "example.com" },
}

plugin.provider("e2e-limited", {
  credentials = { ui.raw_json_form },

  models = {
    { name = "limited-quota", display_name = "E2E Limited Quota" },
    { name = "limited-unavailable", display_name = "E2E Limited Unavailable" },
  },

  chat = function(ctx, request, reply)
    if request.model == "limited-unavailable" then
      error(errors.unavailable("model unavailable"))
    end
    error(errors.quota("quota exceeded"))
  end,

  test_credential = function(ctx, credential)
    return "healthy"
  end,

  test_model = function(ctx, model)
    if model.name == "limited-unavailable" then
      return "unhealthy", "model unavailable"
    end
    return "limited", "quota exceeded"
  end,
})
