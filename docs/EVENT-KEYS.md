# Event Keys

Single source of truth for the metadata keys on persisted log events
(`GET /api/events`, `make log`, `llm-router logs`). `make`-syntax examples run verbatim;
angle brackets hold a real id taken from a prior query. The `msg` example
needs direct `/api/events` access (see below). The plugin-side
vocabulary in `docs/PLUGIN-API.md` (logging convention) owns Lua key naming;
this document owns the full filterable key inventory, query mechanics, and
the Go-core keys no other document lists. A change that adds, renames, or
removes an event key updates this document in the same change.

## Record shape

One event carries `id`, `timestamp`, `severity` (0-4), `message`, and free-form
`keys` (`internal/services/events/service.go:62-68`). Services log
`snake_case` keys with full words; machine data never lives in message text,
so filtering always targets keys, never substrings.

## Query mechanics

- `severity` is a minimum: `0` debug, `1` info, `2` warn, `3` error, `4` fatal.
- `limit` defaults to 50 (`internal/services/events/service.go:29-30`).
- `filter.<key>[=<value>]` predicates match metadata exactly; a bare
  `filter.<key>` matches presence only
  (`internal/services/events/service.go:38-43`,
  `internal/dashboard/events.go:97-130`). There is no substring or pattern
  match: `filter.code=rate_limit` works, `filter.reason=quota` never matches
  `quota_exhausted`. Message text is not filterable.
- `exclude.<key>[=<value>]` predicates drop matching rows; a bare
  `exclude.<key>` drops presence only. Multiple exclusions unite: one match
  drops the row. Exclusions apply after inclusions.
- `EVENT_FILTERS` splits on whitespace, so values with spaces cannot pass
  through `make log`: query `/api/events` directly with URL-encoded values
  instead. A leading `!` marks exclusion (`!event`, `!event=stream`).
- Entries below the active log level never persist, plugin lines
  included. The dashboard Logging setting overrides `LOG_LEVEL` when set.
  Missing `debug` lines on an `info` stack are not evidence the path never ran.
- Retention is `EVENTS_RETENTION_DAYS` (default 3); older rows are pruned and
  cannot be queried back.

`llm-router logs` reads the events database directly and needs no running
server: `--severity`, `--subsystem`, `--filter key[=value]`, `--exclude
key[=value]`, `--from`, `--to`, `--limit`, `-f` map onto the mechanics above.

## Prefer stable keys

`code`, `model`, `type`, `provider_id`, `endpoint`, `operation`, `event`,
`credential_id` carry bounded values and make reliable filters. `reason`, `error`,
`detail`, `body`, `line`, `msg` carry variable text; use them to read, not
to filter, except for exact `msg=` matches against stable one-sentence
plugin messages.

## Request path (router + `/v1` compat)

Emitted by `internal/services/router/service.go` (`Routing request to ...`,
`... request fails`) and `internal/api/v1/compat_errors.go`
(`Request fails`, `Request validation fails`, `Request denied by token
rules`, `Request decode fails`, `Authentication fails`). `Request fails` logs
at error for server-side faults and at warn for limits and client-side
failures (`APIError.LogLevel`).

| Key | Meaning | Example filter |
|---|---|---|
| `subsystem` | Part of the server that logged the event (`providers`, `virtual_models`, `plugins`, `plugin_repos`, `tokens`, `credentials`, `proxy`, `docker`, `settings`, `cache`, `backup`) | `EVENT_FILTERS="subsystem=backup"` |
| `provider_id` | Provider instance serving the call | `EVENT_FILTERS="provider_id=google"` |
| `type` | Plugin type key (`google`, `groq`, ...) | `EVENT_FILTERS="type=google"` |
| `model` | Full router model id (`provider/model`) | `EVENT_FILTERS="model=google/gemini-2.5-flash"` |
| `endpoint` | Request path (`chat/completions`, `audio/speech`, ...) | `EVENT_FILTERS="endpoint=audio/speech"` |
| `token_id` | Router token authorizing the call; empty on admin-listener calls. Peer requests carry `network_id` instead | `EVENT_FILTERS="token_id"` |
| `error` | Variable failure text | read, do not filter |
| `code` | Wire error code (`rate_limit`, `server_error`, `not_found`, `authentication_error`, `insufficient_quota`, ...) | `EVENT_FILTERS="code=rate_limit"` |
| `reason` | Variable machine reason (`unrestricted`, `provider_not_found`, ...) | read, do not filter |
| `operation` | Failing operation (`create_batch`, `test_credential`, ...) | `EVENT_FILTERS="operation=create_batch"` |
| `detail` | Record or resource id the operation acted on | `EVENT_FILTERS="detail=<batch-id>"` |
| `count` | Result cardinality or allow-list size | `EVENT_FILTERS="count=0"` |
| `latency_ms` | Upstream round-trip time (number) | read, do not filter |
| `status` | Upstream HTTP status (number) | `EVENT_FILTERS="status=429"` |
| `tokens`, `context_window` | Estimated request tokens and the member window on `Skipping member model` (numbers) | read, do not filter |

