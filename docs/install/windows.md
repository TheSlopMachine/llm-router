# Install on Windows

## Scoop

```powershell
scoop bucket add theslopmachine https://github.com/TheSlopMachine/llm-packages
scoop install theslopmachine/llm-router
```

Then set a password and start the router:

```powershell
llm-router passwd
llm-router daemon start
```

Update later with `llm-router update` or from the dashboard.
