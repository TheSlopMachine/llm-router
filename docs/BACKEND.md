# Backend Architecture

Single-binary OpenAI-compatible routing gateway: Go backend, embedded Svelte
SPA, embedded SQLite DB. This file maps the code: where each part lives,
how a request flows and where each kind of change goes. The plugin contract
is `docs/PLUGIN-API.md`.

## System map

```
cmd/program.go           llm-router for the lifecycle framework: serve, hooks (instance lock, database backup before update, dashboard status row)
cmd/password.go          passwd (the only way to set the first password)
cmd/logs.go              logs: reads the events database read-only
internal/cli/            pure CLI helpers (argument parsing, formatting)
internal/i18n/           ru/en catalogs of CLI text (messages_en.go, messages_ru.go); add a key to both
internal/server/         HTTP server: public listener (HOST, PORT) + optional loopback admin listener (127.0.0.1, ADMIN_PORT, API only, no auth); route tables in httpapi, source in requestsource
internal/services/
  token/                 router-token issue/validate; a token yields its `models.Grant`
  router/                ModelId → backend, grant allow-list gate, single pass, no repeats
  network/               router networks: node identities, signed roster, invites, peer links (WebSocket, TLS, yamux), membership sync, offers, pool dispatch, peer requests, shares; "Router networks" below
  provider/              ProviderInstance CRUD (all types, one path) + schema/capability delegation
  credential/            credential storage + admin mutation + plugin lifecycle writes (no ordering, no usage)
  virtual/               virtual models (fall-through lists + instruction). `auto_sort` orders a manual model's members by rank on every read. Provider-managed ones: one per endpoint, members are the provider's enabled models in its list order, resynced on model import, toggles, provider updates and a changed ranking. Per-provider switch (`provider_virtual_settings`, no row = off): off holds no managed rows and keeps which endpoints were switched off; on creates the rest enabled
  responses/             router-side compat records (responses, conversations, assistants, threads, messages, runs)
  batches/               router-side Anthropic message batches (entries + JSONL-ready results)
  luaplugin/             Lua execution core: manifest, author/plugin-name plugin identity, sandbox, pooled states per plugin bucket, HTTP+SSRF, storage+TTL, credentials/proxies tables, jobs, catalog descriptions (`describe.go`: subsystems and icon of an uninstalled source, cached by digest). View uploads stream through `view_upload.go` into a plugin container
  pluginrepo/            plugin store: single-URL index repos (repo URL or direct index.json, files resolved against the index directory); code-defined built-in repos (`BuiltinRepos`, seeded on startup, protected from removal)
  modelinfo/             model metadata cache (1h TTL); merged views carry the model rank and, with the provider `sort_models` switch on (default), list best first
  dataset/               public data files: the last download in the cache file, else the snapshot `make init`/`make build` downloads and the binary embeds; downloads daily, keeps the last good file on failure
  ranking/               Veritas model ranking (a dataset); `internal/modelname` matches the names
  pricing/               list prices of models without plugin prices: the OpenRouter model list (a dataset)
  exchangerates/         ECB reference rates of the last 90 days (a dataset); a day without rates uses the last day before it
  metrics/               minute, hour and day buckets with dimension children, queried by calendar period
  accounting/            value and charge of every served request; hands it to metrics, meters and budgets
  meters/                limits and balances plugins report: state per scope, consumption between readings, exhaustion, history; also the blocks of keys, so `Closed` alone answers whether a key may serve a model
  budgets/               spend budgets with alerts; an enforced router token budget blocks requests
  performance/           Performance tab sampler: router host and process (gopsutil), router containers (`dockerhost.Usage`), a Docker host on another machine (gateway `host-stats`); samples while read and stops after 1 min idle (the dashboard reads on every page while its browser tab is visible); a read that restarts it gets the last sample marked `stale` until the new run has its first sample (a sample with a Docker fault is dropped and the read waits), and that first sample skips the disk read
  maintenance/           plugin job scheduler, model sync and import, 5m expired cache pruning (storage TTL), hourly expired-session cleanup
  events/                operator telemetry: append-only records with metadata keys, retention prune, filtered queries
  videojobs/             router-side video job rows (local id → upstream job)
  healthcheck/           failure-triggered credential verification (test_credential, cooldown, singleflight, disable on unhealthy only with automation on)
  admin/                 dashboard password (one hash, no accounts) + sessions; "password set" cached once true
  config/                instance-wide router configuration
  datamanagement/        backups (zip export, import preview, import; "Backups" below), selective category clear, orphan credentials, rebuildable cache clear, provider purge
  proxypool/             free-pool hosting, Lua feed bridge, SQLite cache, custom pools (built-in auto row seeded), lane scheduler adapter, in-process proxy router
  dockerhost/            plugin containers on the configured Docker host: connection settings, registry logins, directives and spec rules, compose YAML subset, naming and ownership labels, egress gateway, image pulls and builds, reconcile, container dials, cleanup
internal/httpkit/        shared transport helpers (SSE headers, StreamWriter: 200 + headers on the first byte, flush per write; SSEFrameSplitter: frames on lines, CR-tolerant, capped at MaxSSEFrame)
internal/netguard/       outbound-address policy: public-only destinations, pinned-IP dial, guarded HTTP client, manifest hosts matcher
internal/dockerengine/   minimal Docker Engine API client: unix, tcp (TLS outside loopback) and ssh transports, exec hijack, stream demultiplexing; no Docker CLI
internal/dockergateway/  gateway program of plugin containers (yamux uplink, nftables + Fake-IP DNS netns sidecar, allow-list proxy, port relay, Docker host counters); `make init` cross-compiles it into dockerhost/payload
internal/credentialcipher/ AES-256-GCM sealing of credentials.data (credential_cipher GORM serializer, key from CREDENTIALS_KEY or CREDENTIALS_KEY_FILE)
internal/logging/        bracket stderr renderer plus events handler (persist and display by active log level)
internal/requestsource/  RequestSource in request context (public, private listener, peer request with its grant) and the network execution mark
internal/httpapi/        shared route tables + public/private mux builders; a development build also mounts `/debug/pprof` on the private mux
internal/errors/         domain sentinels + ToAPIError + response header allow-list
internal/db/             SQLite open (database + cache + events files), DSN, migrations, record shapes, maintenance allowlist
internal/dialogue/       cross-protocol canonical message prefix hashing, SSE stream accumulator, 15m TTL session tracker backed by cache plugin_storage
internal/repository/     typed SQLite operations (generics API)
internal/dashboard/      admin REST API (providers, tokens, credentials, models, virtual-models, metrics and performance, plugins, repos, config, backups and clears, proxy status/refresh/pools, provider jobs, events, self-update over the lifecycle `Updater`)
internal/api/v1/         OpenAI-compatible /v1/chat/completions, /v1/completions, /v1/messages (+count_tokens, +batches, /v1/complete), /v1/models list + retrieve (grant-filtered, Anthropic dual shape), /v1/videos submit + poll + content + models, audio/transcriptions (+JSON variant)/translations/speech, images/generations/edits/variations, embeddings, moderations, responses (+cancel/input_items/compact/input_tokens) + conversations (+items), assistants, threads (+messages/runs/cancel/submit_tool_outputs)
internal/models/         shared wire types
internal/testutil/mockplugin/ deterministic Lua fixtures for Go tests (one source per capability)
internal/calendar/       calendar periods and their bins in the router time zone
internal/config/         settings schema, configuration migrations and the Config the server runs with
internal/adapters/generic/ built-in custom backend (Go, single pass over gated pool)
providers/virtual/       built-in virtual-models backend (Go, sticky winning member with list-order fall-through on failure + first-byte gate)
providers/network/       backend of network-backed rows (Go stub: no local capacity; the router pool runs their requests on peers)
web/                     Svelte SPA (web/openapi.yaml and src/lib/generated/ are generated, never hand-edited)
scripts/                 separate Go module: build and dev helpers, never imported by the main module
scripts/e2e/             black-box e2e suite (live upstreams and deterministic mock mode)
docs/                    PLUGIN-API.md (plugin contract), BACKEND.md (this map), EVENT-KEYS.md (event keys), CHANGELOG.md
Makefile                 thin launcher for scripts/ (targets: `make help`, `AGENTS.md`)
.github/workflows/       CI: ci (each branch push: the validate, mutation and harness suites its changes since the last passed run touch, then one ci-passed gate), release (each tag: validate and harness next to one build job per `make platforms` entry; publish needs all of them), scheduled (weekly full mutation sweep)
```

