# Changelog

## Unreleased (v4.3.0)

- **Period picker icon and preset labels.** Dropped the leading `calendar_today` icon from the `PeriodPicker` trigger button used in Metrics filters and the Logs toolbar, and updated period preset labels (`Last hour`, `Last 3 hours`, `Last 12 hours`, `Today`, `This week`, `This month`, `This year` and their Russian equivalents).

- **Hide models from API listings.** Added a `hidden` flag (migration 37) and an eye icon button for real, custom, manual virtual, and managed virtual models across the Models page and provider Models and Virtual models tabs. Hidden models stay dimmed in the dashboard UI and remain selectable and fully routable for direct requests and virtual models, while being omitted from OpenAI/Anthropic `/v1/models`, Gemini `/v1beta/models`, Google internal `fetchAvailableModels`, `/v1/videos/models`, and model retrieve endpoints (`404`). Visible virtual models keep folded metadata from hidden enabled members. Backups export and restore `hidden` for model overrides and manual virtual models.

- **Detach providers when deleting a custom proxy pool.** `DeleteCustomPool` now clears `proxy_pool_id`, `proxy_countries`, `proxy_fallback`, and `proxy_sticky_ttl_seconds` on providers using the pool inside the same transaction instead of failing with `invalid input` from the `ON DELETE RESTRICT` foreign key, invalidates cached provider proxy policies, and notifies Docker uplinks to refresh routing. `ClearPools` reuses the same path.

- **Auto proxy pool as a recommendation.** Changed `proxy.auto_pool = false` from a hard block to a recommendation. Providers can now select and save the auto pool, and the router and Lua runtime no longer reject it. Removed `ErrAutoProxyPoolRejected`, `auto_proxy_pool_rejected`, and `auto_pool_rejected`. The Proxy tab always lists `Auto pool`, keeps the toggle enabled without custom pools, defaults to the first custom pool when one exists, and shows a quiet hint under `Proxy pool` only when the auto pool is selected.

- **Remove Share column from Metrics models table.** Removed the `Share` column (table, sorting, mobile cards, and `metrics.usage.share.label` i18n key) from `ModelUsageTable` and widened the `Model` column from `2fr` to `3fr` to take the freed space.

- **Plugin auto-update and toolbar settings.** Added `plugins_auto_update` (default `false`, database migration 36) to router settings and a periodic maintenance pass (`6h` interval) that refreshes repositories and installs compatible updates without widening permissions or downgrading. Replaced the Plugins toolbar `Manage` and `Refresh` text buttons with an icon-only `text` refresh button on the left and a filled `settings` gear `prominent` button on the right opening Plugin settings (auto-update toggle and repositories). Balanced the Plugins toolbar spacing (`Section` `spacing="group"`).

- **Tighter table rows, headers, provider spacing, wrapped code snippets, and unclipped token actions.** With FUI `v6.6`, tightened `Table` header and row padding (`8px` header, `9px` body), centered plain table headers on their cap height, raised `--fui-spacing-tight` to `5px`, trimmed icon sidebearings in icon+text and `bleed` buttons, added `bleed` and `iconSize` props to `CopyButton` (matched to adjacent text sizes in `ModelsTable` and `ProviderVirtualModelsTab`), moved `ModelsTable` and `ProviderVirtualModelsTab` cells to `RowText`, balanced `CodeBlock` snippet padding and wrapping, sized `Banner` status icons to match text lines, removed double category spacing on provider scroll pages, dropped the redundant `Automation` headings from provider Credentials and Models tabs, and sized the `Tokens` actions column to its five buttons so `Regenerate` is no longer clipped.

