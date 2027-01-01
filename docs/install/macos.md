# Install on macOS

## Homebrew

```sh
brew tap theslopmachine/packages https://github.com/TheSlopMachine/llm-packages
brew install theslopmachine/packages/llm-router
```

Set a password and start the service:

```sh
llm-router passwd
brew services start llm-router
```

## Nix

```sh
nix profile install github:TheSlopMachine/llm-packages#llm-router
```

Update later with `llm-router update` or from the dashboard.