## Probes (model and credential)

Emitted by `internal/services/router/probe.go` (`Probing model succeeds`,
`Probing model reports quota exhaustion`, `Probing model fails`, `Probing
credential reports ...`). Quota exhaustion logs at info so a live but
limited model never reads as dead. `internal/services/maintenance` logs
`Disabling unavailable model` with `operation` `model_import` or
`model_check` (a failed client request started the probe).

| Key | Meaning | Example filter |
|---|---|---|
| `model` | Full router model id under probe | `EVENT_FILTERS="model=google/gemini-2.5-pro-preview-tts"` |
| `code` | Probe verdict code (`rate_limit`, `unhealthy`, `unknown`, ...) | `EVENT_FILTERS="code=rate_limit"` |
| `reason` | Verdict reason (`quota_exhausted`, ...) | `EVENT_FILTERS="reason=quota_exhausted"` |
| `error` | Variable upstream text behind the verdict | read, do not filter |
| `latency_ms` | Probe round-trip time (number) | read, do not filter |
| `provider_id`, `type`, `credential_id` | Credential probe identity | `EVENT_FILTERS="credential_id=<id>"` |
| `operation` | Always `test_credential` on disable-path failures | `EVENT_FILTERS="operation=test_credential"` |

## Credentials

Emitted by `internal/services/credential/gorm_service.go` (`Credential
creation succeeds`, `Credential disables by ...`) and
`internal/services/luaplugin/credentials.go` (`Credential blocked`,
`Credential rejected`, ...).

| Key | Meaning | Example filter |
|---|---|---|
| `credential_id` | Credential identifier attempting or affected by the call | `EVENT_FILTERS="credential_id=<id>"` |
| `provider_id` | Owning provider instance | `EVENT_FILTERS="provider_id=google"` |
| `reason` | Variable cause (`gemini rate limited`, ...) | read, do not filter |
| `until` | When the block ends, RFC3339 (`Credential blocked` only) | read, do not filter |
| `model`, `scope` | The model or meter group a block closes; both absent for the whole key | `EVENT_FILTERS="model=llama"` |
| `wait` | Cooldown seconds (number) | read, do not filter |
| `operation` | Gated sub-operation (`generate_id`, `create`, `get`, `list_usable`, `disable_unhealthy`, `disable_by_plugin`, `require`, `query`, ...) | `EVENT_FILTERS="operation=disable_by_plugin"` |
| `count`, `total`, `disabled`, `denied`, `expired` | Pool census numbers | `EVENT_FILTERS="expired=1"` |
| `error` | Variable failure text | read, do not filter |

## Docker

Emitted by `internal/services/dockerhost` (`Docker daemon connected`,
`Docker container created`, `Docker image ready`, `Docker egress blocked`,
`Docker sweep fails`, ...) and the plugin lifecycle (`Plugin Docker cleanup
fails`). Every line carries `subsystem=docker` except the lifecycle line.

| Key | Meaning | Example filter |
|---|---|---|
| `plugin_id` | Plugin owning the container, image or gateway | `EVENT_FILTERS="subsystem=docker plugin_id=<id>"` |
| `container_key` | Plugin target: a key or `project/service` | `EVENT_FILTERS="container_key=nginx"` |
| `image` | Image reference pulled, built or run | `EVENT_FILTERS="image=node:20-alpine"` |
| `url` | Build context URL of a manifest `docker.builds` entry | read, do not filter |
| `host` | Destination the gateway refused | `EVENT_FILTERS="code=docker_egress_blocked"` |
| `code` | `docker_egress_blocked` on refused container egress | `EVENT_FILTERS="code=docker_egress_blocked"` |
| `reason` | Refusal cause (`not_allowed`, `not_public`, `resolve_failed`) or lifecycle reason (`delete`, `disable`) | `EVENT_FILTERS="reason=not_allowed"` |
| `endpoint` | Daemon endpoint, without secrets | read, do not filter |
| `namespace` | Docker namespace whose objects a connection change removed | `EVENT_FILTERS="subsystem=docker namespace=llm-router"` |
| `object_kind` | Kind of a removed object (`container`, `network`, `volume`, `image`) on `Docker object removed` | `EVENT_FILTERS="object_kind=volume"` |
| `object_name` | Name or id of a removed object | read, do not filter |
| `dial_mode` | Resolved container connection mode (`route`, `relay`) | `EVENT_FILTERS="dial_mode=relay"` |
| `version` | Daemon version | read, do not filter |
| `distribution` | WSL distro of a Docker setup or of the keeper | `EVENT_FILTERS="subsystem=docker distribution=Ubuntu-24.04"` |
| `retry_ms` | Delay before the WSL keeper restarts (number) | read, do not filter |
| `path` | Docker context file the local socket search skipped | read, do not filter |
| `status` | Exit code of an exec (number) | read, do not filter |
| `count` | Containers stopped at shutdown | read, do not filter |
| `latency_ms` | Image preparation time (number) | read, do not filter |
| `error` | Variable failure text | read, do not filter |