- **Always show per-endpoint virtual models.** Removed the provider-wide `Enable virtual models` toggle from the Virtual models tab so individual per-endpoint toggles are always shown. `SyncProviderModels` now ensures managed virtual model rows exist for enabled providers (new rows start disabled unless the provider's legacy setting is on), and `ProviderVirtualBackup` exports enabled state from managed rows.

- **Always open visibility filters on `All`.** Changed `All / Enabled / Disabled` filters on the Models page, provider Models tab, and provider Credentials tab to ephemeral component state defaulting to `All` instead of persisting the last choice in `localStorage` or `models_filter`.

- **Models table responsive collapse order.** Reordered `ModelsTable` column folding and tightened column minimums (including `modalities` from `160px` to `120px`, `context` to `100px`, and `status` to `130px`) with a single width calculation per layout mode so narrow desktop tables fold in order: hide `Price`, hide `Status`, merge `Modalities` and `Capabilities`, merge those with `Context`, and switch to mobile cards below `640px`.

- **Skipped model probe status (Plugin API 3.2.0).** Added a `"skipped"` verdict for `test_model` (plus `"unsupported"` providers) that records probes without errors, skips `502` metrics and failure warnings, renders a gray skipped status and info toast in the dashboard, and keeps skipped models out of `Test unchecked` batches.

- **Video model probe routing.** Mapped the `video` and `moderation` probe endpoints to their `videos` and `moderations` test families so probing a video model no longer sends a chat request or auto-disables the model.

- **Per-account Models filter, persisted checks, and terminal-only credential blocks.** Added an account dropdown (`All accounts` or one credential) to the provider Models tab backed by `GET /api/llm-router/dashboard/providers/{id}/models?credential_id=...&peek=...` and optional `credential_id` on `POST /api/llm-router/dashboard/models/test`. Persisted model probe outcomes per `(provider, model, credential)` in `cache.db` (`model_check_states`), retiring browser `localStorage` model checks and unifying statuses on both Models pages with aggregated owner counts and live block/meter states. Added `code` to `credential_blocks` (cache migration 23) so `exhaustionError` returns the real error code when every owning credential fails with a non-retryable reason instead of `429 every credential is cooling down`, `reject()` records `authentication_error`, `TestCredential("limited")` records `rate_limit`, and single-account probes only auto-disable a model when every enabled owner is `unavailable`. Filtered `GET /api/llm-router/dashboard/credentials` blocks and the Credentials tab to terminal whole-account errors only, while keeping `MeterBars` and account-level status labels. Added `ModelCredentials` and `ForgetCredentials` cleanup on credential deletion and reset.

## Done (2027-01-01, v4.2.0)

- **Transient blob handles (Plugin API 3.1.0).** Added hybrid memory and temp-file blob storage with SHA-256 hashing, reference-counted multi-reader access, request-scope cleanup, TTL reaping, and startup/shutdown cleanup. Added opt-in `media = "handles"`, `ctx.blobs` (`from_data_url`, `fetch`), `blob` handles, streaming `body = blob` and `multipart` requests, and `container:put_blob`.

- **Configurable upload limits and remote URL downloads.** Added `max_upload_bytes` (default 32 MiB, range 1 to 512 MiB) and `fetch_remote_urls` (default false) to router settings, backup compatibility, `/v1` request size guards, `ctx.blobs:fetch` (guarded by `netguard`), and Settings -> Uploads.

- **Multimodal edge APIs and usage breakdowns.** Added `video_url`, MIME-based `file` classification for model input modalities, `input_audio` and `input_video` in `/v1/responses`, extended Gemini audio formats, video `inlineData`/`fileData`, attachment token estimates in `countTokens`, Anthropic `document.source.type = "content"`, and modality token breakdowns across OpenAI, OpenRouter, Responses, Anthropic, Gemini, and `reply:usage`.

- **Cleaner proxy sources table.** Removed secondary error and unsupported-count lines from the proxy sources table rows.

## Done (2026-12-31, v4.1.0)

- **Provider navigation preference.** Added a `Navigation preference` switcher (`Tabs | Scroll`, defaulting to `Scroll`) in Settings -> Appearance after `Background brightness` that switches the provider detail page between the tabbed layout and a single scrolling page with section headers and extra spacing between categories. Moved provider `Settings` after any plugin pages in both modes, hid the category picker in `Scroll` mode, and capped stacked Credentials and Models tables at `60vh` while disabling `grow` in stacked plugin views.

- **Simplified model batch test button and removed retest cooldown.** Removed the 15-minute cooldown check that blocked `ModelRetestButton` and skipped recently passing models during batch checks, along with `models.test.recently_checked_hint`. Shortened the button labels to `Test all` and `Test unchecked`, updated the Russian `credentials.testing` label, and dropped "custom" from `models.actions.add_custom`.

- **Selective data clearing.** Restored selective category clearing in Settings -> Data between `Backup` and `Cache` for `tokens`, `credentials` (including orphans), manual `virtual_models`, `providers`, `plugins` (keeping provider credentials as orphans), `proxy` pools, `budgets`, `metrics`, and `events` via `GET /api/llm-router/dashboard/data/clear` and `POST /api/llm-router/dashboard/data/{category}/clear`. Fixed clipped left edge of `DeleteButton` in the `Orphans` table by sizing its column to `var(--fui-ctl-md)`.

- **Test imported models off by default.** New providers and providers without a stored `test_imported_models` value now default it to `false` instead of `true`.

- **Provider Virtual models tab.** Moved the provider virtual models switch out of the Models tab's Automation section into a dedicated `Virtual models` tab right after `Models` (`#/providers/{id}/virtual`), restoring the per-endpoint virtual models table (including `/v1/videos`) shown below the switch when enabled.

- **Removed `Needs Docker` chip in Plugins list.** Removed the `Needs Docker` warning chip from the Plugins table and its `dockerConfigured` page state, keeping the Docker setup prompt when installing or enabling a Docker plugin without a configured host.

- **Plugin version rollback and floating menu actions.** Snapshotted popover menu state before closing in `PluginsTable` (version selection and plugin page links) and `ProviderCredentialsTab` (credential card menu) so Svelte 5 `{@const}` getters are not read after clearing state to `null`, and (with FUI `v6.5.4`) gated `bindDismiss` on open state in `FloatingView` and `MenuPicker` so opening a second popover inside a click handler no longer self-dismisses on the same click.

- **Responsive table sizing and overflow.** Added `minWidth` bounds and dynamic `full` -> `merged` column folding in `ModelsTable` so headers and `ModalitiesFlow` chips never wrap mid-word or overlap neighboring columns, added `lineLimit={1}` to context values, added `minWidth` floors across the remaining dashboard tables, and (with FUI `v6.5.3` `Table` updates) kept headers single-line, clipped cell overflow, and enabled synchronized horizontal scrolling outside card mode.

- **Credentials visibility filter and search.** Added the `All` / `Enabled` / `Disabled` segmented filter with counts (defaulting to `Enabled`) and search field to the provider Credentials tab inside a `Toolbar`, matching the Models tab layout.

- **Aligned plugin list default icons.** Passed empty `iconUrl` strings directly to `ListRow`'s `image` slot in the Plugins table so fallback subsystem icons use the same 32px box as custom plugin icons and align row text in one column.

- **Plugins and credentials toolbar polish.** Removed the spacer after the Plugins search field (with FUI `v6.5.2` stretching `Toolbar` rows that contain a filling `ToolbarItem`), restored contextual tab selection on `#/plugins` (`Updates` when compatible updates exist, else `Catalog`) resolved before mounting the picker so no slide animation plays, shortened the Catalog `Manage` and `Refresh` button labels, and right-aligned `Test all` and `Add credential` on the provider Credentials tab.

- **Resilient legacy backup import.** Importing backups now normalizes Gen 1 and Gen 2 plugin IDs, matches official store repositories across trailing slashes, `.git` suffixes, host casing, and raw index URLs, resolves missing or pre-4.0 store plugins to their latest compatible API 3.0 version, skips missing, replaced, or unreachable store plugins with a `store_plugin_unavailable` warning while preserving orphan credentials (no dangling provider rows), and surfaces import warnings on the completion step.

- **Informational plugin permissions.** Removed permission digest enforcement (`ApprovedDigest`, `permissions_digest`, `409 permissions_changed`) from plugin installs, updates, and backups. Removed the install and permission review modals so installing, updating, `Update all`, and file uploads run directly (keeping the Docker setup prompt when needed), and replaced the plugin info modal with a flat icon-heading-text floating view.

## Done (2026-12-31, v4.0.5)

- **Busy state for plugin view buttons.** Clicking a plugin view button right after editing a field now disables the button and shows its spinner immediately, and unchanged actions keep stable handles across re-renders so the busy state stays active until the action finishes.

- **Drain active container requests before replacing outdated images.** Updating a plugin image now waits for active HTTP requests (including open streams) to finish before removing the old container, preventing mid-request EOF errors.

## Done (2026-12-31, v4.0.4)

- **Per-action timeouts on `ui.view` actions.** View `actions` entries now accept `{ timeout = "3m", run = function(view, ctx, args, event) ... end }` (bounds `"1s"` to `"15m"`, default `"30s"`) alongside plain functions, so slow browser or Docker sign-in actions no longer hit the hardcoded 30s limit.

## Done (2026-12-30, v4.0.3)

- **Plugins page load with migrated legacy proxy plugins.** `GET /api/llm-router/dashboard/plugins` now returns `"subsystems": []` instead of `null` for incompatible pre-4.0 proxy plugins, preventing an uncaught render error that left the Plugins page stuck on the spinner.

## Done (2026-12-30, v4.0.2)

- **Keep the update agent alive during self-updates (`lifecycle` `v1.2.0`).** Package updates now mark an active update with a live PID while stopping the main service, so stopping the service for an update no longer kills the update agent mid-upgrade while manual stops still stop both services.

- **Stop spinning on `/update` after a missing result.** When the router is back online and reports no pending update and no new result for 10 seconds, the `/update` page now shows the missing-result error and dashboard button instead of waiting 30 minutes.

## Done (2026-12-30, v4.0.1)

- **No GitHub REST API calls for self-update (`lifecycle` `v1.1.0`).** Update checks now resolve the latest version from GitHub's `/releases/latest` redirect instead of calling `api.github.com`, avoiding unauthenticated hourly API rate limits.

- **Faster, resilient plugin store sync.** Concurrent store reads now share one in-flight sync per repository instead of queuing duplicate clones and fetches, Git repository fetches obey `netguard`, `Use IPv6`, and bounded timeouts, and Git cache updates flush atomically in one SQLite transaction.

- **Non-blocking Plugins page.** Installed plugins and page controls now render immediately while store catalogs and updates load in the background, and store fetch failures surface in a banner instead of leaving an endless spinner.

- **Pre-4.0 backup import with store plugins.** Importing backups from router versions before 4.0 now remaps legacy store repository ids, matches already-installed lowercase API 3.0 plugins, and skips uninstalled pre-4.0 store plugins with a warning while preserving their credentials as orphans.

## Done (2026-12-30, v4.0.0)

- **Model output token limit clamping.** Clamped `max_tokens` and `max_completion_tokens` to the resolved model card's `max_output_tokens` before routing (and before mapping reasoning effort to a thinking budget), without mutating the caller's request for virtual-model fallback.

- **Responses SSE message framing.** Always serialized `"content": []` on `response.output_item.added` for `message` items so Responses clients such as Codex CLI initialize the active message item before `response.output_text.delta` arrives.

- **Plugin view event delivery.** Released the view action lock before broadcasting renders, prevented older renders from overwriting newer ones, and kept one event subscription across re-renders so topic events are not dropped.

- **Embedding modality and one-sided card warning.** Added `embedding` to the model card `input_modalities`/`output_modalities` contract and the `openai` kit, updated the `gemini` kit to emit `output_modalities` for chat and embedding cards, and logged a warning when a plugin card declares only one modality side.

- **Removed provider status from plugin API.** Removed `ctx:status`, provider status chips in the providers list, provider status banners on provider detail pages, and the `provider_instances.status_json` column (migration 34). Per-credential `credential:status` stays unchanged.

- **Docker container logs page.** Replaced the container logs modal with a full page (`#/providers/<provider>/docker/logs/<target>`) backed by structured timestamped lines in chronological order, a 4 MiB tail cap, best-effort level detection and filtering (`All levels`, `Warn+`, `Error`), since window presets (`15m`, `1h`, `6h`, `24h`, `All time`), tail line count, live polling, search with match-case and regex toggles, timestamp and wrap toggles, line detail modal with JSON formatting and surrounding-lines view, multi-select copy, `.log` download, and container start/stop/restart actions.

- **Multi-select and JSONL copy in Logs.** Added row checkboxes and a selection bar (`Select all`, `Copy`) to Metrics Logs so multiple events can be copied as JSONL (one compact JSON line per entry). Copying a single event from the detail modal now also copies a single-line JSON payload.

- **Dashboard log level setting.** Added a `Logging` card in Settings to switch the router log level (`Debug`, `Info`, `Warn`, `Error`) immediately without restarting. The chosen level persists across restarts and overrides `LLM_ROUTER_LOG_LEVEL` when set.

- **Unified plugin details and permissions modal.** The plugin install, update, upload, and version review modal now shows the plugin icon, description, and compact metadata above grouped permission rows with small domain chips (subdomains grouped under their primary domain with exact hosts in tooltips), short Docker limit chips, and library versions without source hashes or file paths. The info button on plugin rows now opens the same modal with a `Close` button instead of a floating popover.

- **Inline plugin versions.** Plugin rows now show the version as a plain gray label between the title and info icon instead of a right-side chip, with optical bleed alignment on the info button (`fui v6.4`).

- **Plugin Docker chip and setup prompt.** Plugin rows now show a yellow `Needs Docker` chip only when Docker is not configured. Installing a Docker plugin without Docker configured opens a prompt explaining that the plugin requires Docker, with `Cancel` and `Setup` buttons that open the `Set Up Docker` wizard.

- **Clearer unrestricted network permission warning.** Plugins with `hosts = { "*" }` now show a danger banner across install, update, and details views stating that localhost, LAN, and private networks remain blocked. `netguard` now also blocks TEST-NET/documentation ranges (`192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`, `2001:db8::/32`), and the Docker DNS sidecar immediately refuses `localhost`, `.localhost`, `.lan`, and `.home.arpa`.

- **Buttons beside labelled plugin fields.** A button next to a labelled plugin field now lines up with the input. The label stays above the row.

- **Plugin table icon buttons.** Icon-only plugin buttons draw as square row actions. Loaded tables ignore intrinsic column widths (`auto`, `min-content`, `max-content`, `fit-content`) so headers stay aligned with cells.

- **Responsive plugin views and tables.** Loaded plugin tables and lists (and `vstack`, `section`, `tabs`, `table`, `list` with `grow = true`) now stretch to fill the remaining viewport height on desktop while still hugging shorter content. Plugin table columns support `min_width` and `priority`, and tables switch to compact cards below 640px.

- **Plugin pages, modals and icon buttons.** Plugin settings opened hash-routed pages. A view showed `ui.modal` with optional `subtitle` and `stepper`. `ui.modalities` renders input and output modality flows. `ui.status` renders colored text without a dot. `ui.radio` object options accept `hint` and `disabled`. `ui.badge` supports `purple`, `teal` and `orange` tints. `ui.upload` supports `style = "dropzone"` and `placeholder`. `ui.search` supports `grow`. `button` supports `filled` icons. Icon-only buttons used the node tooltip as their name. `plugin.page` opened as a dashboard page instead of a modal.

- **Plugin view uploads.** Plugins can declare `ui.upload` to stream a large file from the dashboard into one of their containers. The bytes never enter Lua or view state. The upload route checks the view session, revision and bind. File names with path separators are rejected. A plugin can send a container token on the upload without putting that token in the view tree. Inside `ui.modal`, an active upload replaces the modal footer buttons with Cancel and locks closing until the upload finishes or cancels.

- **Read-only plugin volumes.** A container can mount a named volume read-only with `{ path, read_only = true }` or compose `:ro`.

- **View navigation and table search.** `view:go` accepts a view id string as well as the value `ui.view` returns. Table loaders omit an empty `search`, so `query.search or view.state.query` works.

- **Plugin allocation status.** Plugins can read the current GPU flag and each container's CPU and memory with `ctx.docker:allocation()`.

- **Provider Docker limits.** Opt-in plugins show CPU and memory sliders on the provider Docker tab. The operator can raise the plugin budget up to the Docker host capacity. The plugin allocation table splits that budget across its containers. Saving new limits updates existing containers in place.

- **Metrics Models dropdown search.** The Models filter on Metrics now includes a search field, matching the Provider filter.

- **Proxy pool telemetry at debug.** Periodic snapshots, limit ramps, feed ingest, demand flow, starved flips, and good or degraded network changes moved from info to debug. A pool panic moved to error. A down network and an open breaker stayed at warning. Mode changes and breaker close stayed at info.

- **Plugin preview no longer kept compiled source.** Previewing or reading a plugin file no longer left that compile in memory after the preview ended. Installed plugins still reused their compiled programs.

- **Sticky routing forgot deleted models and providers.** A virtual model that was deleted or updated, and a custom provider that was deleted, no longer kept the last winning member or key.

- **Usage history stayed bounded when a flush could not store.** If the calendar could not be read, meters and metrics kept pending minutes up to 24 hours and dropped the oldest minutes past that.

- **Development pprof.** A development build serves the standard Go profiler on the loopback admin port. Release builds and the public listener do not serve it.

- **Updated `proxypool` (`v2.2.0`).** The proxy pool drops retained maps after mass deletes, caps the unchecked candidate queue, and skips new candidates while the network is down.

- **Keep typed `ui.secret` values across plugin view re-renders.** Typing into one secret field in a plugin view no longer wipes other secret fields when a render arrives.

- **Normalize reasoning controls per model.** Unsupported `reasoning_effort` values now clamp to the model's nearest supported effort, `reasoning_effort` translates to `reasoning.max_tokens` for budget-only models (such as Gemini 2.5) and vice versa, and reasoning controls strip cleanly for non-reasoning models.
- **Preserve images and files in tool results.** Tool outputs arriving through the Responses (`function_call_output`), Anthropic (`tool_result`), and Gemini (`functionResponse.parts`) endpoints now keep image and file attachments instead of dropping them to plain text.
- **Accept `system` role messages in `/v1/messages`.** Anthropic message requests that include inline `role: "system"` entries (such as Claude Code session-start hooks) now convert to system chat turns instead of failing validation.
- **Support freeform `custom` tools in `/v1/responses`.** Responses requests declaring `type: "custom"` tools (such as Codex Code Mode `exec` and `apply_patch`), `custom_tool_call`, and `custom_tool_call_output` items now bridge through the chat pipeline and stream `response.custom_tool_call_input.*` events.
- **Support `additional_tools` and `namespace` tools in `/v1/responses`.** Tools declared inside `input[]` `additional_tools` items and nested `namespace` containers now flatten into chat-compatible tool names on ingress (without collisions or exceeding 64 characters) and restore their original `name`, `namespace`, and `custom_tool_call`/`function_call` type on egress and SSE events.
- **Lower CPU use during proxy revival (`proxypool` `v2.1.3`).** When the proxy pool runs out of working proxies and retries dead ones, it now picks candidates from a priority heap instead of copying and sorting the full dead list on every wakeup.
- **Restoring pre-4.0 backups.** Backup import now skips embedded plugins built for older plugin APIs with a warning instead of stopping the import, preserves their credentials as orphans until compatible plugins are installed, matches legacy index store repositories by source URL, and keeps stored calendar and IPv6 settings when older backups omit them.
- **Deduplicated virtual model members on upgrade.** Upgrading from versions with `network:<slug>` virtual model members no longer leaves duplicate members when a virtual model listed both a network copy and a local copy of the same model. Existing duplicate members are collapsed in priority order on startup, and cached TTL plugin storage moves to lowercase plugin ids along with durable storage.

- **Tabbed provider page.** Provider detail pages split into tabs (Credentials, Models, Docker, Proxy, Settings, and plugin pages), showing only tabs the provider supports. Model filters and catalog actions live in one toolbar above the table, virtual models toggle lives in Models Automation without a separate endpoint table, automation and limits use lightweight section headers below auto-fitting tables, desktop credential meters span the full row width, mobile credential cards group secondary actions into a compact overflow menu beside the toggle, and Docker omits the permissions popover.

- **Compact mobile cards and clean empty states.** On narrow screens, Metrics model cards fit on two lines and the Metrics models table supports column sorting, provider credential cards stack full-width meters above grouped actions without breaking meter labels, sub-pages with a back button hide the drawer menu icon in the header, and empty tables and lists separate their title and subtitle consistently.

- **Stable dashboard layout on load and refresh.** Pages load their initial layout data together before appearing, tables and lists keep existing rows on refresh without skeleton flashes or height jumps, provider credentials use a virtualized table, and the Metrics Usage card keeps one height across all four chart views.

- **Simplified backups, orphaned credentials, and cache cleanup.** Settings -> Data now groups full backups (excluding Docker settings and cache), orphaned credentials left behind after removing plugins, and a Clear Cache button for rebuildable caches. Removing a plugin keeps its credentials as orphans so reinstalling the plugin restores them automatically; unwanted orphaned credentials can be deleted individually. Single-provider export remains on the provider page.

- **Plugin API 3.0.** Plugins use a new contract (`docs/PLUGIN-API.md`). Plugins written for 2.x stop serving requests: the Plugins page lists them as incompatible until a 3.0 version is installed. Every plugin of the official store has a 3.0 version. Plugin ids are lowercase now, and installed plugins move to the new ids by themselves, with their providers and keys.
- **Forward-compatible plugin catalog and updates.** The catalog, Install button, and Update all now pick the newest version in each Git repository that matches this router's plugin API and resolves its shared libraries, skipping newer commits built for future router APIs instead of showing parse errors. Outdated installed plugins show a red Outdated badge and update through the standard Updates tab and Update all flow when a compatible version exists. Multiple commits that keep the same plugin version collapse to the latest commit in version history, and a newer commit of the installed version shows as an available update. The Install split button is now a plain button, and the Versions popover uses a scrollable list with working rollback confirmation.
- **Reserved provider names.** A plugin that calls its provider `custom`, `virtual` or `network` is refused, because the router uses these names itself.
- **Plugin views.** Sign-in, plugin settings, proxy fields and extra provider sections are drawn by the plugin. A view can show forms, tables, lists, tabs, menus, meters, QR codes and live progress. Plugins can also add their own pages, opened from the plugin details on the Plugins page.
- **Credential status and provider tabs.** Keys show the status their plugin reports. Plugin pages are tabs on the provider page. A failed plugin migration shows its error and a retry button. Keys that support it have a "Sign in again" button that keeps the key and its history.
- **Usage meters.** Plugins report quotas such as requests per day or token budgets. A key whose quota is spent is skipped until the reset, for one model or for all of them. Group meters can bind to named model groups, individual meter readings can be cleared, and `try:cool` can target a single model or group.
- **Quotas in router networks.** Routers of a network tell each other how much quota is left for each shared model, without naming keys. Requests go to routers with quota left first, and routers whose quota is spent are skipped until the reset.
- **Plugin commands.** `llm-router plugin install`, `plugin list` and `plugin remove` manage the plugins of a running router. `plugin dev` reinstalls a plugin file on every save and prints its logs. `plugin check`, `plugin test`, `plugin stubs` and `plugin index` need no running router: they check a plugin, run its test file against mocked upstreams, write type stubs for the Lua language server, and write a repository's `index.json`.
- **Shared plugin libraries.** A plugin can use libraries published in the same repository. They install with the plugin. A newer library shows as an update of each plugin that uses it.
- **Places for models the ranking does not know.** A plugin can say which ranked model a new model is close to. Sorting then puts it next to that model instead of at the end of the list.
- **IPv6 without a proxy.** Settings has a Connections card with a "Use IPv6" switch. It is off by default: connections without a proxy use IPv4 only, as before.
- **Key removal hooks.** When a plugin needs to clean up after a removed key and fails, the router retries for up to 7 days, also after the provider is deleted.
- **Docker data of other routers is safe.** Two routers on one Docker host used the same namespace, so each one's hourly cleanup removed the other's plugin containers and volumes, sign-ins included. Each router now labels its objects with its own id and cleans up only those. The cleanup never removes volumes: they go only when you uninstall the plugin or remove the Docker host's objects. Shutdown stops only this router's containers, a plugin the router cannot read still counts as installed, and every removed object is logged.
- **Keys with renewable tokens stay in use.** A key whose provider renews its sign-in token, such as Kiro, was left out of requests and marked Expired once its token lapsed. The router now renews the token on the next request, and the key no longer shows Expired. Requests that arrive together renew it once.
- **Plugin view buttons in the footer.** The closing buttons of a sign-in or plugin page sit in the window footer next to Cancel.
- **Plugin settings save themselves.** Every change on the provider page is saved at once, without a Save button. Changing the proxy or another switch of the provider no longer brings back older plugin settings or fails with "provider is managed automatically".
- **Native Responses API.** Plugins that implement `/v1/responses` themselves get those requests directly instead of through chat.
- **Calendar periods and custom date ranges in Metrics.** Overview and Logs pick preset ranges (1h, 3h, 12h, day, week, month, year) or any custom date and time range. The charts cover the whole range.
- **New charts in Metrics.** Overview has four charts: Requests with the failed ones behind them, Tokens with input above and output below, Usage, and Cost. Cost draws spend per bin stacked by model: "Paid" is what you pay, "API Value" is what the same requests cost at API list prices, and budgets or balances show what is left in the bar above. Usage follows a provider limit for all keys together, spent keys included. Every chart splits by model, shows the details of a bar under the pointer and works with the keyboard.
- **Several models in the Metrics filter.** The model filter takes several models, and the checkboxes of the table set the same filter. The table shows the cost of each model, and says whether the provider reported it or the router estimated it.
- **Load Older at the end of the logs.** At the last loaded event, the button over the log table loads older events. Scrolled back up, it is Jump To Latest again.
- **Performance tab is always current.** The router measures its load while any dashboard page is open, so the Performance tab opens on fresh numbers. Measuring pauses while the browser tab is hidden.
- **Budgets in the dashboard.** Settings has a Budgets card that adds, changes and deletes budgets and shows what is left of each. The Tokens page shows the budget of each token and can set one.
- **Limits on the provider page.** Each key shows what is left of its limits, when they reset and how its requests are paid. Limits of the whole provider have their own section. For plans that sell use beyond the limit, a switch there allows it. It is off by default. Switching it on now works for automatically managed providers.
- **Model prices.** The Models page and the provider page show the price of each model per 1M input and output tokens. The tooltip says whether the provider or the public price catalog states it.
- **Time zone and week start.** Settings has a Calendar card with the current server time, the time zone of the router and the first day of the week. Every viewer sees the same periods.
- **Two years of usage history.** Daily usage totals are kept for two years instead of 90 days. The setting `METRICS_RETENTION` changes it. Existing history is converted on the first start. Hours split from wider old records are marked approximate.
- **Metrics API.** `GET /api/llm-router/dashboard/metrics/usage` takes `period` and `offset`, or custom `from` and `to` bounds, instead of `time_range`, and answers with the bounds of the range. `GET /api/llm-router/dashboard/metrics/period` returns the bounds alone.
- **Cost of every request.** The router keeps two amounts per request: its value at list price, and what you pay for it. Requests on a subscription or a free key have a value and cost nothing. Costs reported by the provider come first, then the prices of the plugin, then the OpenRouter price list. Amounts in other currencies use the exchange rate of the day. Model checks (`test_model`) are accounted under `token_id = "probe"` and failed upstream requests still count against request meters.
- **Budgets API.** `/api/llm-router/dashboard/budgets` sets a budget per day, week, month, year or once, for a provider, a router token or everything. The router logs a warning at 25% and 10% left. An enforced budget of a router token answers further requests with 429 until the period ends.
- **Meters API.** `GET /api/llm-router/dashboard/meters` lists the limits and balances of providers. `GET /api/llm-router/dashboard/metrics/meters` returns the history of one, and `GET /api/llm-router/dashboard/metrics/spend` the spend of a period.
- **Limits between readings.** The router counts requests, tokens and money against a provider's limits itself until the next reading, so a spent key is skipped at once.
- **Limits of the store plugins.** Kiro keys show the credits left this month, their reset and the plan name, and each answer reports the credits it used. Google AI Studio, OpenRouter free models, Alibaba, Z.ai and Qwen Web show a spent limit on the key, and other models on that key stay in use. Google daily quotas come back at midnight Pacific time. Before, a spent Kiro account was left out for a week.
- **One reason and one end for a closed key.** A key that cannot serve now shows why and until when, for the whole key or for one model. The "Unpark" button is gone: a key opens when its limit resets, when the plugin sees credits again, after a successful test, or when you switch it off and on. Signing in again also clears the old limits. When nobody knows how long a refusal lasts, the router waits one minute and doubles the wait with every further refusal, up to six hours. Before, it always waited an hour or a day.
- **No more "database is locked".** Writes that ran at the same time failed at once instead of waiting for each other. A request could end with a 502, some request metrics were saved late, and provider status lines stayed after a shutdown.
- **Continued responses.** `/v1/responses` now sends the earlier turns when a request names `previous_response_id` or `conversation`. Before, the model saw only the last message. A conversation keeps each new turn.
- **Parallel tool calls in Responses.** Several tool calls of one turn reach chat providers as one message. Providers that check the order of tool results refused them before.
- **Keys of model lists after a restart.** For providers whose keys list different models, the router remembers which key lists which model. Before, it could pick a key without the model until the next refresh.
- **Metrics opens on your last requests.** The Overview tab opens on the shortest period that shows requests. Before, requests the chart leaves out, such as virtual model requests no member answered, could make it open on an empty range.
- **Zero sampling values.** A request that sends `temperature: 0`, `top_p: 0` or `max_tokens: 0` now keeps the zero. Before, the router dropped it and the provider used its default.
- **Test new or failed models.** The test button on the Models and provider pages checks models that were never checked or failed. When there are none, it checks the ones that passed more than 15 minutes ago. While a check runs, the list shows only its models. Your filters come back when it ends.
- **Credential log key.** Log events now name the credential `credential_id`. The old key `cred_id` is gone, so update saved log filters.

## Done (2026-12-19, v3.3.1)

- **Security hardening.**
  - Restricted compat list, delete, update, thread, message, run, batch, and video follow-up endpoints with the caller's token grant, and filtered `/v1/videos/models` by grant. Multi-model batches check every entry and fail closed on corrupt parameters. Moderation requests now check the moderations endpoint gate.
  - Hardened Lua plugins against metatable hijacking, cyclic and deeply nested table crashes, cross-provider credential access, invalid park/storage TTLs, and global/builtin leaks across pooled executions.
  - Added `netguard` SSRF checks to default plugin repository fetches, blocked additional reserved IPv4/IPv6 ranges, escaped single-segment Docker API IDs and video job IDs, and bounded chunked proxy lines, git objects (16 MiB), backup archives (128 MiB total), Argon2id parameters, dashboard JSON bodies (413), `/api/events` limits, and Google streaming tool call indices.
  - Throttled wrong `current_password` attempts on password change, preserved `AutoSort` on managed virtual model updates, and escaped backup `Content-Disposition` headers with `mime.FormatMediaType`.
- **Memory leak and concurrency fixes.**
  - Reused shared proxy HTTP transports per pool, capped avoided exits and login limiter entries (including when all entries are locked), evicted expired exit parks, and closed oversized Lua VMs instead of pooling them.
  - Removed leaked multipart temp files, Docker `gzip.Reader` handles, idle download connections, and stale plugin caches; capped Docker rewrite extraction and tracked layers; bounded concurrent store and model fetches; compacted SSE pending buffers; rejected oversized SSE chunks before buffering; and dropped raw ranking CSV retention in favor of a SHA-256 hash.
  - Fixed races and deadlocks in metrics tickers/buckets, logging event handler wiring, maintenance cancellation cleanup, model info waiters, and credential key file creation. Made metrics rollup compression atomic and bounded overflow retention.
  - Preserved proxy ingest on plugin changes, cleaned up startup resources on `server.New` failure, cancelled `WarmMissing` on shutdown, preserved whitespace-only Anthropic stream deltas, and fixed CLI `TailLines` and `parseAge` edge cases.
- **Updated `lifecycle` (`v1.0.1`) and `proxypool` (`v2.1.2`).** Picks up symlink/redirect/TOCTOU hardening, lock/process/daemon fixes, shared direct proxy transport cleanup, deduplicated scheduling heaps, DNS-rebinding dial checks, proxy credential redaction, and reduced pool snapshot churn.
- **Network tab row.** The network tabs stay segments while they fit and turn into a dropdown when they do not. The dropdown is as wide as the selected network name, not stretched. Invite node and Leave network keep their place.

## Done (2026-12-18, v3.3.0)

- **Memory leak fixes.** The router no longer grows in memory or open connections over a long run:
  - Every Lua `http_client` call and every custom provider request left an idle upstream connection behind. Lua clients now close their connections when the call ends, and custom providers reuse one connection pool.
  - Proxy sticky sessions of finished conversations, past network catalogs, routers and cooldowns of changed custom proxy pools, old model check times and finished Docker image tasks are now dropped.
  - Docker: a gateway uplink no longer keeps running on a replaced Docker host session. Removing a compose service also removes its network sidecar. Plugin and target locks are freed after use.
  - Stream conversion for Anthropic, Google and completions clients now handles CRLF upstreams. Before, such a stream was held in memory and the client got no events. Frames are capped at 4 MiB.
  - Custom provider streams are no longer cut after 60 seconds. The 60-second limit now applies to the wait for response headers.
  - A custom provider stream that fails after output started no longer moves on to the next key, so the client never gets two answers joined.
  - Docker gateways always end on the newest route policy when several changes arrive at once.
  - The Performance tab no longer keeps polling after you leave it. A model or key test run stops when you leave its page.
  - Saved model test results in the browser drop models and providers that no longer exist.

- **No gap beside short tables (FUI 4.6.3).** A table with few rows no longer leaves an empty strip at its right edge where the scrollbar would be. The strip appears only while the table scrolls.
- **Faster Performance tab.** Opening the tab after a minute without reads shows the last sample at once, marked stale, and replaces it within about 2 seconds. A sample that reported a Docker fault is never shown again, and a failed new run shows its error instead of the old sample. The first sample after idle skips the slow disk read and takes it on the next tick.
- **Sticky virtual models.** A virtual model now tries the member model that last succeeded first, reducing KV-cache misses across turns. When that member fails before output starts, fall-through resumes from the top of the list so higher-priority members recover once available again. Editing or reordering a virtual model clears its sticky member immediately.
- **Dialogue fingerprinting and sticky sessions (Plugin API 2.4.0).** Chat requests across `/v1/chat/completions`, `/v1/messages`, `/v1/responses`, `/v1beta/models/*`, and `/v1/completions` now resolve a canonical UUID `session_id` from an explicit `X-Session-ID` header, `session_id`, or string `prompt_cache_key`, or by hashing the trimmed conversation prefix up to the last assistant reply in `cache.plugin_storage` with a 15-minute TTL. Entries are atomically popped on acquire and restored on pre-output failure so concurrent branches diverge while retries keep their session.
- **Sticky credentials and proxy exit affinity (Plugin API 2.4.0).** Added `llm_router.credentials.stick(id)` and two-tier ordering in `llm_router.credentials.list()` so requests stick to the session's winning credential first and the provider/model sticky credential second until parked, disabled, or replaced. Built-in `custom` providers now apply the same sticky credential order and send `X-Session-ID`. `http_client` proxy routing defaults `proxy.session` to `request.session_id` with a 15-minute sticky TTL.
- **Sticky network peer routing.** Pooled router network requests now pin continuing sessions to the node that served their previous turn before falling back to weighted ranking, keep weighted balancing for new sessions, and forward `X-Session-ID` to peers.
- **TTL storage lock optimization and periodic pruning.** `GetStorageSQLite` now reads the cache database without opening a write transaction on hits or misses, and `SetStorageSQLite`/`DeleteStorageSQLite` skip write transactions on absent keys. Maintenance now prunes expired plugin storage entries and lapsed credential parks at startup and every 5 minutes.
- **Network tabs.** The Network page shows one network at a time. Each network has a tab with its node count, and the open tab is part of the link (`#/network/<id>`). Invite node and Leave network sit on the tab row. A network you create or join opens in its own tab.
- **No Incompatible chip on installed plugins.** A plugin that works no longer gets an Incompatible chip when a newer store version needs a different plugin API. The version menu now lists incompatible versions as disabled rows with an Incompatible tooltip instead of hiding them.
- **Plugin row buttons.** On an installed plugin the delete button and the version button are separate buttons instead of one split button. A plugin installed from a file shows the upload button where the version button would be. Plugins in the catalog keep the split install button.

## Done (2026-12-13, v3.2.0)

- **Git-backed plugin store and version rollback.** Plugin repositories now support any HTTP/HTTPS Git repository using an embedded pure-Go Git client (`go-git`) with no external `git` binary or working-tree clones on disk. Repository objects, refs, parsed plugin metadata, and simple `index.json` URL snapshots are cached in `cache.db`, making catalog browsing and update checks local and offline-capable until an explicit refresh or per-repository sync. The official built-in store now uses its Git repository directly, and plugin install and delete buttons for Git repositories include a compact scrollable dropdown of compatible versions so you can install or roll back to any compatible version through the permissions review flow.
- **Provider and token search.** The Providers and Tokens pages have a search field. Providers filter by name, id and type, tokens by name. Both lists scroll inside the page and render only the rows in view.
- **Disable failing models from the Models page.** Testing or re-testing models on the Models page now disables models that report unavailable or not found when their provider has `Disable failing models` enabled, matching the provider page.
- **Daily re-checks for non-terminal model check failures.** Models whose check fails with a non-terminal error (such as `health check inconclusive`, rate limits, quota exhaustion, or transient upstream errors) from model import, request-triggered checks, or manual dashboard tests are now scheduled for a single follow-up check 24 hours later. Passing or terminal results clear the pending re-check, `model_unavailable` disables the model when `Disable failing models` is on, and repeated non-terminal failures continue rescheduling daily without a retry cap.
- **Model re-test button.** The model Test all button on the Models and provider pages now shows Re-test failed while eligible failed models exist and Re-test outdated otherwise, skipping passing models checked less than 15 minutes ago and disabling when all eligible models are recent. Individual row test buttons and bulk-selected tests still run on demand.
- **Fresh dashboard after update.** Opening the dashboard from the update page now reloads the page from the server so the updated UI appears right away.
- **Token regeneration modal.** Regenerating a router token now displays the new secret in the token summary modal instead of inline on the tokens page.

## Done (2026-12-13, v3.1.0)

- **Plugin permissions review and compatibility labels.** Update all now opens a review dialog for plugins whose permissions changed, showing added and removed network hosts, unrestricted network changes, and Docker limit, image, or build diffs instead of failing with an error. Single-plugin installs, file uploads, and permission-changing updates open the same dialog. Plugins that require a different plugin API version now show an Incompatible chip with version details instead of replacing their description with an error, and stay out of the Updates tab and Update all.
- **One plugin list.** The Plugins page has the tabs Catalog, Installed and Updates over one list with one search field. The buttons for the open tab sit on the same row: Manage repositories and Refresh repositories on Catalog, Upload file on Installed, Update all on Updates. Plugins no longer group by repository; the info button on a row shows its author, license, repository and permissions. Manage repositories opens a window where you add or remove repositories. The page opens on Updates when an update is available, on Catalog when nothing is installed, and on Installed otherwise. The Updates only switch and the Updates available card are gone.
- **Model tools on the Models page.** The Models page now has what a provider's model list has: the Test button per model, Test all, the Status column, row selection with Enable, Disable and Test, the modality and capability filters, and Delete for custom models. A test from either page shows on both. Disabling failing models stays a provider setting, so a test here never disables a model.
- **Disable failing models on requests.** A request that fails because the model is missing or unavailable now tests that model in the background. With Disable failing models on, the router disables the model when the test confirms it is unavailable. Before, only Import models and automatic sync tested models. Image and video models are not tested, and one model is tested at most once in 5 minutes. Disable failing models is on by default.
- **Disable failing credentials on requests.** A request that fails for a reason a key can cause now runs the credential health check on the keys that request used. With Disable failing credentials on, the router disables a key the check finds unhealthy. Failures caused by the request or the model, such as an invalid request or a missing model, check no key. Plugin API `2.3.1` documents when the router runs `check_health` and `check_model`.

## Done (2026-12-13, v3.0.0)

- **Pooled network capacity.** A network no longer appears as its own provider. Keys that members share now add capacity to the provider they belong to: `kiro/glm-5` runs on this router's own kiro keys and on the kiro keys other members share, balanced by free keys, and moves on when one side hits a rate limit. A router without its own kiro provider still serves `kiro/glm-5` through the network. That provider shows up on the Providers page with the number of nodes that offer it, and token rules and virtual models can name it like any other. It stays while members are offline. Leaving the last network that offers it removes it, with the token rules and virtual model members that name it.
- **Breaking: no more `network:<slug>` model ids.** Clients that call `network:<slug>/<provider>/<model>` must call `<provider>/<model>`. On upgrade, token model rules, virtual model members and model settings that named a network model move to the plain id. Token rules that allowed a whole network provider are removed: allow the providers you want instead. All routers in a network need this version; older ones show as incompatible.
- **Network models in model lists.** A provider's model list includes the models other members offer under the same provider, marked with the nodes that offer them. Model import tests and disables only this router's own models.
- **Token key limits stay local.** A token limited to some keys of a provider still uses the capacity other members share for that provider. Disabling a model or a provider on this router blocks it for this router's clients on every node.

## Done (2026-12-12, v2.3.0)

- **Model chat limits.** Plugin API `2.3.0` adds two optional model card fields: `streaming = false` for a model that cannot stream chat, and `max_messages` for a model that takes only a few messages per request. The router rejects a stream to such a model with `endpoint_not_supported`, and a request with too many messages with `invalid_request_error`, before the upstream is called. A virtual model then moves on to its next member.
- **Settings section order.** Moved the Update section before Appearance on the Settings page.
- **Simpler Network page.** Each network now shows its nodes, open invites and shared providers together. The node table has three columns: node with its address, status, and sharing. Create Network asks only for the network name and Join Network only for the invite code. The node takes the host name, and you can rename it with the edit button on its row. Invite Node shows a single-use code right away. Saving a new public address checks it from a connected node.
- **Smaller network API.** Every invite admits one node, so `single_use` is gone. Create and join take no `node_name`; the node takes the host name. Network views no longer carry `reachable`, member `free_keys`, `served`, `sent` and `admitted_by`, share `free_keys`, invite `uses_left`, or the reachability `checker`. Share `total_keys` now counts every key of the provider, so picked keys read as a part of it. The cache drops the `network_peer_traffic` table.
- **Auto-sync models switch.** Turning off Auto-sync models now prevents automatic upstream model refreshes when listing models, opening a provider, restarting the router, or changing provider switches. Models update only when you run Import models.

## Done (2026-12-12, v2.2.0)

- **Plugin opt-out from the auto proxy pool.** Plugins can declare `proxy.allow_auto_pool = false` (Plugin API `2.2.0`) to reject the built-in public proxy pool while still allowing custom proxy pools or direct connections. Providers for such plugins hide the auto pool in the dashboard, reject `"auto"` in configuration updates, and fail closed at runtime.
- **Network catalog delivery.** A router that received a peer's updated state before its forwarding neighbor finished downloading the matching model catalog could drop that catalog permanently. Catalog fetches now fall back to the publishing node and other connected peers and retry missing catalogs during sync.
- **Stale Performance tab.** Opening the Performance tab showed the last sample taken before the tab was last left, which could be hours old. After a router start it was the sample taken before Docker came up, so the tab said Docker was unavailable until the next sample. A router stop also showed a Docker error from the interrupted sample. The tab now waits for a fresh sample when it opens, and an interrupted sample is never shown. Container stats are read up to 16 at a time instead of 4, so a sample with many containers takes less time.

## Done (2026-12-11, v2.1.0)

- **Router networks.** Routers can now share provider capacity with each other. A new Network page creates a network, invites nodes with a one-paste code, and lists members with how each one is connected. Routers without a public address take part through routers that have one. Each network appears as a provider whose models run on the node with the most free keys, this router included, and move to the next node when one hits a rate limit. Members are equal: any member can invite or remove another.
- **Shared providers.** A network share offers one provider to a network: all or picked models, all or picked keys, and an optional limit on concurrent requests. Shares are separate from router tokens. Virtual and network providers cannot be shared.
- **Subdomain wildcards in `@allow_host`.** Plugin API 2.1.0 accepts `*.example.com`, which allows every name below `example.com`. Plugins whose upstream calls hosts with changing names no longer need the unsafe `*`. The wildcard needs a domain of at least two labels and a plugin that declares `@plugin_api 2.1.0`.
- **Removed cluster setting.** The unused `is_cluster_node` setting is gone from the settings API. Backups that carry it still import.

## Done (2026-12-11, v2.0.0)

- **Plugin API 2.0.0.** The plugin contract now uses full SemVer (`MAJOR.MINOR.PATCH`): patch versions stay backward and forward compatible, minor versions stay backward compatible, and major `2.0.0` cuts off all `1.x` plugins at install, startup, enable, and store checks until reissued.

## Done (2026-12-11, v1.3.1)

- **Release binaries.** The v1.3.0 release build stopped before it produced any binary: the build jobs could not find the prebuilt dashboard and gateway assets. v1.3.1 ships the v1.3.0 changes below.

## Done (2026-12-11, v1.3.0)

- **Model check reasons.** A failed model check showed only its verdict, such as `health check inconclusive`, and kept the upstream's explanation in a hover tooltip. The status label and the result toast now show the verdict followed by the upstream's reason.
- **Parked proxy exits as a last resort.** An exit a plugin parked with `rotate_proxy` stayed out of use for the whole park, even when the upstream had misreported a limit. When no unparked exit connects, a request now tries up to 10 parked exits, soonest-ending park first: the exit that carries it is unparked, the others are parked again for their previous length. Docker plugins park the exit behind their containers with the new `llm_router.docker.park_exit` (`@plugin_api 1.12`); a provider's containers keep one exit until it fails or is parked.
- **Automatic proxy router.** Providers now expose unified proxy preferences (pool, countries, fallback policy, and sticky session duration) across `@plugin_api 1.11` Lua plugins, Docker plugins, and `custom` providers. `@plugin_api 1.11` `http_client` instances route through the selected pool automatically without opening host ports and support `rotate_proxy` for upstream IP blocks, while existing `proxies.query`/`require` and `proxy_url` APIs remain supported.
- **Transparent Docker container proxy routing.** Docker plugin containers now route all outbound traffic transparently through a router-owned `netns` sidecar and persistent gateway uplink using pure-Go `nftables` and Fake-IP DNS, requiring no proxy configuration inside workload containers.
- **Proxy router reliability fixes.** Docker `netns` now redirects DNS queries to Fake-IP DNS before loopback accept rules, the gateway uplink server creates its Unix socket parent directory on scratch gateway images, Docker workload containers omit `ExposedPorts` when sharing a `netns` sidecar (`container:` network mode), Docker lifecycle `initialize` hooks default `DefaultProviderID` to the plugin type key, operator country settings take precedence over plugin `default_countries`, and auto-proxy clients reset last-exit tracking and report `503` on proxy exhaustion/disablement.

- **Google Gemini API.** The router now serves Google Gemini endpoints under `/v1beta/models/...` and `/v1/models/...` (`:generateContent`, `:streamGenerateContent`, `:countTokens`, `:embedContent`, `:batchEmbedContents`, and model listing), along with Code Assist `/v1internal:*` routes (`generateContent`, `streamGenerateContent`, `countTokens`, `loadCodeAssist`, `fetchAvailableModels`). API routes accept `x-goog-api-key` and `?key=` credentials and return Google-format error envelopes for Google requests.
- **Smaller release binaries.** Embedded dashboard assets, the Docker gateway payload, and the model ranking snapshot are compressed with zstd, and redundant web icon files were removed.
- **Streaming tool call indexes.** Streaming tool call deltas did not preserve their tool index, so argument chunks could attach to the wrong tool call in Anthropic and Google streams. Tool call indexes are now preserved and routed to the matching tool block.
- **Windows WSL console detachment.** Running `wsl.exe` for Docker host operations inherited the parent Windows console, which could alter console input or output modes, and waited without a bound during shutdown. `wsl.exe` now runs detached from the parent console with a 5-second teardown limit.

## Done (2026-12-06, v1.2.0)

- **Update from the dashboard.** Settings has an Update card. It shows the running and the latest version, and updates the router after a confirmation. The dashboard waits on an update page until the router is back. The button is off when the router cannot update itself, and the card says why. A package install updates through its package manager: the packages run a root update service for it.
- **Backup before an update.** The database backup before an update wrote through a link at the backup path. It replaces the link with a new file now.
- **GPU label.** The Docker settings said NVIDIA GPUs were available on every Docker 28 or newer host, because the daemon always lists CDI directories. They say it only when the host has an NVIDIA runtime. The same check now stops a `gpus` request on a host without one.
- **Update all in the catalog.** The Updates available block on the Catalog tab had no way to update every plugin at once. It has an Update all button now.
- **Update through a package manager.** `llm-router update` stopped at a confirmation prompt of APT, DNF, Zypper and pkg. It passes `-y` now.
- **Update through Scoop.** `llm-router update` refused to run on a Scoop install, because Scoop cannot replace a running program. It continues from a hidden copy in the background and writes `llm-router.update.log` in the state directory.

## Done (2026-12-05, v1.1.0)

- **Sort models automatically.** A new switch on the provider page and in the virtual model editor orders models by the [Veritas LLM rank](https://github.com/TheSlopMachine/veritas-llm-rank), best first. Models the rank does not list follow in their old order. The switch is on for every provider and every new virtual model. Virtual models made before the update keep their order until you turn it on. While it is on, the editor shows each model's rank and locks drag-reorder. The provider switch orders the provider's model list and its virtual models. The router downloads the rank every day. A build embeds the rank of its day, so a router without internet still sorts.
- **Virtual model context.** A virtual model reported the smallest context window of its models. It reports the largest one now. A chat or embeddings request skips the models whose window is smaller than the request and goes to the next one that fits. A request larger than every model fails with `context_length_exceeded`.
- **Metrics overview by model.** The overview tab shows one usage chart stacked by the five busiest models, with a picker for requests, input tokens, output tokens and errors. Hovering a bar lists the five busiest models at that time. A table lists each model's share, requests, error rate and tokens. An error rate from 40% is orange, from 70% red. Virtual models are not listed: their members show the traffic. Ticking models in the table limits the chart to them. Dragging across the chart limits the table to that time. The total requests, total errors and error rate cards are gone. `GET /dashboard/metrics/usage` replaced the `overview` and `timeseries` routes.

- **Performance tab legend.** The gauges of this machine listed Docker even when Docker runs on another machine. They list it only when Docker runs on this machine.
- **Performance tab loading.** The tab waited for a fresh sample on every visit after a minute away from it, and on the first visit after the router started. It shows the latest sample at once now, and the router takes one sample at start.
- **Log noise from disabled plugins.** Each disabled plugin logged four warnings and errors per minute. Discovery and automatic sync skip it at debug level now. A failed provider lookup is logged once, by the caller that handles it.
- **Request failure levels.** A rate limit, an exhausted quota or an empty credential pool logged `Request fails` as an error. It is a warning now. Only server-side faults stay errors. Failure messages follow one form: `Request fails`, `Authentication fails`.
- **Duplicate failure logs.** A failed call logged an error in the service, again in the router and a third time in the handler. Services return the error and log it at debug. The handler logs it once at the level its status implies: a server fault is an error, a conflict or a denial a warning, a client mistake debug. A missing virtual model answers 404 only when it is missing, and 500 on a storage failure.
- **Plugin log levels.** A plugin logged a rate limit or a rejected request as an error, and a parked credential as a warning. Handled failover logs at info now. A request the client caused logs a warning. Only a server fault is an error. The store plugins follow the new tiers in `docs/PLUGIN-API.md`.
- **Plugin log lines.** Each `llm_router.log` call wrote two events: the plugin's own line and a second `plugin log` line. It writes one event now, with the `plugin` and `type` keys. The `plugin_id` and `msg` keys are gone: filter by `plugin` and `type`. Plugin messages start with a capital letter like every router message, and a failure message in Go code reads `X fails`.

## Done (2026-11-30, v1.0.0)

- **Settings names.** Every setting carries the `LLM_ROUTER_` prefix: `PORT` became `LLM_ROUTER_PORT`, `DB_PATH` became `LLM_ROUTER_DB_PATH`. Configuration files migrated on their own at the first command and kept a backup as `.env.v0.bak`. Variables set outside the file kept the old name and printed a warning: rename them.
- **Configuration file variable.** `ENV_FILE` became `LLM_ROUTER_CONFIGURATION_FILE`, and `LLM_ROUTER_LANG` became `LLM_ROUTER_LANGUAGE`.
- **Admin shutdown route.** `POST /api/llm-router/shutdown` was removed. `llm-router daemon stop` stops the server gracefully on every OS.
- **Lifecycle framework.** `serve`, `daemon`, `config`, `status`, `update` and `version` moved to the lifecycle library. `status` and `version` show how the binary was installed. `config migrate` migrates the configuration file, and `update` checks that a new binary accepts it before replacing the old one.
- **Development builds.** A build without a release version used the production configuration and database. It uses the `.dev` files now.
- **Child processes.** The daemon, the package manager and Docker helpers inherited the values of the configuration file. They no longer see them.
- **Windows daemon.** A daemon killed after a hung shutdown left its child processes running. They end with it now.
- **Dev stack.** `make start` runs the backend through `llm-router daemon start` and returns once it is ready, or fails with the end of its log. `make restart` builds first, so a build error leaves the running backend alone.

- **Performance tab.** The Metrics page got a Performance tab between Overview and Logs. Gauges show the CPU, memory and storage of this machine, split into the router, Docker and the rest. A Docker host on another machine gets its own row. A table lists the router's containers with their status, CPU, memory and storage. Other containers on the Docker host stay out.
- **Container images on update.** A plugin update left its running container on the old image until a request or job recreated it, sometimes never. An update now pulls tag-only images again. Once every image is ready, the router removes the containers on an image the new manifest no longer names, and the next call creates them. A tag pushed again under the same name reached the containers too.
- **Containers of disabled providers.** Disabling a provider left its plugin's containers running. Disabling or deleting the last enabled provider of a plugin now stops them, and the plugin cannot start them until a provider is enabled.
- **Containers after a Docker restart.** Docker started the containers of a disabled plugin again after its own restart, for example when WSL booted. The router now stops them within 30 seconds.
- **Plugin API 1.10.** Docker calls `ensure`, `compose` and `start` return the `provider_disabled` fault while every provider of the plugin is disabled.
- **Dropdown width.** A dropdown menu could be narrower than its field. It is at least as wide as the field now and grows with its longest option.
- **Models filters.** The Real and Virtual filter moved before the status filter.
- **Test imported models.** A provider switch, on by default, tests each new model after Import from /models and after an automatic sync. Image and video models are skipped. With Disable failing models on, the router disables the models that fail. Models present before the update count as imported.
- **Backup restore of removed plugins.** A restore that removed a plugin stopped at the plugin's provider with "not found": the plugin removal had already deleted it. The import now plans against what each step leaves. Providers, virtual models and tokens of such a plugin restore in full.
- **Store plugins in backups.** A backup holds every plugin store, the built-in one too. A store plugin travels as its store and file, and the import installs it from the store. It refuses a store version that asks for other permissions. A plugin uploaded by hand keeps its source in the file. Older backups still import.
- **Plugins of imported providers.** An import of only the providers section skipped the providers whose plugin was not installed. It now installs those plugins and the proxy pools the providers need first, and removes no other plugin.
- **Plugin type conflicts.** A backup plugin whose type another installed plugin serves stopped the import. It is skipped with a warning now.
- **Docker disconnect.** Disconnecting a Docker host left the router's containers running on it, with their networks, volumes and images. Disconnect, a host change and a namespace change now delete them from the old host first. When the old host cannot be reached, the connection stays and Disconnect Anyway or Save Anyway leaves the objects there.

## Done (2026-11-29, v0.12.6)

- **Docker plugin delete.** A plugin delete returned before its Docker containers, networks, volumes and images were gone. A failed removal only logged a warning and left the objects on the host. The delete now waits for the removal. A failure fails the delete and keeps the plugin, so a retry removes them.
- **Clear All.** The data card no longer has a Clear All button. A section still clears from its row.
- **Docker rows.** An image showed its short name and tag instead of the full reference with its digest. Row icons were larger, and Stop was a filled square.
- **Row spacing (FUI 4.2).** The lines of a row sat closer to each other than to its edges: in Docker rows, the backup choices and lists. Rows of the data card were equally tall with and without a delete button.

## Done (2026-11-27, v0.12.5)

- **Plugin API 1.9.** Plugins got `llm_router.sha256_hex`, `json.null` and `json.array`. A request body could carry `null` and an empty `[]`, which an empty Lua table encoded as `{}`.
- **Plugin API minor check.** Install accepted a plugin that declared a newer minor than the router served, such as `@plugin_api 1.9` on a router with API 1.8. Install and startup now reject it as `too_new`.
- **Credentials without a validator.** A plugin without `validate_credentials` could not save credentials: the router failed with `does not declare handler "validate_credentials"`. A missing validator accepts any payload again, as the plugin contract states.
- **Model discovery for sign-in plugins.** A plugin with a sign-in flow and no `credential_schema` was asked for models while it had no account. Discovery now waits for the first credential, as it did for plugins with a credential schema.
- **Dashboard spacing.** Every page took its spacing from FUI 4 defaults, as SwiftUI does: lists, tables, cards, forms and modals inset their content themselves. Plugin rows kept their actions centred beside the text, and the text no longer ran under them. Tables ended at their last row, and their empty state sat in the middle. A long image name no longer ran into the next column. Fields side by side were equally tall. A modal's title, body and buttons shared one margin.
- **Counts in pickers.** The Models page showed the counts of the selected kind next to All, Enabled and Disabled, instead of one total under the title. The plugin tabs and the provider model filter showed their counts the same way.
- **Plugin updates.** The version chip of a plugin with an update read `v1.0.1 → v1.1.2`.
- **Model status.** The last check of a model showed as a glyph and one line, with the full reason on hover.
- **Colours.** Tints took Apple's system colours. Red buttons were a strong red with white text, and icon buttons were a quieter grey.
- **Provider virtual models.** The provider switch for virtual models was on by default while every virtual model under it was off. The switch is now off by default, and turning it on enables every endpoint's model. Endpoints switched off before keep their state. An update switched off providers whose virtual models were all disabled.
- **Startup.** The dashboard returned 502 for about ten seconds after a restart while plugins started their Docker containers. The router now serves at once and brings plugins up in the background. A request that needs a plugin's containers waits for them.
- **Healthy proxies.** The proxy page listed every healthy proxy in one scrolling table. It used to fold the list away and show the first 200.
- **Update through a package manager.** `llm-router update` refused to run on a package install. It now runs the package manager of the install: Homebrew, APT, DNF, Zypper, APK and pkg. A manager that needs root runs through `sudo` or `doas`. The package repository decides the latest version. Scoop and Nix installs print the command to run.
- **Loading.** Tables and lists glided to their height when their data arrived, instead of jumping from the skeleton. Sections that load later slid into the page. The plugin tabs showed placeholder rows instead of a spinner.
- **Plugin removal.** Deleting a plugin left its providers and credentials in the database. The router kept resolving them and logged `no plugin registered for type key` errors. Deleting a plugin now deletes them, and so does an update that drops a type. Startup deleted the providers that earlier removals left behind.
- **Token rules.** A provider delete left the token's allowed models of that provider. They now go with the provider.
- **Database Doctor.** The Doctor card and the `doctor` command were removed. The router keeps its data consistent itself. Providers the Doctor had disabled were enabled again.
- **Backups.** Six separate exports were replaced by one backup file. An export takes everything or chosen sections, and a provider's export carries its plugin and proxy pool. Secrets are encrypted with the router key or a password, written as plain text, or left out. An import shows what it will add, change and remove before it writes. It restores in dependency order, so plugins no longer have to be imported first. Merge keeps the rest, Restore replaces the chosen sections. A provider's page exports that provider.
- **Duplicate credentials on import.** Importing the same file twice added every credential again. Credentials, providers, virtual models and tokens now keep their identifiers, and a credential with the same data lands on the stored one. Imported tokens keep their secrets: clients no longer get 401 after a restore. Disabled credentials stayed disabled, and their order came back.
- **Backup coverage.** The Docker connection, registry logins, router settings and the provider switches for virtual models were not exported. They are now part of a backup.
- **Backup files.** Files of the former per-section exports no longer import. Export a new backup.
- **Model automation.** Auto-sync models and Disable failing models are on by default. A provider that never stored a value now reads both as on. A stored off stays off.

## Done (2026-11-24, v0.12.4)

- **Docker plugin reinstall.** Deleting and reinstalling a Docker plugin raced the container removal against the new version. `initialize` and the first job run failed with Docker 409 errors. Lifecycle hooks of one plugin ran in launch order, and Docker calls from handlers and jobs waited for a pending teardown. Plugin-wide removal and stop no longer overlapped container operations.
- **Stale gateway network.** A network removed under a stopped gateway left the gateway unable to start: every request failed with `network <id> not found` until the container was removed by hand. A stopped gateway or plugin container that holds an endpoint of a removed network is now replaced on the next ensure.
- **Doctor disable.** A provider the doctor disabled for a missing backend stayed disabled after the plugin was installed. Installing or enabling the plugin now enables it again. Admin disables stay.

## Done (2026-11-23, v0.12.3)

- **`passwd` command.** `set-dashboard-password` was renamed to `passwd`. The old name was gone.
- **Mobile layout.** The footer hid the router version on phones. Provider cards dropped the credential and model counts on phones. Plugin cards kept their actions on the title row. The Docker card tested the connection with an icon next to its status, and the registry list showed nothing when empty.
- **Upload button.** The plugin upload button kept its label after a pick.
- **Secret fields.** Browsers autofilled the saved dashboard password only on the login page. Credential, registry, SSH and password-change fields stayed empty and showed one reveal button.
- **Registry logins.** The Add button opened a modal with the registry fields.
- **Metrics.** The Overview cards came before the filters. Jump To Latest floated over the bottom of the log table and no longer moved the table.
- **Toasts.** A toast no longer showed a scrollbar next to its text.

## Done (2026-11-23, v0.12.2)

- **Faster releases.** The release workflow built each platform in its own job, all at once. `make build` built several platforms in parallel: `BUILD_WORKERS` set how many, one per CPU by default.
- **Static Linux binaries.** Release and install builds ran with cgo off on every platform. Native builds linked no libc, so they ran on glibc and musl systems alike.
- **Docker setup in WSL.** The Docker wizard listed the WSL distros of the PC and set up Docker in the chosen one: a service that started with the distro and listened on 127.0.0.1:2375. It turned systemd on when it was off. The manual `dockerd` command was gone. WSL support was built only into Windows binaries. Other platforms offered no WSL option, had no WSL routes, and a stored `tcp://127.0.0.1:2375` opened as plain TCP there. The connection view returned `connection_kinds` instead of `router_os`.
- **WSL distro kept running.** WSL stopped an idle distro, and its Docker with it, even while dockerd ran. The router kept the distro of a WSL setup running while it ran, and started it at launch. The Settings card named the distro.
- **Docker on this machine.** On Linux and macOS the wizard found the local Docker sockets itself: `DOCKER_HOST`, Docker contexts (Docker Desktop, OrbStack, Colima, Rancher Desktop), system and rootless Docker, and Podman. It showed which ones answered. For a socket without access or a stopped daemon it named the router user and showed the command that fixed it. The manual socket field became an optional path check. FreeBSD routers no longer offered a local Docker option. The wizard listed the local option first, then SSH, then TLS.
- **Cross-platform vet.** `make go-vet VET_GOOS=linux` checked the files of another platform's build.

## Done (2026-11-23, v0.12.1)

- **Daemon on Windows.** `daemon start|stop|restart|status` ran on Windows. The server ran with a hidden console of its own. `daemon stop` set a named stop event of the server process in place of SIGTERM, so the shutdown stayed graceful. A server that did not exit in time was ended with TerminateProcess.
- **Stop during startup.** `serve` accepted stop requests from process start. A request during initialization no longer killed the process mid-migration: the server finished starting, then shut down.
- **Package installs.** With no `.env` of the user's own, llm-router read the system file of a package install: `/etc/llm-router/.env` on Linux, `/usr/local/etc/llm-router/.env` on FreeBSD. Root ran commands as the owner of that file, so `sudo llm-router set-dashboard-password` configured the service. `update` refused to replace a binary installed by a package manager and named the manager to use.
- **Daemon commands control the package service.** With sudo on a package install, `daemon start`, `stop`, `restart` and `status` went through systemd, OpenRC or FreeBSD rc.d. New `daemon enable` and `daemon disable` switched the start at boot; `--now` also started or stopped the service. `status` showed whether the service starts at boot.
- **Daemon start aborts cleanly.** `daemon start` printed a waiting line after 2 seconds. Ctrl+C during the wait stopped the starting server and reported `start aborted`; a second Ctrl+C killed it. A child that took no lock within 20 seconds was stopped too. Before, both cases left a server running behind a silent or failed start.

## Done (2026-11-23, v0.12.0)

- **Docker for plugins (plugin API 1.8).** `--- @require_api docker` gave a plugin `llm_router.docker`: `ensure`, `compose` (Lua table or compose YAML subset), `start`, `stop`, `remove`, `status`, `list`, `logs`, `wait`, `exec` and `open_http`. `@docker.image` and `@docker.build` declared what may run; `@docker.memory_limit_mb`, `cpu_limit`, `pids_limit`, `container_limit`, `gpu_limit` and `shm_limit_mb` bounded it.
- **Docker host setup.** A wizard set up the Docker host: another machine over SSH, this machine, the Docker API over TLS, or WSL on this PC. It checked the SSH host key fingerprint, then saved and tested the connection. A failed test named the stage that broke (connect, host key, login, Docker socket, TLS, daemon) and what to fix. The Settings card showed the connection state, advanced options and registry logins. Secrets were sealed like credentials. The router spoke the Engine API itself, without the Docker CLI.
- **Containers on the provider page.** Providers of Docker plugins got a Docker section: a table of containers and preparing images, with the plugin permissions behind an info button. Images showed progress (source download, image download, build step). Containers had start, stop, restart, delete and a logs window that followed new output. While the image built or the container started, the model list showed that progress instead of an error and loaded once the container was ready.
- **Permissions approved on install.** The install and update popovers listed the network hosts and, for Docker plugins, the container limits. Uploading a plugin file showed the same review before installing. Dashboard installs passed the reviewed permissions digest, and a file requesting other permissions was refused. Update all installed only updates that kept the permissions. API installs, such as `make upload-plugins`, needed no review. Plugin and store views returned `permissions` instead of `allow_hosts`, `unsafe` and `required_apis`. `POST /dashboard/plugins/preview-file` read an upload without installing it.
- **Docker plugins need a Docker host.** A Docker plugin installed disabled while no Docker host was configured. Enabling it opened the Docker setup first. Removing the Docker host disabled these plugins.
- **Contained egress.** Plugin containers ran on internal networks. A router gateway per plugin forwarded only to the plugin's `@allow_host` list and to public addresses. Refused hosts logged `code=docker_egress_blocked`.
- **Lifecycle.** Deleting a plugin removed its containers, networks, volumes and built images. Disabling it stopped its containers. Router shutdown stopped every plugin container. An hourly sweep removed objects of plugins gone.
- **Plugin rollback removed.** The dashboard offered no way to reach it. `POST /dashboard/plugins/{id}/rollback`, `history_count` and the stored previous versions were removed. An update replaced the plugin without keeping the old source.
- **Virtual models on every endpoint.** Virtual models served transcription, translation, speech, images, embeddings, moderations and videos, not only chat. Members fell through in list order. Before, the provider STT, TTS, Images, Embeddings and Videos virtual models answered `endpoint_not_supported`.
- **Dashboard polish.** The bulk action bar of a provider's models hid when no model was selected. The Real / Virtual picker sat next to All / Enabled / Disabled. Proxies opened on Custom pools while the auto pool was off.
- Storage: tables `docker_connections` and `docker_registry_credentials` (migration 12). Migration 13 dropped `plugin_versions`.

## Done (2026-11-22, v0.11.4)

- **One models page.** Real and virtual models moved to the Models page. The Virtual models page and its sidebar entry were removed, and `#/virtual` opened Models.
- **Models page filters.** All / Enabled / Disabled and Real / Virtual pickers sat over the search field. The browser remembered both. A first visit showed enabled real models.
- **Models page actions.** New model moved to the page header. Real models got an enable switch. Virtual models kept clone, edit, delete and their switch.
- **Disabled models listed.** `GET /dashboard/models/available?include_disabled=true` also returned disabled models, marked `disabled`. The Models page showed them dimmed.
- **Provider virtual models switch.** A switch in a provider's Virtual models block turned all its virtual models off or on. Off deleted them and kept which were enabled. On rebuilt them in that state. API: `GET`/`PUT /dashboard/providers/{id}/virtual-models/settings`. Storage: table `provider_virtual_settings` (migration 10).
- **Provider list.** The Models column was left-aligned and counted enabled models only. `/dashboard/providers/stats` returned `enabled_model_count` instead of `model_count`. A failing read returned an error instead of a zero.
- **Plugin contract.** `docs/PLUGIN-API.md` opened with what llm-router is, how a request reaches a plugin, a complete quickstart plugin and the development loop. Tests failed when a sandbox function or handler slot was missing from it, or when the quickstart stopped installing.
- **Shorter texts.** UI hints and messages lost internal details. Provider virtual models were described as "Fall-through across <provider> <endpoint> models." Migration 11 rewrote stored descriptions in the old form.

## Done (2026-11-22, v0.11.3)

- **Metrics range from activity** — the overview opened on the shortest range (last hour, 1, 7, 28 or 90 days) holding the last request, and picked again on a provider or model change until a range was chosen by hand. `GET /dashboard/metrics/last-activity` returned the start of the newest bucket with requests.
- **Proxy pools and discovered proxies apart** — data management split the `proxy` subsystem into `proxy_pools` (pools, switches, check cap) and `proxies` (discovered proxies), each with its own export, import and clear. A file from the former combined export imported into either.
- **Toggle labels name the state** — the provider header button read "Enabled" or "Disabled" instead of "Enable provider" for both states; provider, credential, model and virtual model switches were labelled "Enabled".
- **Large model lists** — the models page, provider models and the token wizard rendered only the rows in view, so 500+ models no longer froze the dashboard; long names truncated. Model search stopped re-normalizing every model per keystroke.
- A provider whose model overrides failed to load was logged instead of skipped without a trace in the available models list.
- **FUI 2.2.7** — the peak chart tip was no longer cut off by the card: it floated over the page and stayed inside the window.
- `make publish` let ssh ask for the key passphrase and printed git's own error; before, `git fetch` failed with no cause shown.

## Done (2026-11-13, v0.11.2)

- **FUI 2.2.6** — segmented pickers no longer launched the selection pill from the left edge when the selected label was the longer one: selection recoloured the label instead of bolding it, so segments kept their width. Separators stayed drawn under the pill; the pill's width settled at 75% of its slide.

## Done (2026-11-13, v0.11.1)

- **Plugin icons** — plugin cards (installed and catalog) showed the plugin's icon left of the title and description. Proxy sources accepted `icon` like providers (plugin API 1.7); the limit rose from 32 KiB to 64 KiB for `data:image/` values.
- **Subsystem fallback** — a plugin without an icon, or whose image failed to load, showed the icon of its subsystem: `cloud` for providers, `vpn_lock` for proxy sources, `extension` when unknown. The provider list used `cloud` the same way instead of the broken image placeholder.
- **Catalog descriptions** — the catalog ran the dry-run of uninstalled files to read their subsystems and icon. The dry-run stopped after 5 seconds; before, a plugin looping at top level hung install.
- **Virtual model grant covers members** — a token allowing only a virtual model failed every request: each member was checked against the token's own provider and model rules. Members reached through an allowed virtual model passed, with every credential of a member provider the token does not allow; direct member calls stayed denied.
- **Plugin tabs kept mounted** — switching between installed and catalog no longer rebuilt the lists and reloaded the icons.
- **Provider icon from the plugin type** — seeded providers kept a copy of the plugin icon that never followed plugin updates. The copy was cleared (migration 9) and the icon resolved from the plugin type at read time; a provider's own icon still wins.

## Done (2026-11-12, v0.11)

- **Provider models: selection and bulk actions** — every row got a checkbox; the first pick opened a bar pinned to the bottom of the list (count, select all / none, enable, disable, test) that closed only by its close button.
- **Provider models: status, filters, sorting** — a status column kept each model's last check (latency or failure reason, and when) in the browser; modality and capability filter chips, counts on the all/enabled/disabled filter, the search field right over the table; columns sorted instead of rows dragged (the drag order was never saved); context and output limits on one line.
- **One report per model check** — a single model, the picked models or all of them each ended in one localized toast with the totals (and how many were disabled), instead of one English toast per model.
- **Fewer toasts** — plugin enable/disable, provider enable/disable, successful key unpark, provider settings save, proxy check limit save and password change no longer toasted; plugin update toasts were localized.
- **Naming a key on add** — the add-credential dialog took a name; device-login flows named the new key right after login. Schema sections drew as a heading with their links as buttons, not as a card inside the dialog.
- **No discovery without a key** — a plugin that declares a credential schema was not called while its provider had no credential; the model list stayed empty ("No models"), a list cached earlier included.
- **Health checks through the proxy pool** — `check_health` got the provider config in `ctx`, so key checks use the provider's selected pool; before, they always went direct.
- **Provider virtual models start disabled** — new provider-wide fall-through models are created off; enabling them is the admin's call.
- **Background brightness** — Settings gained darker / normal / lighter surfaces (default normal, one step lighter than before).
- Virtual model editor listed models as `provider/model` and grouped modality, capability and limit chips; section headings showed counts on the title line; plugin docs were synced with the code.

## Done (2026-11-12, v0.10.1)

- **Input modality gate** — chat requests carrying image (`image_url`) or audio (`input_audio`) parts answered 400 before the plugin ran when the model card lists input modalities without that one, as file parts already did; before, the request reached the upstream and came back with its own unclear error.
- **Readable model list errors** — the provider page and «Import from /models» showed the plugin's message under «Could not fetch the model list» instead of the Go wrapping chain (`provider "x" discovery: provider error (401): ...`); a failed import kept the cached list on screen and said why, where before it failed silently.
- **Credential label for plugins** — `credentials.list()`, `credentials.get()` and health checks handed plugins the key's dashboard `label` next to `id` and `data`, so plugin errors name the key they mean.
- **Proxy page** — the subsystem switch moved into the header as a power button; with proxies off the page showed only that switch and a placeholder. Two tabs replaced three: Auto pool (its switch, statistics, sources, lanes, working proxies; hidden while the pool is off) and Custom pools; old `#/proxy/status` and `#/proxy/sources` links opened Auto pool. The switches no longer toasted «saved».
- **Logs on phones** — range, severity, the key filter builder and top values moved into a Filters modal on narrow screens; the page kept live, search, the active filter chips and the table.
- **FUI 2.2.5** — columns of bounded height no longer squashed their rows over each other (logs on short screens), and a segmented picker's hidden measuring copy no longer widened the page's scroll area.
- **`make restart`** — restarted the whole dev stack (stop + start); before, a live frontend was kept and kept serving the dependencies it loaded at its own start.

## Done (2026-11-12, v0.10)

- **File attachments** — chat completions accepted `{"type":"file","file":{"file_data","filename"}}` parts, any number per message; before, file parts were dropped while the request was parsed and the model never saw them. Responses carried `input_file` and `input_image` blocks (images were dropped too), and Messages carried `document` blocks with `base64` or `text` sources. `file_id`, `input_file` URLs and url document sources answered 400; a model whose card lists input modalities without `file` answered 400 before the plugin ran.
- **Larger request bodies** — the JSON body cap rose from 8 MiB to 32 MiB for inline base64 attachments.
- **Thinking budget flag** — model cards carried `reasoning.supports_max_tokens` (the OpenRouter field), folded across virtual-model members.
- Fixed Messages user turns that dropped the text written after the last image block.

## Done (2026-11-12, v0.9)

- **Provider purge keeps the provider** — purging a plugin-backed provider in data management removed its settings, credentials and model data and created its default row again at once; before, the provider left the list until a restart or a plugin reinstall. Clearing the providers subsystem restores the plugin and virtual default rows the same way. A custom provider still leaves with its data.
- **Dashboard opens without a second page load** — the login form and the dashboard switched in place; before, an open of `/` without a session, an open of another path with a session, a login and a logout each loaded the document again. A failed `status` request shows its error on the start screen instead of the login form.

## Done (2026-11-06, v0.8.3)

- **Darker shell** — the dashboard shell sits two surface levels lower (sidebar -2, content column -1, cards 0); modals stand on the content column level, so cards inside a modal are lighter than the modal (FUI 2.2.4).

## Done (2026-11-06, v0.8.2)

- **Data management polish** — the group header stands one level above the subsystem rows; "clear all data" is a prominent red button with text; trash buttons are red; the proxy row keeps its actions in line with the collapsible rows.
- **Dashboard on FUI 2.2.3** — buttons with an icon pad both sides equally; table headers keep the table's corners in every shape.

## Done (2026-11-06, v0.8.1)

- **Footer** — the dashboard shows `LLM Router <version>`, a GitHub link and the API address (`<origin>/v1`, copyable); the authenticated `status` answer carries `version`.
- **Logs as a lazy table** — newest first, a coloured square per level, the table fills the rest of the page and only its body scrolls; new events wait while the list is scrolled down.
- **Settings** — Appearance card (language, theme as a segmented picker, accent with custom colours, widget shape), applied and saved at once; the instance card and the save button are gone; password fields are large.
- **Data management** — one titled list of subsystem cards with icon-only import / export / clear and "clear all data"; providers, virtual models, plugins and tokens expand into per-item exports. Providers and virtual models import one item or the whole set. Plugins export and import as a zip (`plugins.json` plus one `.lua` per plugin); a single plugin downloads as its `.lua` (`GET /plugins/{id}/source`).
- **Dashboard on FUI 2.2.1** — CardGroup, tinted header actions, capsule containers with rounded corners, text buttons hover in the accent wash.

## Done (2026-11-06, v0.8)

- **Dashboard password, no accounts** — the dashboard has one operator: login asks for the password only. Migration 8 (`dashboard_password`) moved one hash out of `admin_users` (the `admin` account, else the oldest) into a single-row table, then dropped `admin_users` and the `bootstrapped` flag; cache migration 2 recreated sessions without a username, so existing dashboard sessions ended once. `set-dashboard-password` is the only way to set the first password and `serve` refuses to start without one; the first-run Bootstrap page and the login list are gone. Login failures lock out per client address (socket peer only). A session lives 8 hours, or 30 days with `remember_me`, and slides while in use; a password change keeps sessions.
- **Dashboard on FUI 2.1** — cards (`Card`) replaced GroupBox and DisclosureGroup; controls, text centring, surfaces and shadows follow the new FUI.

## Done (2026-11-06, v0.7)

- **Daemon stop waits for exit** — `daemon stop`, `daemon restart` and `update` waited up to 5 minutes for the instance lock to drop instead of 30 seconds, printed a waiting line after 2 seconds, then sent SIGKILL and waited 10 more seconds. A graceful shutdown runs plugin hooks, listener and events drains and a vacuum, which outlasted the old bound.
- **Update keeps the daemon** — `update` replaced the binary only after the daemon exited. A daemon that did not stop left the old binary in place with `the binary is not replaced`; before, the staged binary was dropped after SIGTERM and the daemon was not started again. A failed backup or swap started the old binary again and reported a failed restart.
- **Ready mark in the instance lock** — `serve` bound its listeners synchronously and then recorded `ready` in the lock record. `daemon start` waited 20 seconds for the lock and up to 2 minutes for the mark instead of polling HTTP, so a listener bound to another address, TLS or a firewall no longer failed the start. A server that held the lock without the mark yet counted as started and printed its log path.

## Done (2026-11-05, v0.6.9)

- **Outbound address policy** — the new `internal/netguard` package owned the public-address rule (loopback, private, link-local, CGNAT, multicast, reserved, NAT64, 6to4 and local hostnames blocked). The plugin HTTP client, the JSON `input_audio` URL download and the proxy feed bridge used it.
- **Transcription URL audio** — `/v1/audio/transcriptions` and `/v1/audio/translations` downloaded `input_audio.data` URLs only after the token rules allowed the model, through the netguard client, and answered one generic download error instead of upstream status or connection details.
- **Plugin `proxy_url` admission** — `client:request` / `client:stream` accepted only proxy URLs served by `proxies.query` / `proxies.require` in the same execution or held by a router pool (free pool cache, custom pool entry); any other value raised `request blocked`.
- **Proxy feed candidates** — candidates on non-public hosts were rejected at the feed bridge and import.
- **Streams commit on the first byte** — `httpkit.StreamWriter` sent status 200 and SSE headers with the first byte and flushed every write. Failures before any output answered with their real status, JSON envelope and `Retry-After`; mid-stream errors rendered `WireMessage` only. Streamed requests recorded token usage from the last `usage` frame.
- **Responses name the answering model** — chat (unary and stream), legacy completions, Anthropic messages and complete, Responses objects and embeddings carried the routed `<provider>/<model>` of the model that answered, overwriting whatever the backend reported. A virtual request reported the member that answered, and metrics counted it against that member.
- Removed the `*WithProxy` router variants and their always-empty proxy value.
- **Token rules for virtual members** — every virtual-model member checked the outer token's provider and model rules; a denied member failed over like an unavailable one.
- **Credentials encrypted at rest** — `credentials.data` was sealed with AES-256-GCM (`internal/credentialcipher`, serializer `credential_cipher`). The key came from `CREDENTIALS_KEY` (base64, 32 bytes) or `CREDENTIALS_KEY_FILE` (default `~/.config/llm-router/credentials.key`, created with mode 0600 on first start). Migration 7 `encrypt_credentials` sealed existing rows; a missing key failed startup.
- **Listener hardening** — both listeners set `ReadHeaderTimeout` and `IdleTimeout`; the admin listener answered 421 to any `Host` other than its loopback address; public responses carried `X-Frame-Options`, `X-Content-Type-Options`, `Referrer-Policy` and a framing CSP.
- **Login hardening** — failed logins locked out per client address and username after five failures (doubling up to 15 minutes, `429` with `Retry-After`); a missing account cost the same bcrypt time as a wrong password; session cookies set `Secure` behind TLS; bootstrap on a bootstrapped instance answered `409`.
- The bootstrap flag was cached once true; maintenance removed expired sessions hourly; a credential storage failure no longer read as `no_credential`; per-request routing logs moved to `debug`.
- Removed dead code: `/dashboard/agents*` aliases, the legacy `{name, base_url}` provider bodies, the `*Routed` plugin call variants and their always-empty route value, the `allowAnonymous` auth parameter, `admin.DeleteUser`, the `agents/` virtual guard and the `i18n/*.orig` files. Healthcheck and dashboard logs used `cred_id` instead of `credential_id`.

## Done (2026-11-03, v0.6.6)

- **Plugin sources are interchangeable** — plugin identity no longer embeds the installation source. The record id is now `Author Name/Plugin Name` sanitized from the `@plugin` and `@author` manifest tags (`luaplugin.BuildID`), replacing the previous store-qualified (`<repo>/<author>/<basename>`) and manual (`manual/<author>/<slug>`) ids: installing the same plugin from store A, store B, or a file upload id-overrides the previous installation and pushes it to rollback history. `@plugin` and `@author` now reject `/` so the identity string stays unambiguous.
- **Migration 6 `plugin_identity`** rebuilds existing plugin ids to the author/plugin form, moving `plugin_allow_hosts`, `plugin_versions` and `plugin_storage` rows along; collisions keep the most recently updated row. The `plugin_identity_migration` table maps old to new ids.
- Origin columns stay as provenance records only (`Origin.Manual`, `Origin.RepoID`, `Origin.Path`): they no longer contribute to identity.

## Done (2026-11-01, v0.6.4)

- Fixed remaining OpenRouter probe inconclusive cases: alias model names (`~anthropic/claude-haiku-latest`) now validate with `~` in `safe_model_name`; speech probes resolve a real supported voice from `supported_voices` in the speech-filtered model list and walk `response_format` options (omit, `mp3`, `pcm`) because providers differ (HeyGen pcm-only, MiniMax mp3-only, ElevenLabs voice-required). Video models now probe as `video` endpoint instead of falling through to `chat`. Bumped the plugin to `@version 1.1.0`.
- Dashboard "Test all models" skips video and image endpoints to avoid priced media generations during bulk checks; single-model tests still probe them.

## Done (2026-10-31, v0.6.3)

- Reworked OpenRouter `check_model` into a real availability probe: after the cheap endpoints listing rules out a missing model or an endpoint modality mismatch, a minimal generation runs on every available credential until one succeeds (`chat` and `vision` one-word prompts, one embedding string, one speech word, one second of silence for transcription, one image prompt, one video job submission). Verdicts: a real generation makes the model `healthy`; any 429 or every credential answering 402 makes it `quota_exceeded`; provider-side failures (wrapped "Provider returned error" raws, generation 404, 5xx) make it `unhealthy`; probes never park, bench, or disable, and a rejected key only skips its credential. Bumped the plugin to `@version 1.0.3`.
- OpenRouter account-affordability 402s ("requires more credits, or fewer max_tokens") no longer park the credential: the attempt skips to the next key, and unary and streaming chat retry once with `max_tokens` clamped to the affordable token count when the caller sent none. Plain balance shortfalls keep parking.
- OpenRouter provider-wrapped failures ("Provider returned error") now surface the provider's own error text from `error.metadata.raw` instead of the opaque wrapper, never bench or park the key on the wrapped status, and log the provider name as `detail`.
- Documented the current `check_model` generation-probe semantics in `docs/PLUGIN-API.md`.

## Done (2026-10-31, v0.6.3)

- OpenRouter model probes now report a model with no operational provider endpoint as unavailable (`unhealthy`) instead of inconclusive. The dashboard toast shows "model unavailable", the failure carries the `model_unavailable` code, and the disable-failed-models toggle applies. Probe-infrastructure failures (transport error, unparsable listing, no usable credential) and capability mismatches stay inconclusive. Bumped the plugin to `@version 1.0.2`.
- Localized the "model unavailable" probe summary (`models.summary.unavailable`).

## Done (2026-10-21, v0.4.3)

- Replaced the flag-only CLI with commands: `serve`, `daemon start|stop|restart|status`, `logs`, `config` (menu, `init`, `get`, `set`, `unset`, `list`), `set-dashboard-password`, `status`, `doctor`, `update`, `version`, `help`. Running the binary without a command prints the help; systemd units and containers run `llm-router serve`.
- Removed `--generate-config`, `--bootstrap`, `--create-login`, `--list-login`, `--remove-login`, `--reset-login` and `-v`. The dashboard has one user, `admin`; `set-dashboard-password` creates it on first use and changes its password without a restart. `--password-stdin`, `--generate` and `--if-absent` cover scripts and entrypoints.
- Added a per-database instance lock (`<DB_PATH>.lock`): a second `serve`, `daemon start`, `doctor` or `update` on the same database fails with the holder's pid. `daemon stop` and `status` find any instance through the lock, including one started with `serve`.
- `logs` reads the events database read-only, so it works without a running server and from any terminal.
- `update` installs the latest GitHub release after a checksum check, keeps the old binary as `llm-router.prev`, copies the database to `<database>.pre-update.bak` and restarts a background server.
- Command line output is localized in Russian and English (`internal/i18n`): help, errors, prompts and status labels. The language comes from `LLM_ROUTER_LANG`, `LC_ALL`, `LC_MESSAGES`, `LANG` or the Windows user locale, and falls back to English. Event messages, `--json`, config values, command and flag names stay English.
- The release template and `config` no longer include `ADMIN_PORT`; the loopback admin listener stays a dev-only setting of `make start`.

## Done (2026-10-20, v0.4.3)

- Fixed the dashboard metrics page flashing every 30 seconds: a background refresh set `loading` and replaced every card and chart with the loading text. Only the first load and a filter change show the loading state now. Responses to superseded requests are dropped, and a hidden tab no longer polls.
- Fixed provider page reloads on unrelated changes: the provider detail effect and the models section effect tracked the provider object, so every config toggle reloaded capabilities, credentials, proxy pools and the model list, and reset unsaved settings and proxy form edits. Both effects depend on the provider id only.
- Fixed out-of-order proxy status responses overwriting newer ones; the proxy page no longer polls in a hidden tab.
- Moved page header actions to the FUI app bar data model: pages pass `actions` and `primary` as data to `<Header>` instead of `ToolbarItem` snippets (providers, provider detail, virtual models, proxy, tokens). Provider deletion confirms through `modal.confirm` instead of an anchored popover, and the proxy narrow-width actions menu is the app bar's own overflow menu.
- Migrated the dashboard to FUI 0.3.0: one size scale (`xs` to `2xl`), `tint` and `foregroundStyle` instead of `tone`, `buttonStyle` and `role` on buttons, `Picker` replacing `Select`, renamed widgets (`Toggle`, `TextField`, `TextEditor`, `ContentUnavailable`, `LabeledContent`, `DisclosureGroup`, `GroupBox`), `halign` and `valign` on stacks. Plugin UI schema values (`error`, `primary`, `secondary`, `danger`) are unchanged and mapped in `DynamicForm`.

## Done (2026-10-18, v0.4.3)

- Corrected `docs/PLUGIN-API.md` against the code: response body cap is 32 MiB; job `ctx` carries `run_reason` and no `reason`; `check_health` runs from explicit probes only; `MarkDead` reason mapping (dead versus suspect); `http_client` timeout covers the response body; proxied requests check hostnames only.
- Documented `proxies.query` returning an empty array for direct, the full `proxies.require` result table including `direct=true` when the router proxy switches are off, `ErrDemandLimit` and custom-pool country handling.
- Added the `Provider proxy configuration` section (`proxy.pool`, `disable_failed_credentials`, `proxy_enabled`, `proxy_pool_enabled`, plugin flow) and fixed the worked example to acquire proxies through `proxies.require`.
- Removed the version history table from `docs/PLUGIN-API.md` and the history-row rules from `AGENTS.md`: the contract doc describes the current contract only.
- Fixed `complete_stream` emulation: a plugin without the handler now streams through `complete` as one chunk plus `[DONE]` instead of failing with handler-not-found.
- Fixed `proxies.require` with the router proxy switches off: a non-empty pool returns `nil, "disabled"` under `fallback="fail"` (was `direct=true`) and `direct=true` under `fallback="direct"`.
- Manifest parsing now rejects an empty `@plugin` or `@author` value.

## Done (2026-10-17, v0.4)

- Reworked the dashboard proxy page and its controls. A new `proxy_max_checks` router setting (migration 4, `0`-`2000`, `0` keeps the adaptive AIMD range) caps parallel proxy checks: a positive value becomes the upper bound of the adaptive range, applied at startup and on `PUT /dashboard/config`; a write that omits the field keeps the stored value. Added `POST /api/llm-router/dashboard/proxy/force-foreground` and `forced_foreground` in the proxy status: it runs candidate checks at foreground speed until the candidate queue is drained (needs `proxypool` `ForceForeground`). The page header carries refresh, speed-up and recheck-banned actions that fold into icons and then into the menu as the width shrinks; the recheck section, the mode block and the per-source reason line and key are gone, and ban reasons use localized names.

## Done (2026-10-14, v0.4)

- Fixed the Responses path so multi-turn tool use survives: `ToChat` now converts function call and function call output items into assistant tool calls and tool turns, keeps assistant text as `assistant` (it was relabeled `user`), and maps `developer` turns to `system`. Chat-to-response output now carries `call_id` and `arguments` on function calls and `content` output_text parts on messages, and the streamed `/v1/responses` events follow the Responses schema (typed payloads, output item open/delta/done for messages and function calls, `response.completed`). Previously the stream sent only text deltas without a `type` field, so function calls never reached a streaming client. The converter lives in `internal/models/responses_convert.go`; `previous_response_id` history is still not loaded.
- Added the three-harness validation: `make harness HARNESS=claude|codex|opencode` drives Claude Code, Codex CLI and OpenCode through three resumed phases against the router, with the deterministic `harness-mock` plugin (`test/harness/plugins/harness-mock.lua`) answering each phase, then checks the marker files and the plugin's phase events. The workflow `.github/workflows/harness.yml` runs one matrix job per harness plus driver and plugin tests.

- Split the push validation workflow into milestone jobs (`setup`, `static`, `test`, `race`, `frontend`) with parallel fan-out after `setup` (`race` still waits for `test`): `setup` ran `make init` once and shared the generated files as an artifact, every job carried a timeout with a step-summary milestone line, rapid pushes cancelled superseded runs, and triggers covered pushes, pull requests and manual runs. Bun dependencies cached on `web/bun.lock` plus `web/package.json`.

- Fixed `~`-backslash expansion on non-Windows systems: `expandTildePath` normalized `\` to `/` in the remainder before joining, so `~\data\db.sqlite3` resolved identically on every OS. Applied the fix in both mirrors (`internal/config/expand.go`, `scripts/shared/expand.go`); the Linux-only `TestExpandPath/tildeBackslash` CI failure passed.

- Added push validation workflow (`.github/workflows/validate.yml`): every push ran `make init`, `make go-vet`, `make go-fmt-check`, `make sql-policy`, `make go-test`, `make go-test-race` and `make check-frontend` in order in one sequential job on `ubuntu-latest` with Go `1.27.1` and Bun latest.

- Added operator-owned plugin disable state: the `plugins` table gained a persisted `disabled` flag (migration 3 `plugin_disabled`), reinstalls and rollbacks preserved it, and the type registry served enabled types only. Disabled types failed `Lookup` with `ErrPluginDisabled`, the router denied them with `provider_disabled`, proxy feeds and startup/shutdown hooks skipped them, and doctor stopped reporting them as missing backends. `PUT /dashboard/plugins/{id}` flipped the flag with `deinitialize` reason `disable` and `initialize` reason `enable`; the dashboard toggle called it and survived reloads.

- Closed plugin API enforcement gaps beyond install: rollback rejected a previous version with a mismatched `@plugin_api` major (`too_new`/`too_old`) without writing, and the startup registry skipped incompatible rows with a warning while keeping them inventoried, so newer-major plugins never activated under an older router.

- Moved model health checks into plugin responsibility with a new `check_model` handler (contract 1.5): plugins received `(ctx, model_ref)` with full model, bare name and open endpoint and returned `{status, message?, response?}` (`healthy`/`quota_exceeded`/`unhealthy`/`unknown`); the router resolved, timed, measured latency and mapped verdicts only, and reported `unsupported` for missing handlers and Go backends with no live request.
- Deleted hardcoded router probes (`TestVision`, `TestSpeech`, `TestTranscribe`, `TestImageGeneration`, `TestEmbeddings`, `ProbeCapabilities`, WAV/PNG builders, quota/summary mappers) and the `POST /dashboard/models/capabilities` endpoint; the dashboard model test passed the endpoint through verbatim and the model list stayed the single capability source.

- Standardized backend logging across all services: severity tiers covered debug, info, warn, error and fatal with critical aliasing fatal, messages used one stable Sentence-case sentence per site with facts in snake_case keys, and the vocabulary extended to provider_id, token_id, plugin_id, job, operation, attempt, latency_ms and proxy_url.
- Covered previously silent systems including router decisions and credential gates, upstream HTTP requests, token and admin mutations, compat stores, plugin repository, data management, doctor, proxy selection and dashboard plus v1 handlers; wired missing service loggers in the server and dashboard params.
- Updated the plugin logging contract to 1.4 with the extended tiers and vocabulary, accepted critical in llm_router.log, and fixed stale version references.

- Added `make install` (human-only): built the host release binary through the same frontend and version pipeline as `make build` via shared release helpers, placed `llm-router` into `~/.local/bin` replacing any previous install, and refused when the installed app was running. Unix installs warned with shell setup steps when the directory missed `PATH` without editing shell files; Windows registered the per-user `PATH` once when missing.

- Moved default paths to XDG directories with dev/prod separation: configuration (`.env` prod, `.env.dev` dev) lived under `XDG_CONFIG_HOME/llm-router`, the database (`llm-router.sqlite3` prod, `llm-router.dev.sqlite3` dev) under `XDG_DATA_HOME/llm-router`, the cache (`llm-router.cache.sqlite3` prod, `llm-router.cache.dev.sqlite3` dev) under `XDG_CACHE_HOME/llm-router`, and events plus pidfile plus frontend log under `XDG_STATE_HOME/llm-router`. Bases fell back to `~/.config`, `~/.local/share`, `~/.cache`, `~/.local/state` on every OS. Removed `DEV_DB`/`DEV_CACHE`/`DEV_EVENTS`; `make start` injected the dev files through `DB_PATH`/`CACHE_PATH`/`EVENTS_PATH`/`ENV_FILE`/`PID_FILE`.
- Made directory creation managed-only: missing managed XDG parents were created, missing custom parents failed startup with `ErrParentMissing` instead of creating stray trees. The storage layer stopped creating directories and required parents.

- Made the event system honor `LOG_LEVEL`: the logging handler dropped records below the configured level before persistence and display, and plugin `appendLog` dropped severities below the server-wired minimum, so debug events no longer landed in the events database at higher levels.

- Expanded file paths from the environment (`DB_PATH`/`DEV_DB`, `CACHE_PATH`/`DEV_CACHE`, `EVENTS_PATH`/`DEV_EVENTS`, `ENV_FILE`, `--generate-config` target, dev `PID_FILE`): a leading `~`, `~/` and `~\` resolved to the home directory on every OS, `%NAME%` and `$VAR`/`${VAR}` resolved on every OS, then the result cleaned. A tilde elsewhere stayed literal and `~other/...` failed startup instead of creating a literal `~` directory.

- Added interactive admin login flags: `--bootstrap` created the initial login and marked the instance bootstrapped (refused when already bootstrapped), `--create-login` added accounts to a bootstrapped instance, `--list-login` printed one username per line, `--remove-login` deleted an account after `[y/N]` confirmation (refused the last account, cleared its sessions), and `--reset-login` stored a new password without asking the current one. All five required a terminal, opened SQLite without serving traffic, re-prompted on validation failures, and exited after acting; only one login flag applied per invocation.
- Extended the admin service with `ListLogins` (usernames ordered, hashes never exposed), `CreateLogin` (bootstrapped instances only, duplicates denied), `DeleteUser` (last-account refusal, sessions deleted before the user row) and `ResetPassword` (unknown accounts denied with not-found, sessions survived).

- Documented the plugin logging convention: one stable human sentence per site with facts in `snake_case` keys from a standard vocabulary, severity tiers for flow, failover and terminal failures, and a fixed `event` category set.

- Added `llm_router.log` (contract 1.4): structured plugin logging with string severity and arbitrary keys into the events database under router-owned `plugin`/`type` keys, `print` shims info severity, and per-plugin log reads serve from events with severity and keys.
- Vacuumed all three database files on shutdown: `Close` checkpoints, vacuums and optimizes each file with per-file errors never skipping remaining closes, background writers stop first through one service context, and the events queue drains after the listeners stop.
- Replaced file logging with the events database: `EVENTS_PATH` (fallback `DEV_EVENTS`, default `llm-router.events.sqlite3`) owned `event_records` plus `event_keys` with severity 0-4, `EVENTS_RETENTION_DAYS` (default 3, minimum 1) pruned on startup and hourly with incremental vacuum, and every record persisted regardless of `LOG_LEVEL` while stderr kept the bracket format filtered by level.
- Added `GET /api/events` with `severity` (>=), `id`, `start`/`end` and `filter.<key>` existence or value match (limit default 50, max 500), served on both listeners with session auth on public and bypass on admin.
- Reworked `make log` into an events query client (`EVENTS_SEVERITY`, `EVENTS_ID`, `EVENTS_START`, `EVENTS_END`, `EVENTS_LIMIT`, `EVENT_FILTERS`, polling follow) and removed the backend log file.

- Moved deterministic provider coverage from the smoke harness into Go tests: new `internal/testutil/mockplugin` owns twelve small Lua fixtures (chat, tools, quota, auth error, stream, transcribe, speech, image, embeddings, completed and pending video, chat-only), consumed by install checks, sixteen router tests (routing, terminal errors, endpoint gates, virtual fan-out, probe), one handler tool-calls test, and seventeen `/v1` HTTP tests (unary, streams, tools, `srt`, image and embeddings variants, video pipeline, gates, listings).
- Removed the smoke `mock` provider (`scripts/smoke/testdata/mock.lua`, mock branches in `matrix.go`/`provision.go`/`config.go`, `SMOKE_CLEANUP` plumbing): `SMOKE_PLUGINS` defaults to `all` known live types, missing credentials skip as before.
- Untangled the smoke harness from plugin names: types discover from `SMOKE_STORE_DIR` register keys with sorted `all` expansion, unknown names fail listing available; installs yielding no provider instance (proxy sources) skip with reason; fixed `make go-test`/`go-test-race` scoping so `scripts/`-relative `PKG` patterns run inside the scripts module like `go-vet`.

- Made `make stop` outwait backend startup: it polls the admin listener up to 30s before asking for graceful shutdown, so an immediate stop after start shuts down gracefully instead of dropping to the kill path.
- Kept the frontend across `make restart`: only the backend is rebuilt and respawned while a live frontend keeps serving (vite hot-reloads the SPA); `SCOPE=backend` scopes `make stop`/`make start` the same way, and restart falls back to a full start when the frontend is down.
- Stopped restarting on `make smoke`: the harness exercises the running dev stack through the admin listener and fails fast with `make start` guidance when nothing answers (`make restart` first after code changes).
- Added graceful backend shutdown via `POST /api/llm-router/shutdown` (admin listener only, public 404s): the endpoint signals the `Run` loop, which runs the single shutdown path (hooks, metrics flush, both listeners) after answering `200 {"ok":true}`. `make stop` asks first with a 15s wait and kills past it; the frontend is always killed. `make restart` inherits the flow.
- Added the loopback-only admin listener and removed `NO_AUTH`: `ADMIN_PORT` (empty disables; dev default `38082`) serves the same `/v1` + `/api` routes without authentication or bootstrapping and no dashboard, bound to `127.0.0.1` regardless of `HOST`. Route tables live once in `internal/httpapi` and mount on both listeners; the `requestsource` in the request context selects authenticated vs bypass behavior at the auth gates, bootstrap gate and status endpoint. Smoke and plugin upload drive the admin listener.
- Merged the dashboard and `/v1` listeners onto one port: `PORT` (default `8080`) replaced `WEB_PORT`/`API_PORT` in `Config`, `.env` template and `.env.example`; legacy names are ignored. One `http.Server` dispatches `/v1` to the token-authed API, `/api` to the session-authed dashboard API and `/*` to the SPA. API prefixes (bare names included) answer JSON only and never redirect or serve HTML; the boot gate returns JSON `503` on API paths and redirects SPA paths only. Dev runs vite on `PORT` (default `38080`, proxies `/api` + `/v1`) with the backend on fixed `38081`.
- Split SQLite storage into durable database plus disposable cache: `DB_PATH` kept configuration, `CACHE_PATH` (fallback `DEV_CACHE`, default `llm-router.cache.sqlite3`) held rebuildable state. Sessions, proxy states, model info rows, credential parks plus health, metric buckets, video jobs, response records and message batches moved to the cache file; plugin storage routed by TTL (TTL rows in cache, durable rows in database). Cache rows referenced durable parents softly with explicit cleanup on delete; deleting the cache file while stopped only logged operators out and refilled in the background.
- Migrated single-file databases forward-only (version 2 `split_storage`): the startup copied legacy cache tables into the cache file, then dropped them from the primary file; each file owned its own `schema_migrations` history and version 1 stayed untouched.

- Added optional plugin lifecycle hooks `initialize` / `deinitialize` (contract 1.2): one-time `ctx`-table slots with `ctx.reason` (`install`/`update`/`startup`, `delete`/`update`/`shutdown`/`disable`), concurrent fan-out with a 30s bound, failures logged without blocking. Install/update/delete/rollback dispatched detached after commit, startup ran in the server gate, shutdown ran before metrics stop, and provider disable transitions dispatched from the provider service (`Update`/`SystemDisable`/`Delete` only). Lifecycle sandboxes carried storage, HTTP and proxy tables with read-only credential access on the disable path.
- Replaced CLI flags with environment variables (`HOST`, `WEB_PORT`, `API_PORT`, `DB_PATH`, `LOG_LEVEL`, `NO_AUTH`, `DEV_UI_REDIRECT`) plus `.env` file support through `ENV_FILE`; process environment won over the file and a missing file no longer failed startup.
- Added `--generate-config` to write the default `.env` template; the command failed when the target file existed.
- Made the `Makefile` inherit `.env` from the project root; `make VAR=value` overrode the file.

- Cut over to SQLite as the only database with no bbolt import: fresh files started empty per D1, old bbolt state stayed untouched beside the new file.
- Stored dashboard sessions by token hash as primary key; plaintext tokens never landed in storage.
- Carried deletes through foreign keys: provider deletes cascaded credentials, model overrides, model info, managed virtual models and virtual members; plugin deletes cascaded hosts, versions and storage; metric bucket deletes cascaded dimension children.
- Blocked pool deletes with providers behind RESTRICT on `provider_instances.proxy_pool_id`.
- Pinned virtual-model duplicate detection on the UNIQUE `virtual_models.name_key`.
- Retired five orphan doctor categories to foreign keys; kept duplicate, corrupt, missing-backend, broken-index and integrity checks.
- Indexed `plugin_storage.expires_at` for TTL expiry scans.
- Persisted metrics as one `metric_buckets` row plus provider, model, token and error-type dimension children; provider dimensions carried no duration columns.

## Done (2026-10-06, contract 0.7.0)

- Bumped `proxypool` to v1.0.6: publish builds now resolve the lane-scheduler API (`PoolStats`, `PoolEvent`, `Reporter`, `TaggedURL`, `FailReason`, `SetLimits`, `Start`/`Stop`) used by the router.

## Done (2026-10-07, contract 0.8.0)

- Classified body-read failures on proxied legs (connection reset, broken pipe, truncated body) alongside the existing first-byte faults: the proxy is marked suspect and re-verified by the pool instead of banned. Added `EPIPE` plus Windows Winsock equivalents for reset, refused and broken pipe through platform-specific helpers.
- Added `transport`, `reason`, `proxy_fault` and `retryable` to transport error tables. `retryable` turns false once stream output reached the client, so plugins retry on another proxy only before the first delivered byte.
- Added `llm_router.proxies.require`: demand-driven proxy acquisition with an OR country list, exclusion list, limit, request-wide wait deadline and an explicit `direct`/`fail` fallback chosen by the plugin. The free pool no longer returns an empty list for a missing country; it registers a demand, prioritizes finding that country and waits. Custom pools answer from their entries without waiting. `proxies.query` is unchanged.
- Passed per-feed country hints from Lua proxy sources to the pool so candidates of a demanded country are checked first.
- Exposed registered demands (countries, state, waiters, alive, target, served) in the proxy status and in the periodic pool log.
- Bumped the router contract version to 0.8.0; the oldest served plugin contract stays 0.7.0.

## Done (2026-10-06, proxypool 1.1.0)

- Moved proxy-pool orchestration to the library-backed lane scheduler: foreground/background modes, liveness/revival lanes, adaptive concurrency and network-health breaker state are now exposed through the dashboard status API.
- Added `POST /api/llm-router/dashboard/proxy/recheck-banned` with optional reason/source filters and a queued-count response; proxy cache persistence now records only validated entries.


## Done (2026-10-04, contract 0.7.0)

- Bumped `proxypool` to v1.0.5: unified timeout configuration (separate handshake and probe phases), deadline-bounded SOCKS4/5 implementation, progress reporting every 5000 completions, removed `golang.org/x/net` dependency.

## Done (2026-10-04, contract 0.7.0)

- Accepted https, socks4 and socks5 proxy candidates (plus the socks4a alias and `user[:pass]@` credentials) in feed validation and per-request transport; bumped `proxypool` to v1.0.4 and delegated `TransportFor` to the library instead of the HTTP-only dialer.
- Documented the `fetch_proxies` row shapes and accepted protocol set in `PLUGIN-API.md`.
- Batched proxy cache persistence behind a write-behind flush: `Set` now buffers in memory and `Flush` lands each refresh cycle in 20K-entry transactions instead of one fsync'd write per proxy; manual marks flush synchronously.

## Done (2026-10-04, contract 0.7.0)

- Bumped the frontend toolchain to latest: Vite 8.3.2, vite-plugin-svelte 7.3.1, Svelte 5.57.1, TypeScript 6.0.3. Pinned openapi-typescript at 5.4.2 (last line reading the Swagger 2.0 spec) and skipped TypeScript 7 (its main export is version-only, which broke codegen). Migrated tsconfig paths to `./`-relative form after dropping the deprecated `baseUrl`. The `failed to load config from vite.config.ts` svelte-check warning disappeared under Vite 8.

## Done (2026-10-03, contract 0.7.0)

- Decentralized request orchestration to Lua plugins: credential selection, proxy selection, retry loops and rate-limit handling moved out of the core router into plugin code. Removed the credential failover pool, the stream first-byte gate package, router credential ordering and usage accounting, the exhausted joint-key store, geo bans, proxy rank/metadata/source policy, provider proxy mode/retry config and the `classify_error` slot plus helper.
- Shipped the 0.7.0 plugin runtime: explicit per-request `proxy_url` on the HTTP client with router-owned TLS-fault `MarkDead`, read-only `proxies.query` over the free pool and custom pools, `credentials.list/get` plus job-only `credentials.update`, KV `storage.set` with TTL, static schema tables (`credential_schema`, `config_schema`, `settings_schema`, `proxy_schema`) with presence-driven dashboard surfaces, and colocated `jobs` with interval/startup/timeout schedules. Terminal errors are OpenAI-shaped (`message`, `code`, `param`, `status`) and render verbatim.
- Replaced credential refresh with the plugin job scheduler: per-provider-instance tickers with overlap-skip and a 4-worker bound, `run_on_startup` jobs before listen, model autosync and auth cleanup retained, plus a dashboard manual job trigger.
- Purged legacy state without backward compatibility: dropped `exhausted`, `geo_bans`, `providers`, `custom_providers`, `model_info`, `proxies`, `proxies_v2`, `active_regions`, `proxy_source_meta` and `proxy_limits` buckets on open; added the `custom_pools` bucket with Proxies-page CRUD and a provider pool selector defaulting to direct.
- Rewrote all dashboard and `/v1` error paths around terminal plugin errors: no `MapUpstream`, no envelope parsing, no `Retry-After` synthesis, no per-route reclassification. Rewrote the mock provider to the 0.7.0 contract and extended the smoke harness skip codes with `insufficient_quota`.
- Made the provider `disable_failed_credentials` switch master every non-manual credential disable: single probes and detached health checks report `unhealthy` without disabling while off, and disable as before while on. Threaded the provider ID into discovery so `credentials.list()` sees the provider's rows; empty pools yield empty lists via `ListUsable` instead of errors.
- Unified the credential-disabled state across dashboard and plugins: `credentials.disable/enable` set the shared flag (`DisabledBy="plugin"`, first-wins, plugin restore clears only plugin causes), gated on the automation switch; KV parking stays for transient cooldowns while dead keys disable visibly.

## Done (2026-10-03, contract 0.5.3)

- Unified same-credential proxy retries under one provider `proxy_retry` policy (`fail_fast`/`next_proxy`, `max_attempts` 1..10, default 3): geo blocks, proxy-scoped rate/quota limits, transport failures and overloads now share a single attempt budget instead of the detached geo count plus the hardcoded route budget of three. Legacy `geo` sections migrated to `proxy_retry` at startup. Credential failover and stream first-byte rules stayed unchanged.
- Made fresh model discovery refresh known rows (modalities, endpoints, capabilities) instead of freezing the first-seen record; transiently omitted names are still retained until the backend reports them missing. The dashboard Test probe no longer writes modality overrides for rows that already report modalities, so plugin `model_specs` stopped being masked by stale probe data.

## Done (2026-10-03, contract 0.5.0)

- Made the gateway a drop-in superset for OpenAI-family and Anthropic clients. Added `POST /v1/completions` (prompt+suffix mapped onto the chat pipeline, Ollama/Mistral aliases translated), `POST /v1/images/edits` and `POST /v1/images/variations` (multipart, same images response, `image_b64`/`mask_b64` passed to the `generate_image` handler), `POST /v1/audio/translations` (transcription pipeline with `task: translate`), `POST /v1/moderations` (new optional `moderate` plugin handler plus `Moderator` Go capability), `POST /v1/messages/count_tokens` (documented 4-chars-per-token heuristic), `POST /v1/complete` (legacy Anthropic completions over the messages pipeline), the `POST /v1/responses` family (create/retrieve/cancel/input_items/compact/input_tokens plus `POST /v1/conversations` with items), prior-generation assistants/threads/messages/runs shims with `requires_action` tool continuations, and the six Anthropic `POST|GET /v1/messages/batches` operations with JSONL results. Responses-family state persists in the new `responses` and `message_batches` buckets.
- Hardened the shared surface: `GET /v1/models` and `GET /v1/models/{model}` require tokens, filter by TokenRules (denied ids 404 like missing ones), and dual-serialize the Anthropic models shape when `anthropic-version` is present; all `/v1` routes accept `x-api-key` as a Bearer alias; Anthropic-style requests get the `{type:error,error:{type,message}}` envelope (429/529 for rate/congestion) and echoed version header; Mistral `random_seed`/`output_dimension`, Ollama `options`/`format`, and OpenRouter `reasoning` envelopes translate at the edge; JSON STT (`input_audio` base64 or URL download) parses on transcriptions. No endpoint carries `deprecated:true`.
- Bumped the plugin contract to 0.5.0 (`moderate` slot, `image_b64`/`image_name`/`mask_b64` image fields); older plugins install unchanged.

## Done (2026-10-02, contract 0.4.0)

- Added the OpenRouter-compatible video generation endpoint: `POST /v1/videos` returns 202 with a router-local job id and polling URL, `GET /v1/videos/{jobId}` polls upstream status, `GET /v1/videos/{jobId}/content` streams the video bytes, and `GET /v1/videos/models` lists video-capable models. Job rows persist in the new `video_jobs` bucket (local id maps to the upstream job; polls re-enter the credential pool with fresh credentials). Lua plugins serve `generate_video`/`poll_video`/`video_content`, `custom` providers proxy the same paths upstream, and virtual models fan submits out over members. The mock provider serves a deterministic completed job with synthesized ftyp/mdat bytes, and the smoke harness covers submit, poll, content and the chat-only negative path under `SMOKE_TARGETS=video`.

## Done (2026-10-02, v0.3.10)

- Restricted manual provider creation to `custom` (OpenAI-compatible) rows: `POST /dashboard/providers` rejected other type keys, the Type picker and qualifier input left the New Provider wizard, and the `adapter-types` and `type-schemas` endpoints with their `TypeKeys`/`IsCreatableTypeKey` helpers were removed. Plugin type registration and core seeding stayed unchanged.

## Done (2026-10-01, v0.3.9)

- Added the request `cache_key`: a stable cross-turn prefix-cache partition (model, first message, sorted tool names) so consecutive turns of one conversation reuse the upstream prefix cache. Request tables carry it; old routers omit it.

## Done (2026-10-01, v0.3.8)

- Added manual proxy exclusion: structural proxy faults (DNS, address, TLS identity and handshake, refused, reset, early EOF, client-build failures) mark the proxy dead on an escalating 15m-4h schedule with 24h forgiveness, without touching probe scoring. Refresh write-back preserves newer manual marks over stale pipeline snapshots. Rotation stops at once on client cancellation instead of burning the pick list.

## Done (2026-09-30, v0.3.7)

- Added the `overloaded` error type for congested backends (exact `service_overloaded` code, wire `overloaded`, 503). Overloads retry the same credential on another proxy within the route budget with no marks or cooldown. Unary JSON errors now carry `Retry-After` when the router knows a wait time, and the contract documents the client backoff rules per wire code.

## Done (2026-09-30, contract 0.3.6)

- Added the plugin `model_specs` registration table: pinned per-model rows merged over discovered catalog rows in `GetModelInfos`. Specs win per field except the id, unknown ids are ignored, and unknown fields or mistyped values reject the plugin at install. Old routers ignore the unknown field.

## Done (2026-09-30, contract 0.3.5)

- Added the `transport` error type for connectivity failures (EOF, reset, broken tunnel, timeouts) with wire code `transport_error`. Transport failures carry no marks or disables and retry the same credential on another proxy within the three-attempt route budget. The HTTP client reports transport failures with the new type; plugins forward `req_err` tables as-is to preserve it.

## Done (2026-09-30, contract 0.3.4)

- Allowed `proxy` scope for `quota_exceeded` and retried proxy-scoped limits with the same credential on alternate routes, up to three attempts. Streaming retries stop after the first byte reaches the client, and requests return the original limit error when no alternate route is available.
- Reclassified OpenCode Free 429 responses as proxy-scoped rate limits or quotas instead of geo blocks. Classified the OpenCode-only 401 response as `upstream` so it does not geoban a proxy or disable a credential.
- Prevented proxy routing from falling through to direct when every ranked candidate was filtered. Updated the plugin contract and OpenCode Free plugin version.
- Fixed pool skip returning a silent empty success when every credential carried a live limit mark. An all-skipped pool now attempts in order as a last resort, matching the router drop-exhausted fallback.

## Done (2026-09-30, contract 0.3.3)

- **Library-backed proxy pool.** Added the external `proxypool` dependency, a Lua source adapter, and a bbolt `CacheSource`. Migrated supported HTTP proxies, selected provider IDs, proxy-scoped limits, and geo-ban references. Removed old pool settings from `router_configuration`, deleted the router-owned probe, health, ranking, rotation, CRUD, and per-source refresh code, and dropped the obsolete `proxies` bucket.
- **Adaptive refresh.** Started a refresh at startup. Refreshed every minute during proxy use, then backed off to five, ten, and fifteen minutes after eight idle minutes. Moved proxy-scoped limits to library metadata.
- **Proxy API and dashboard.** Removed manual proxy add/delete, per-source refresh/detail, and proxy export/import/clear controls. Kept read-only health, source diagnostics, status, and one global refresh action.
- **Proxy source contract.** Restricted candidates to unauthenticated HTTP proxies. Updated both Proxifly feeds to use ETag/Last-Modified conditional requests and handle `304 Not Modified` responses.

Tests: `make go-test`, `make go-vet`, and `make go-fmt-check` passed. `make check-frontend` completed with two existing accessibility warnings.

## Done (2026-09-28, contract 0.3.2)

- **Limit keys scoped to provider instance** — exhausted rate/quota/model marks and all read paths (credential filter, pool skip, proxy pick filter, virtual fan-out pre-checks) keyed by configured provider instance ID instead of the shared adapter type key; two instances of one type no longer shared account-less marks. Geo bans stayed keyed by adapter type (shared upstream region policy). Fixed the pool skip resolving the plugin namespace via lookup, the data-management purge clearing geobans under the resolved plugin ID, and the doctor flagging every geo ban as orphan.
- **Maintenance startup refresh** — server refreshed stale credentials synchronously before listening (30s cap, serves anyway on expiry) instead of racing the first tick behind the slow proxy rotation; refreshes ran through a bounded pool (4 workers) so many stale keys no longer serialize. Added regression tests for the gate, worker overlap, and the worker cap.
- **Smoke virtual-model collisions** — harness generated a unique virtual-model name per run and swept stale `smoke-vm*` rows at startup.
- **Doctor false orphans** — model-override inspection validated the stored provider value instead of splitting the key (keys join with `/`, the check split on `:`); plugin-storage inspection parsed the NUL-joined key via the owning `luaplugin` helper, with unparseable rows moved to an inspect-only corrupt category the fix button never deletes. Purge deleted overrides through the owning service instead of a dead `:`-prefix scan, imports remapped credentials and overrides to the created instance ID on collisions, and qualifier lookup slugified like ID creation.
- **Doctor missing backends** — inspection flagged enabled providers whose type had no installed plugin or built-in backend; fix disables them (manual re-enable clears), and maintenance stopped refreshing parked providers so disabled keys cost nothing and warn nothing — checked before backend resolution, so backend-less parked providers stay silent too.

Tests: `internal/services/maintenance/refresh_test.go`, `internal/services/luaplugin/exhausted_test.go`, `internal/services/router/exhausted_test.go`, `internal/services/doctor/service_test.go`, `internal/services/datamanagement/service_test.go`, `internal/services/luaplugin/storage_test.go`. `make go-test` green.

## Done (2026-09-27, contract 0.3.1)

- **Credential pool pre-skip** — pools skipped credentials with a live exhausted key before the attempt (unary and stream) and virtual fan-out applied the same filter to member calls.
- **Manual credential refresh** — added `POST /dashboard/credentials/{id}/refresh` with a dashboard button on the provider detail page.
- **Provider export/import/purge** — added `GET /dashboard/providers/{id}/export`, `POST /dashboard/providers/import`, `DELETE /dashboard/providers/{id}/purge`.
- **Data management and doctor** — added subsystem export/import/clear (`GET/POST /dashboard/data/...`, `GET /dashboard/data/stats`) and database doctor (`GET /dashboard/doctor/inspect`, `POST /dashboard/doctor/fix`); settings page gained security, data management and doctor sections with localized keys.
- **Admin password** — added `POST /dashboard/admin/password` for password change.
- **Smoke 0.3.0 codes** — smoke matrix classified `content_policy`, `model_unavailable` and `structural_fault` outcomes; mock plugin reissued.
- **UI kit consistency** — summarized header, table, button, empty-state, list, box, checkbox and container style updates in one pass.

Tests: `internal/pool/pool_test.go`, `internal/services/router/exhausted_test.go`, `providers/virtual/adapter_test.go`. `make go-test` green.

## Done (2026-09-27, contract 0.3.0)

- **Error contract rework** — removed `ErrorTypeTimeout` (merged into `upstream`); added `content_policy` (wire `400`), `model_unavailable` (wire `503`, fixed 2-minute model cooldown), `structural_fault` (wire `502`, stops the pool and disables the provider). Fixed `MapUpstream` order so code fallbacks run before the bare 400 default. Contract tables validated strictly at the boundary: unknown types, missing/past `retry_after` on rate/quota, and `scope`/`retry_after` where forbidden became `PluginInternalError`. Added `upstream_status`/`upstream_body` passthrough with 4KiB snippet cap and debug spill files in `upstream_dumps/`.
- **Geo bans** — added `geoban.Service` (bucket `geo_bans`): indefinite `(plugin, provider, proxy)` flags cleared on proxy delete or explicit admin clear. Proxy picks filter bans after ranking with other-region preference. Provider `config.geo` (`fail_fast` default, `retry_same_key` with `max_proxies` 1..10) drove same-key retries for unary pools; streams kept pool failover only.
- **Auto-disable** — `auth`/`payment_required` disabled the attempt credential and `structural_fault` disabled the provider instance (first cause won, `DisabledBy/Reason/At` on both models, manual re-enable cleared them). Direct-leg DNS/TLS/refused transport failures surfaced as `structural_fault`; timeouts, resets and proxy-leg failures stayed `upstream`.
- **Manifest floor 0.3.0** — older plugin contracts rejected at install; test fixtures and the smoke mock reissued.
- **Manual proxy without selection goes direct** — `manual` mode with empty `ids` no longer failed requests with `no usable proxy among 0 selected`; only an explicit selection resolving to nothing fails loudly.

Tests: `internal/errors/api_test.go`, `internal/models/geo_test.go`, `internal/services/geoban/service_test.go`, `internal/services/luaplugin/{contract_strict_test,service_test,exhausted_test}.go`, `internal/services/{credential/disable_test,provider/disable_test}.go`. `make go-test` green.

## Done (2026-09-26, v0.2.0)

- **DynamicForm rework** — normalized `flow`/`grid` `gap` and `spacer` `size` to Step int `0..8` (legacy `sm|md|lg` retained); `flow.justify` gained `around`/`evenly`; `input_type=secret` accepted; `link.url` restricted to `http`/`https`/`mailto` and relative paths; `provider_config` passed into `auth_initiate` and `auth_step` `ctx`. Router version rose to 0.2.0.
- **Exhausted model and proxy skip** — router skipped likely-exhausted models and joint proxy limits before selection; virtual fan-out applied the same filter.
- **Proxy log redaction** — pool and probe logs reported redacted hostport values.

Tests: `internal/services/luaplugin/{authctx_test,uinodes_test}.go`, `internal/services/router/exhausted_test.go`, `providers/virtual/adapter_test.go`. `make go-test` green.

## Done (2026-09-25, v0.1.2)

- **`payment_required` error type** — added `ErrorTypePaymentRequired` for upstream paywalls (status 402 mapped to status `402` + `payment_required`). Exhausted marking ignored it like `auth`; smoke harnesses treated it as a skip with reason, not a failure.

Tests: `internal/errors/api_test.go`, `internal/services/luaplugin/service_test.go`, `internal/services/luaplugin/classify_test.go`. `make go-test` green.

## Done (2026-09-25, contract 0.1.1)

- **Unified exhausted store** — added `internal/services/exhausted` (bucket `exhausted`): joint limit keys over plugin, provider type, account, model, proxy. Stored keys filtered candidates by subset match; expired entries deleted on read. Credential pools dropped matching combinations (full pool kept as last resort); proxy picks filtered after ranking.
- **Error `scope`** — added `ProviderError.Scope` (`account`/`model`/`proxy`, parsed from the contract table, unknown words failed closed). Empty scope on rate/quota marked the full combination. Marking happened once, in the exec defer, for rate/quota outcomes only.
- **`classify_error`** — added the handler slot plus `llm_router.classify_error` helper (default from status plus envelope code/type, quota wording, retry-after header/body hints; extension received `(raw, default)` and returned the final table or nil; pure, no recursion).
- **Removed old limit state** — deleted the credential `quota_reset_at` path and the `proxy_limits` bucket, with named startup migrations (`migrateDropProxyLimits`, `migrateClearCredentialQuota`). `geo` no longer persisted anything.
- **Streamlined pipeline** — threaded `HandlerMeta` through pool/handlers/exec; added `request.model_name` to every request table and `encoding_format` to embed; `client:stream` returned `(resp, err)` with an `on_response` hook; renamed the constructor to `llm_router.http_client`; `invalid_request` stopped pool failover; manifest floor rose to 0.1.1 (older contracts rejected at install); registry rebuild failed closed on duplicate type keys; rollback snapshots covered proxy source keys.

Tests: `internal/services/exhausted/store_test.go`,
`internal/services/luaplugin/{classify_test,exhausted_test,stream_api_test,meta_test}.go`,
`internal/services/router/exhausted_test.go`,
`internal/server/{migrate_test,proxy_wiring_test}.go`. `make go-test` green.

## Done (2026-09-24, v0.0.7)

- **Virtual metadata serve-time** — `GET /v1/models` and `GET /v1/models/{id}` folded virtual metadata from member views on every call (`virtual.FoldMembers` in `internal/services/virtual/fold.go`): capabilities/supported_parameters/modalities/reasoning intersected, context/max-tokens minimized. Unknown members skipped with a WARN log; a virtual model with no available members stayed hidden (list) + WARN / 404ed (single) + WARN. Disabled virtual models hid from both endpoints. Removed stored aggregates (`Capabilities/ContextLength/MaxCompletionTokens` on `models.VirtualModel`, `computeAggregates`, List backfill): old bbolt rows read fine, fields were ignored and dropped on next write.
- **Live managed members** — `virtual.Service.LiveMembers`: managed (`provider:<id>:<slug>`) virtual models resolved their endpoint group live from the provider list on every call; the stored member list served manual models only. The adapter snapshotted members once per request and walked the same fall-through queue.
- **Managed read-only** — `PUT /dashboard/virtual-models/{id}` rejected any change to a managed virtual model except the disabled toggle (`managedUpdateIsToggleOnly`); the marker was preserved server-side.
- **Upstream model-gone** — new plugin error type `not_found` (PLUGIN-API.md, `models.ErrorTypeNotFound`, generic adapter mapped HTTP 404). The router dropped the model from the info cache (`modelinfo.RemoveModel`, best-effort, WARN log) on all routed paths and returned the original error.
- **Rename agents → virtual-models** — dashboard routes became `/dashboard/virtual-models[/{id}]` (`virtual_models.go`, `apiVirtualModels*`); legacy `/dashboard/agents*` stayed as deprecated aliases on the same handlers until the frontend migrated. `POST /dashboard/providers/{id}/virtual-models/sync` ensured one managed record per non-empty endpoint group (idempotent, cache-only).
- **models/available parity** — `availableModelView` carried `description/input_modalities/output_modalities/reasoning/supported_parameters` from the already-fetched views (zero extra cost); virtual entries removed server-side (cycle safety). `agents/available-models` removed.
- **Sync robustness** — one bad group no longer aborted the whole sync (per-group WARN + continue); an unmanaged record squatting an auto-generated name was adopted instead of colliding (`virtual.Service` logger via `SetLogger`).
- **Per-provider token credential policy** — `TokenRules.AllowsCredential(providerID, ...)` evaluated provider-scoped rules in `router.Service.filterCredentials` alongside the globals.

Tests: `internal/services/virtual/fold_test.go`,
`internal/services/modelinfo/remove_model_test.go`,
`internal/dashboard/managed_guard_test.go`,
`internal/services/virtual/live_members_test.go`;
`TestAvailableModelsIncludesVirtualWithoutCredentials` asserted absence.
`make go-test` green.

## Done (2026-09-19, v0.0.7)

- **Proxy pool replaced** — two-stage probe (CONNECT tunnel ping, 1MB download speed), one live state per proxy-provider pair (rate limit, block), demand-driven fetch. Buckets `proxies_v2` + `proxy_limits` + `active_regions`; old buckets unread. Dead proxies deleted; slow ones (under `min_download_speed_kbps = 15000`) kept as fallback until their location filled, then displaced one-for-one by faster newcomers; rotation trimmed locations to the fastest `max_proxies_per_location`. Exit locations verified through the proxy on add. Demand accumulated request whitelists over defaults `US/DE/NL/GB/FR/CA` (observed entries expired after 48h); scheduled fetch paused while every demanded region held N fast proxies. Source fetch covered a rotating 1500-window in 150-chunks while shortfall persisted (zero probes on a full pool); manual refresh short-circuited on a full pool; 64 probe workers. Settings lived in `RouterConfiguration` with defaults `15000/10/15`, no UI editing yet.
- **Pair outcomes** — handler `rate_limit`/`quota_exceeded` limited the pair until `retry_after` (`+60s` default); `geo` blocked the pair with the message as reason. Blocks never expired; pairs died with the proxy. Handler geo-rotation removed; retries belonged to the credential retry engine, transport failover stayed inside one call.
- **Manifest** — repeatable `@proxy_location` whitelist (empty = any), new `@proxy_default_option disabled|auto|manual` (absent = disabled, applied in `EnsureSeeded`); `@proxy_force_on_mismatch` removed (tolerated on install); server `geoip` service and `RouterConfiguration.server_country` removed. Router version 0.0.7.

## Done (2026-09-12, v0.0.4)

- **Singleton plugin providers** — `provider.Service.Create` reused the seeded row (`id == type_key`) for unqualified plugin types instead of creating `type-2` duplicates. Regression test in `provider/service_test.go` (`TestCreateReusesSingletonRow`).
- **Orphaned plugin providers hidden** — dashboard provider list and management endpoints dropped rows whose type key had no installed plugin (`Handler.providerTypeKnown`; nil luaSvc = subsystem absent, keep visible). Data stayed in DB; reinstalling the plugin brought the row back. Test: `TestProvidersListHidesOrphanedPluginRows`.
- **Plugin error contract: `geo` type** — `models.ErrorTypeGeo`; `asProviderError` mapped `{type="geo"}` (400). Plugins returned it for location blocks (google.lua v1.2.0). When a handler failed geo through a proxy, `exec` reported proxy failure for that provider (the HTTP layer counted 400 as dial success) → `Select`/`SelectManual` skipped it next time. /v1 wire code: `geo_blocked` (400).
- **Proxy resolver hard-fails** — `SetProxyResolver` signature returned an error; handler aborted before Lua ran when manual mode had no usable selected proxy, or a `@proxy_force_on_mismatch` plugin needed a proxy but the pool was empty. No more silent direct fallback in those modes.
- **Provider `disabled` flag** — `ProviderInstance.Disabled`; PUT accepted `disabled` (also on readonly rows, alongside operational config keys `proxy`/`models_auto_sync`/`disable_failed_models`). Disabled providers skipped in `/v1/models`, dashboard available-models, and router `Complete`/`CompleteStream` (`ErrProviderDisabled` → 400 `provider_disabled`); settings/discovery kept working.
- **Model auto-sync** — `config.models_auto_sync` warmed the modelinfo cache via `MergedView` (TTL-throttled) on every maintenance tick; disabled providers skipped.
- **Available-models credential gate removed** — the dashboard models list no longer required routable credentials, so keyless providers (opencode-zen) showed up.
- **Multimodal message parts** — `ChatMessageContentPart` carried OpenAI `image_url` (`{url, detail}`) and `input_audio` (`{data, format}`) through unmarshal/marshal round-trips; text flattening ignored binary parts, so token counting and text views stayed unchanged.
- **Proxy egress overhaul** — one request resolved its route fresh and rotated through untried pooled proxies while attempts failed; proxy exhaustion surfaced the last error, never a silent direct fallback (the transport-build-failure direct fallback was removed). `force` locations resolved strictly (`SelectStrict`): a wrong-country exit no longer satisfied a region demand. Known-bad per-provider health demoted (`-1000` score) instead of excluding, in both `Select` and `SelectManual`. `Check` verified the real exit country through the proxy (`DetectExitCountry`, same ip-api technique as geoip) instead of trusting list metadata. Country codes normalized to alpha-2 everywhere (`NormalizeCountryCode`: manual adds, list syncs, manifest `@proxy_location`, geoip override, resolve-time). `ParseProxyMode` and `ResolveProxy` moved to `proxypool` with full matrix tests.
- **Lua `client:request` transport-error order fixed** — failure returned `(nil, errtable)` per the `(resp, err)` contract. Previously the error table arrived in the `resp` slot with `err == nil`, so plugins read a missing `status` off the error table instead of failing.
- **Provider stats never touch the network** — `/dashboard/providers/stats` read the model cache via `PeekModelInfos` (no fetch on miss) and dropped the per-provider day-long metrics scan with `RequestsToday`. Auto refresh stayed opt-in via `models_auto_sync` (maintenance loop); everything else synced on explicit user action. Opening the providers tab no longer pinged upstreams.
- **Proxy pool: sticky exits, soft force, parallel checks, geo rotation** — `Select` ranked the freshest known-good proxy for the provider first (+500), so repeat traffic kept one working exit instead of re-walking the pool. Forced exits (`@proxy_force_on_mismatch`) became a preference, not a gate: matching countries led, others fell through, and only an empty pool errored. `SelectStrict` removed. `CheckAll` ran 16-wide (per-proxy egress meant the geo endpoint's per-IP limit applied per proxy). Region-locked answers rotated silently through untried pooled proxies inside `Complete`/`CompleteStream` (stream only before the first chunk); pool exhaustion returned one synthesized geo error ("region-locked upstream: all N pooled proxies were rejected"), and dial-level exhaustion wrapped `proxypool.ErrProxyPoolExhausted`. `POST /dashboard/proxies/check-all` stayed synchronous and died with the request context, so a client abort cancelled the remaining checks.
- **Model cache persisted, startup warm, browse never fetches** — the model metadata cache lived in bbolt (`model_infos` bucket) and survived restarts; `PeekModelInfos` hydrated memory from it. `WarmMissing` ran in the background at startup and created caches for providers that had none, so first clicks never waited on upstream discovery. The available-models endpoints (`/dashboard/models/available`, agents variant) merged from the cache only (`PeekMergedView`): browsing the models tab no longer pinged upstreams. Refresh stayed opt-in (`models_auto_sync` maintenance) or manual (provider page import).
- **Audio transcription endpoint + plugin contract doc** — `POST /v1/audio/transcriptions` (multipart, 32 MB cap) routed through the same resolve → credential-pool → single backend pass as chat. Lua plugins declared an optional `transcribe` handler; Go adapters implemented the optional `provider.Transcriber` interface; a provider without either failed loudly with `endpoint_not_supported`. The plugin returned the normalized OpenAI `verbose_json` shape and the router rendered the client's `response_format` from it, including SRT/VTT from segments. `llm_router.multipart(parts)` built multipart bodies for plugins. `ModelInfo.endpoints` declared which endpoints a model served (empty = chat only); the router gated chat and transcription calls against it. Router version bumped to 0.0.5; PLUGIN-API.md became the binding plugin-author contract.

## Done (2026-09-11, v0.0.4)

### Base

- **Rename/update credential** — `PUT /api/llm-router/dashboard/credentials/{id}` (`label`, `disabled`, `data` with revalidation). `Credential.Disabled`, `Credential.Order` added to `internal/models`.
- **Enable/disable credential** — `Credential.Disabled`; `credential.Service.All` (the routing pool) excluded disabled and expired.
- **Manual credential ordering** — `Credential.Order` (1-based, 0 = unordered) + `PUT /api/llm-router/dashboard/credentials/reorder`. Pool sort: manual order, then computed priority, then LRU (`credential.SortPool`).
- **Test credential** — `POST /api/llm-router/dashboard/credentials/{id}/test` (`router.Service.TestCredential`, pinned to the credential, no rotation).
- **Model overrides** — bucket `model_overrides`, `models.ModelOverride`, `modelinfo.Service.MergedView/SetOverride/DeleteOverride/IsModelEnabled`. Disabled models disappeared from `GET /v1/models` and the router refused them (`ErrModelDisabled` → 404 `model_not_found`). Custom models appended by `MergedView`. Endpoints: GET/PUT/DELETE `.../providers/{id}/models[/{model...}]`.
- **Model capabilities** — `ModelInfo.Capabilities`; groq.lua v1.0.1 reported `supported_features` + vision/audio from modalities; `models/available` passed them through.
- **Force-refresh model list** — `POST .../providers/{id}/models/refresh` (used existing `modelinfo.InvalidateProvider`).
- **Test model** — `POST /api/llm-router/dashboard/models/test` (`router.Service.TestModel` through the normal routing path).

Tests: `internal/services/credential/ordering_test.go`,
`internal/services/modelinfo/overrides_test.go`. `make go-test` green.

### Second pass

- **Capabilities probe** — `POST /api/llm-router/dashboard/models/capabilities` (`router.Service.ProbeCapabilities`: live probes for `tools` and `json_mode`). UI stored the detected list as the model's override capabilities.
- **Maintenance sentinel errors** — `provider.ErrNotRefreshable` for Go adapters; maintenance matched `luaplugin.ErrHandlerNotFound` / `provider.ErrNotFound` via `errors.Is` instead of message substrings (killed the per-minute WARN spam for plugins without refresh handlers). `provider.Service.Get` returned `ErrNotFound`-wrapped errors.
- **API fallback is JSON 404** — the SPA fallback no longer dev-redirected unknown `/api/llm-router/*` paths (they looped through the Vite proxy).

### OpenAI-compat pass

- **Canonical `/v1/models`** — stable `created` (provider creation time, was `time.Now()` per request), plus extended fields: `display_name`, `context_window`, `max_completion_tokens`, `capabilities`. Same shape in `GET /v1/models/{model}` (powered by `MergedView`).
- **Usage details** — `prompt_tokens_details.cached_tokens` and `completion_tokens_details.reasoning_tokens` in `ChatCompletionUsage` (omitted when absent, per OpenAI spec).
- **Reasoning content** — `ChatMessage.ReasoningContent` (`reasoning_content`, DeepSeek-style; Groq's `reasoning` alias normalized on unmarshal). Worked in responses and stream deltas.
- **Stream usage chunk** — `emit` contract accepted chunks with empty choices when usage was present; `stream_options.include_usage` reached clients. groq.lua v1.0.2 forwarded it.
- **Empty-table contract fix** — Lua `{}` encoded as JSON object; wire arrays (`choices`, `tool_calls`) normalized recursively in the luaplugin boundary before schema validation.

Tests: `internal/models/wire_test.go`,
`internal/services/luaplugin/stream_test.go`. Harness scenarios
`streamusage`, `reasoning` passed live against Groq.

- **Canonical stream chunks** — `emit` wrote the re-marshaled `StreamChunk` struct, not raw plugin bytes: aliases normalized (`reasoning` → `reasoning_content`) and the stream shape matched non-stream responses.
- **Capability probes headroom** — probe requests used `max_tokens: 512` (was 16): reasoning models spent the whole budget on thinking and the forced tool call never arrived (`tool_use_failed`).
- **Dev start builds a real binary** — `scripts/start` stopped using `go run`: the pidfile tracked the wrapper while the compiled child could be orphaned holding the ports. The pidfile tracked the actual server after the change.

Live reference comparison `test_shit/compare_groq.py` (Groq direct vs router): 22 checks across /models, retrieve, basic, tools, JSON mode, streaming, errors.

### Proxy subsystem

- **Proxy pool** (`internal/services/proxypool`) — bucket `proxies`; deterministic IDs (sha256 of URL); manual + list-sourced entries; `Check` with immediate culling of dead list-sourced proxies; per-provider health memory (`RecordOutcome`/`Select` excluded only for the failing provider); preference-ordered `Select` (location match > provider-known-good > latency).
- **Protocols** — http/https/socks4(4a)/socks5 with optional auth; `proxypool.TransportFor`; socks4 implemented in-house, socks5 via `golang.org/x/net/proxy` (new dep).
- **Geo-IP** (`internal/services/geoip`) — ip-api.com, 1h cache; manual override `RouterConfiguration.server_country` (PUT config).
- **Plugin proxying** — execContext carried proxyID/proxyURL; plugin HTTP routed through the pool proxy; target allow-list still enforced, redirects validated; outcome feedback per provider. Manifest tags: `@proxy_location CC`, `@proxy_force_on_mismatch true`, `@proxy_source true`.
- **Proxy source plugins** — `llm_router.register_proxy_source(key, {fetch_proxies})`; `test_shit/proxifly.lua` v1.0.0 (2307 live proxies fetched in harness). Dashboard: GET/POST/DELETE `/dashboard/proxies`, `.../{id}/check`, `.../check-all`, GET `/dashboard/proxy-sources`, `.../{key}/refresh`, GET `/dashboard/proxy/status`.
- **Provider proxy mode** — `ProviderInstance.Config.proxy`: `disabled` (default; plugin force still applied on location mismatch), `auto` (pool select by plugin preference), `manual` (explicit proxy IDs). Resolution wired in server.go.
- **Maintenance** — hourly: refreshed all sources + `CheckAll`.

Tests: `internal/services/proxypool/service_test.go` (validation, sync idempotency, selection/health, live CONNECT proxy, socks4 handshake). Harness scenario `proxies` passed live.
