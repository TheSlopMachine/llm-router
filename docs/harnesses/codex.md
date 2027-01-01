# Codex CLI

Codex CLI connects to the router's `/v1/responses` endpoint.

Add a provider entry to `~/.codex/config.toml`:

```toml
model = "virtual/auto"
model_provider = "llm-router"

[model_providers.llm-router]
name = "llm-router"
base_url = "http://localhost:8080/v1"
env_key = "LLM_ROUTER_API_KEY"
wire_api = "responses"
```

Export your router token and run `codex`:

```sh
export LLM_ROUTER_API_KEY="<your router token>"
codex
```

Replace `virtual/auto` with any `<provider>/<model>` or `virtual/<id>` allowed by your token.
