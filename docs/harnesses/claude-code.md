# Claude Code

Claude Code talks to the router through the Anthropic Messages endpoint at `/v1/messages`.

Set these environment variables before launching `claude`:

```sh
export ANTHROPIC_BASE_URL="http://localhost:8080"
export ANTHROPIC_API_KEY="<your router token>"
```

Run with any router model id (`<provider>/<model>` or `virtual/<id>`):

```sh
claude --model virtual/auto
```

On PowerShell:

```powershell
$env:ANTHROPIC_BASE_URL = "http://localhost:8080"
$env:ANTHROPIC_API_KEY = "<your router token>"
claude --model virtual/auto
```
