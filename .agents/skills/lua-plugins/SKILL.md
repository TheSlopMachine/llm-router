---
name: lua-plugins
description: Lua provider plugin contract, sandbox constraints, and sibling store reissue workflow. Use when editing luaplugin, docs/PLUGIN-API.md, or .lua store plugins.
---

# Lua Plugins

[docs/PLUGIN-API.md](../../../docs/PLUGIN-API.md) is the binding contract for all plugin handlers, sandbox APIs, and manifests.

## Contract and core rules

- `luaplugin.PluginAPIVersion` and the manifest `api` follow SemVer (`MAJOR.MINOR.PATCH`):
  - **Patch** (`X.Y.Z+1`): backward and forward compatible. Non-breaking contract clarifications or internal sandbox fixes. Any patch under a matching `MAJOR.MINOR` passes.
  - **Minor** (`X.Y+1.0`): backward compatible. Additive sandbox functions, optional handler slots, or optional manifest fields. Plugins targeting an equal or lower minor under the same major pass; a higher minor fails with `too_new`.
  - **Major** (`X+1.0.0`): cuts off backward compatibility. Breaking changes to handlers, sandbox APIs, or manifest rules. Plugins with a different major fail (`too_old` or `too_new`), and all `../llm-router-store` plugins must be reissued with a major `version` bump and the new `api`.
- Every handler or sandbox API change must update `docs/PLUGIN-API.md` and `luaplugin.PluginAPIVersion` together in the same change.
- `TestPluginContract*` in `luaplugin` fails if a sandbox function or handler slot is missing from `docs/PLUGIN-API.md` or if its quickstart plugin stops installing.
- Every new provider is one `.lua` file that calls `plugin.manifest` and `plugin.provider`. Never add a new Go backend for a provider.
- Plugins never mark proxies dead and never return HTML. A new view widget is a node kind in `internal/services/luaplugin/spec` and in `web/src/components/domain/pluginview/`.
- A spent limit is a meter reading (`try:observe`, then `try:next_credential`). `try:cool` is for what no meter describes, such as a short rate limit. Rejected keys disable under `disable_failed_credentials`.

## Sibling store reissue loop

Store `.lua` plugins live in the sibling store repository (`UPLOAD_STORE_DIR`), not in `llm-router`. For every plugin content edit:

1. Preflight the manifest in one pass: keep `version` unchanged during debugging and unreleased edits (`make upload-plugins`, `llm-router plugin dev`, and `make e2e` skip only when the source digest and locked library SHA-256s match). Bump `version` only when shipping a release (major on contract breaks) or adding a new `plugin.migrations` step, which must sit above the last migrated version and at or below `plugin.manifest { version }`. Keep `id` unchanged so the upload replaces the plugin in place, and keep `api` compatible (major matches `luaplugin.PluginAPIVersion.Major`, minor does not exceed `luaplugin.PluginAPIVersion.Minor`).
2. Upload and run scoped e2e together: `make upload-plugins` (it runs `llm-router plugin install` from the dev binary and stops at the first file the router refuses), then `make e2e E2E_MODE=live E2E_PLUGINS=<name>`. After a source or library change, confirm the plugin printed as installed, not as already current. For tight single-plugin edit-reload loops, `llm-router plugin dev <file>` reinstalls on save without version bumps and streams logs.
3. Reproduce the fixed path with a direct `/v1` call.
4. A plugin that names a new bridge image ships after that image is published so it can pin the digest (`release-workflow`). A plugin declaring a newer `api` may be bumped and pushed ahead of the `llm-router` release because older routers safely skip `too_new` versions.

Offline checks (`llm-router plugin check` and `plugin test`) never replace live `/v1` checks on streaming paths.