## Frontend map

```
web/src/main.ts, App.svelte    boot: GET /status, then Login, Update (/update?requested=&deadline=) or Dashboard, switched in place through the history API
web/src/pages/Update.svelte    waits through a self-update: polls GET /dashboard/update until the result of that update arrives
web/src/pages/Dashboard.svelte sidebar and hash routing (#/<panel>/<segments>). Plugin page hosts live in `web/src/lib/plugin-pages.ts`
web/src/pages/<panel>/         one folder per sidebar page: metrics, providers, models, plugins, tokens, network, proxy, settings. `plugins/PluginPage.svelte` renders a hash-routed plugin page
web/src/pages/virtual-models/  virtual model editor (#/virtual/new, #/virtual/<id>); the list is the Models page
web/src/pages/*/components/    widgets used by one page only
web/src/components/domain/     widgets shared by pages: ModelsTable (windowed model lists), PluginView and pluginview/ (plugin views), ModalitiesFlow
web/src/components/wizards/    CustomProviderWizard
web/src/lib/api.ts             dashboard API client over api-client.ts and generated/ (OpenAPI types, `make init` regenerates)
web/src/lib/types.ts           frontend wire types
web/src/lib/i18n/              UI text keys: types.ts, en.ts, ru.ts
web/src/lib/<concern>.ts       one helper module per concern: format, model-search, model-aggregates, token-rules, token-scope, capabilities, modalities, download, errors, list-resource, update
```

## Request flow

`tokenDenies → Parse → Resolve → Disabled → requireModelEnabled → checkEndpoint → capability
→ gateCredentials (token allow-list) → invoke → suspectModel → dropMissingModel(not_found) → metrics.`

- `router/route.go:resolveRequest` owns the shared prefix (token
  provider/model rules, parse, resolve, disabled gate, model-override gate,
  endpoint gate). Virtual models skip the endpoint gate: their cards declare
  no endpoints, and every member call runs it on the member's card. Endpoint
  code in `router/service.go` and `router/moderate.go` adds virtual
  short-circuit, capability pre-check
  (`HasHandler` / `Transcriber` / `Speaker` / `ImageGenerator` / `Embedder` /
  `Moderator` / `VideoGenerator` / `VideoSubmitter`), the credential gate and one backend
  call. Video submits persist a
  `videojobs` row mapping the local job id to the upstream one; polls and
  content downloads resolve that row first and gate fresh credentials.
- Accounting: `api/v1` `auth` puts an `accounting.Report` into the request
  context. The router notes in it who answered (`ServedBy`) and what the
  plugin reported (`Use`), and the edge calls `accounting.Service.Record`
  once at the end. The value of a request comes from the cost the plugin
  reported, else from the prices of the model card, else from the price
  catalog. The billing kind of the credential turns the value into a charge.
  Peer requests have a value and no charge. A video is priced when a poll
  first sees it completed, as a `Continuation` event that adds amounts and no
  request. Probes and other internal calls carry no report.
- Budgets block before routing: `auth` answers a `POST` of a router token
  whose enforced budget is spent with 429 `insufficient_quota`.
- Responses state (`router/response_state.go`): a stored response keeps the
  input of its own turn, and the router expands `previous_response_id` or
  `conversation` into the whole history. A plugin with
  `responses_state = "upstream"` gets the upstream response id instead, with
  the credential that owns it. When that account is out of reach, the plugin
  gets the history.
- `allowDisabled` probe paths bypass the disabled gate; virtual short-circuit
  runs before the credential gate.
- Virtual models fan out through the router re-entrantly in list order, on
  every endpoint (`providers/virtual/adapter.go:fallThrough` over the
  `provider.MemberRouter` port). The outer grant travels in ctx (`router/service.go:withOuterGrant`).
  A virtual model reports the largest member context window
  (`virtual.FoldMembers`). Chat and embeddings skip a member whose cached
  window is below the `models.EstimateInputTokens` estimate; an unknown
  window is tried. All skipped fails as `ErrContextLengthExceeded`.
  Resolving a virtual model marks ctx with the virtual grant
  (`withVirtualGrant`): member calls under it skip the provider/model rules,
  and the credential gate applies the token's credential rules only to
  member providers the token allows; other member providers use every
  credential. Members stay closed to direct calls. A member denied by
  credential rules fails over like an unavailable one. `nil` token with no
  snapshot stays unrestricted (admin probes only).
- Response model identity: non-virtual chat and embeddings responses carry
  the routed id (`router/service.go` for unary, `router/model_stamp.go`
  rewriting every SSE data frame for streams). Virtual requests pass the
  member's stamped value through, so clients and metrics see the member
  that answered; the Anthropic and Responses envelopes take the model from
  the response, and stored records keep the requested model for token
  checks.
- Streams commit on the first byte (`httpkit.StreamWriter`): a failure
  before any output answers with its real status and JSON envelope; after
  it, an SSE error frame. `api/v1.StreamMetricsTap` reads the last `usage`
  frame and the answering model for metrics.