## Proxy pool

Emitted by `internal/services/proxypool/reporter.go` (`Proxy pool event`,
`Proxy pool stats`, `Proxy lane stats`, `Proxy source stats`, `Proxy demand
stats`, `Proxy check`) and `pool.go`/`source.go` (`Querying proxies`,
`Requiring proxies ...`, `Proxy feed fetch fails`, `Marking proxy`).

| Key | Meaning | Example filter |
|---|---|---|
| `operation` | Pool event kind (`limit_change`, `net_change`, `background`, `ingest_done`, `warm`, `demand_priority`, ...) or query state | `EVENT_FILTERS="operation=limit_change"` |
| `count` | Pool, lane, queue, or waiter cardinality | `EVENT_FILTERS="count=0"` |
| `limit` | Pool concurrency limit | read, do not filter |
| `from`, `to` | Limit or network transitions (`degraded`/`good`, numbers) | `EVENT_FILTERS="to=good"` |
| `net` | Network quality (`good`, `degraded`) | `EVENT_FILTERS="net=degraded"` |
| `rtt_ms` | Measured round-trip on `net_change` (number) | read, do not filter |
| `lane` | Pool lane (`background`, `foreground`, `liveness`, `revival`) | `EVENT_FILTERS="lane=revival"` |
| `source` | Proxy feed name (`proxifly`, `monosans`, ...) | `EVENT_FILTERS="source=proxifly"` |
| `countries` | Demand country set (`any` or comma-joined ISO codes) | `EVENT_FILTERS="countries=US"` |
| `state` | Demand or pool state (`idle`, ...) | `EVENT_FILTERS="state=idle"` |
| `pool` | Custom pool id, or queried pool name | `EVENT_FILTERS="pool=auto"` |
| `country` | Queried country | `EVENT_FILTERS="country=US"` |
| `reason` | Ban-reason histogram or check failure | read, do not filter |
| `proxy_url` | Redacted endpoint under check or at fault | read, do not filter |
| `direct`, `timed_out` | Booleans on proxy require outcomes | `EVENT_FILTERS="timed_out"` |

## Plugin bridge

Each Lua `ctx.log` call is one event. It carries the Lua-supplied fields plus
`plugin` and `operation`, and `type`, `provider_id`, `model` and `token_id`
when they are known. Plugin fields with these names are ignored.

| Key | Meaning | Example filter |
|---|---|---|
| `plugin` | Plugin record id | `EVENT_FILTERS="plugin=TheSlopMachine/Google-AI-Studio"` |
| `type` | Plugin type key | `EVENT_FILTERS="type=google"` |
| `event` | High-volume debug category (`exits`, `rate_limit`, `forbidden`, `request_dump`, `response_dump`, `reasoning_replay`, `payload`, `cache`, `request_start`, `http`, `http_error`, `stream`, `stream_response`, `stream_error`, `stream_done`, `sse`) | `EVENT_FILTERS="event=stream_error"` |

Remaining Lua keys follow the `docs/PLUGIN-API.md` vocabulary (`status`,
`code`, `credential_id`, `provider_id`, `token_id`, `model`, `endpoint`, `count`,
`job`, `attempt`, `reason`, `detail`, `wait`, `latency_ms`, `exit`,
`proxy_url`, `body`, `line`, payload facts) plus per-plugin extras; filter
the stable ones, read the variable ones.

## Provider virtual models

Emitted by `internal/services/virtual/provider_setting.go` (`Provider virtual
models switched`, `Provider virtual models switch fails`) and
`internal/services/virtual/sync.go` (`Managed virtual model sync fails`).

| Key | Meaning | Example filter |
|---|---|---|
| `provider_id` | Provider whose managed virtual models were switched or synced | `EVENT_FILTERS="provider_id=groq"` |
| `enabled` | Switch state after the change (boolean) | `EVENT_FILTERS="enabled=false"` |
| `operation` | Failing step (`switch_off`, `read_setting`, `clear_flag`, `drop_setting`, `load_setting`, `groups`, `create`, `update`, `delete`, ...) | `EVENT_FILTERS="operation=switch_off"` |

