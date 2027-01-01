# Antigravity

Antigravity (`agy`) connects to the router's Gemini API endpoint.

Add a custom model entry to `~/.gemini/antigravity-cli/settings.json`:

```json
{
  "modelProvider": "gemini",
  "customModelsConfig": {
    "customModels": {
      "virtual/auto": {
        "modelName": "virtual/auto",
        "label": "virtual/auto"
      }
    }
  }
}
```

Set the environment variables before running `agy`:

```sh
export GOOGLE_GEMINI_BASE_URL="http://localhost:8080"
export GEMINI_API_KEY="<your router token>"
agy --model virtual/auto
```

Replace `virtual/auto` with any `<provider>/<model>` or `virtual/<id>` allowed by your token.