- The gate resolves to credential ID allow-lists carried in
  `luaplugin.HandlerMeta.AllowedCredentials` and enforced inside
  `credentials.list/get` (nil = unrestricted). Go adapters (`custom`,
  `virtual`) receive the gated credential slice directly.
- Token credential scopes (`models.CredentialScope`) union with the legacy
  flat `allowed_credentials`: scope `{provider, all}` covers future keys.

## Router networks

Routers in a network share provider capacity. A model id names one upstream
on every router: `kiro/glm-5` runs on this router's own kiro keys and on
the kiro keys peers share, pooled under that id. No id names a network.

- Pool (`router/pool.go`, `network/dispatch.go`): after `resolveRequest`,
  every endpoint (chat, stream, embeddings, images, audio, moderations,
  video submit) runs through `pooled`. Without a peer offer for the provider
  id and model, or under the network execution mark, the request takes the
  local path unchanged. Otherwise `network.Service.Run` ranks the local leg
  (weight: usable gated keys, 1 when keyless) with the offers of every
  joined network and tries each once. The local leg exists only when the
  local catalog names the model, an override adds it, or the catalog is not
  cached yet. Token key scopes filter the local leg only: peers stay
  available. A local gate failure drops the local leg. `network.Classify`
  applies the peer failover rules to local errors. When every offer is
  muted the pool answers 429 with the soonest `Retry-After`.
- Network-backed rows (`provider.TypeNetwork`, `providers/network` stub
  adapter): the network service creates a row for every offered provider id
  that has no row, so token rules, overrides and virtual members can name
  it. Rows stay while peers are offline and go when the router leaves the
  last network. Creating a local provider with that id (custom create,
  plugin seeding) takes the row over in place. Deleting a local provider a
  peer offers turns it back into a network-backed row and drops its keys
  and shares. A network-backed row a peer offers cannot be deleted
  (`provider_offered_by_network`). Backups carry these rows.
- Models (`modelinfo`): merged views list local models, then models only
  peers offer under the same id (`Local`, `Nodes` on each view).
  `PeekCard` gates requests on the local card, else a peer's. Model import
  probes local models only.
- Grants: the router checks a `models.Grant` (subject, subject id,
  `AccessRules`), never a token. A router token yields one; a share yields
  one narrowed to its provider, models and keys. `nil` stays the admin
  listener. Logs carry `token_id` or `network_id` through
  `Grant.LogAttribute`; metrics take the token dimension from token grants
  only.
- Identity and roster (`network/identity.go`, `roster.go`): one Ed25519
  key per membership, sealed with the credential cipher. The node id is
  base32 of the key's SHA-256. The network id is the SHA-256 of the
  founder's self-signed genesis admit. Every member may admit and remove.
  Records carry a per-signer sequence; a remove names the last sequence of
  the subject that stays valid, the lowest one wins, and members derive by
  fixed point, so every node with the same records sees the same members.
- Invites (`invite.go`, `sync.go:serveJoin`): a one-time Ed25519 key. The
  code carries the seed and every member address with its node id. The
  joining node signs the TLS exporter value with it. The issuer counts the
  use and signs the admit; another member forwards the claim
  (`invite_issuer_offline` when the issuer is unreachable).
- Links (`links.go`): `GET /cluster/link?network=<id>` on the public
  listener, outside dashboard auth. WebSocket carries mutual TLS 1.3 with
  the node keys, then yamux. Both sides of two reachable nodes dial; with
  two links up both keep the one the lower node id dialed. A node without
  an address keeps at most 16 links. A node is reachable while a member
  dialed its address in the last 5 minutes (`inbound_dialers` in its state).
- Sync (`sync.go`): anti-entropy on every link every 10 s and on change:
  roster records by per-signer sequence, signed node states by version,
  catalogs by digest. States persist in the cache file so a restart knows
  where to dial. A removal reaches the removed node over one last sync
  before its link closes.
- Streams (`streams.go`): every stream starts with a `streamOpen` frame.
  Only the origin routes. A relay splices one unrelayed stream to a direct
  neighbor; the relayed stream runs TLS again end to end, so the relay sees
  ciphertext and the target authorizes the far end, never the relay.
- Offers (`offers.go`): rebuilt every 2 s from the shares, the cached local
  model lists and the credential state (`UsableKeys`: enabled, not expired,
  not closed as a whole, not unhealthy; keys out of quota stand in when no
  other key is left, so peers see the reset). Weight is the free key count, 1 for providers
  without credentials. In-flight counts the node's own client requests on
  those keys too. Upstream identity is `plugin:<plugin id>#<type key>` or
  `<provider id>@<base URL>`; per provider id the origin uses the identity
  it serves itself, else the one most nodes offer.
- Dispatch (`dispatch.go`, `remote.go`): score is (open requests + 1) /
  weight; two candidates drawn by weight lead, the rest follow by score.
  Rate limits and `network_busy` mute the candidate until `Retry-After`,
  stale offers wait for a new state, link failures back off the node.
  Streams fail over only before the first byte (`httpkit.FirstByteGate`).
  Peer legs send the OpenAI shape with the same model id. Video jobs store
  the peer offer that took them (`video_jobs.network_id`, `node_id`,
  `share_id`); polls, downloads and continuations go there.
- Peer requests (`peer.go`, `httpapi.BuildPeerMux`): the stateless `/v1`
  routes only. The middleware checks membership, loads the share named in
  `X-LLM-Router-Share`, enforces its concurrency limit (429
  `network_busy`) and sets `requestsource.ContextWithPeerGrant`, which also
  marks the request as running for a network. Under that mark the pool runs
  the local leg only and `resolveRequest` refuses a network-backed row
  (`ErrNetworkReentry`, 508). `virtual` and network-backed rows are never
  shareable, so a router never offers capacity it gets from peers.
- Network-backed rows store their model automation off
  (`provider.PinNetworkSettings`).

## Plugin execution

- `luaplugin/exec.go:handlerCallEx` is the single call site: pooled `LState`
  per call (`luaplugin/statepool`: per-plugin buckets keyed by
  `<pluginID>\x00<typeKey>`, `LUA_POOL_BUCKET_SIZE` idle states per bucket,
  default 16, excess closes on return, update/disable/delete
  invalidates), rebind of per-call globals, source load, handler lookup
  (including `jobs.<name>.run` for `job:<name>` invocations), `PCall`,
  terminal-error decode. Lua error tables matching
  `{message, code?, param?, status?, headers?}` become `ProviderError`;
  everything else becomes `PluginInternalError` with crash accounting.
