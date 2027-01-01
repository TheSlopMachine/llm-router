# OpenCode

OpenCode connects to `/v1/chat/completions` through `@ai-sdk/openai-compatible`.

Create or update `opencode.json` in your project or OpenCode config directory:

```json
{
  "$schema": "https://opencode.ai/config.json",
  "provider": {
    "llm-router": {
      "npm": "@ai-sdk/openai-compatible",
      "name": "llm-router",
      "options": {
        "baseURL": "http://localhost:8080/v1",
        "apiKey": "<your router token>"
      },
      "models": {
        "virtual/auto": {
          "name": "virtual/auto"
        }
      }
    }
  },
  "model": "llm-router/virtual/auto"
}
```

Replace `virtual/auto` with any `<provider>/<model>` or `virtual/<id>` allowed by your token.
