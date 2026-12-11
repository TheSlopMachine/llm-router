---
name: lua-plugins
description: Lua provider plugin contract, sandbox constraints, and sibling store reissue workflow. Use when editing luaplugin, docs/PLUGIN-API.md, or .lua store plugins.
---

# Lua Plugins

[docs/PLUGIN-API.md](../../../docs/PLUGIN-API.md) is the binding contract for all plugin handlers, sandbox APIs, and manifests.

## Contract and core rules

- Every handler or sandbox API change must update `docs/PLUGIN-API.md` and `luaplugin.PluginAPIVersion` together in the same change.
- `TestPluginContract*` in `luaplugin` fails if a sandbox function or handler slot is missing from `docs/PLUGIN-API.md` or if its quickstart plugin stops installing.
- Every new provider is one `.lua` file with a `--- @` manifest. Never add a new Go backend for a provider.
- Plugins never mark proxies dead and never return HTML. New config or UI widgets belong as first-class node kinds in `web/src/components/domain/DynamicForm.svelte`.
- Rate limits and quota windows park a credential; rejected keys disable it under `disable_failed_credentials`.

## Sibling store reissue loop

Store `.lua` plugins live in the sibling store repository (`UPLOAD_STORE_DIR`), not in `llm-router`. For every plugin content edit:

1. Preflight syntax and manifest headers in one pass: verify `luac -p <file.lua>` (when available), bump `@version` (major on contract breaks, because `make upload-plugins` skips unchanged versions), and verify `@plugin_api` major matches the served contract.
2. Upload and run scoped e2e together: `make upload-plugins && make e2e E2E_PLUGINS=<name>`. Confirm `make upload-plugins` prints `installed` (never `already current`).
3. Reproduce the fixed path with a direct `/v1` call.
4. A plugin that names a new bridge image or a newer `@plugin_api` ships after those releases (`release-workflow`, dependency release order).

Synthetic checks (install dry-run or `classify` on fake `{status, headers, body}`) never replace live `/v1` checks on streaming paths.