- Lua memory settings: `LUA_STATE_MEMORY_LIMIT` (default `128MiB`) bounds the
  live heap of a state. A state that keeps more than
  `LUA_STATE_RETAINED_LIMIT` (`16MiB`) after a call closes instead of
  returning to the pool. `LUA_PLUGIN_IDLE_MEMORY_LIMIT` (`256MiB`) bounds the
  idle states of one plugin, and `LUA_STATE_IDLE_TIMEOUT` (`5m`) closes
  unused ones.
- Failure-triggered health verification runs detached: a client request
  (`HandlerMeta.Traffic`) that fails with a code a key can cause marks every
  credential `credentials.list/get` returned in it suspect
  (`luaplugin.suspectsCredentials`). The healthcheck service bounds check
  frequency by cooldown and disables only on an explicit unhealthy verdict
  with the provider `disable_failed_credentials` switch on. Off reports the
  verdict without touching the credential.
- Provider config composes in `composeProviderConfig`
  (`internal/services/provider/gorm_convert.go`). It owns the defaults:
  the model automation switches (`provider.ModelAutomationDefaults`) read
  their default until a value is stored (`test_imported_models` defaults
  to `false`; the other switches default to `true`). Readers never apply
  their own default.
- Request handlers run `(ctx, request, reply)`. `chat` answers streaming and
  non-streaming calls through the same `reply`.
- `test_credential(ctx, credential)` returns `status`, `message` and
  `retry_after`. `test_model(ctx, model)` returns `status`, `message` and
  `sample`. Statuses: `healthy`, `limited`, `unhealthy`, `unknown`.
- `credentials.validate(ctx, data)` and `settings.validate(ctx, values)` check
  form input before it is stored.
- Dashboard model test (`POST /dashboard/models/test`) delegates to
  `test_model`: resolve, `HasHandler` gate (`unsupported` with no live
  request, including Go backends), bounded invoke, verdict mapping
  (`healthy`/`quota_exceeded`/`unhealthy`/`unknown`; `unhealthy` surfaces as
  `model_unavailable` for explicit dashboard disables). Probes never mutate.
  `ModelInfo.ProbeEndpoint` picks the probe endpoint of a model.
- Model import (`maintenance/model_import.go`) runs after the manual import
  (`POST .../models/refresh`) and after each automatic sync. Models of the
  list without a `model_imports` row are new. With `test_imported_models`
  on, it probes the enabled new models, except image and video ones,
  4 at a time. With `disable_failed_models` on, it disables the
  `model_unavailable` ones. Then it records every new model. One import
  runs per provider at a time.
- Model check (`maintenance/model_check.go`, `maintenance/model_recheck.go`):
  a local Lua leg that fails with `not_found` or `model_unavailable`
  (`router.suspectModel`, before `dropMissingModel`) hands the model to
  `SuspectModel`. With `disable_failed_models` on, a detached probe
  disables it on a `model_unavailable` verdict. Image and video models
  never probe; one model checks at most once per 5 minutes. Non-terminal
  probe failures (`unknown` / inconclusive, `quota_exceeded`,
  `upstream_error`, transient limits) from imports, `SuspectModel`, or
  manual tests schedule a single `model_rechecks` row per `(provider_id,
  model_name)` for `+24h` (skipping disabled models and image/video);
  `runDueModelRechecks` probes due rows on the maintenance tick and
  clears or reschedules them without a retry cap.
- Credential, settings and proxy forms are views. The declaration is checked at
  install, and unknown fields fail.
- `proxy = { countries, direct_fallback, auto_pool, view }` declares the proxy
  hints of a provider and its extra proxy form fields (`auto_pool = false` is a
  dashboard recommendation, not a block).
- `jobs.<name> = { every, on_start, timeout, run }` validates at install.
  `every` is 1m to 24h, `timeout` is 1s to 15m. `run` gets `{ job, reason }`.
  Runs of one job never overlap. `ctx.jobs:trigger(name)` starts a job early.
- Proxy source keys qualify per plugin (`<plugin id>:<key>`). The Lua feed
  bridge accepts http, https, socks4 and socks5 entries on public hosts
  (optional `user[:pass]@` credentials) into the free pool. The
  external proxypool library owns candidate ingestion, health checks,
  scoring and cache lifecycle. `proxypool.Service` owns the read-only
  `Query`, `Require` (demand-driven acquisition: waits on the free pool, never
  falls back to direct itself), custom-pool CRUD, `MarkDead` (proxy faults only, called from the
  plugin HTTP client: TLS/DNS faults ban, reset/refused/broken-pipe/truncated
  body mark the proxy suspect), lane scheduler adapter, adaptive limiter, foreground/
  background modes and network-health breaker. Only checked proxies persist.
- `providers/virtual/adapter.go:firstByteGate`: failover continues only
  before the first byte reaches the client. After that the stream belongs
  to one member.

## Docker

- The manifest table `docker = { images, builds, limits }` enables `ctx.docker`
  (`luaplugin/docker.go`) and owns the policy. `DockerManifest.Directives()`
  turns it into `dockerhost.Directives`. Without the table every `ctx.docker`
  call fails. Optional `limits.configurable` and `allocation` keep Plugin API
  3.0. Every Docker policy build goes through `luaplugin` budget helper: it
  loads `plugin_docker_budgets` (no row means the default `docker.limits`
  budget), clamps to the aggregate minima and Docker host `NCPU`/`MemTotal`,
  and writes per-container limits. Non-opt-in plugins keep per-container
  ceilings. Gateway and netns limits stay fixed and outside the budget.
