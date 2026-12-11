--- @plugin E2E Limited
--- @author llm-router
--- @version 2.0.0
--- @plugin_api 2.0.0
--- @allow_host example.com
--- @description Deterministic quota/unavailable mock plugin for E2E failover tests. No network use.

llm_router.register("e2e-limited", {
  validate_credentials = function(data)
    return true
  end,

  check_health = function(ctx, credential)
    return { status = "healthy" }
  end,

  check_model = function(ctx, model_ref)
    if model_ref.model_name == "limited-unavailable" then
      return { status = "unhealthy", code = "model_unavailable", error = "model unavailable" }
    end
    return { status = "quota_exceeded", code = "quota_exceeded", error = "quota exceeded" }
  end,

  complete = function(ctx, request)
    if request.model_name == "limited-unavailable" then
      return nil, { message = "model unavailable", code = "model_unavailable", status = 503 }
    end
    return nil, { message = "quota exceeded", code = "quota_exceeded", status = 429 }
  end,

  get_model_infos = function(ctx)
    return {
      { name = "limited-quota", display_name = "E2E Limited Quota", endpoints = { "chat/completions" } },
      { name = "limited-unavailable", display_name = "E2E Limited Unavailable", endpoints = { "chat/completions" } },
    }
  end,
})
