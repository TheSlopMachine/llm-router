<p align="center">
  <img src="./assets/readme/hero.svg" width="100%" alt="llm-router: one endpoint for every AI model.">
</p>

<p align="center">
  <a href="https://github.com/TheSlopMachine/llm-router/releases/latest"><img src="https://img.shields.io/github/v/release/TheSlopMachine/llm-router?style=flat-square&color=2483e2&label=release" alt="Latest release"></a>
  <a href="./LICENSE.txt"><img src="https://img.shields.io/badge/license-MIT-30d158?style=flat-square" alt="MIT License"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/TheSlopMachine/llm-router?style=flat-square&color=40c8e0&logo=go&logoColor=white" alt="Go version">
  <a href="https://github.com/TheSlopMachine/llm-router/stargazers"><img src="https://img.shields.io/github/stars/TheSlopMachine/llm-router?style=flat-square&color=5ea8f5" alt="GitHub stars"></a>
</p>

<p align="center">
  <a href="#providers">Providers</a> &middot;
  <a href="#install">Install</a> &middot;
  <a href="#quick-start">Quick start</a> &middot;
  <a href="#supported-harnesses">Harnesses</a> &middot;
  <a href="#running">Running</a> &middot;
  <a href="#plugins">Plugins</a> &middot;
  <a href="#virtual-models">Virtual models</a>
</p>

<p align="center">
  <img src="./assets/readme/features.svg" width="100%" alt="Core features: virtual models, Lua plugins, quota tracking, cost analytics, proxy pool, and router networks.">
</p>

## Providers

<p align="center">
  <img src="./assets/readme/providers.svg" width="100%" alt="Official providers grouped into Free, Paid, and Local.">
</p>

Browse the full catalog at [TheSlopMachine/llm-router-store](https://github.com/TheSlopMachine/llm-router-store).

## Install

- Via [GitHub Releases](https://github.com/TheSlopMachine/llm-router/releases/latest)
- Via package manager:
  - [Windows](./docs/install/windows.md)
  - [macOS](./docs/install/macos.md)
  - [Linux](./docs/install/linux.md)
  - [FreeBSD](./docs/install/freebsd.md)

## Quick start

<p align="center">
  <img src="./assets/readme/how-it-works.svg" width="100%" alt="Four steps: install, add plugins, create token, and connect your app to localhost:8080/v1.">
</p>

```sh
llm-router passwd
llm-router daemon start
```

Open `http://localhost:8080`. The router uses defaults out of the box.

## Supported harnesses

- [Claude Code](./docs/harnesses/claude-code.md)
- [Codex CLI](./docs/harnesses/codex.md)
- [OpenCode](./docs/harnesses/opencode.md)
- [Antigravity](./docs/harnesses/antigravity.md)

Any OpenAI-compatible client also works with base URL `http://localhost:8080/v1` and a router token.

## Running

Run in the background:

```sh
llm-router daemon start
llm-router daemon status
llm-router daemon stop
```

Start at boot:

```sh
llm-router daemon enable
```

Run in the foreground:

```sh
llm-router serve
```

Settings can be changed with `llm-router config` or `LLM_ROUTER_*` environment variables.

No official prebuilt Docker image is published yet. To run in a container, download the Linux release binary into your image, mount a persistent data volume, and expose port `8080`.

## Updating

Update in one click from the dashboard, or run:

```sh
llm-router update
```

## Plugins

Install, update, enable, or roll back providers and proxy sources right from the catalog.

<p align="center">
  <img src="./assets/readme/screenshots/plugins.png" width="100%" alt="Plugins page showing the catalog, installed plugins, version numbers, and quick install controls.">
</p>

## Tokens

Create one access key per app. Limit each token to specific providers, models, credentials, or spend budgets.

<p align="center">
  <img src="./assets/readme/screenshots/tokens.png" width="100%" alt="Tokens page listing API access keys with usage counts and budget controls.">
</p>

## Virtual models

Group multiple models behind one `virtual/<id>` endpoint with ordered fallback and automatic sorting by model ranking.

<p align="center">
  <img src="./assets/readme/screenshots/models.png" width="100%" alt="Models page filtered to virtual models with context windows, modalities, and capability badges.">
</p>

## Network

Connect multiple `llm-router` instances into an encrypted mesh and share provider capacity without sharing raw keys.

<p align="center">
  <img src="./assets/readme/screenshots/network.png" width="100%" alt="Network page showing mesh nodes, invites, and shared providers.">
</p>

## Proxies

Pull free proxy lists automatically, test exit health in the background, and rotate away from blocked exits.

<p align="center">
  <img src="./assets/readme/screenshots/proxy.png" width="100%" alt="Proxies page showing live pool health, ban reasons, and proxy feed sources.">
</p>

## Metrics

Track requests, tokens, errors, paid spend vs API list value, logs, and host load across custom time ranges.

<p align="center">
  <img src="./assets/readme/screenshots/metrics.png" width="100%" alt="Metrics page showing request charts and per-model breakdown.">
</p>

<p align="center">
  <a href="https://github.com/TheSlopMachine/llm-router/releases/latest">Releases</a> &middot;
  <a href="https://github.com/TheSlopMachine/llm-packages">Packages</a> &middot;
  <a href="https://github.com/TheSlopMachine/llm-router-store">Plugin Store</a> &middot;
  <a href="./docs/PLUGIN-API.md">Plugin API</a> &middot;
  <a href="./docs/CHANGELOG.md">Changelog</a> &middot;
  <a href="./LICENSE.txt">MIT License</a>
</p>