- Plugin permissions (hosts, Docker table, libraries, `unsafe`) are exposed in plugin and store responses for display only; install and update endpoints do not require an approved digest.
- A Docker plugin stays disabled while no Docker host is configured: install and update store it disabled, enabling fails with `ErrDockerUnconfigured`. Removing the host disables these plugins through the connection removed hook. Installing or updating an enabled Docker plugin runs `dockerhost.Refresh`: it prepares the declared images, pulls tag-only references again on update, and once every image is ready removes the containers on an outdated image (`retireOutdated`).
- Provider gate (`luaplugin.pluginIdle` over `provider.AnyEnabled`): while a plugin serves provider types and none of their providers is enabled, container create and start calls fail with `provider_disabled`. The last provider disable or delete stops the plugin's containers after its `stop` hook.
- Platform split: `connection_kinds_windows.go`, `connection_kinds_freebsd.go` and `connection_kinds_local.go` (Linux, macOS) own the ways a router reaches Docker. `ConnectionSettings.connection_kinds` hands them to the wizard, and `validateEndpoint` refuses the rest. Each platform registers its own routes through `registerDockerPlatformRoutes`: WSL on Windows (`dockerhost/wsl_windows.go`, `dashboard/docker_wsl_windows.go`), local sockets on Linux and macOS (`dockerhost/local_docker.go`, `dashboard/docker_local.go`), none on FreeBSD, which has no native Docker.
- Local Docker (`dockerhost/local_docker.go`) finds sockets in `DOCKER_HOST`, the Docker CLI contexts of the router user, and the system, rootless and Podman paths. It pings each one and names what blocks it: no access, daemon stopped, no answer. The router never escalates. It shows the command for the operator to run. A failed local socket dial is the `local_socket` stage, the socket behind SSH stays `socket`.
- WSL setup (`dockerhost/wsl_windows.go`) runs `wsl.exe`. It lists distros, probes Docker as root and adds a `docker.socket` drop-in that listens on `127.0.0.1:2375`. `dockerd -H fd://` serves every socket systemd passes. It turns systemd on in `/etc/wsl.conf` and terminates the distro first when systemd is off.
- WSL keeper (`dockerhost/wsl_keeper_windows.go`): WSL stops an idle distro, and systemd services do not count as activity. While `docker_connections.wsl_distribution` is set, the router holds `wsl.exe --exec sleep infinity` in that distro and restarts it with backoff. `ResumeConnection` starts it before plugin `start` hooks, `PutConnection` switches it, `Close` ends it.
- One live session per settings revision (`dockerhost/service.go`): connector, Engine client, daemon info, resolved dial mode. Saving the connection drops it. Failed calls keep it: the connector redials a lost SSH connection.
- Leaving a host (`PutConnection` with a new endpoint or namespace, removal included) first runs `clearNamespace` on the stored session: it holds the lock of every owning or installed plugin and removes every object of the namespace. A failure returns `ErrHostCleanup` (dashboard code `docker_cleanup_failed`) and keeps the stored connection. `LeaveHostObjects` (`?leave_host_objects=true`) skips the removal.
- Objects carry `io.llm-router.*` labels (namespace, plugin, key, service, role, spec hash). Names `<namespace>.<author>.<plugin>.<key>[.<service>]-<hash8>` make creation atomic. A name match without our labels is an ownership conflict.
- Containers join an internal network per plugin (standalone) or per compose project. One gateway container per plugin joins those networks and the `<namespace>.egress` bridge. Its proxy applies `netguard.HostAllowList` and public-address dials; containers get proxy variables with a per-gateway token.
- Reconcile renders the engine config, hashes it with the files into the spec label and recreates on change. Memory and CPU stay out of that hash. A memory or CPU drift updates the container in place. An update failure keeps the previous limits and does not recreate. A container whose image ID differs from the one its reference resolves to is recreated too. Images prepare in background tasks keyed by reference; builds download the context through `httpclient.New`. The gateway image is imported from the embedded payload.
- `open_http` clients dial per new connection: `route` dials the container address on the host or through SSH `direct-tcpip`, `relay` runs `gateway relay` by exec. Transports are cached per plugin, target and port.
- Cleanup: plugin delete waits for the `uninstall` hook, then removes every plugin object. A failed removal fails the delete and keeps the plugin row. Plugin disable stops its containers, shutdown stops every namespace container after the hooks, an hourly sweep removes objects of plugins no longer declaring Docker. Every 30 s the router polls gateway logs for blocked egress and stops the running containers of inactive plugins (`StopInactive`, `Policy.Active`): the daemon starts on-failure containers again after its own restart.
- Locks (`dockerhost/service.go`): target operations hold the plugin lock shared plus a per-target mutex. Plugin-wide teardown (`RemovePlugin`, `StopPlugin`, each swept owner) holds the plugin lock exclusively, so no target operation overlaps a removal. The sweep checks an owner again under that lock.
- A stopped container keeps the endpoint of a network removed under it and then fails to start. `ensureGateway` and `reconcile` replace a stopped container that holds an endpoint of a network that no longer exists (`holdsRemovedNetwork`). The gateway keeps its proxy token.

## Error contract

- Domain errors live in `internal/errors`: sentinels (`ErrNotFound`,
  `ErrTimeout` → status `timeout`, `ErrRateLimited`,
  `ErrContextLengthExceeded` → 400 `context_length_exceeded`, …) + simplified
  `models.ProviderError{StatusCode, Message, Code, Param}`. No
  `strings.Contains` matching anywhere.
- `ToAPIError(err)`: renders `ProviderError` verbatim (status sanitized to
  400..599, empty code defaults to `server_error`); sentinels map through the
  fixed table. `ErrorTypeForCode` maps wire codes to OpenAI error types.
- Plugin `not_found` (code `not_found`) evicts the model from the info cache
  on every routed path (`router/service.go:dropMissingModel`).
- Terminal tables validate strictly at the Go/Lua boundary: missing or
  empty `message`, out-of-range `status`, empty `code` and non-string
  `param` reject the table as `PluginInternalError`.
- Edge layers render through `v1.WireMessage` (`handleRouterError`,
  `handleCompatRouterError`, SSE error frames, dashboard chat): plugin
  messages verbatim, the Go `Error()` prefix never reaches clients.
- Plugin `proxy_url` values pass `executionContext.admitProxy`: served in
  this execution by `proxies.query`/`require`, or held by a router pool
  (`proxypool.Service.AdmitProxyURL`). Feed and import candidates on
  non-public hosts never enter the free pool (`candidateURL`).

## Transactions

- One public method owns one transaction per file when the operation must be atomic. Examples: `token.Create/Delete/Regenerate` (token and join rows), `provider.Delete` (foreign keys cascade credentials and model overrides, then cached health verdicts and model rows clear), metrics bucket persist (base row and dimension children).
- The database and cache files share no transaction. Cross-file writes go to the database first, then the cache. Plugin storage `set` writes the routed file first and then removes the key from the other, so an interrupted write duplicates instead of losing.
- Each transaction holds one pooled connection: `MaxOpenConnections=16` per file, WAL, `_txlock=immediate`. Writers serialize on the database lock.
- Each migration runs in one transaction with its `schema_migrations` row.
- `repository` wraps `ErrNotFound` with `%w`. Services match it with `errors.Is`.

## Lifecycle

- `db.OpenSQLite` connects both files, configures each pool, asserts open
  state (`AssertOpenState`: WAL, foreign keys, SQLite >=3.35.0), migrates
  the cache schema (`migrations.RegistryCache`), copies legacy cache tables
  out of single-file databases once, then migrates the primary schema
  (`migrations.RegistryDatabase`, `schema_migrations` history per file,
  forward-only). A missing cache file recreates empty; orphaned `-wal` /
  `-shm` sidecars clear before open. `server.New` seeds providers
  (`EnsureSeeded`), builtin repos (`EnsureBuiltinRepos`) and the builtin
  `auto` pool row; failures stop startup.
- `metrics.Stop`: workers join, `eventCh` drains, all in-memory buckets
  flush. The same flush runs every minute; buckets return to memory when a
  write fails.