## Router networks

Emitted by `internal/services/network` (`Peer link opens`, `Peer link
closes`, `Peer link fails`, `Membership sync fails`, `Roster record
rejects`, `Network attempt fails`, `Node is removed from network`, ...) and
by the router for pooled and peer requests (`Routing request to network
peer`, `Pooling without local keys`, `Denying network reentry`).

| Key | Meaning | Example filter |
|---|---|---|
| `network_id` | Network the event belongs to; on a pooled request, the network of the peer that ran it; on a peer request, the network whose share grant it runs under | `EVENT_FILTERS="network_id=<network-id>"` |
| `node_id` | Node of this router, or the node a relay targets | `EVENT_FILTERS="node_id=<node-id>"` |
| `peer_node_id` | Member on the other end of a link, sync, join, request or pooled attempt | `EVENT_FILTERS="peer_node_id=<node-id>"` |
| `relay_node_id` | Node that relays a stream between two outbound-only members | `EVENT_FILTERS="relay_node_id"` |
| `offer_provider_id` | Provider id a pooled attempt on a peer targeted | `EVENT_FILTERS="offer_provider_id=custom:pool"` |
| `share_id` | Share a dashboard action changed | `EVENT_FILTERS="share_id=<share-id>"` |

## Public data files

Emitted by `internal/services/dataset/dataset.go` (`Dataset load succeeds`,
`Dataset download fails` and load failures) for the model ranking, the price
catalog and the exchange rates, and by `internal/server/server.go` (`Dataset
load fails`, and `Managed virtual model sync fails` after a changed ranking).

| Key | Meaning | Example filter |
|---|---|---|
| `subsystem` | Data file (`ranking`, `pricing`, `exchange_rates`) | `EVENT_FILTERS="subsystem=ranking"` |
| `source` | Data in use after a load (`download`, `snapshot`) | `EVENT_FILTERS="subsystem=pricing source=snapshot"` |
| `operation` | Failing load step (`parse_stored`, `read_snapshot`) | `EVENT_FILTERS="operation=read_snapshot"` |
| `count` | Entries of the file: models or currencies | read, do not filter |
| `error` | Variable failure text | read, do not filter |

## Costs, meters and budgets

Emitted by `internal/services/accounting/service.go` (`Request accounting
completes`, at debug), `internal/services/budgets/service.go` (`Budget runs
low`, `Budget refresh fails`), `internal/api/v1/handler.go` (`Budget blocks
request`), `internal/dashboard/budgets.go` (`Budget created`, `Budget
updated`, `Budget deleted`) and `internal/services/meters` (`Meter flush
fails`, `Meter history cleanup fails`).

| Key | Meaning | Example filter |
|---|---|---|
| `subsystem` | `accounting`, `budgets` or `meters` | `EVENT_FILTERS="subsystem=accounting"` |
| `cost_source` | Where the value of a request came from: `reported` by the plugin, `estimated` from prices, or `none` without a price | `EVENT_FILTERS="cost_source=none"` |
| `billing` | Billing kind of the credential (`metered`, `prepaid`, `free`, `subscription`) | `EVENT_FILTERS="billing=prepaid"` |
| `source` | `network` on a request a peer served | `EVENT_FILTERS="subsystem=accounting source=network"` |
| `value_usd`, `charge_usd`, `overage_usd` | List-price value, what the operator pays, and the part beyond a plan (numbers) | read, do not filter |
| `currency`, `amount`, `exchange_rate` | Reported cost before conversion and the rate to USD | `EVENT_FILTERS="currency=CNY"` |
| `consumption` | Meter amounts the plugin reported for the request | read, do not filter |
| `budget_id`, `budget` | Budget id and name | `EVENT_FILTERS="budget_id=<id>"` |
| `spent_usd`, `amount_usd` | Spend and size of a budget that runs low (numbers) | read, do not filter |

## Worked examples

One model exhausts quota; which other models failed right after, and did it
close the whole key or one model of it:

```
make log EVENT_FILTERS="code=rate_limit" EVENTS_LIMIT=50
make log EVENT_FILTERS="type=google" EVENTS_START="<window-start>" EVENTS_END="<window-end>"
make log EVENT_FILTERS="credential_id=<id>" EVENTS_LIMIT=20
make log EVENT_FILTERS="type=google !event=stream" EVENTS_LIMIT=50
```

A `Credential blocked` row without `model` and `scope` means every model on
the key stops until `until`. With one of them, only that model or meter group
stops. A spent limit writes no row: the key shows it as a meter.