- `maintenance.Start(ctx)`: one goroutine, one 60s tick, independent work
  (due plugin jobs with overlap-skip and 4-worker bound, model sync and import).
- Startup (`server.runStartup`) runs in the background once the listeners
  serve, so the dashboard never waits for Docker or plugins: Docker resume,
  then `RunStartupRefresh` (`on_start` jobs) and the `start` hooks under one 30s gate, then `maintenance.Start` and the Docker
  sweep. Failures log, never fail startup. Shutdown waits for it to stop.
- `luaplugin` lifecycle hooks (`lifecycle.go`): `install`, `update` and
  `uninstall` run once per plugin, `start` and `stop` once per enabled
  provider. Plugins run in parallel, the providers of one plugin in order.
  Each call has 30s. Failures log and never block. Install/update/delete dispatch
  detached after commit; startup runs in the startup gate, one lifecycle
  step per plugin; shutdown runs before metrics stop; provider disable
  transitions dispatch from the provider service only
  (`Update`/`Delete` are the trigger sites); plugin
  enable/disable toggles dispatch from `SetDisabled` (`enable`/`disable`
  reasons). The plugin registry serves enabled types only; disabled rows
  stay inventoried and fail with `provider_disabled`.
- A plugin that stops serving a type deletes its providers through
  `SetOnTypesRemoved` (`provider.DeleteByTypes`): plugin delete runs it
  before the row delete, and an update that drops a type runs it after the
  commit. A failure fails the plugin change. Startup deletes providers whose
  type has no Go adapter and no plugin row (`startupCleanup`,
  `provider.DeleteWithoutBackend`). A disabled plugin keeps its providers.
- Detached lifecycle steps run one at a time per plugin ID, in launch order
  (`lifecycleOrder` in `luaplugin/lifecycle.go`). A disable step is the `stop` hook plus
  stopping the containers. A delete waits for its
  hook and the Docker removal before it returns, so a following install
  starts after the old teardown. Docker calls outside lifecycle
  hooks wait for the plugin's pending steps (`dockerBridge.settle`), so a
  request right after startup or install waits for its containers.
- Shutdown enters one path (SIGINT/SIGTERM, the Windows stop event of
  `llm-router daemon stop`, or a listener error): background
  writers stop (startup plugin work, maintenance, proxy flush, events prune, Docker sweep),
  hooks, plugin containers stop (20s), metrics
  flush, then both listeners `Shutdown` (in-flight requests wait only
  until the 10s timeout expires, so the shutdown response is always
  delivered), then the events queue drains.
  `Close` vacuums all three files after checkpointing each write-ahead
  log; vacuum failures never skip the remaining closes. `make stop` runs
  `llm-router daemon stop`, which kills only past 5 minutes; the frontend
  is always killed.
- `proxypool.Service.Start(ctx)` starts the proxypool library scheduler and
  the 3s cache flush loop. The library owns check lanes, foreground and
  background modes, adaptive concurrency, suspect handling and the network
  breaker. Only validated proxies persist. Cancelling the context stops it.
- `proxypool.New` loads the persisted library cache and surfaces read errors
  during server construction.

## Storage

SQLite (`internal/db/sqlite.go`, `OpenSQLite`) owns three files.

| File | Variable | Release default | Holds |
|---|---|---|---|
| Database | `DB_PATH` | `~/.local/share/llm-router/llm-router.sqlite3` | Instance settings, dashboard password, proxy pools and entries, tokens and rules, providers, credentials, model overrides, virtual models, provider virtual settings, plugin repos, plugins, hosts, durable plugin storage, Docker connection, registry logins, plugin Docker budgets, network memberships, roster records, invites, shares |
| Cache | `CACHE_PATH` | `~/.cache/llm-router/llm-router.cache.sqlite3` | Rebuildable state: sessions, proxy states, model info snapshots and rows, model imports, the downloaded model ranking, credential blocks and health, TTL plugin storage, metric buckets and dimensions, video jobs, response records, message batches, network node states |
| Events | `EVENTS_PATH` | `~/.local/state/llm-router/llm-router.events.sqlite3` | Operator telemetry, pruned on startup and hourly after `EVENTS_RETENTION_DAYS` (default 3, minimum 1), `auto_vacuum=INCREMENTAL` |

- The variables carry the `LLM_ROUTER_` prefix: `LLM_ROUTER_DB_PATH`, and so on. Table rows name them without it.
- The lifecycle framework (`github.com/TheSlopMachine/lifecycle`) owns `serve`, `daemon`, `config`, `status`, `update` and `version`, the configuration file, installation detection, the service manager and the instance lock. Its `docs/PLAN.md` describes them.
- `GET` and `POST /api/llm-router/dashboard/update` serve `Run.Updater` of the framework (`internal/dashboard/update.go`). The framework decides whether the router can update itself, runs the update and records its result. A package install updates through the package's root update agent.
- A development build runs the development profile: `.dev` files in the same directories (`llm-router.dev.sqlite3`, `llm-router.cache.dev.sqlite3`, `llm-router.events.dev.sqlite3`, `.env.dev`). The credential key file is shared between profiles.
- The instance lock sits next to the database (`config.LockPath`): one server per database.
- A change to a setting key, its name or its format adds a migration to `config.Migrations` and a fixture to `cmd/testdata/configuration`. Released migrations are frozen.
- `internal/db/migrations` owns every table. `internal/db/record/` holds the row shapes.
- Reads and writes go through `internal/db/query` with typed clauses (`make sql-policy-test`). `repository.GormRepository` owns the generic operations: 500-row upsert batches, `Clear` as the only `AllowGlobalUpdate` path. `maintenance.go` owns the only raw statements: checkpoint, vacuum, freelist count, optimize, backup, events prune.
- The DSN pins foreign keys, WAL, synchronous NORMAL, busy timeout and the immediate lock.
- Cache rows reference database rows without foreign keys. Deletes clear related cache rows explicitly. Deleting the cache file while stopped signs operators out, and the cache refills.
- Foreign keys cascade: a provider delete removes its credentials, model overrides, managed virtual models, virtual members, virtual setting and token allow-list rows. A plugin delete removes hosts, durable storage and the Docker budget. A metric bucket delete removes its dimension rows.
- Provider `proxy.pool` references `proxy_pools` with RESTRICT.
- `virtual_models.name_key` is UNIQUE and signals duplicate names.
- `plugin_storage.expires_at` routes a row: TTL rows live in the cache, durable rows in the database.
- Metrics persist one `metric_buckets` row plus dimension rows (`metric_bucket_providers`, `metric_bucket_models`, `metric_bucket_tokens`, `metric_bucket_error_types`). Provider dimensions carry no duration columns.
- Metric buckets live in three tiers (`metrics/tiers.go`): minutes for 2 hours, local hours for 62 days, local days for `METRICS_RETENTION` (default `730d`). Every flush adds each request to all three, so a query reads exactly one tier (`spanTier`) plus the minutes still in memory. A request counts at its start time, so a long stream adds to rows stored earlier.
- `internal/calendar` computes the hour, day, week, month and year periods in the router time zone (`instance_settings.time_zone`, empty follows the host) with their bins. Hours and days start on the local clock, also in zones with a 30 or 45 minute offset and on clock changes. A zone change applies to new rows only.
- `metrics.QueryUsage` sums the model dimensions into the bins of one period. A bin is marked approximate when its tier is wider than the bin, or when the row was split from a wider bucket of an older version. It leaves out virtual models: a member that answers a virtual request records it under its own id.
- Amounts are whole micro-USD. Meter states live in memory (`meters`) and reach `meter_states`, `meter_samples` and `meter_consumption` every minute, in the same tiers as metrics. A deleted provider or credential loses its states and keeps its history.
- Budgets keep no spend of their own: `metrics.Sum` recounts the period every minute, and each request adds to it at once.
- `plugin_catalogs` holds which credential lists which model and the meter group of each model, as of the last catalog fetch.
- `proxypool.gormCache` buffers proxy states in memory. `Set` stages a state. `Flush` writes 500-row upserts, one transaction per 20000 states. The 3s `flushLoop` calls it.
- `GET /api/events` filters the events file by `severity` (minimum), `id`, `start`/`end` (RFC3339), `filter.<key>[=<value>]` and `exclude.<key>[=<value>]`. Default limit 50.

### Credentials at rest

- `credentials.data` stores `llmr-enc:v1:<base64>`: AES-256-GCM through the `credential_cipher` serializer. `docker_connections.secrets` and `docker_registry_credentials.secret` use the same serializer.
- The key comes from `CREDENTIALS_KEY` or `CREDENTIALS_KEY_FILE` (created with mode 0600 when missing) and installs before `OpenSQLite`. Without it every credential read and write fails.

### Backups, orphans, and cache

- `datamanagement` owns backups, orphan credential cleanup, and rebuildable cache clearing. A backup is a zip: `manifest.json` (format version, router version, sections, secrets mode), `data.json`, one `plugins/<plugin id>.lua` per plugin without a stored store repository. Format version 1 carried every plugin source and still imports.
- A full export includes every available section in `sectionOrder`: `settings`, `plugins`, `proxy`, `providers`, `virtual_models`, `tokens` (`tokens` is omitted when `secrets` is `none`). `provider_ids` scopes an export to those providers plus the plugins and proxy pools they need (`sectionRequirements`). Docker settings, plugin Docker budgets and discovered proxies never enter new backups; older archives that contain them are accepted on read and those sections are ignored.
- The plugins section holds every store repository, built-in ones too. A store plugin is a reference: repository, file path and the digest of its approved permissions. The import downloads it and refuses a file with another plugin ID or other permissions. A plugin uploaded by hand, or one whose repository was removed, carries its source.
- The virtual provider row and provider-managed virtual models stay out: every router rebuilds them (`provider.RouterManaged`). Network-backed provider rows travel so token rules and virtual members keep their references; network memberships, roster records, invites and shares never enter a backup.
- `credentials.provider_id` is a soft reference (no FK cascade from `provider_instances`). Uninstalling a plugin deletes its provider instances while keeping its credentials as orphans without running `on_delete` hooks; reinstalling the plugin recreates the default provider row and reattaches those credentials. `credential.ListAll` excludes orphans; `ListOrphans` and `DeleteOrphan` inspect and delete them. Explicit provider `Delete` and `PurgeProvider` remove the provider's credentials as before.
- Secrets are the values sealed at rest plus token hashes. Modes: `router_key` seals them with the credential key, `password` with an Argon2id key (parameters in the manifest), `plain` writes them as JSON, `none` leaves out credentials and tokens. The manifest `check` proves the key before anything is read.
- An import always plans every section the archive carries (`backup_import.go`). The preview counts it; the import runs it and stops at the first failed step. Identifiers stay: providers, credentials, virtual models and tokens restore under their backup IDs through each service's `Restore`. A credential without a stored ID lands on a stored credential of the provider with the same data; a token on the stored one with the same hash. Token rules follow the credential mapping. References to providers, pools and credentials that will be missing are dropped with a warning. Restore mode removes stored items that the file lacks.
- `ClearCache` wipes rebuildable caches across owning services: discovered proxies (`proxy_states`), model catalog snapshots and re-checks (`model_info_*`, `model_rechecks`), plugin repository caches (`plugin_repo_*`), `credential_health`, ephemeral plugin caches (`plugin_catalogs`, cache-DB `plugin_storage`, in-memory `ctx.cache`), and downloaded datasets (`datasets`, falling back to embedded snapshots). Sessions, metrics, events, meters, credential blocks, and durable configuration stay intact.

### Dashboard authentication

- One operator, no accounts. `dashboard_password` holds one bcrypt hash (row id 1). Login takes the password only.
- `passwd` sets the first password. `serve` refuses to start without one (`admin.ErrPasswordNotSet`). Containers set it in the entrypoint with `--password-stdin --if-absent`.
- Failed logins lock out per socket peer address (`login_limiter.go`), never by `X-Forwarded-For`.
- A session lives 8 hours, or 30 days with `remember_me`. Use moves the expiration forward. Without `remember_me` the cookie ends with the browser session. With it the cookie carries the server expiration and is reissued when it moves.
- Sessions store the token hash as primary key, never the token.
- A password change keeps existing sessions. The admin listener needs neither password nor session.

## Logging

One owner logs a failure at its real level: the layer that handles it. A service that returns an error logs it at debug at most. The dashboard handler (`logFailure`: status picks the level), the `/v1` handler (`APIError.LogLevel`), a background job or startup code logs it once, with the failing operation as keys.

| Level | Use | Examples |
|---|---|---|
| Debug | Flow, lookups that miss, a choice the operator made | A disabled plugin skipped by discovery, a validation rejection |
| Info | A state change the operator would audit | Credential created, plugin installed |
| Warn | A handled failure that degrades service, or a client denied by a rule | A rejected credential, a conflict, a token rule denial |
| Error | A failure the user must act on, or an unhandled one | A failed write answered with 5xx, an upstream outage after every credential failed |
| Fatal | The process cannot continue | |

- A failure the caller caused (bad input, a rate limit, an exhausted quota, a disabled provider) never logs at Error.
- Messages are one stable sentence per call site: `Subject verb-phrase`, sentence case, present tense, no values. Failures read `X fails`, beside `X succeeds` and `X misses`. Values go into keys.
- Every message starts with a capital letter. `TestLogMessagesUsePresentFailureForm` enforces the case and the failure form for Go code.
- `ctx.log` writes one line through the router logger (`luaplugin/logging.go`)
  at `debug`, `info`, `warn` or `error`. The router attaches `plugin`,
  `operation`, `type`, `provider_id`, `model` and `token_id`, and ignores plugin
  fields with these names. The events handler displays and persists the line.
- Keys use `snake_case` full words from `docs/EVENT-KEYS.md`. `operation` and `code` carry bounded values. `error` carries variable text and is never a filter.

## E2E suite

`scripts/e2e/` drives the public API, auth/token rules, dialogue scenarios, negative validation, and safety checks black-box against a dev stack (`make e2e` runs it against the running stack with no restart). Quota (`quota_exceeded`, `insufficient_quota`), payment, rate, missing-model, and fallback outcomes fall through or skip with reason; router/plugin faults fail. It runs the deterministic mock plugins in `test/e2e/plugins/` by default; set `E2E_MODE=live` to run store plugins against real upstreams. Exit 0 means clean.

## Where a change goes

| Change | Touch |
|---|---|
| `/v1` endpoint | steps below |
| Dashboard API route | handler with swag annotations in `internal/dashboard/<area>.go`, route in `dashboard/handler.go`, `make init` (OpenAPI and `web/src/lib/generated`), client method in `web/src/lib/api.ts` |
| Dashboard error the UI branches on | an `errorCode*` constant in `dashboard/handler.go` (sent as `code` by `jsonErrCode`, or by `serviceErr` for a sentinel), the `ApiErrorCode` union in `web/src/lib/errors.ts`, a check with `errorCode(e)` |
| Dashboard page | `web/src/pages/<panel>/`, `PANELS` and `nav` in `pages/Dashboard.svelte`, keys in `web/src/lib/i18n` |
| UI text | `web/src/lib/i18n/types.ts`, `en.ts`, `ru.ts` |
| Spacing, insets, control sizes | FUI (`@fuckyouryan/fui`, its `docs/LAYOUT.md`): the default of the container or widget; the page only picks containers. The rules `make check-frontend` enforces live in `scripts/fcheck/layout.go` |
| Table or column | numbered migration in `internal/db/migrations` (registry in `0001_initial_schema.go`), row shape in `internal/db/record`, table list in `internal/db/sqlite_test.go`, the owning service, "Storage" below |
| Provider setting | the owning service: provider config keys (`provider/gorm_convert.go`, seeded-provider allow-list in `dashboard/providers.go`) or a table of that service (`provider_virtual_settings`) |
| Backup section | `Section` and `sectionOrder` in `datamanagement/backup.go`, collect in `backup_export.go`, a plan builder in `backup_import.go`, a `Restore` in the owning service, its count in `Stats`, its title in `web/src/pages/settings/backup.ts` |
| Plugin API function or handler | `luaplugin` (`descriptor.go`, `declare.go`), `luaplugin.PluginAPIVersion`, `docs/PLUGIN-API.md` |
| Docker rule or Lua function | rules in `dockerhost`, Lua argument mapping in `luaplugin/docker.go`, Engine calls in `dockerengine`, `docs/PLUGIN-API.md` |
| Manifest field | `luaplugin/manifest.go` |
| Event key | the log call, a row in `docs/EVENT-KEYS.md` |
| Make target or variable | `scripts/`, `Makefile`, `scripts/help.txt`, `scripts/README.md` |
| CLI command or text | `cmd/` (a `lifecycle.Command` in `Program`), `internal/i18n/messages_en.go` and `messages_ru.go`; the framework commands change in the lifecycle repository |
| Setting | `internal/config/config.go` (key, `Config` field, `key.<NAME>` text), plus a migration and a fixture when an existing key changes |

### `/v1` endpoint

1. `models`: `Endpoint*` constant + `SupportsEndpoint` coverage.
2. `provider`: capability interface (`Transcriber` / `Speaker` / `ImageGenerator` / `Embedder` / `Moderator` / `VideoGenerator`) for Go backends.
3. `luaplugin`: `Handler*` constant and `RequestHandlers` in `descriptor.go`,
   validated in `declare.go`.
4. `router`: resolve + capability + gate + single call (see `route.go`).
5. `api/v1`: handler + `authorizeModel` + `recordRouteMetric`.
6. Plugin contract: extend `docs/PLUGIN-API.md` in the same change.

Edge translation: one plugin handler serves several edge routes. The edge
normalizes the wire shape, the router runs one pipeline, the plugin sees
one request table.

| Edge routes | Router pipeline | Plugin handler |
|---|---|---|
| `chat/completions`, `completions` (`ToChat`), `messages` (`ToChat`), `complete` (wraps as messages), `/v1beta/models/...` & `/v1/models/...` (`:generateContent`, `:streamGenerateContent`), `/v1internal:` (`generateContent`, `streamGenerateContent`) | `Complete` / `CompleteStream` | `chat` |
| `responses` family, `threads` runs, `messages/batches` entries | chat pipeline + `responses` / `message_batches` rows | `chat` or `responses`, whichever the provider serves (`CreateResponse`, `CreateRun`, `CreateBatch` convert first) |
| `audio/transcriptions`, `audio/translations` | `Transcribe` | `transcriptions` (edge marks the translation response) |
| `images/generations`, `images/edits`, `images/variations` | `GenerateImage` | `images` (`image_b64` / `mask_b64`) |
| `audio/speech` | `Speech` | `speech` (edge serves the native `format` bytes, no transcoding) |
| `embeddings`, Google `:embedContent` / `:batchEmbedContents` | `Embed` | `embeddings` (edge renders `base64` from float vectors) |
| `moderations` | `Moderate` | `moderations` (request gate keys on `chat/completions`) |
| `videos` submit/poll/content | `SubmitVideo` / `PollVideo` / `VideoContent` | `videos.create` / `videos.poll` / `videos.content` (`videojobs` maps local ids to upstream ids) |

`messages/count_tokens`, `responses/input_tokens`, and Google `:countTokens` run a local heuristic,
no upstream call. `models` list/retrieve read the cached catalog and
dual-serve the Anthropic shape, while `/v1beta/models` and `/v1internal:fetchAvailableModels` serve Google model shapes. New wire shapes that reuse a pipeline skip
step 3 and persist async state in `responses` / `message_batches` (see
`responses/service.go`, `batches/service.go`). Auth accepts `Authorization: Bearer`,
`x-api-key`, `x-goog-api-key`, and `?key=` across API routes; the `anthropic-version` header
selects the Anthropic success/error envelope, and `/v1beta`, `/v1internal:`, `POST /v1/models/...`, or `x-goog-api-key` select the Google error envelope via `writeCompatError` /
`handleCompatRouterError`.
