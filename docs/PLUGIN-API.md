# Plugin API 3.0

The complete contract for llm-router plugins. A plugin can be written from
this file alone. The router enforces every name, argument, return shape and
limit described here: a violation is a plugin crash with a message that names
the field.

Plugin API: **3.1.0**. It breaks 2.x on purpose. [Migration from 2.x](#migration-from-2x)
maps every old name to its replacement.

## Contents

1. [Concepts](#concepts)
2. [Quickstart](#quickstart)
3. [Command line](#command-line)
4. [Conventions](#conventions)
5. [Execution model](#execution-model)
6. [Manifest](#manifest)
7. [Providers](#providers)
8. [Context](#context)
9. [Handlers](#handlers)
10. [Models](#models)
11. [Tests](#tests)
12. [Errors](#errors)
13. [Attempts](#attempts)
14. [Credentials](#credentials)
15. [Usage, cost and limits](#usage-cost-and-limits)
16. [Settings](#settings)
17. [HTTP](#http)
18. [Proxies](#proxies)
19. [Router networks](#router-networks)
20. [Storage, cache and locks](#storage-cache-and-locks)
21. [Jobs and lifecycle](#jobs-and-lifecycle)
22. [Data migrations](#data-migrations)
23. [Events](#events)
24. [UI](#ui)
25. [Docker](#docker)
26. [Logging](#logging)
27. [Standard library](#standard-library)
28. [Protocol kits](#protocol-kits)
29. [Shared libraries](#shared-libraries)
30. [Testing plugins](#testing-plugins)
31. [Security](#security)
32. [Limits](#limits)
33. [API index](#api-index)
34. [Migration from 2.x](#migration-from-2x)

## Concepts

llm-router is a self-hosted gateway with an OpenAI-compatible API. Clients
call the OpenAI routes and the Anthropic `/v1/messages` route with one router
token. The router picks the backend and the upstream key.

| Term | Meaning |
|---|---|
| Plugin | One Lua file. It declares a manifest and one or more providers or proxy sources. |
| Provider | One backend served by the plugin, for example `groq`. Installing a plugin creates one provider instance per declared provider key. |
| Model id | `provider/model`, for example `groq/llama-3.3-70b-versatile`. The part before the first slash picks the provider. |
| Credential | One upstream key or account, stored encrypted. A provider holds many. |
| Router token | The client key. It can limit providers, models and credentials. |
| Virtual model | `virtual/<id>`, an ordered list of models tried in turn. Plugins never see it. |
| View | A piece of dashboard UI that the plugin renders and drives. |

### Who owns what

| Router | Plugin |
|---|---|
| Routing, token gates, model gates, endpoint gates | Upstream payloads and response translation |
| The attempt loop: credential order, cooldowns, proxy rotation, stream boundary, stickiness | The verdict for each upstream response |
| Proxy pools, Docker hosting, storage, encryption of credentials | Which proxies, containers and stored values it uses |
| OpenAI and Anthropic envelopes, ids, `model` fields, metrics | Model catalog and model tests |
| UI sessions, transport, rendering | View state, view trees, view actions |

### Request flow

1. A client sends `POST /v1/chat/completions` with `model = "groq/llama-3.3-70b-versatile"`.
2. The router checks the token, finds provider `groq`, checks the model and narrows the credentials to those the token allows.
3. The router calls the provider `chat` handler with a clean OpenAI request.
4. The handler calls `ctx:attempt`, which tries credentials and proxies until a verdict says `ok`.
5. The router renders the result in the envelope the client asked for and records metrics.

## Quickstart

An OpenAI-compatible upstream in one file:

```lua
local plugin = require("plugin")
local openai = require("openai")

plugin.manifest {
  id = "example/acme",
  name = "Acme",
  version = "1.0.0",
  api = "3.0",
  hosts = { "api.acme.example" },
  description = "Acme chat and embeddings.",
}

plugin.provider("acme", openai.provider {
  base_url = "https://api.acme.example/v1",
  serves = { "chat", "embeddings" },
})
```

This serves unary and streaming chat and embeddings. It also lists models,
tests keys and models, rotates keys, cools rate-limited keys for the
upstream `Retry-After`, rejects dead keys, rotates proxies on blocked exits,
and offers an "API key" credential form.

A provider with its own protocol:

```lua
local plugin = require("plugin")
local errors = require("errors")
local ui = require("ui")

plugin.manifest {
  id = "example/echo", name = "Echo", version = "1.0.0", api = "3.0",
  hosts = { "echo.example" },
}

plugin.provider("echo", {
  credentials = {
    ui.credential_form { id = "key", label = "API key",
      ui.secret { bind = "api_key", label = "API key", required = true } },
  },

  models = { { name = "echo-1", display_name = "Echo 1" } },

  chat = function(ctx, request, reply)
    local response = ctx:attempt {
      send = function(try)
        return try.http:post("https://echo.example/v1/say", {
          bearer = try.credential.data.api_key,
          json = { model = request.model, text = request.messages[#request.messages].content },
        })
      end,
    }
    reply:text(response:json().text)
    reply:finish("stop")
  end,

  test_credential = function(ctx, credential)
    local response = ctx.http:get("https://echo.example/v1/me", { bearer = credential.data.api_key })
    if response.ok then return "healthy" end
    if response.status == 401 then return "unhealthy", "rejected key" end
    return "unknown", "status " .. response.status
  end,
})
```

## Command line

The `llm-router plugin` command covers the whole loop.

| Command | Needs a running router | Effect |
|---|---|---|
| `llm-router plugin check <file>` | no | Runs the dry-run offline and prints every contract error with its file and line. Resolves libraries from the file's directory and the local store cache. |
| `llm-router plugin test <file>` | no | Runs `<name>.test.lua` next to the file. See [Testing plugins](#testing-plugins). |
| `llm-router plugin stubs <directory>` | no | Writes LuaLS type stubs for the served API: one file per module, plus `types.lua`. Add the directory to `workspace.library` of the Lua language server. |
| `llm-router plugin index <repository directory>` | no | Writes the repository's `llm-router-plugins/index.json` from its plugins and libraries. See [Repository layout](#repository-layout). |
| `llm-router plugin install <file or directory>` | yes | Installs a plugin, with the libraries it needs from its directory and from `llm-router-libraries/` beside it (the [repository layout](#repository-layout)). Prints the hosts, Docker table and libraries to approve and asks for confirmation (`--yes` skips the question). Replaces an installed plugin with the same id. |
| `llm-router plugin list` | yes | Lists installed plugins: id, version, API, providers, libraries, state. `--json` for scripts. |
| `llm-router plugin remove <id>` | yes | Removes a plugin with its providers, credentials, storage and containers. Asks for confirmation. |
| `llm-router plugin dev <file>` | yes | Installs the file, then reinstalls it on every save and streams its logs. A failed check keeps the last good version running. |

Commands that change plugins talk to the running router through its local
admin listener, the one `make upload-plugins` uses. The router owns its
database, so nothing edits a stopped router's data. Without a running router
these commands fail with a message that says how to start it.

The dashboard does the same: Plugins, upload a file or a directory archive.

Reuploading the same `version` with changed source or locked libraries replaces
the installed plugin in place across file upload, `llm-router plugin install`,
and `llm-router plugin dev`. Bump `version` when releasing a new version or
adding a new `plugin.migrations` step. For git store repositories, the
dashboard also offers updates for a newer commit of the same version or newer
locked shared libraries.

## Conventions

These rules hold for the whole API. Learn them once.

- **Modules use `.`, objects use `:`.** `json.encode(value)`, `ui.button { ... }`, but `ctx:attempt { ... }`, `credential:cool("60s")`, `response:json()`.
- **One global.** Apart from the Lua base library, the only global is `require`. Every router module comes from `require("<name>")`. There is no `llm_router` table and no `json` global. Globals are read-only.
- **Raise, do not return errors.** Handlers return results. Failures raise typed errors: `error(errors.rate_limit("slow down"))`. No API returns an error as a second value, with two exceptions that exist to turn raising into a value: `errors.try` and the per-request slots of `client:all`.
- **Durations are strings or seconds.** `"250ms"`, `"30s"`, `"5m"`, `"1h30m"`, `"7d"`. A number means seconds.
- **Sizes are strings.** `"64KiB"`, `"512MiB"`, `"2GiB"`.
- **Bytes are strings.** Binary input and output (audio, images, video, files) are raw byte strings. The router does every base64 step at the edge. One exception: parts inside chat and responses messages (`input_audio.data`, `file_data`, `data:` image URLs) keep OpenAI's base64 form, so a request can be forwarded upstream unchanged. `encoding.base64` converts them when needed.
- **Options are tables.** Optional arguments come in one trailing table. Unknown option keys raise.
- **Names are full words.** `credential`, `request`, `response`, `configuration`. Wire fields keep their OpenAI names.
- **Absent means default.** A field you do not set takes its documented default. `nil` and absent are the same.

## Execution model

- **Lua 5.1 (gopher-lua).** Open libraries: base (without `load`, `loadstring`, `dofile`, `loadfile`, `collectgarbage`, `rawlen`), `table`, `string`, `math`, `coroutine`. No `io`, `os`, `debug`, `package`: the [`time`](#time) module replaces `os.time` and `os.date`.
- **`require` loads router modules and the plugin's locked libraries only.** The router modules are listed in [Standard library](#standard-library) and [Protocol kits](#protocol-kits). Libraries are those the manifest declares in `libraries` (see [Shared libraries](#shared-libraries)). Any other name raises.
- **Compile once, load once per state.** The router compiles the file once per plugin version. Each Lua state in a provider's pool runs the top level once, when the state is created. After that, the router calls the functions the declarations hold: handlers, view actions, data loaders, job `run` functions, lifecycle hooks. The top level never runs again in that state.
- **One call per state at a time.** A call takes a state from the provider's pool, or builds one when none is idle. It runs one function with a fresh `ctx`, resets the stack and returns the state. Calls of one provider run in parallel on separate states. See [State pool](#state-pool).
- **Module locals are a per-state cache.** A module-level `local` lives as long as its state. Two calls on one state see the same value, calls on different states do not. Never keep request data, credential data or anything token-specific there. Shared state lives in [storage, cache and locks](#storage-cache-and-locks).
- **States are replaced.** The router discards a state after a crash, when it hits its [memory limit](#memory), when it keeps too much memory after a call, when it stays idle too long, and on plugin update, disable or removal. A new state runs the compiled top level again, with no parsing.
- **The top level runs once per state, not once in total.** It has no services: `ctx` arrives only in function calls. Values computed there, such as `crypto.random` or `time.now()`, differ between states. Do not use them as identities or shared state.
- **Read-only globals.** Assigning a global raises. The standard library tables (`string`, `table`, `math`, `coroutine`) and every router module are frozen. No call can change what a later call sees.
- **Dry-run.** Install, update and the store catalog run the top level once in a separate empty state that never joins the pool. The manifest, every declaration, every view and every static table are checked then. Handler bodies do not run.
- **Every call is bounded.** Each call has a timeout (see [Limits](#limits)). `ctx:cancelled()` turns true when the client goes away. Blocking calls (`http`, `time.sleep`, Docker waits, locks) end early with `errors.cancelled` then.

### Services per call kind

`ctx` carries only the services a call kind may use. A missing service is
absent, not a function that raises.

| Service | Request handlers | `test_*` | Jobs | Lifecycle | Views | Proxy `fetch` |
|---|---|---|---|---|---|---|
| `ctx.http` | yes | yes | yes | yes | yes | yes |
| `ctx:attempt` | yes | probe mode | yes | no | yes | no |
| `ctx.credentials` | usable, token-filtered | yes | all | read | all | no |
| `ctx.storage`, `ctx.cache`, `ctx:lock` | yes | yes | yes | yes | yes | yes |
| `ctx.proxies` | with proxy surface | with proxy surface | with proxy surface | with proxy surface | with proxy surface | no |
| `ctx.docker` | with `docker` | with `docker` | with `docker` | with `docker` | with `docker` | no |
| `ctx.events` | publish | publish | publish | publish | publish and subscribe | no |
| `ctx.jobs` | trigger | no | trigger | trigger | trigger | no |
| `ctx.log` | yes | yes | yes | yes | yes | yes |
| `ctx.usage` | yes | yes | yes | read | yes | no |

### Memory

Every Lua state has a hard memory limit: 128 MiB by default, set router-wide
with `LUA_STATE_MEMORY_LIMIT`.

- **What counts.** The live Lua heap of the state:
  - strings,
  - table slots,
  - functions and their upvalues,
  - the value stack,
  - router objects held by Lua, such as a buffered response body (counted by its byte size), a cookie jar or a WebSocket buffer.
- **What does not count.** Data the router keeps outside Lua, such as a stream in transit to the client or a response body not read into Lua yet. Those have their own caps (see [Limits](#limits)).
- **How it is enforced.**
  - The router counts every allocation as it happens.
  - It measures the live heap whenever the bytes allocated since the last measurement reach half of the live heap measured then (at least 8 MiB). A loop that churns through temporary strings never trips the limit, and a loop that keeps them does.
  - Large single allocations are checked before they happen: `string.rep`, `table.concat`, `text.buffer`, a response body read into Lua, a decompression.
- **What happens at the limit.**
  - The call stops at once with a crash of reason `memory_limit`. `pcall` and `errors.try` cannot catch it.
  - The state is closed.
  - The crash is logged with the peak size, counted against the plugin, and the call answers `502 upstream_error`. A view shows the crash banner.
- **Memory kept between calls.** After each call the router measures what the state still holds. A state that keeps more than 16 MiB (`LUA_STATE_RETAINED_LIMIT`) is closed instead of returned to the pool. Module-level caches must stay small: big data belongs in `ctx.cache` or `ctx.storage`.
- **Large payloads.** Read a large upstream body with `stream = true` and its iterators. Pass a large binary answer straight to the client (see `videos.content` and `speech`) instead of loading it into Lua.

The default fits every store plugin with room to spare. It also bounds the
worst case of a plugin bug to 128 MiB per concurrent call, instead of the
whole router's memory.

### State pool

Each provider has its own pool of idle states.

- **Most recently used first.** A call takes the state that was returned last. Busy periods keep reusing the same few warm states, and the others go unused and age out.
- **Idle cleanup.** An idle state unused for 5 minutes (`LUA_STATE_IDLE_TIMEOUT`) is closed. The most recently used state of each enabled provider stays, so a quiet provider still answers its next call without building a state. Building a state is cheap: the file is already compiled, so only the top level runs.
- **Idle cap.** A pool keeps at most `LUA_POOL_BUCKET_SIZE` idle states (default 16). A state returned to a full pool is closed.
- **Plugin budget.** The idle states of one plugin may retain at most 256 MiB in total (`LUA_PLUGIN_IDLE_MEMORY_LIMIT`). Over it, the least recently used idle states close first.
- **No concurrency cap.** The pool does not limit how many calls run at once. A burst builds extra states, and the idle rules trim them afterwards.

### Lua runtime

The router replaces the gopher-lua functions that break on large inputs or
differ from Lua 5.1. Plugins write normal Lua and get the behavior below.

| Function | gopher-lua problem | Router behavior |
|---|---|---|
| `table.concat` | Pushes every element and separator onto the value stack, so about 2500 items overflow it. | Joins in one buffer. Only the memory limit bounds the size. |
| `unpack`, `select`, `string.byte`, `string.char`, varargs | A fixed 5120-slot value stack, so long argument and result lists overflow it. | The value stack grows up to 262144 values (counted against memory). Past that, the call raises `too many values`. Use `encoding.bytes` for whole strings. |
| `string.find`, `string.match`, `string.gmatch`, `string.gsub` | A recursive matcher, one Go stack frame per repetition, up to 1,000,000 deep. A long subject can grow a huge Go stack outside Lua memory. | An iterative Lua 5.1 pattern matcher with no recursion. It honors the call deadline and cancellation. `%f` frontier patterns are supported. |
| `string.rep` | No size check. | Checks the result against the memory limit before allocating. Takes an optional separator: `string.rep(s, n, separator)`. |
| `string.format` | Go `fmt` semantics: `%q`, `%d` on fractions and width rules differ from Lua. | Lua 5.1 semantics. `%d` on a value with a fraction raises. |
| `table.sort` | Go `sort.Sort`: an invalid comparator gives a silent wrong order. | Introsort. Raises `invalid order function` for comparators that are not consistent. |
| `math.random`, `math.randomseed` | One Go-global generator shared by every plugin. `randomseed` changes it for all of them. | One generator per state, seeded from the system's cryptographic random source. `randomseed` affects only that state. Use `crypto.random` for secrets. |
| Call depth | 256 frames. | 1000 Lua frames. A deeper call raises `stack overflow`. |
| `tostring(number)`, `tonumber` | Mostly Lua 5.1. | Exactly Lua 5.1: `%.14g` formatting, hex and exponent parsing, surrounding spaces allowed. |

Other runtime facts:

- **Numbers** are 64-bit floats. Integers are exact up to 2^53. Bitwise operations come from the [`bit`](#bit) module.
- **String building.** `s = s .. part` in a loop copies the whole string every time. Collect parts with `text.buffer()` or a table and `table.concat`.
- **Coroutines** work inside plugin code. A coroutine cannot yield across a router call: an iterator or callback the router runs. It raises `attempt to yield across a router call`.
- **Tracebacks.** A crash report carries the Lua traceback with file line numbers. `errors.traceback()` returns the current one as a string, for logs.
- **`#` on tables with holes** follows Lua 5.1: the result is any border. Keep arrays without holes, or count yourself.
- **JSON depth.** `json.decode` and `json.encode` refuse nesting deeper than 512 levels. `json.encode` raises on cycles.

## Manifest

The manifest is the first statement of the file. Dry-run evaluates it, so
values may come from file-level locals such as `ICON`. It holds no functions
and cannot depend on `ctx`.

```lua
local plugin = require("plugin")

plugin.manifest {
  id = "example/bridge",
  name = "Example Bridge",
  version = "3.0.0",
  api = "3.0",
  hosts = { "api.vendor.example", "*.vendor.example" },
  description = "Subscription and API key access.",
  license = "MIT",
  homepage = "https://github.com/example/llm-router-plugins",
  icon = ICON,
  docker = {
    images = { bridge = "ghcr.io/example/bridge:1.4.0@sha256:..." },
    limits = { memory = "512MiB", cpu = 1 },
  },
}
```

| Field | Rule |
|---|---|
| `id` | Required. `<owner>/<name>`, each part `^[a-z0-9][a-z0-9-]{0,63}$`. The identity: an install with the same id replaces the plugin. |
| `name` | Required display name, 1 to 80 bytes. |
| `version` | Required `MAJOR.MINOR[.PATCH]`. Missing patch means `.0`. |
| `api` | Required `MAJOR.MINOR[.PATCH]`. See versions below. |
| `hosts` | Required, at least one. Bare hostnames or `*.domain` (at least two labels, covers names below the domain, not the domain itself). `"*"` alone marks the plugin unsafe and the dashboard says so at install. |
| `description`, `license`, `homepage` | Optional strings. `homepage` is `https`. |
| `icon` | Optional `https://` URL or `data:image/` URI, at most 64 KiB and 256x256 pixels. Providers may override it. |
| `docker` | Optional. Its presence grants Docker access. See [Docker](#docker). |
| `libraries` | Optional. Library id to version range. See [Shared libraries](#shared-libraries). |

`hosts`, `docker` and `libraries` are what the operator approves, at install
and on every update that widens any of them. Libraries run with the plugin's
`hosts` and `docker`, never with their own.

Unknown fields fail install. `plugin.manifest` must run once, before any other
`plugin.*` call.

### Versions

- `api` major must equal the served major `3`. A different major fails install (`too_old`, `too_new`).
- `api` minor must not exceed the served minor (`too_new`). Lower minors work.
- Any patch under a matching `MAJOR.MINOR` works.
- Startup skips installed plugins that no longer match, and the dashboard lists them as incompatible.

### Other `plugin` functions

| Function | Use |
|---|---|
| `plugin.provider(key, declaration)` | Declare a provider. See [Providers](#providers). |
| `plugin.proxy_source(key, declaration)` | Declare a proxy source. See [Proxies](#proxies). |
| `plugin.locales(table)` | Translations for every view and label of the plugin. See [Localization](#localization). |
| `plugin.page(id, declaration)` | A plugin-level dashboard page. See [Slots](#slots). |
| `plugin.migrations(steps)` | Data migrations between plugin versions. See [Data migrations](#data-migrations). |

Keys match `^[a-z0-9][a-z0-9_-]{0,63}$` and must be unique across installed
plugins. The provider keys `custom`, `virtual` and `network` are reserved by the
router. At least one provider or proxy source is required.

## Providers

```lua
plugin.provider("groq", {
  icon = GROQ_ICON,

  -- surfaces
  credentials = { ... },        -- credential methods; presence means the provider uses credentials
  settings = { ... },           -- settings view, defaults and validation
  proxy = { countries = { "US" } },  -- presence shows the proxy switch
  pages = { ... },              -- extra provider page tabs

  -- catalog
  models = function(ctx) ... end,
  model_overrides = { ["llama-3.3-70b"] = { context_window = 131072 } },

  -- usage
  meters = { ... },             -- limits the upstream enforces

  -- handlers
  chat = function(ctx, request, reply) ... end,
  responses = function(ctx, request, reply) ... end,
  embeddings = function(ctx, request) ... end,

  -- tests
  test_credential = function(ctx, credential) ... end,
  test_model = function(ctx, model) ... end,
  test_cooldown = "5m",

  -- background
  jobs = { ... },
  lifecycle = { ... },
})
```

| Field | Kind | Meaning |
|---|---|---|
| `icon` | string | Overrides the plugin icon. |
| `credentials` | array or table | Credential methods and validation. See [Credentials](#credentials). Absent means a keyless provider. |
| `settings` | table | Settings view, defaults and validation. See [Settings](#settings). |
| `proxy` | table | Proxy surface and defaults. See [Proxies](#proxies). |
| `pages` | array | Extra tabs on the provider page. See [Slots](#slots). |
| `models` | function or array | Catalog. See [Models](#models). |
| `models_per_credential` | boolean | The catalog differs per credential. See [Models](#models). Default false. |
| `model_overrides` | table | Per-model card fields merged over the catalog. |
| `meters` | table | Limits the upstream enforces. See [Usage, cost and limits](#usage-cost-and-limits). |
| `chat`, `responses`, `embeddings`, `images`, `speech`, `transcriptions`, `moderations`, `videos` | function or table | Handlers. See [Handlers](#handlers). |
| `test_credential`, `test_model` | function | See [Tests](#tests). |
| `test_cooldown` | duration | Minimum time between automatic credential tests of one credential. `"1m"` to `"1d"`, default `"5m"`. |
| `jobs` | table | See [Jobs and lifecycle](#jobs-and-lifecycle). |
| `lifecycle` | table | See [Jobs and lifecycle](#jobs-and-lifecycle). |
| `billing` | string | Billing kind of a keyless provider. See [Billing kinds](#billing-kinds). Providers with credentials set it per credential. |
| `responses_state` | string | `"router"` (default) or `"upstream"`. See [`responses`](#responses). |

A provider must serve at least one handler. Unknown fields fail install. A
handler the provider does not declare answers `endpoint_not_supported`.

### Edge routes

The router maps client routes onto handlers. Plugins never see the Anthropic
shape.

| Handler | Client routes |
|---|---|
| `chat` or `responses` | `/v1/chat/completions`, `/v1/completions`, `/v1/messages`, `/v1/responses`, conversations, assistants, threads, runs, batches |
| `embeddings` | `/v1/embeddings` |
| `images` | `/v1/images/generations`, `/v1/images/edits`, `/v1/images/variations` |
| `speech` | `/v1/audio/speech` |
| `transcriptions` | `/v1/audio/transcriptions`, `/v1/audio/translations` |
| `moderations` | `/v1/moderations` |
| `videos` | `/v1/videos` and its job routes |

A provider serves text generation with `chat`, `responses` or both. See
[Choosing chat or responses](#choosing-chat-or-responses).

## Context

`ctx` is the first argument of every handler, test, job, lifecycle hook,
view action, data loader and proxy fetch.

| Member | Meaning |
|---|---|
| `ctx.kind` | `"request"`, `"test"`, `"job"`, `"lifecycle"`, `"view"`, `"proxy_fetch"`. |
| `ctx.plugin` | `{ id, version }`. |
| `ctx.provider` | `{ id, key, settings }`. `settings` is the provider's saved settings merged over `settings.defaults`. Absent for proxy sources and plugin-level lifecycle hooks. |
| `ctx.route` | Request handlers only: `{ model_id, family, handler, token_id, origin }`. `model_id` is `provider/model`. `family` is the endpoint family, the same words as the card field `serves`: every text route (chat, completions, messages, responses) reports `"chat"`. `handler` is the handler running: `"chat"`, `"responses"`, `"embeddings"`, and so on. `origin` is `"local"` or `"network"`. |
| `ctx.session` | Chat only: `{ id, cache_key }`. `id` is a stable UUID per conversation. `cache_key` is a prefix-cache partition (`pck_` plus 32 hex digits). |
| `ctx.event` | Jobs: `{ job, reason }`. Plugin lifecycle hooks: `{ hook, from_version }` (`from_version` in `update` only). Provider lifecycle hooks: `{ hook, reason }`. Absent elsewhere. See [Jobs and lifecycle](#jobs-and-lifecycle). |
| `ctx.locale` | The dashboard locale code in views, `"en"` elsewhere. |
| `ctx:cancelled()` | True once the caller went away. |
| `ctx:deadline()` | Seconds left in this call. |
| `ctx:t(key, variables)` | Translated text. See [Localization](#localization). |
| `ctx.http`, `ctx:attempt`, `ctx.credentials`, `ctx.proxies`, `ctx.storage`, `ctx.cache`, `ctx:lock`, `ctx.docker`, `ctx.events`, `ctx.jobs`, `ctx.log`, `ctx.usage` | Services. See their sections. |

The router's own provider switches ("Disable failed credentials", "Disable
failed models", "Sync models", "Test imported models", the proxy pool choice)
are not part of `ctx`. The router applies them itself: `credential:reject`,
`test_model` results and `ctx.http` routing follow them. The one value a
plugin may need is `ctx.proxies.pool`.

## Handlers

### `chat`

```lua
chat = function(ctx, request, reply) end
```

`request` is a clean OpenAI chat body:

- **`request.model`** is the bare upstream model name.
- **`request.stream`** tells what the client asked for. The handler may serve either way.
- **Client aliases are folded in before the call.** `random_seed`, `reasoning.effort`, `reasoning.max_tokens`, Ollama `options` and `format` become the canonical fields. The canonical fields win.
- **Sent means present.** A field is present exactly when the client sent it. `temperature = 0` arrives as `0`.
- **The table can be forwarded upstream as is.** Router-only data lives in `ctx.route` and `ctx.session`.

| Field | Shape |
|---|---|
| `messages` | `{ role, content, name, tool_calls, tool_call_id, refusal, reasoning_content }`. `content` is a string or an array of parts: `{type="text", text}`, `{type="image_url", image_url={url, detail}}`, `{type="input_audio", input_audio={data, format}}`, `{type="file", file={file_data, filename}}`. |
| `tools` | `{ type="function", ["function"]={ name, description, parameters, strict } }`. |
| Sampling | `tool_choice`, `parallel_tool_calls`, `max_tokens`, `max_completion_tokens`, `temperature`, `top_p`, `n`, `stop`, `seed`, `frequency_penalty`, `presence_penalty`, `logprobs`, `top_logprobs`, `response_format`, `user`, `service_tier`, `reasoning_effort`, `verbosity`, `stream_options`, `prompt_cache_key`. |
| Pass-through | Other client fields arrive under `request.extra`, for kits that need them. |

`chat` writes its answer to `reply` and returns nothing. With `request.stream`
false, the router joins what was written into one response. The router fills
`id`, `object`, `created` and `model`.

### The reply writer

`chat` and `responses` share one writer. Its builder methods describe the
answer, not a wire format: the router renders them as Chat Completions chunks,
Responses events or Anthropic events, whichever the client asked for.

| `reply` method | Effect |
|---|---|
| `reply:text(text)` | Appends assistant content. |
| `reply:reasoning(text, { signature })` | Appends reasoning content. `signature` carries an opaque upstream reasoning signature for replay. |
| `reply:tool_call { id, name, arguments }` | Starts a tool call. `arguments` is a string or a table (encoded as JSON). Returns its index. |
| `reply:tool_arguments(index, text)` | Appends argument text to a started tool call. |
| `reply:refusal(text)` | Appends a refusal. |
| `reply:annotation { type, url, title, start, stop }` | Attaches a citation to the content written so far. `type` is `"url_citation"`. |
| `reply:image { data, url, content_type, revised_prompt }` | Appends a generated image: bytes in `data`, or a `url`. |
| `reply:audio { data, format, transcript, id, expires_at }` | Appends generated audio: bytes plus its format (`"wav"`, `"mp3"`, `"pcm16"`, ...). |
| `reply:logprobs(entries)` | Appends log probabilities: `{ { token, logprob, bytes, top = { { token, logprob } } } }`. |
| `reply:usage { input_tokens, output_tokens, cached_tokens, cache_write_tokens, reasoning_tokens, audio_input_tokens, audio_output_tokens, cost }` | Sets usage. A later call replaces it. `cost` is the charge the upstream reported for this request: a number in USD, or `{ amount, currency }`. See [Usage, cost and limits](#usage-cost-and-limits). |
| `reply:consume(meter, amount, { model, group })` | Records how much of a meter this request used, when the upstream reports it per request. See [Meters](#meters). |
| `reply:finish(reason)` | `"stop"`, `"length"`, `"tool_calls"`, `"content_filter"`. Missing finish reads as `"stop"` (or `"tool_calls"` when calls were sent). |
| `reply:chunk(chunk)` | `chat` only: writes a raw OpenAI stream chunk, for kits that pass upstream chunks through. |
| `reply:response(body)` | `chat` only: writes a whole OpenAI chat response. |
| `reply:event(event)` | `responses` only: writes a raw Responses stream event. |
| `reply:result(body)` | `responses` only: writes a whole Responses object. |
| `reply:choice(index)` | `chat` only: a writer for choice `index` when `n > 1`. |
| `reply.started` | True once anything reached the client. |

The stream boundary: once `reply.started` is true, a failure is final, and
`ctx:attempt` never fails over to another credential or proxy.

A client that asked for something the writer cannot carry (audio output
through `/v1/messages`, for example) gets the parts its format holds. The
router logs the dropped parts at `debug`.

### `responses`

```lua
responses = function(ctx, request, reply) end
```

`request` is a clean Responses API body: `model` (bare name), `input` (an
array of items), `instructions`, `tools`, `tool_choice`, `reasoning`, `text`,
`max_output_tokens`, `temperature`, `top_p`, `store`, `include`, `metadata`,
`stream` and `extra`. The same rules as `chat` apply: sent means present,
aliases are folded, and router data lives in `ctx`.

- **Conversation state.** The router keeps conversation state. It expands
  `previous_response_id` and `conversation` into the full `input` before the
  call, so the plugin always gets the whole history. A provider whose
  upstream keeps state itself sets `responses_state = "upstream"`. The router
  then stores the upstream response ids it gets back, and passes the one a
  request continues as `previous_response_id`, with only the credential that
  created it. When that credential is gone or not allowed, the plugin gets
  the whole history and no `previous_response_id`.
- **Built-in tools.** Hosted tools such as `web_search` or `file_search`
  reach the plugin only when the model card lists them in `parameters`.
  Otherwise the router answers `400 invalid_request_error`.

### Choosing chat or responses

A provider implements `chat`, `responses` or both:

- **Only one.** The router serves every text route through it and converts
  the other format. A `/v1/responses` request reaches a `chat`-only plugin as
  chat messages, and the reply comes back as Responses events.
- **Both.** The router calls the native one for each route: `responses` for
  `/v1/responses`, `chat` for everything else. Implement both only when the
  upstream speaks both natively. Otherwise pick the one the upstream speaks
  and let the router convert.

Conversion is lossless for messages, tools, reasoning, images, audio,
citations and usage. Features with no equivalent in the target format, such
as hosted tools on a `chat`-only plugin, fail with `400 invalid_request_error`
instead of being dropped.

### `embeddings`

```lua
embeddings = function(ctx, request) return response end
```

`request`: `{ model, input (string array), encoding_format, dimensions, user }`.
It returns `{ vectors = { {0.1, ...}, ... }, usage = { input_tokens } }`.
There must be one vector per input, and each vector must be non-empty.
`openai.embeddings_result(body)` converts an OpenAI body.

Every handler other than `chat` returns one canonical shape, listed with the
handler. Usage always uses the names `input_tokens`, `output_tokens`,
`cached_tokens` and `reasoning_tokens`.

### `images`

```lua
images = function(ctx, request) return response end
```

`request`: `{ model, operation ("generate" | "edit" | "variation"), prompt, n, size, quality, style, background, output_format, image (bytes), image_name, mask (bytes), user }`.
It returns `{ images = { { data = bytes } | { url = string }, revised_prompt? }, usage? }`
with at least one image. The router renders `b64_json` or `url` as the client
asked.

### `speech`

```lua
speech = function(ctx, request) return response end
```

`request`: `{ model, input, voice, instructions, speed, format }`.
It returns `{ audio = bytes, format }`, where `format` is one of `"mp3"`,
`"opus"`, `"aac"`, `"flac"`, `"wav"` or `"pcm"`. `audio` must be non-empty.

To pass audio through without loading it into Lua, return
`{ response = upstream_response, format }`. `upstream_response` is an
accepted response sent with `stream = true`. The router copies its body to
the client as it arrives.

### `transcriptions`

```lua
transcriptions = function(ctx, request) return response end
```

`request`: `{ model, task ("transcribe" | "translate"), file (bytes), file_name, content_type, language, prompt, temperature, timestamp_granularities, needs_segments }`.
`needs_segments` is true when the client format (`srt`, `vtt`, `verbose_json`)
needs segments.

It returns `{ text, language, duration, segments, words }`:

- `segments` entries are `{ id, start, end, text, ... }`, in the OpenAI `verbose_json` shape.
- `words` entries are `{ word, start, end }`.

The router renders the client format.

### `moderations`

```lua
moderations = function(ctx, request) return response end
```

`request`: `{ model, input (string array) }`.
It returns `{ results = { { flagged, categories, category_scores } } }`, one
result per input. Missing maps become empty maps.

### `videos`

```lua
videos = {
  create = function(ctx, request) return job end,
  poll = function(ctx, request) return job end,
  content = function(ctx, request) return { response = upstream_response, content_type = "video/mp4" } end,
}
```

`content` returns `{ data = bytes, content_type }`, or, better for large
files, `{ response = upstream_response, content_type }` with a response sent
with `stream = true`. The router copies the body to the client without
loading it into Lua.

- **`create`** gets `{ model, prompt, duration, resolution, aspect_ratio, size, seed, generate_audio, frame_images, input_references, previous_job_id, options, user }`.
- **`poll`** gets `{ model, job_id }`.
- **`content`** gets `{ model, job_id, index }`.
- **A job** is `{ id, status, generation_id?, urls?, usage = { cost }?, error? }`. `status` is one of `"pending"`, `"in_progress"`, `"completed"`, `"failed"`, `"cancelled"`, `"expired"`.

### Input gate

Image, audio, video and file parts reach `chat` only when the model card lists
that modality in `input_modalities`, or lists none. Inline `file` data URLs
classify by MIME prefix (`video/*`, `audio/*`, `image/*`, else `file`).
Otherwise the router answers `400 invalid_request_error` before the call.
Models missing from the catalog pass the gate.

### Blob handles

Providers declaring `media = "handles"` receive inline and multipart binary
inputs outside the Lua heap as lightweight `blob` userdata handles (`part.blob`
in `chat`/`responses`, `request.image_blob`/`mask_blob` in `images`,
`request.file_blob` in `transcriptions`). Blobs spill from RAM (4 MiB per blob,
`LLM_ROUTER_BLOB_MEMORY_LIMIT` default 256 MiB) to private temp files
(`LLM_ROUTER_BLOB_DISK_LIMIT` default 4 GiB), expire after `LLM_ROUTER_BLOB_TTL`
(default 5m), and release automatically when the owning request ends. Pass a
blob directly to `body = blob`, `multipart` (`{ blob = blob }`), or
`container:put_blob(path, blob)`. `ctx.blobs:fetch(url)` downloads public
`http(s)` URLs through `netguard` only when `fetch_remote_urls` is enabled in
router settings.

## Models

```lua
models = function(ctx) return cards end
-- or a static list
models = { { name = "echo-1", display_name = "Echo 1" } }
```

A provider that uses credentials does not get catalog calls while it has no
credential. The dashboard shows an empty catalog then. The router caches the
result for one hour. A fresh result updates known cards and adds new ones.
Cards the result leaves out stay until a request reports
`errors.model_not_found`.

### Catalogs per credential

When keys of one provider see different models (free and paid keys, or
accounts on different plans), set `models_per_credential = true`. Then:

- **One call per credential.** `models(ctx, credential)` is called once per usable credential. The router merges the cards by `name` and remembers which credentials listed each model.
- **Attempts follow the catalog.** `ctx.credentials:usable` and `ctx:attempt` for a request offer only credentials that listed the requested model. A model no credential lists answers `errors.model_not_found` before the handler runs.
- **Refresh.** A credential's list refreshes on the catalog schedule, after the credential is created or updated, and when a request on it reports `errors.model_not_found`.
- **Dashboard.** The model list shows how many credentials serve each model.

| Card field | Meaning |
|---|---|
| `name` | Required bare upstream name. |
| `display_name`, `description` | Optional text. |
| `serves` | Endpoint families: `"chat"`, `"embeddings"`, `"images"`, `"speech"`, `"transcriptions"`, `"translations"`, `"moderations"`, `"videos"`. Default `{ "chat" }`. The router rejects other families with `endpoint_not_supported`. |
| `context_window`, `max_output_tokens` | Whole numbers. |
| `limits` | `{ rpm, tpm, rpd }`, whole numbers. |
| `input_modalities`, `output_modalities` | `"text"`, `"image"`, `"audio"`, `"file"`, `"video"`, `"embedding"`. |
| `parameters` | Request parameters the model takes. The dashboard derives its feature chips from them (`tools`, `response_format`, `structured_outputs`) and from `reasoning`. |
| `reasoning` | `{ efforts = {...} (highest first), default_effort, enabled_by_default, mandatory, budget_tokens = boolean }`. |
| `stream` | `false` when the model cannot stream. Default `true`. |
| `max_messages` | Most messages per request. Absent means no cap. |
| `rank` | A ranking anchor for a model the global ranking does not know. See [Ranking unknown models](#ranking-unknown-models). |
| `pricing` | List prices of the model. See [Prices](#prices). |
| `meter_group` | The meter group the model draws from, for meters with `scope = "group"`. See [Meters](#meters). |

`model_overrides` maps a name to card fields merged over the catalog card.
Only non-empty values replace. Overrides for names missing from the catalog
are ignored. An override cannot set `name`.

The card fields `pricing` and `meter_group` belong to
[Usage, cost and limits](#usage-cost-and-limits).

### Ranking unknown models

The router orders models by the global model ranking: the dashboard lists,
virtual model auto-sort and pickers all use it. A model the ranking does not
know falls to the end in catalog order. Aliases and fresh releases often hit
this, such as `gemini-flash-lite-latest`. A card can anchor such a model next
to models the ranking knows:

```lua
model_overrides = {
  ["gemini-flash-lite-latest"] = { rank = { like = "gemini-3.1-flash-lite" } },
  ["gemini-4-flash-preview-0611"] = { rank = { before = "gemini-4-flash" } },
  ["acme-tiny"] = { rank = { after = "gemma-3-4b" } },
}
```

| Anchor | Placement |
|---|---|
| `{ like = name }` | The same rank as `name`. It sorts right after `name`. |
| `{ before = name }` | Right above `name`: better than `name`, worse than the model ranked above it. |
| `{ after = name }` | Right below `name`. |

- **One key.** An anchor has exactly one of `like`, `before`, `after`. Anything else fails install for static cards, and is a schema violation in a `models` result.
- **Name matching.** `name` is matched like any ranking lookup: vendor prefixes, case, dots and release suffixes do not matter.
- **The global ranking wins.** An anchor applies only while the ranking does not know the model. Once the ranking lists it, the anchor is ignored.
- **Chains.** An anchor may name another anchored model of the same catalog, and the chain resolves. A cycle, or an anchor whose target the ranking does not know either, leaves the model unranked and logs a warning with the model name.
- **Shared anchors.** Several models anchored to the same spot keep their catalog order among themselves.
- **Scope.** The placement applies wherever this router sorts this provider's model. It does not change the published ranking.

## Tests

```lua
test_credential = function(ctx, credential) return status, message, retry_after end
test_model = function(ctx, model) return status, message, sample end
```

Both tests return `"healthy"`, `"limited"` (rate limit, quota or balance:
usable later), `"unhealthy"` or `"unknown"`. `test_model` also accepts
`"skipped"`.

### `test_credential`

The router calls it from the dashboard test, from probe endpoints, and in the
background after a failed request. It calls it for each credential the
request used, at most once per `test_cooldown`. It skips failures a key
cannot cause: invalid requests, missing models, unsupported endpoints,
cancelled requests and streams that already sent output.

| Status | Effect |
|---|---|
| `"healthy"` | Nothing. |
| `"limited"` | The limit is a [meter](#meters): record the reading with `credential:observe` before returning, and the router skips the scope until its reset. When the test can name no meter, the router closes the credential for the `retry_after` the test returns (third value, a duration), for a [growing pause](#cooldowns) without one. |
| `"unhealthy"` | `credential:reject(message)`: disables when the provider's "Disable failed credentials" switch is on, closes for a growing pause otherwise. |
| `"unknown"` | Nothing. |

### `test_model`

`model` is `{ name, family, input }`. `family` is a `serves` family:
`"chat"`, `"embeddings"`, `"images"`, `"speech"`, `"transcriptions"`,
`"translations"`, `"moderations"`, `"videos"`. `input` is the modality under
test, for example `"image"` for a vision probe of a chat model, or `"text"`.
The router calls it from the dashboard test and from import.
It also calls it in the background after a request fails with
`model_not_found` or `unavailable`, at most once per model per five minutes.

A test is a real minimal generation. `ctx:attempt` runs in **probe mode**
here: verdicts never cool, reject or stick. A failing credential only skips.
An optional fourth return value reports `usage` (same shape as `reply:usage`,
including `cost`) so probes count toward metrics, budgets and meters.

| Status | Effect |
|---|---|
| `"healthy"` | Keeps routing. `sample` is a short excerpt of the answer. |
| `"limited"` | Skips without disabling. |
| `"unhealthy"` | Disables the model when the provider's "Disable failed models" switch is on. |
| `"skipped"` | Records the check as skipped without disabling or counting as an error (for families with no probe). |
| `"unknown"` | Changes nothing. |

## Errors

```lua
local errors = require("errors")

error(errors.invalid_request("size must be 1024x1024", { param = "size" }))
error(errors.rate_limit("every key is limited", { retry_after = "30s" }))
```

Every constructor takes `(message, options)`. `message` is required.
`options` takes `status` (400 to 599, overrides the default), `retry_after`
(duration), `param` (string, the offending request field, rendered into the
envelope `param`) and `detail` (string, logged, never sent).

| Constructor | Code | Default status | OpenAI type | Anthropic type |
|---|---|---|---|---|
| `errors.invalid_request` | `invalid_request_error` | 400 | `invalid_request_error` | `invalid_request_error` |
| `errors.context_length` | `context_length_exceeded` | 400 | `invalid_request_error` | `invalid_request_error` |
| `errors.authentication` | `authentication_error` | 401 | `invalid_request_error` | `authentication_error` |
| `errors.payment` | `payment_required` | 402 | `invalid_request_error` | `permission_error` |
| `errors.permission` | `permission_denied` | 403 | `invalid_request_error` | `permission_error` |
| `errors.model_not_found` | `model_not_found` | 404 | `invalid_request_error` | `not_found_error` |
| `errors.rate_limit` | `rate_limit` | 429 | `rate_limit_error` | `rate_limit_error` |
| `errors.quota` | `insufficient_quota` | 429 | `rate_limit_error` | `rate_limit_error` |
| `errors.overloaded` | `overloaded` | 503 | `server_error` | `overloaded_error` |
| `errors.timeout` | `timeout` | 504 | `api_error` | `api_error` |
| `errors.unavailable` | `unavailable` | 503 | `server_error` | `api_error` |
| `errors.upstream` | `upstream_error` | 502 | `server_error` | `api_error` |

- **`errors.model_not_found`** means the upstream says the model does not exist. The router drops the model from the catalog. Use it for nothing else.
- **`retry_after`** becomes a `Retry-After` header on unary errors.
- **`errors.from_response(response, options)`** builds an error from an upstream response:
  - It reads the message from OpenAI, Anthropic and Google error bodies, or uses the start of the body.
  - It maps the status to a constructor: 400, 404, 413 and 422 give `invalid_request`, 401 `authentication`, 402 `payment`, 403 `permission`, 408 and 504 `timeout`, 429 `rate_limit`, 503 `overloaded`, other 5xx `upstream`.
  - It takes the `Retry-After` header.
  - `options.constructor` picks the constructor yourself.

### Error objects

An error object has `code`, `message`, `status`, `retry_after`, `param`,
`detail` and `source`. `source` is `"plugin"`, `"transport"`, `"docker"` or
`"proxy"`. Router-raised errors also carry `reason`:

| Source | Reasons |
|---|---|
| `transport` | `connection_refused`, `connection_reset`, `broken_pipe`, `early_eof`, `unexpected_eof`, `dns_resolution`, `tls_certificate_verification`, `tls_handshake`, `timeout`, `body_too_large`, `target_blocked`, `network`. Plus `proxy_fault` (boolean) and `retryable` (boolean). |
| `docker` | See [Docker](#docker). |
| `proxy` | `disabled`, `timeout`, `no_match`. |

| Helper | Use |
|---|---|
| `errors.is(value, code)` | True when `value` is an error object with that code, or with that source when `code` is a source name. |
| `errors.try(body, ...)` | Calls `body(...)`. Returns its results, or `nil` plus the error object when it raised a typed error. It re-raises `cancelled` and crashes, so neither can be swallowed. |
| `errors.cancelled` | The error raised when the caller went away, code `cancelled`. |
| `errors.traceback()` | The current Lua traceback as a string, for logs. |

Raising anything that is not an error object (a string, a plain table, a
runtime fault) is a crash. The router answers `502 upstream_error` with the
crash text and counts it against the plugin. Handle typed errors with
`errors.try`, not `pcall`:

```lua
local response, failure = errors.try(function() return ctx.http:get(url) end)
if failure and errors.is(failure, "transport") then ... end
```

## Attempts

`ctx:attempt` is the router-owned retry loop. It tries credentials and proxy
exits until a verdict accepts a response.

```lua
local response = ctx:attempt {
  cooldown = "model",
  send = function(try)
    return try.http:post(BASE .. "/chat/completions", {
      bearer = try.credential.data.api_key,
      json = body,
      stream = request.stream,
    })
  end,
  policy = {
    [403] = "next_proxy",
    [200] = function(response, try) note_limits(try.credential, response) return try:ok() end,
  },
  read = function(response, try)
    for event in response:events("sse") do
      if event.data ~= "[DONE]" then reply:chunk(event:json()) end
    end
  end,
}
```

| Option | Meaning |
|---|---|
| `send(try)` | Required. Sends one upstream request and returns the response. |
| `policy` | Optional. How each response becomes a verdict. Merged over the default policy (below). |
| `read(response, try)` | Optional. Consumes an accepted response. Transport failures here retry until `reply.started`. Its return value is the result of `ctx:attempt`. Without `read`, the result is the accepted response. A body that carries a failure, such as an error frame in a stream, makes `read` return a verdict instead (`return try:cool("1m", { error = ... })`). This works only before `reply.started`, and never with `try:ok()`. |
| `cooldown` | What a `cool` verdict closes. `"credential"` (default) closes the whole key. `"model"` closes the key for `request.model` only. `{ group = string }` closes the key for one `meter_group`. |
| `credentials` | Optional array of credentials to use, in order. Default `ctx.credentials:usable` with the same `cooldown`. Pass `false` for keyless calls: the loop then rotates proxies only. |
| `proxies` | Exits to try per credential. Default 3. `1` disables proxy rotation. |

`try` holds `try.credential`, `try.http` (a client bound to the current exit),
`try.number` (1-based attempt count), `try.exit` (the proxy exit or `nil`) and
`try.probe` (true in model tests).

### Policy

A policy is a table. Its keys are:

- a status (`429`),
- a status class (`"4xx"`, `"5xx"`),
- `"transport"` (a transport fault),
- `"default"` (anything else).

The most specific key wins. Each value is a verdict name or a function
`(response, try)` that returns a verdict. A `"transport"` function gets the
error object instead of a response.

Verdict names are `"ok"`, `"next_proxy"`, `"next_credential"`, `"refresh"`,
`"reject"` and `"upstream_fault"`. A name runs that verdict with the error
from `errors.from_response`. `attempt.policy(table)` from
`require("attempt")` builds a reusable policy merged over the default one.

### Verdicts

Optional arguments come in one trailing table: `{ reason, error }`. `error`
is the error to raise if no other credential or exit succeeds. Without it,
the loop uses `errors.from_response`.

| Verdict | Effect |
|---|---|
| `try:ok()` | Accept the response. |
| `try:next_proxy { reason, error }` | Same credential, next exit. When exits run out, next credential. |
| `try:next_credential { reason, error }` | Next credential. |
| `try:cool(duration, { reason, error, scope, model, group })` | Close what `cooldown` names for `duration`, then next credential. Without a duration the [pause grows](#cooldowns). `scope` (`"credential"`, `"model"`, `"group"`), `model` or `group` overrides what is closed. |
| `try:refresh()` | Runs the provider's `credentials.refresh` for this credential, then sends again once. Without a refresh hook it acts as `reject`. |
| `try:reject(reason)` | `credential:reject(reason)`, then next credential. |
| `try:upstream_fault(error)` | A fault every key shares: next exit only, never another credential, then raise `error`. |
| `try:fail(error)` | Stop and raise `error`. |
| `try:retry()` | Sends again with the same credential and exit, once per attempt. |

`try:observe(meter, observation)` is not a verdict. It records a
[meter](#meters) reading for the current credential, model and exit, and can
run before any verdict.

A spent limit is a meter reading, not a cooldown: observe it and return
`try:next_credential`. Cool for what no meter describes, such as a short rate
limit or a model the key has no access to.

### Default policy

| Key | Verdict |
|---|---|
| `"2xx"` | `ok` |
| `401` | `refresh` when the provider declares `credentials.refresh`, `reject("rejected key")` otherwise |
| `402` | `cool(nil, { reason = "payment required", error = errors.payment(...) })` |
| `403` | `next_proxy` |
| `400`, `404`, `413`, `422` | `fail(errors.from_response(response))` |
| `408`, `"5xx"` | `upstream_fault(errors.from_response(response))` |
| `429` | `cool(wait, { reason = "rate limited", error = errors.rate_limit(...) })`. `wait` is `Retry-After`, then `x-ratelimit-reset-*`, then `"60s"`. |
| `503` | `fail(errors.overloaded(...))` with `Retry-After` |
| `"transport"` | `next_proxy` |
| `"default"` | `fail(errors.from_response(response))` |

A reusable policy:

```lua
local attempt = require("attempt")
local GROQ_POLICY = attempt.policy {
  [498] = "upstream_fault",
  [429] = function(response, try) return try:cool(groq_wait(response), { reason = "rate limited" }) end,
}
```

### Exhaustion

When no credential is left, the loop raises:

1. the error of the last verdict, if it had one,
2. otherwise, when every credential is closed, `errors.quota` if all of them are out on a meter and `errors.rate_limit` if not, with `retry_after` set to when the first one opens,
3. otherwise `errors.unavailable("no usable credential")`.

### What the loop does for you

- Orders credentials: sticky first, then the token allow-list order, without closed or disabled rows.
- On `ok`, sticks the credential to the conversation.
- Rotates exits with `try.http:rotate_proxy()`.
- Turns transport faults into `next_proxy` until `reply.started`.
- Logs each attempt at `debug` and each verdict at the right severity, with `credential_id`, `status`, `attempt` and `wait`.
- Triggers background credential tests for failures a key can cause.

## Credentials

### Declaring credentials

```lua
local t = ui.t

credentials = {
  ui.credential_form { id = "key", label = t"acme.api_key",
    ui.secret { bind = "api_key", label = t"acme.api_key", required = true } },
  { id = "device", label = t"acme.device_login", view = device_login, reauth = true },
  ui.raw_json_form,

  validate = function(ctx, data)
    if data.api_key and not text.starts_with(data.api_key, "acme_") then
      error(errors.invalid_request("an Acme key starts with acme_"))
    end
    return data
  end,

  refresh = function(ctx, credential)
    local token = oauth.refresh(ctx.http, TOKEN_URL, {
      refresh_token = credential.data.refresh_token, client_id = CLIENT_ID,
    })
    return { access_token = token.access_token, refresh_token = token.refresh_token },
      time.now() + token.expires_in
  end,

  label = function(data) return data.email end,
}
```

- **Methods.** The array part lists the methods. Each method is a tab in the "Add credential" modal, in order. A method is `{ id, label, view, reauth }`.
- **`reauth = true`** offers the method again on an existing credential ("Sign in again"). The view then gets `view.props.credential`.
- **`validate(ctx, data)`** runs before every save, from any method, `credential:update` or the API. It returns the data to store, possibly normalized, or raises `errors.invalid_request`.
- **`refresh(ctx, credential)`** renews short-lived tokens. It returns a patch merged into `data` and the new `expires_at`.
  - The router calls it before a call uses a credential whose `expires_at` has passed.
  - `try:refresh()` (the default reaction to a 401) calls it too.
  - It runs once at a time per credential, across calls and states. Callers that wait get the new data.
  - A raised `errors.authentication` rejects the credential.
- **`label(data)`** suggests a dashboard name when the operator leaves it empty.
- **`concurrency`** and **`queue`** limit parallel use. See [Concurrency](#concurrency).
- **`billing`** is the [billing kind](#billing-kinds) of credentials without a kind of their own. Default `"metered"`. `credential:billing` changes it per credential.
- **`on_create`**, **`on_update`** and **`on_delete`** react to changes. See [Credential hooks](#credential-hooks).

### Credential hooks

```lua
credentials = {
  ...,
  on_create = function(ctx, credential) bridge_add_account(ctx, credential) end,
  on_update = function(ctx, credential, previous) bridge_update_account(ctx, credential, previous) end,
  on_delete = function(ctx, credential) bridge_remove_account(ctx, credential) end,
}
```

| Hook | When | Failure |
|---|---|---|
| `on_create(ctx, credential)` | After `validate`, before the new credential is used. | Raising undoes the creation. The error reaches the caller: the "Add credential" modal, `view:save_credential` or the API. |
| `on_update(ctx, credential, previous)` | After the data or label changed, from any source: the dashboard, `credential:update`, `credentials.refresh` or a migration. `previous` is the credential before the change. | Logged. The change stays. The credential gets a `warning` status with the error until a later `on_update` succeeds. |
| `on_delete(ctx, credential)` | After the credential is removed. `credential` holds its last data. | Logged and retried in the background with backoff (1 minute, doubling, up to 6 hours) for 7 days, across restarts. A pending retry shows on the provider page. |

- **Order.** Hooks of one credential run one at a time, in event order.
- **Bounds.** Each run has a 60 second bound.
- **Context.** Hooks get the services of a job, so they can call Docker, HTTP and storage.
- **Removing a provider or plugin.** This runs `on_delete` for every credential first, and the uninstall waits for those runs.

### Concurrency

```lua
credentials = {
  ...,
  concurrency = 1,       -- or function(credential) return credential.data.plan == "pro" and 4 or 1 end
  queue = "20s",
}
```

- **`concurrency`** is the most calls one credential serves at once. The default is no limit.
- **Busy credentials.** `ctx:attempt` skips a busy credential and tries the next.
- **All busy.** When every credential is busy, the call waits up to `queue` (default `"0s"`) for one to free up. After that it raises `errors.rate_limit("every credential is busy", { retry_after = "5s" })`.
- **Accounting.** A credential counts as busy from the start of `send` until `read` ends, including the whole stream.
- **Probes.** `test_credential` and `test_model` count against the limit too, so a probe never overlaps a live request on a single-session account.

### Reading credentials

| Method | Returns |
|---|---|
| `ctx.credentials:usable { model, group }` | Credentials a request may use now, in attempt order. A credential qualifies when it is allowed by the token, not disabled, and not closed for `model` or `group` by a [meter](#meters) or a [cooldown](#cooldowns). `group` defaults to the `meter_group` on the card of `model`. With `models_per_credential`, it must also list `model`. Expired credentials are included when the provider declares `refresh`. |
| `ctx.credentials:get(id)` | One usable credential, or `nil`. |
| `ctx.credentials:all()` | Every credential of the provider with its state. Jobs and views only. |
| `ctx.credentials:create { data, label }` | Views and jobs only. Runs `validate`. Returns the credential. |

A credential object:

| Member | Meaning |
|---|---|
| `id`, `label`, `data` | Identity, dashboard name and decrypted payload. |
| `created_at`, `expires_at` | Unix seconds. `expires_at` is the expiry of the current token and is optional. A provider with `refresh` renews a credential past it. Without `refresh`, a past `expires_at` hides the credential. |
| `state` | `all()` only: `"active"`, `"closed"` (the whole key, by a meter or a cooldown), `"disabled"`, `"expired"`. |
| `credential:cool(duration, { reason, model, group })` | Close it for `duration` (at most `"90d"`): for `model` only, for `group` only, or as a whole when neither is given. Without a duration the [pause grows](#cooldowns). For code that walks credentials without `ctx:attempt`. |
| `credential:reject(reason)` | The key is dead. Disables it when the provider's "Disable failed credentials" switch is on, closes it for a growing pause otherwise. Never raises. |
| `credential:restore()` | Ends a disable this plugin caused. Manual disables stay. |
| `credential:stick()` | First choice for this conversation and model until closed, rejected or replaced. |
| `credential:update(patch)` | Merges `patch` into `data` and saves. `json.null` deletes a key. Runs `validate`. In a view it also forgets the credential's readings and cooldowns: a person who signs in again may use another account. |
| `credential:refresh()` | Runs the provider's `credentials.refresh` now, with the same single-flight rule. |
| `credential:status { text, tint, detail }` | Shows a short status in the credential list, strictly for account-level state such as the plan name or a sign-in problem, never for per-model errors. `tint` is `"neutral"`, `"info"`, `"success"`, `"warning"` or `"danger"`. Replaces the previous status. `credential:status(nil)` clears it. Limits and balances are [meters](#meters), not statuses. |
| `credential:observe(meter, observation)` | Records a meter reading for this credential. See [Meters](#meters). |
| `credential:billing(kind)` | Sets how requests on this credential are paid. See [Billing kinds](#billing-kinds). |

### Cooldowns

A credential leaves routing for two reasons: a [meter](#meters) that covers
it is exhausted, or a cooldown closes it. `try:cool`, `credential:cool`,
`credential:reject` and a limited test without a reading start cooldowns.
They survive a restart and never show in charts.

- **Known end.** Pass the duration the upstream names.
- **Unknown end.** Pass no duration. The pause starts at one minute and doubles with every refusal in a row, up to six hours. A served request starts it over. Refusals that arrive while the scope is already closed do not count.
- **Longest wins.** A cooldown never shortens a longer one.
- **Early end.** A healthy test from the dashboard, switching the credential off and on, and new credential data open it at once. Background tests do not.
- **Display and exhaustion.** Only terminal whole-account blocks (`authentication_error`, `payment_required`, `permission_denied`) appear on the Credentials tab; per-model and per-group blocks and transient pauses surface on the Models tab. When every credential is closed without a meter and none is temporarily cooling down, the attempt raises the block's error code instead of `rate_limit`.

## Usage, cost and limits

The router records what every request costs and how much of each upstream
limit is left. Plugins report what the upstream tells them, and the router
stores it, charts it, routes around exhausted limits and shares remaining
capacity with [router networks](#router-networks). This replaces marking
credentials as limited by hand.

There are three pieces:

| Piece | Question it answers | Declared in |
|---|---|---|
| [Prices](#prices) | What does a request cost at list price? | Model card `pricing` |
| [Billing kinds](#billing-kinds) | Does the operator pay per request? | `credential:billing` |
| [Meters](#meters) | How much of a limit is left, and when does it reset? | Provider `meters`, readings from the plugin |

### Prices

```lua
pricing = {
  currency = "USD",          -- ISO 4217, default "USD"
  input = 0.30,              -- per 1M input tokens
  output = 2.50,             -- per 1M output tokens
  cached_input = 0.075,      -- per 1M cache-read tokens, default input
  cache_write = 0.375,       -- per 1M cache-write tokens, default input
  audio_input = 1.00,        -- per 1M audio input tokens, default input
  audio_output = 10.00,      -- per 1M audio output tokens, default output
  request = 0,               -- per request
  image_output = 0.039,      -- per generated image
  second = 0,                -- per second of audio or video
  tiers = { { above = 200000, input = 0.60, output = 5.00 } },  -- prices for prompts above 200000 tokens
}
```

- **Where.** `pricing` is a model card field. Set it in `models` results or in `model_overrides`.
- **Free models.** Set `pricing = { input = 0, output = 0 }`.
- **Reasoning tokens.** They are billed as output, which is how every current upstream bills them.
- **Missing prices.** Without `pricing`, the router falls back to its public price catalog, matched like the [model ranking](#ranking-unknown-models). With no match there either, the request has no list price and shows as unpriced, never as free.
- **Currency.** Other currencies convert to USD at the router's daily exchange rate. The rate of the request day is stored with the request, so history never changes when rates move.

Each request ends with two amounts:

| Amount | Meaning |
|---|---|
| Value | The list price: the reported upstream cost when there is one, otherwise `pricing` times usage. |
| Charge | What the operator actually pays for this request. It depends on the [billing kind](#billing-kinds). |

An upstream that reports its own charge (OpenRouter `usage.cost`, for
example) passes it in `reply:usage { cost = ... }`. A reported cost always
wins over an estimate. The dashboard marks estimated amounts.

### Billing kinds

```lua
credential:billing("free")
```

| Kind | Charge per request | Examples |
|---|---|---|
| `"metered"` (default) | The value: reported cost, otherwise the estimate. | Paid API keys billed to a card or invoice. |
| `"prepaid"` | The value, also drawn from the credential's balance meter (see [Balances](#balances)). | OpenRouter credits, Z.ai balance. |
| `"free"` | Zero. The value is still recorded. | Free tiers, free web accounts. |
| `"subscription"` | Zero per request while the plan allowance lasts. The plan price is fixed. Beyond the allowance, a meter with `overage` charges per unit (see [Overage](#overage)). | Claude and ChatGPT subscriptions, Kiro plans. |

- **Who sets it.** A plugin sets the kind when it learns it: at sign-in, in `test_credential`, or when an upstream answer reveals it (a free-tier error, for example).
- **Defaults.** Credentials without a kind of their own use `credentials.billing`. A keyless provider declares its kind with the provider field `billing`.
- **Dashboard.** Free and subscription traffic shows its value as "list price", so the operator sees what the traffic would cost on a metered key.

### Meters

A meter is one limit the upstream enforces: a request count per day, a
token rate, a credit allowance, a usage window or a money balance.

```lua
meters = {
  credits = { title = t"kiro.meter.credits", unit = "credits", scope = "credential", window = "month" },
  session = { title = t"bridge.meter.session", unit = "percent", scope = "credential", window = "5h" },
  weekly = { title = t"bridge.meter.weekly", unit = "percent", scope = "credential", window = "7d" },
  daily_requests = { title = t"groq.meter.daily", unit = "requests", scope = "credential_model", window = "1d" },
  minute_tokens = { title = t"groq.meter.minute", unit = "tokens", scope = "credential_model", window = "1m", hidden = true },
  balance = { title = t"openrouter.meter.balance", unit = "USD", scope = "credential", window = "none" },
  model_family = { title = t"vendor.meter.family", unit = "percent", scope = "group", window = "5h" },
  per_ip = { title = t"opencode.meter.daily", unit = "requests", scope = "exit", window = "1d" },
}
```

| Field | Meaning |
|---|---|
| `title`, `description` | Dashboard text. |
| `unit` | `"requests"`, `"tokens"`, `"input_tokens"`, `"output_tokens"`, `"credits"`, `"percent"`, or a currency code (`"USD"`, `"CNY"`, ...) for balances. `unit_title` names a custom unit, for example `t"kiro.unit.credits"`. |
| `scope` | What one reading belongs to: `"provider"` (one shared limit), `"credential"`, `"model"` (per model, all credentials), `"credential_model"`, `"group"` (per credential and the card's `meter_group`), or `"exit"` (per proxy exit or direct address, for keyless upstreams that limit by IP). |
| `groups` | Optional list of `meter_group` names for `scope = "group"`. Restricts consumption and readings to those groups; a single-element list also supplies the default `group` on `observe` and `ctx.usage:meter`. |
| `window` | `"none"` (a balance or lifetime allowance), a rolling duration (`"1m"`, `"5h"`, `"1d"`, `"7d"`), or `"day"`, `"week"`, `"month"` (calendar windows the upstream resets). Readings may carry the exact reset time. |
| `hidden` | Tracked and enforced, but not charted. For fast rate limits. Default false. |
| `exhaust` | What `remaining = 0` means: `"skip"` (default: requests avoid the scope until reset) or `"report"` (only shown, never enforced). A meter with `overage` keeps serving past zero, see [Overage](#overage). |
| `overage` | `{ amount, currency }`: the price per unit used beyond the limit, for plans that bill extra use. Absent means the plan has no overage. |

#### Readings

Plugins report what the upstream says. Where a reading comes from decides
which call records it:

| Call | Where |
|---|---|
| `try:observe(meter, observation)` | Inside an attempt, for the current credential, model and exit. |
| `credential:observe(meter, observation)` | Anywhere with a credential: tests, jobs, views, hooks. |
| `ctx.usage:observe(meter, observation)` | For `provider`, `model` and `exit` scopes, with `model` or `exit` in the observation. |
| `reply:consume(meter, amount, { model, group })` | The amount this request used, when the upstream reports it per request. |

An observation is a table with any of these fields:

| Field | Meaning |
|---|---|
| `used`, `limit`, `remaining` | Amounts in the meter unit. Two of the three give the third. |
| `fraction` | Remaining share from 0 to 1, when the upstream gives only a percentage. |
| `resets_at`, `resets_in` | When the window refills: unix time or a duration. |
| `model`, `group`, `exit` | The scope key, when the call cannot infer it. |
| `exhausted` | `true` when the upstream refused for this limit but gave no numbers. |
| `clear` | `true` to drop the stored reading and exhaustion state for this scope. Passing `nil` as the observation clears an implicit or single-group scope. |

```lua
policy = {
  [200] = function(response, try)
    try:observe("daily_requests", {
      limit = tonumber(response:header("x-ratelimit-limit-requests")),
      remaining = tonumber(response:header("x-ratelimit-remaining-requests")),
      resets_in = response:header("x-ratelimit-reset-requests"),
    })
    return try:ok()
  end,
  [429] = function(response, try)
    try:observe("daily_requests", { exhausted = true, resets_in = openai.wait(response) })
    return try:next_credential { reason = "daily requests spent" }
  end,
}
```

#### What the router does with readings

- **Current state.** It keeps the latest reading per meter and scope key, with its time.
- **Projection.** Between readings, it projects the state: a passed reset refills the meter, and `reply:consume` amounts and requests counted in the meter unit lower it.
- **Exhaustion.** A meter that reaches zero, or a reading with `exhausted = true`, takes its scope out of `ctx.credentials:usable` and `ctx:attempt` until the reset, when `exhaust = "skip"`. Without a known reset, it stays out for a [growing pause](#cooldowns). A reading with something left opens it at once.
- **Exhaustion errors.** When every credential is out on a meter, the attempt raises `errors.quota` with `retry_after` set to when the first one opens. The message names the meter.
- **History.** A sampled history of every non-hidden meter feeds the dashboard usage charts.
- **Attribution.** Amounts from `reply:consume`, and requests, tokens or money the router counts itself, belong to the request they came from. What else a reading lost since the last one is shared among the models used in between, in proportion to their tokens. Each drop then shows on the chart in the colors of the models that caused it.

The dashboard shows meters on each credential (a bar, the remaining amount
and the reset time), on the provider page (`provider`, `model` and `exit`
scopes) and in the metrics Usage view.

#### Balances

A meter whose `unit` is a currency code is a balance. A `"prepaid"`
credential pays from it:

- **Draws.** Each request's charge is drawn from the credential's balance meter in the same currency. A charge in another currency converts at the request day's rate.
- **Empty balance.** It exhausts like any meter and skips the credential until a reading shows money again. Top-ups appear as the next reading.
- **More than one balance.** A credential with several balance meters (rare) draws from the first one declared.
- **No balance meter.** A `"prepaid"` credential without one is charged as `"metered"`, and the dashboard says the balance is unknown.

#### Overage

Some plans bill use beyond the included allowance (subscription overage,
paid extra credits). A meter with `overage = { amount, currency }`:

- **Keeps serving past zero.** It does not exhaust at zero. Requests continue, and the meter's `used` grows past its `limit`. Only a reading with `exhausted = true` closes it, for a growing pause: the upstream refused in spite of the overage, for example at a spending cap.
- **Charges the excess.** Each request that consumes units beyond the limit is charged `units beyond the limit * overage.amount`, converted to USD. This applies on `"subscription"` and `"free"` credentials too. It is the one case where they cost money.
- **Turning it off.** The operator can set a provider to stop at the limit instead, with the "Allow overage" switch (default off). With the switch off, the meter exhausts at zero like any other.
- **Dashboard.** Overage spend shows separately in the cost view and on the credential.

### The usage service

`ctx.usage` reads the router's view:

| Method | Returns |
|---|---|
| `ctx.usage:observe(meter, observation)` | Records a reading (see above). |
| `ctx.usage:meter(meter, { credential, model, group, exit })` | The projected state: `{ used, limit, remaining, fraction, resets_at, observed_at, exhausted }`, or `nil` without readings. |
| `ctx.usage:convert(amount, from, to)` | Converts between currencies at today's router rate. |

## Settings

```lua
settings = {
  view = ui.settings_form {
    ui.select { bind = "credential_order", label = t"bridge.config.credential_order", options = {
      { "subscription_first", t"bridge.config.subscription_first" },
      { "api_key_first", t"bridge.config.api_key_first" } } },
  },
  defaults = { credential_order = "subscription_first" },
  validate = function(ctx, values)
    if values.credential_order ~= "subscription_first" and values.credential_order ~= "api_key_first" then
      error(errors.invalid_request("unknown credential order", { param = "credential_order" }))
    end
    return values
  end,
}
```

| Field | Meaning |
|---|---|
| `view` | The settings view. See [Slots](#slots). Without it, settings exist only as `defaults`. |
| `pages` | Hash-routed pages opened from the settings view. Each page is `{ id, title, view, params }`. `params` lists the path names in URL order. |
| `defaults` | Values every provider starts with. `ctx.provider.settings` is `defaults` merged with the saved values, so handlers never see a missing key. |
| `validate(ctx, values)` | Runs before every save, from the view or the API. It returns the values to store, or raises `errors.invalid_request`. |
| `on_change(ctx, values, previous)` | Optional. Runs after a save, for example to restart a container with new options. |

A new plugin version may add defaults: providers saved earlier pick them up,
and their saved values still win. [Data migrations](#data-migrations) rename
or reshape saved settings.

## HTTP

`ctx.http` is a client bound to `hosts`, to the server-side request forgery
guard and to the provider proxy configuration.

```lua
local api = ctx.http:with { base_url = "https://api.acme.example/v1", bearer = key, timeout = "2m" }
local response = api:post("/chat/completions", { json = body })
local models = api:get("/models"):json().data
```

### Client

| Method | Meaning |
|---|---|
| `client:request(method, url, options)` | Sends one request. Returns a response. |
| `client:get/post/put/patch/delete/head(url, options)` | Shortcuts. |
| `client:with(options)` | A derived client with default options merged in. |
| `client:all(requests)` | Sends requests in parallel (at most 8 at once). Each entry is `{ method, url, options }`. Returns responses in order. A transport failure becomes an error object in its slot instead of raising. |
| `client:rotate_proxy(cooldown)` | Moves away from the last exit and parks it for the provider (default `"5m"`). Returns false when the last request went direct. |
| `client:websocket(url, options)` | Opens a WebSocket. See below. |

### Request options

| Option | Meaning |
|---|---|
| `headers` | String to string. |
| `query` | Table encoded into the URL query. Arrays repeat the key. |
| `json` | Value encoded as the body with `content-type: application/json`. |
| `form` | Table encoded as `application/x-www-form-urlencoded`. |
| `multipart` | Array of parts `{ name, value }`, `{ name, data = bytes, filename, content_type }`, or `{ name, blob = blob, filename, content_type }`. Streamed without buffering whole blobs. |
| `body` | Raw byte string or `blob` handle. Only one of `json`, `form`, `multipart`, `body`. |
| `bearer` | Sets `authorization: Bearer <value>`. |
| `basic` | `{ user, password }`. |
| `base_url` | Prefix for relative URLs. |
| `timeout` | Whole exchange, body included. `"1s"` to `"15m"`, default `"60s"`. |
| `stream` | `true` returns as soon as headers arrive. Read the body with `lines`, `chunks` or `events`. |
| `redirects` | Most redirects to follow, default 10, `0` disables. Every hop checks `hosts`. |
| `cookies` | A cookie jar (see below). |
| `proxy` | `true` (default: provider routing), `false` (direct), `{ session, countries, fallback }` (`fallback` is `"direct"` or `"fail"`), or an exit from `ctx.proxies:pick`. |
| `decompress` | Default `true`: gzip, deflate, brotli and zstd responses are decoded. |
| `max_body` | Cap for a body read into Lua, default `"32MiB"`, at most `"64MiB"`. A longer body raises a transport error with reason `body_too_large`. Bigger payloads use `stream = true` or a pass-through response. |

### Response

| Member | Meaning |
|---|---|
| `status`, `ok` | Status code, and `true` for 2xx. |
| `headers` | Lowercased names to the first value of each header. |
| `response:header(name)` | Case-insensitive lookup of the first value. |
| `response:header_values(name)` | Every value of a repeated header, in order, for example each `set-cookie`. |
| `body` | Buffered body string. Reading it on a streamed response buffers the rest. |
| `response:json()` | Decoded body. Invalid JSON raises `errors.upstream("invalid JSON from upstream")`. |
| `response:lines()` | Iterator over lines without terminators. Lines up to 1 MiB. |
| `response:chunks()` | Iterator over byte chunks. |
| `response:events(format)` | Iterator over framed events. Formats: `"sse"`, `"ndjson"`, `"aws-eventstream"`, `"json-seq"`. |
| `url` | Final URL after redirects. |
| `elapsed` | Seconds from send to headers. |
| `exit` | The proxy exit `{ id, country }` or `nil` for direct. |

Event shapes:

| Format | Event |
|---|---|
| `sse` | `{ event, data, id, retry }` plus `event:json()`. Comment lines are skipped. |
| `ndjson`, `json-seq` | The decoded value. |
| `aws-eventstream` | `{ headers, payload }` plus `event:json()`. Checksums are verified. |

### Failures

- **Status codes are data.** A non-2xx answer is a normal response.
- **Network failures raise.** They raise a transport error object.
- **Misuse raises a crash:**
  - a host outside `hosts`
  - a scheme other than `http` or `https`
  - a blocked `Host` header
  - two body options in one request
- **Non-public targets are always blocked.** This covers loopback, private ranges, link-local, CGNAT, multicast, reserved ranges, NAT64, 6to4, `localhost`, and names ending in `.localhost`, `.local`, `.internal`, `.lan` or `.home.arpa`. It holds even with `hosts = { "*" }`.
- **Proxy faults feed the pool.** A fault on a proxied leg reports to the pool. Plugins never mark proxies.

### Cookie jars

```lua
local http = require("http")
local jar = http.cookie_jar(credential.data.cookies)   -- from a saved export, or empty
ctx.http:post(LOGIN_URL, { form = fields, cookies = jar })
credential:update { cookies = jar:export() }
```

| Method | Meaning |
|---|---|
| `jar:get(name, domain)` | One cookie value or `nil`. |
| `jar:set { name, value, domain, path, expires, secure, http_only }` | Adds or replaces a cookie. |
| `jar:export()` | A JSON-compatible table for storage or credential data. |
| `jar:clear()` | Removes every cookie. |

### WebSockets

```lua
local socket = ctx.http:websocket("wss://chat.example/ws", { headers = h, timeout = "5m" })
socket:send(json.encode(message))
for frame in socket:frames() do
  if frame.type == "text" then ... end
end
socket:close()
```

| Member | Meaning |
|---|---|
| `socket:send(text, { binary = boolean })` | Sends one message. |
| `socket:receive { timeout }` | Next message `{ type, data }` (`type` is `"text"` or `"binary"`), or `nil` when closed. |
| `socket:frames()` | Iterator over messages until close. |
| `socket:close(code, reason)` | Closes. The router also closes it when the call ends. |

## Proxies

### Proxy surface

```lua
proxy = {
  countries = { "US", "CA" },   -- default countries, the operator may change them
  direct_fallback = true,       -- allow direct when the pool has nothing (default true)
  auto_pool = true,             -- recommend the free pool; false only advises against it (default true)
  view = proxy_view,            -- optional extra fields below the switch, saved into settings
}
```

The presence of `proxy` shows the "Route through a proxy pool" switch. With
the switch on, `ctx.http` routes through the chosen pool on its own:

- one sticky exit per `ctx.session.id` for 15 minutes,
- the country filter,
- the fallback policy.

The plugin never sees exit addresses unless it asks.

### Explicit exits

| Method | Meaning |
|---|---|
| `ctx.proxies.pool` | The provider's pool choice: `nil` for direct, `"auto"` for the free pool, or a custom pool id. Read-only. |
| `ctx.proxies:pick { countries, limit, exclude, timeout, fallback }` | Live exits of the provider's pool for one attempt. `limit` 1 to 50 (default 1). `exclude` lists exit ids. `timeout` (free pool) waits up to `"15m"`, default `"60s"`. `fallback = "direct"` returns `{}` when nothing matches, `"fail"` (default) raises a proxy error. |
| `ctx.proxies:snapshot { country, limit }` | Read-only rows `{ id, country, latency }` of the provider's pool, never waits. |

Pass an exit to a request with `proxy = exit`. Router-wide switches
(`proxy_enabled`, `proxy_pool_enabled`) apply: with them off, `pick` returns
`{}` under `fallback = "direct"` and raises `disabled` under `"fail"`.

### Proxy sources

```lua
plugin.proxy_source("spys", {
  icon = ICON,
  every = "30m",
  fetch = function(ctx)
    local rows = {}
    for line in ctx.http:get(LIST_URL):lines() do
      local address = line:match("^([%d%.]+:%d+)")
      if address then rows[#rows + 1] = { url = "http://" .. address } end
    end
    return rows
  end,
})
```

- **Rows.** `fetch` returns rows shaped `{ url, country }`. `country` is optional. Credentials go in the URL as `user:password@`. `encoding.url.build` assembles a URL from parts.
- **Schemes.** `http`, `https`, `socks4`, `socks5`.
- **Verification.** The pool verifies every row before serving it.
- **Empty is fine.** An empty result keeps the earlier candidates.
- **Interval.** `every` defaults to `"1h"`, from `"5m"` to `"1d"`.

## Router networks

Routers can join a network and share provider capacity. Router A offers
some of its providers and models, and router B sends requests to A's offers.
A runs the request with its own plugin, credentials and proxies, and streams
the answer back to B.

- **Nothing private crosses.** Credential data, settings, storage, cookies and container data never leave the router that owns them. B sees only the offer: provider type, model cards, prices and remaining capacity.
- **Each router has its own state.** Each router keeps its own storage, cache, locks, cooldowns, meters and state pools. A plugin never coordinates with its copy on another router.
- **Plugins do not care.** A request from a peer reaches the handler like a local one. `ctx.route.origin` is `"local"` or `"network"`, for logs. The token gates of the offering router apply.
- **Capacity in offers.** An offer carries the projected state of the offering router's non-hidden meters for each offered model: remaining fraction and next reset. With several keys, the key with the most left counts. A model is exhausted when every key is out, hidden meters included. Peers prefer offers with capacity and skip exhausted ones. This is the only usage data that crosses, and it holds no credential identity.
- **Cost.** The receiving router records the request with the offer's value and a zero charge. The offering router records the real charge on its own key. This assumes network members do not bill each other, which matches how shares work today. Billing between routers would add a charge to offers, and is not part of this API.

## Storage, cache and locks

### Storage

```lua
local cooldowns = ctx.storage("cooldowns")
cooldowns:set(key, { reason = "terms" }, "1h")
local value = cooldowns:get(key)
```

`ctx.storage(namespace)` returns a store. Namespaces and keys are non-empty
strings up to 256 bytes. The data belongs to the plugin: every provider of the plugin
shares it, and other plugins never see it.

| Method | Meaning |
|---|---|
| `store:get(key)` | Value or `nil`. |
| `store:set(key, value, ttl)` | Stores a JSON-compatible value. Without `ttl` it is durable. With `ttl` (at most `"90d"`) it lives in the disposable cache file. |
| `store:delete(key)` | Removes. Missing keys are fine. |
| `store:update(key, function(old) return new, ttl end)` | Atomic read-modify-write. Returning `nil` deletes. |
| `store:increment(key, by, ttl)` | Atomic counter. Returns the new value. |
| `store:list { prefix, limit }` | `{ items = { { key, value } }, cursor }`, at most 1000 items per call. `cursor` gets the next page. |
| `store:clear()` | Removes the namespace. |

### Cache

```lua
local catalog = ctx.cache:remember("catalog", "10m", function()
  return ctx.http:get(CATALOG_URL):json()
end)
```

`ctx.cache:remember(key, ttl, compute)` returns the cached value or computes
it. Concurrent callers wait for one computation. `ctx.cache:forget(key)`
drops a value. The cache is per plugin and lives in memory.

### Locks

```lua
ctx:lock("sign-in:" .. account, "30s", function() ... end)
```

`ctx:lock(name, timeout, body)` runs `body` while holding a named lock for
the plugin, across calls and pooled states. `timeout` bounds the wait.
Waiting past it raises `errors.timeout`. The lock frees itself when `body`
returns or raises.

## Jobs and lifecycle

### Jobs

```lua
jobs = {
  refresh = {
    every = "1h",
    on_start = true,
    timeout = "2m",
    run = function(ctx) ... end,
  },
}
```

| Field | Meaning |
|---|---|
| Name | `^[a-z0-9_]{1,32}$`, at most 8 jobs per provider. |
| `every` | Required, `"1m"` to `"1d"`. |
| `on_start` | Run once after router start. Default false. |
| `timeout` | `"1s"` to `"15m"`, default `"1m"`. |
| `run(ctx)` | `ctx.event` is `{ job, reason }`, `reason` one of `"tick"`, `"start"`, `"manual"`. Raise to mark failure. |

`ctx.jobs:trigger(name)` runs a job now, for example from a view button. A
job never overlaps itself.

### Lifecycle

```lua
lifecycle = {
  install = function(ctx) end,      -- once per plugin
  update = function(ctx) end,       -- once per plugin, ctx.event.from_version
  uninstall = function(ctx) end,    -- once per plugin
  start = function(ctx) end,        -- per provider, ctx.event.reason
  stop = function(ctx) end,         -- per provider, ctx.event.reason
}
```

Two kinds of hooks:

- **Plugin hooks** run once per plugin, without `ctx.provider`.
  - `install` runs on first install.
  - `update` runs when a new version replaces the old one. The order is: the old version's `stop`, then [data migrations](#data-migrations), then `update` in the new version, then `start`.
  - `uninstall` runs on plugin removal, after its providers and their credentials are deleted.
- **Provider hooks** run per provider, with `ctx.provider` set.
  - `start` runs whenever the provider becomes active. `ctx.event.reason` is `"boot"`, `"install"`, `"update"` or `"enable"`.
  - `stop` runs whenever it becomes inactive. `ctx.event.reason` is `"shutdown"`, `"update"`, `"disable"` or `"uninstall"`.
  - The operator toggling a provider or the plugin is just `start` and `stop`.

- **Bounds.** Each hook has a 30 second bound. Hooks of one plugin run in order.
- **Failures.** A failure logs and never blocks the operation.
- **No credential writes.** Lifecycle hooks may read credentials, never write them. Data changes belong in [data migrations](#data-migrations).

## Data migrations

A new plugin version may change the shape of stored data: credential data,
settings, storage or container volumes. Migrations convert old data once, in
order, and record what has run.

```lua
plugin.migrations {
  {
    version = "2.0.0",
    description = "Split the token into access and refresh tokens",
    credentials = function(ctx, data, credential)
      return { access_token = data.token, refresh_token = data.refresh }
    end,
  },
  {
    version = "2.1.0",
    settings = function(ctx, settings)
      settings.order = settings.credential_order
      settings.credential_order = json.null
      return settings
    end,
    storage = function(ctx)
      ctx.storage("cooldowns"):clear()
    end,
  },
  {
    version = "2.3.0",
    run = function(ctx)
      ctx.docker:container("bridge", BRIDGE):exec { "bridge", "migrate-accounts" }
    end,
  },
}
```

| Step field | Runs | Gets | Returns |
|---|---|---|---|
| `version` | Required. The plugin version that introduced the change. Steps run in version order. | | |
| `description` | Optional text for logs and the dashboard. | | |
| `credentials(ctx, data, credential)` | Once per credential of every provider. | A copy of the data and the credential. | The new data. `nil` keeps the data unchanged. |
| `settings(ctx, settings)` | Once per provider with saved settings. | A copy of the saved values, secrets in clear. | The new values. They replace the saved ones: a key left out is removed and falls back to its default. `nil` keeps the settings unchanged. |
| `storage(ctx)` | Once per plugin. | Full storage access. | Nothing. |
| `run(ctx)` | Once per provider, after the other fields of the step. | Job services. | Nothing. |

How migrations run:

1. **Which steps run.** On install and update, the router compares the version that last migrated each provider with the new plugin version. It runs every step whose `version` lies above the first and at or below the second. A first install runs no steps: new data is already current.
2. **When.** Steps run after dry-run and the old version's `stop`, and before the new version's `update` and `start` hooks. No request reaches the provider until its steps finish. The provider shows "Migrating" meanwhile.
3. **Each object is atomic.** A credential or settings object either gets the step's result, validated by `validate`, or keeps its old data.
4. **Failures fail closed.** A credential whose step raises is disabled with the reason "migration to <version> failed: <message>", and the other credentials continue. A failed `settings`, `storage` or `run` step stops the provider's migration, keeps the provider disabled and shows the error. The operator can retry from the provider page after fixing the plugin.
5. **Progress is remembered.** Each provider, each credential and the storage of the plugin records the last step it passed. An update interrupted by a restart continues where it stopped, and no step runs twice for one object.
6. **Downgrades.** Installing a version older than the last migrated one is refused, because old code may misread new data. `llm-router plugin install --force` overrides this and is shown as a risk.
7. **Hooks.** Credential changes from migrations fire `on_update`.

`plugin check` validates the step list: versions are valid, unique, sorted
and not above the plugin's own `version`. `t:migrate(from_version)` in
[tests](#testing-plugins) runs steps against fixtures.

## Events

```lua
ctx.events:publish("credentials", { id = credential.id })
```

- **Topics.** A topic is a string up to 64 bytes. Topics are scoped per plugin, and per provider when the publisher has one.
- **Subscribers.** Views subscribe with `ui.subscribe`. Payloads are JSON-compatible, at most 16 KiB.
- **Router topics.** `credentials` (any change of the provider's credentials), `models` (catalog refreshed), `settings` (settings saved), `meters` (a meter reading changed), `docker` (container state change).

## UI

Plugins build dashboard UI as **views**. A view is server-held state, a pure
`render` function and named actions. The browser shows the tree and sends
events. Lua runs only on the server.

### A view

```lua
local ui = require("ui")
local t = ui.t

local device_login = ui.view("device_login", {
  init = function(ctx, props)
    return { step = "method", method = "builder-id", region = DEFAULT_REGION }
  end,

  render = function(view)
    local state = view.state
    if state.step == "method" then
      return ui.vstack {
        ui.select { bind = "method", label = t"kiro.method", options = {
          { "builder-id", t"kiro.builder_id" }, { "idc", t"kiro.idc" } } },
        ui.when(state.method == "idc", ui.grid { columns = 2,
          ui.input { bind = "region", label = t"kiro.region" },
          ui.input { bind = "start_url", label = t"kiro.start_url" } }),
        ui.button { t"kiro.start_device", style = "primary", on_click = "start" },
      }
    end
    return ui.vstack {
      ui.when(state.notice, ui.banner { t(state.notice), tint = "info" }),
      ui.code { state.user_code, label = t"kiro.device_code", copy = true },
      ui.link { t"kiro.open_browser", url = state.verification_url, style = "button" },
      ui.progress { t("kiro.waiting", { seconds = state.interval }) },
      ui.interval { every = state.interval, on_tick = "poll" },
      ui.timeout { at = state.expires_at, on_fire = "expired" },
      ui.button { t"kiro.start_over", on_click = "restart" },
    }
  end,

  actions = {
    start = function(view, ctx) ... view.state.step = "device" end,
    poll = function(view, ctx)
      local token = poll_token(ctx, view.state)
      if token == nil then return end
      view:save_credential(credentials_from(token, view.state))
    end,
    expired = function(view) view:reset { notice = "kiro.expired" } end,
    restart = function(view) view:reset() end,
  },
})
```

| Field | Meaning |
|---|---|
| `id` (first argument) | Unique per plugin, `^[a-z0-9_]{1,64}$`. |
| `init(ctx, props)` | Returns the first state. `props` come from the slot. |
| `render(view)` | Returns one node or an array of nodes. It must depend only on `view.state`, `view.props` and `view.locale`. It has no `ctx` and no services. |
| `actions` | Name to `function(view, ctx, args, event)` or `{ timeout, run }` (`timeout` `"1s"` to `"15m"`, default `"30s"`). |
| `data` | Name to `function(view, ctx, query)`. See [Tables and data](#tables-and-data). |
| `close(view, ctx)` | Optional. Runs when the session ends. |
| `secrets` | Optional. Array of bound state paths that hold secrets. |

### The view object

| Member | Meaning |
|---|---|
| `view.state` | Mutable state table. Saved after each action that returns without raising. JSON-compatible, at most 256 KiB. It never leaves the server. |
| `view.props` | Slot input: `provider`, `credential` (reauth), `settings`, `page`. Settings pages also receive the declared path params. |
| `view.locale`, `view:t(key, variables)` | Locale and translation. |
| `view:reset(patch)` | Runs `init` again and merges `patch`. |
| `view:go(view, props)` | Replaces this view with another view of the plugin in the same host. `view` is the value `ui.view` returns, or that view's id string. Multi-step flows can be one view per step. |
| `view:open_page(id, params)` | Opens a declared settings page or plugin page. The dashboard writes the host href. Path params are percent-encoded. |
| `view:commit()` | Renders and pushes now, in the middle of an action. Shows progress during long steps. |
| `view:reload(table_key)` | Loads the rows of a loaded table again after the action. |
| `view:toast(text, tint)` | Shows a toast. |
| `view:open(url)` | Opens `url` in a new tab. The scheme must be `https`, `http` or `mailto`. |
| `view:close()` | Closes the host (modal or panel). |
| `view:save_credential(data, { label, expires_at })` | Credential slot only. Runs `validate`, then creates the credential (or updates it on reauth), then closes the modal. `expires_at` (unix seconds) is the expiry of the token in `data`, as `credentials.refresh` returns it. |
| `view:save_settings(values)` | Settings slot only. Saves and publishes `settings`. |

- **Raising in an action.** When an action raises, the state is not saved. The host shows the error message in a banner and keeps the last render.
- **Raising in `render`.** A render that raises or returns an invalid tree is a crash. The host shows the crash banner and keeps the last valid render.
- **Concurrency.** Actions of one session run one at a time, in arrival order.

### Builders

```lua
ui.button { "Save", style = "primary", on_click = "save" }
ui.vstack { gap = "group", ui.text("Hello"), ui.when(admin, ui.button { "Delete", tint = "danger", on_click = "delete" }) }
```

- **Props and children.** The hash part holds props. The array part holds children.
- **Leading string.** A leading string is the text or label of leaf widgets. A leaf builder also takes a bare string: `ui.text("Hello")` equals `ui.text { "Hello" }`.
- **Skipped children.** `false` children are skipped. `ui.when(condition, node)` returns `node` or `false`.
- **Flattening.** Nested arrays without `type` are flattened. `ui.each(list, function(item, index) return node end)` maps a list.
- **Bare strings.** A bare string child of a container is a `ui.text`.
- **Keys.** Every node may set `key`. Keys keep focus, typed text and timers across renders. Siblings built by `ui.each` need keys.
- **Purity.** Builders are pure and work in dry-run.

Functions of the `ui` module besides the widget builders:

| Function | Meaning |
|---|---|
| `ui.view(id, definition)` | Declares a view. Returns the view, which slots and `view:go` take. |
| `ui.t(key, variables)` | A localized message. See [Localization](#localization). |
| `ui.when(condition, node)` | `node` when `condition` is truthy, `false` otherwise. |
| `ui.each(list, map)` | Calls `map(item, index)` for each item and returns the array of results. |
| `ui.tab { title, icon, badge, children... }` | One tab of `ui.tabs`. |
| `ui.credential_form`, `ui.settings_form`, `ui.device_login`, `ui.raw_json_form` | Ready-made views. See [Ready-made views](#ready-made-views). |

Every node takes `key`, `visible` (default true), `disabled` and `tooltip`. The host uses `tooltip` as the control title and accessible name.

Props share one vocabulary across widgets:

| Prop | Values | Meaning |
|---|---|---|
| `tint` | `"neutral"`, `"accent"`, `"info"`, `"success"`, `"warning"`, `"danger"` | Color meaning. |
| `style` | Per widget, listed in the catalog | Visual form: `"primary"` or `"plain"` for a button, `"caption"` or `"mono"` for text, `"button"` for a link. |
| `gap`, `padding`, `size` | `"none"`, `"tight"`, `"default"`, `"group"`, `"section"` | Spacing roles of the dashboard design system. |

### Bindings

`bind = "path"` links an input to `view.state`. Paths are dotted
(`"filters.search"`).

- **Values travel with events.** The browser sends changed bound values with each event. The server merges them into the state before the action runs.
- **The client writes only bound paths.** It may write only paths bound in the last rendered tree.
- **Values are coerced by widget.** A switch gives a boolean, a select must be one of its options, a number must be within `min`..`max`, text is capped at `max_length` (default 4096).
- **Anything else rejects the event.**
- **Immediate reactions.** `on_change = "action"` runs an action as soon as the value changes. Text inputs fire on Enter or when they lose focus, search fields 300 ms after the last key.
- **Renders follow values.** A changed value without `on_change` is sent alone, at the same moment. The state takes it and the view renders again, so `ui.when` branches follow the inputs.
- **Secrets are never echoed.** `ui.secret` values are never sent back in later renders.

### Actions and arguments

`on_click = "name"` or `on_click = { "name", id = row.id }`.

- **Handles.** The browser gets an opaque handle, not the name or the arguments. The server maps the handle back for the current and the previous render. The browser cannot forge arguments.
- **Event data.** `event` carries `{ value }` for `on_change` and `{ query }` for search fields.

### Timers and subscriptions

| Node | Meaning |
|---|---|
| `ui.interval { every, on_tick, immediate }` | Runs `on_tick` every `every` (at least `"1s"`). `immediate = true` also runs it on mount. |
| `ui.timeout { after, at, on_fire }` | Runs `on_fire` once after `after`, or at unix time `at`. |
| `ui.subscribe { topic, on_event }` | Runs `on_event` with `args.payload` when the topic gets an event. |

- **Lifetime.** A timer exists while its node is rendered. It keeps its schedule across renders while its key and settings stay the same. Remove the node and the timer stops, so nothing leaks.
- **On the server.** The router runs the timers, on time even when the browser throttles a background tab. They pause while no browser follows the view. A timer that came due meanwhile runs when one comes back.
- **No overlap.** A tick never overlaps a running action of the session. An interval tick or an event that comes while one runs is skipped. A timeout waits for the action to end.
- **Cap.** A view has at most 8 timers and subscriptions.

### Tables and data

```lua
ui.table {
  key = "accounts",
  rows = "accounts",          -- data loader name: rows load in windows as the user scrolls
  row_key = "id",
  search = true,
  columns = {
    { key = "label", title = t"accounts.label", sortable = true },
    { key = "quota", title = t"accounts.quota", align = "end" },
    { key = "actions", align = "end", width = "auto" },
  },
  empty = t"accounts.empty",
  on_select = "open_account",
}

data = {
  accounts = function(view, ctx, query)    -- { offset, limit, sort?, direction?, search? }
    local page = list_accounts(ctx, query)
    return {
      total = page.total,
      rows = ui.each(page.items, function(account)
        return {
          id = account.id,
          label = account.label,
          quota = ui.meter { value = account.used, max = account.limit },
          actions = ui.menu { icon = "more_vert",
            { t"accounts.disable", on_click = { "disable", id = account.id } },
            { t"accounts.remove", on_click = { "remove", id = account.id }, tint = "danger", confirm = t"accounts.remove_confirm" } },
        }
      end),
    }
  end,
}
```

- **Static or loaded rows.** `rows` is a static array (from state) or a loader name.
- **Windows.** A loader serves windows of at most 200 rows.
- **Cells.** Cells are strings, numbers or nodes.
- **Responsive columns.** Columns accept optional `min_width` (CSS length such as `"10rem"`) and `priority` (`1` always shown, `2` hides under 640px, `3` hides under 1024px). Below 640px, tables switch automatically to compact cards showing the first non-action column as the title, `actions` on the right, and the remaining fields below.
- **Vertical fill.** Loaded tables and lists (and `table`, `list`, `vstack`, `section` or `tabs` with `grow = true`) fill the remaining viewport height on desktop and scroll internally while still hugging shorter content. Set `grow = false` on a loaded table or list to keep the fixed `32rem` height cap.
- **Row selection.** `on_select` gets `args.key`.
- **Lists.** `ui.list` takes the same `rows` and loader as `ui.table`. A list row is a node, or `{ title, subtitle, icon, trailing }` where `trailing` is a cell.
- **Query fields.** `offset` and `limit` are always present. Empty `sort`, `direction` and `search` are omitted, so a loader can write `query.search or view.state.query`.

### Widget catalog

Layout:

| Widget | Props |
|---|---|
| `vstack`, `hstack` | `gap`, `align`, `wrap`, `padding`, `grow` (for vstack). An hstack with one labelled field puts that label above the row and lines sibling controls up with the field. |
| `form` | Groups fields the way a settings card does. |
| `grid` | `columns` (1 to 6) or `min` (`"sm"`, `"md"`, `"lg"`), `gap` |
| `section` | `title`, `subtitle`, `actions` (nodes on the right), `grow` |
| `card` | `title`, `subtitle`, `tint` |
| `header` | `title`, `subtitle`, `actions`. Page hosts lift it into the bar. Back stays router-owned. |
| `modal` | `title`, `subtitle`, `size` (`"sm"`, `"md"`, `"lg"`, `"xl"`), `stepper` (`{ current, labels }`), `on_close`. Presence means open. |
| `tabs` | Children are `ui.tab { title, icon, badge }`. `bind` holds the selected tab. `grow`. |
| `scroll` | `height` |
| `divider`, `spacer` | `spacer.size`, `spacer.grow` |

Content:

| Widget | Props |
|---|---|
| `text` | `style` (`"body"`, `"title"`, `"caption"`, `"mono"`), `tint` (`"neutral"` renders secondary text) |
| `badge` | `tint`, `icon` |
| `modalities` | `input`, `output` (modality name arrays, such as `text`, `image`, `audio`, `video`, `embedding`) |
| `status` | `value` (`"healthy"`, `"warning"`, `"error"`, `"idle"` default, `"busy"`), plus text |
| `icon` | Material symbol name, `tint` |
| `image` | `src` (`https` or `data:image/`), `alt`, `width`, `height` |
| `code` | `language`, `copy`, `label`, `wrap` |
| `banner` | `tint` (default `"info"`), `title` |
| `progress` | `value`, `max` (absent means indeterminate) |
| `meter` | `value`, `max`, `label`, `tint` |
| `stat` | `label`, `value`, `unit`, `trend` |
| `time` | `at` (unix), `style` (`"relative"`, `"date"`, `"datetime"`) |
| `link` | `url`, `style` (`"text"`, `"button"`), `external` (default true) |
| `qr` | `value`, `size` |
| `markdown` | Safe subset: emphasis, code, links, lists. No HTML. |

Inputs (all take `bind`, `label`, `hint`, `required`, `on_change`, `disabled`):

| Widget | Props |
|---|---|
| `input` | `placeholder`, `multiline`, `rows`, `max_length`, `pattern` (RE2), `kind` (`"text"`, `"email"`, `"url"`) |
| `number` | `min`, `max`, `step`, `unit` |
| `secret` | `placeholder`. The value never comes back. |
| `select` | `options` (`{ value, label }` pairs or strings), `searchable`, `placeholder` |
| `multiselect` | `options`, `searchable`, `max` |
| `switch`, `checkbox` | Boolean |
| `segmented`, `radio` | `options` (for radio, object options accept optional `hint` and `disabled`). |
| `slider` | `min`, `max`, `step` |
| `date` | `min`, `max` |
| `file` | `accept`, `max_size` (at most `"1MiB"`). The bound value is `{ name, type, data }`. |
| `upload` | `style` (`"button"` default, `"dropzone"`), `placeholder` (dropzone text), `accept`, `max_size` (required, at most `"128GiB"`), `multiple`, `target` (`{ container, port, path, authorization }`), `on_complete`. The browser streams the file to that container path. The complete action receives `{ name, type, size, upload_id }`. Lua never receives the bytes. |
| `search` | `placeholder`, `grow`. Debounced. `on_change` gets `event.query`. |

`ui.upload` streams one file into a running plugin container. The bytes never enter Lua or view state.

```lua
ui.upload {
  bind = "model_file",
  accept = ".gguf",
  max_size = "128GiB",
  target = {
    container = "manager",
    port = 8090,
    path = "/uploads",
    authorization = { env = "MANAGER_TOKEN" },
  },
  on_complete = "upload_finished",
}
```

- **Session, revision and bind.** The dashboard posts the file to the upload route of the open view. The route needs the session, the current revision and the bind path of a `ui.upload` widget from that render. A stale revision is rejected.
- **One at a time.** A session runs one upload at a time. Cancel closes the stream.
- **Basename.** The file name must be a basename. Path separators, `..` and absolute paths are rejected. The router does not rewrite a path to its basename.
- **Target path.** `target.path` must be a clean absolute path. `..` and unclean paths are rejected.
- **Size.** The router enforces `max_size`. A present `Content-Length` is checked first. The stream still stops at `max_size`.
- **Authorization.** `target.authorization` is a string, or `{ env = "NAME" }` to read `NAME` from the target container. The router sends it as `Authorization`. A value with no scheme becomes `Bearer <value>`. The field never appears in the tree the browser receives.
- **Idle sessions.** An upload in flight keeps the view session open.

Actions:

| Widget | Props |
|---|---|
| `button` | `style` (`"primary"`, `"secondary"` default, `"plain"`), `tint` (`"danger"` for destructive actions), `icon`, `filled` (filled icon glyph), `on_click`, `confirm` (text of a confirm dialog), `busy` (shows busy on its own while its action runs). An icon with no text is icon-only and needs a tooltip or text. |
| `menu` | `icon` or `text`. Items are `{ text, icon, on_click, tint, confirm }` or `ui.divider()`. |
| `copy` | `value`: a copy-to-clipboard button |

Data: `table`, `list` (see above).

Non-visual: `interval`, `timeout`, `subscribe`.

The host draws its own chrome: title, close and Cancel. The trailing buttons
of the tree (buttons at the end of the root or of a single root `vstack`, or
an `hstack` of only buttons there) go to the host's footer: next to Cancel in
a modal, right-aligned at the end of a panel. A button with `confirm` stays
where the tree puts it. Other buttons render in place.

### Slots

| Slot | Declared in | Host | `view.props` |
|---|---|---|---|
| Credential method | `credentials[i].view` | "Add credential" modal tab, and "Sign in again" with `reauth` | `{ provider, credential? }` |
| Settings | `settings.view` | "Plugin settings" section of the provider page | `{ provider, settings }` |
| Settings page | `settings.pages = { { id, title, view, params } }` | Hash page `#/providers/:id/settings/:page/:param...` | `{ provider, settings, page }` plus the path params |
| Proxy fields | `proxy.view` | Below the proxy switch | `{ provider, settings }` |
| Provider page | `pages = { { id, title, icon, view } }` | Tab of the provider page | `{ provider }` |
| Plugin page | `plugin.page(id, { title, icon, view })` | Hash page `#/plugins/:id/page/:page` | `{ plugin, page }` |

Settings pages and plugin pages use the dashboard hash. Path params are percent-encoded, so a Hugging Face `org/name` stays one segment. An unknown page id fails closed. `view:close` on a page returns to the parent.

```lua
settings = {
  view = store_view,
  pages = {
    { id = "model", title = t"llama.model", view = detail_view, params = { "id" } },
    { id = "repo", title = t"llama.repo", view = repo_view, params = { "repo" } },
  },
}
```

```lua
ui.when(state.configure_id, ui.modal {
  title = t"llama.configure",
  size = "lg",
  on_close = "close_configure",
  ui.button { t"llama.save", style = "primary", on_click = "save" },
})
```

A settings or page host may open one `ui.modal`. A credential modal may not open another. Close, Escape and the backdrop send `on_close`.

Settings bound to a `ui.secret` are stored encrypted, like credential data.
API responses and logs show them redacted. Handlers read them in clear from
`ctx.provider.settings`.

### Ready-made views

| Builder | Result |
|---|---|
| `ui.credential_form { id, label, fields... }` | A method whose fields bind into the credential data and whose primary button saves it. |
| `ui.settings_form { fields... }` | A settings view without a Save button: every changed field saves at once through `settings.validate`. Fields bind into the settings and start from `settings.defaults` merged with saved values. A refused value returns to the saved one, and the view shows the error. |
| `ui.device_login { id, label, start, poll, interval }` | Device-code sign-in. `start(ctx, state)` returns `{ user_code, url, expires_in, interval }`. `poll(ctx, state)` returns credential data, `nil` while pending, or raises. The view shows the code, a QR, the link and a countdown, polls on its own and saves. |
| `ui.raw_json_form` | A method that saves pasted JSON as credential data. |

Several providers of one plugin may use the same builder with the same `id`.

### Localization

```lua
plugin.locales {
  en = { ["kiro.waiting"] = "Waiting for sign-in. Checks every {seconds} s." },
  ru = { ["kiro.waiting"] = "..." },
}

local t = ui.t
ui.progress { t("kiro.waiting", { seconds = 5 }) }
ui.button { t"kiro.start_over", on_click = "restart" }
ui.text("Acme")                                   -- a plain string is shown as is
```

- **Explicit messages.** `ui.t(key, variables)` returns a message. Text props take either a plain string, shown as is, or a message, translated at render into the viewer's locale. No string is ever translated by accident.
- **Static declarations.** Messages work in static declarations too, such as method labels and page titles, because they resolve at render.
- **Variables.** `{name}` placeholders take values from `variables`.
- **Checked keys.** `llm-router plugin check` and dry-run fail when a literal `ui.t` key is missing from `en`.
- **Runtime misses.** A key built at run time that is missing from the viewer's locale falls back to `en`. If `en` lacks it too, the key itself is shown and a warning is logged.
- **Outside views.** `ctx:t(key, variables)` and `view:t(key, variables)` return the translated string directly.
- **Keys and values.** Keys are 1 to 128 bytes, values 1 to 1000 bytes, at most 2000 entries per locale.
- **Locales.** A locale code is any code the dashboard supports. `ctx.locale` names the one in use. Plugins may ship any subset, and `en` is required.
- **API errors stay English.** Error messages to API clients are not translated.

### Transport

The plugin author never sees this. It is listed for completeness.

| Route | Purpose |
|---|---|
| `POST /api/llm-router/dashboard/views` | Opens a session: `{ slot, provider_id, plugin_id, view, page, params }` to `{ session, revision, tree }`. |
| `GET .../views/{session}/stream` | Server-sent events: `render` (first the current one, then every new one) and `closed`. |
| `POST .../views/{session}/events` | `{ revision, handle, values }`. Answers with the new render. |
| `POST .../views/{session}/data` | `{ key, offset, limit, sort, direction, search }` to `{ total, rows }`. |
| `POST .../views/{session}/uploads?bind=&revision=` | Multipart `file`. Streams one `ui.upload` file to the widget target and answers with the new render. |
| `DELETE .../views/{session}` | Closes the session and runs `close`. |

- **Lifetime.** A session ends 30 seconds after its stream drops, or after 10 idle minutes.
- **Plugin changes.** Updating, disabling or removing the plugin closes its sessions.
- **Ownership.** Sessions are bound to the dashboard login that opened them.

## Docker

Plugins whose manifest declares `docker` run containers on the Docker host
the operator configures. The operator approves the manifest `docker` table with
the hosts at install and on every update that widens it. The plugin stays
disabled while no Docker host is configured.

### Manifest

```lua
docker = {
  images = {
    bridge = "ghcr.io/example/bridge:1.2.0@sha256:...",
  },
  builds = {
    egress = { url = "https://github.com/acme/egress/archive/v1.tar.gz", dockerfile = "Dockerfile" },
  },
  limits = { memory = "1GiB", cpu = 2, pids = 256, containers = 4, gpus = 0, shm = "64MiB" },
}
```

| Field | Rule |
|---|---|
| `images` | Name to reference, at most 32. A digest pins the content. Names match `^[a-z0-9][a-z0-9_-]{0,31}$`. |
| `builds` | Name to `{ url, dockerfile }`. `url` is an https `.tar` or `.tar.gz` (at most 512 MiB). A single top-level directory is stripped. |
| `limits.memory` | Required, `"16MiB"` to `"64GiB"`, swap included. Without `configurable`, this is the per-container and per-build ceiling. With `configurable`, this is the default budget of all plugin containers. |
| `limits.cpu` | Required, 0.1 to 64. Same ceiling or default-budget rule as `limits.memory`. |
| `limits.pids` | Default 256, 16 to 8192. |
| `limits.containers` | Default 4, 1 to 32, compose services included. |
| `limits.gpus` | Default 0, at most 16. NVIDIA only. |
| `limits.shm` | Default `"64MiB"`, up to `"64GiB"`. |
| `limits.configurable` | Optional. `true` lets the operator raise the CPU and memory budget up to the Docker host. Requires `allocation`. |
| `allocation` | Required with `configurable`. Container key, or compose project with nested `services`, to `{ memory, cpu }`. Every container the plugin creates must appear. |

```lua
docker = {
  images = {
    llama = "ghcr.io/example/llama:1@sha256:...",
    egress = "ghcr.io/example/egress:1@sha256:...",
  },
  limits = { memory = "16GiB", cpu = 8, configurable = true, containers = 3 },
  allocation = {
    ["llama-cpp-1"] = { memory = { minimum = "1GiB", share = "50%" }, cpu = { minimum = 1, share = "50%" } },
    ["llama-cpp-2"] = { memory = { minimum = "1GiB", share = "50%" }, cpu = { minimum = 1, share = "50%" } },
    egress = { memory = { minimum = "128MiB" }, cpu = { minimum = 0.1 } },
  },
}
```

`memory.minimum` uses the same size strings as `limits.memory`. `cpu.minimum` uses the same 0.1 to 64 range. `share` is a percent string in `(0, 100]`. Shares of one resource sum to at most 100%. Omit `share` for a fixed container that keeps its minimum. Shares split the remainder after fixed minima. `limits.memory` and `limits.cpu` must be at least the aggregate minima. An opt-in plugin must not set container `memory` or `cpu`. The router writes the calculated values. `pids`, `containers`, `gpus` and `shm` stay plugin ceilings.

### Containers

```lua
local bridge = ctx.docker:container("bridge", {
  image = "bridge",
  command = { "serve", "--port", "8080" },
  environment = { MODE = "subscription" },
  ports = { 8080 },
  volumes = { accounts = "/data", models = { path = "/models", read_only = true } },
  health = { command = { "/bin/health" }, interval = "10s", timeout = "3s", retries = 3 },
  restart = "on_failure",
})

bridge:up { port = 8080, timeout = "90s" }
local response = bridge:http(8080):post("/v1/chat", { json = body })
```

`ctx.docker:container(key, spec)` returns a handle. It does not touch the
daemon until a method runs. Keys match `^[a-z0-9][a-z0-9_-]{0,31}$` and
belong to the plugin.

| Spec field | Rule |
|---|---|
| `image` or `build` | A manifest image or build name. Exactly one. |
| `command`, `entrypoint` | String arrays, at most 256 entries. |
| `environment` | String to string, at most 256. `LLMR_*` and proxy variables are reserved. |
| `working_directory`, `user` | Absolute path, `user` or `user:group`. |
| `ports` | TCP ports reachable through `http` and `wait`, at most 16. Nothing is published on the host. |
| `volumes` | Name to path, or name to `{ path, read_only }`. Router-owned named volumes only. A string path is read-write. |
| `files` | Path to text, written before the first start, 1 MiB in total. |
| `health` | `{ command, interval, timeout, start_period, retries }`. `command` runs without a shell. |
| `restart` | `"no"` (default) or `"on_failure"` (up to 5 restarts). |
| `memory`, `cpu`, `gpus`, `shm` | Defaults and ceilings come from `limits`. An opt-in plugin leaves out `memory` and `cpu`. |
| `read_only` | Read-only root filesystem. |
| `proxy_provider` | Provider whose proxy configuration governs the container egress. Default: the provider of the call. |

| Method | Meaning |
|---|---|
| `container:ensure()` | Makes the container match the spec. The same spec is a no-op. A memory or CPU change updates the container in place. Any other change recreates it and keeps volumes. A missing image starts preparing in the background. Returns the status. |
| `container:up { port, timeout }` | `ensure`, `start`, then `wait`. Raises `errors.unavailable` with `reason = "preparing"` and `retry_after = "30s"` while the image prepares. The common call. |
| `container:start()`, `container:stop { timeout }`, `container:remove { volumes }` | Lifecycle. Each is a no-op when already in that state. |
| `container:status()` | `{ state, health, exit_code, started_at, image }`. `state` is a Docker state, `"missing"` or `"preparing"`. |
| `container:wait { port, timeout }` | Waits until it runs, is healthy (when it has a check) and accepts TCP on `port`. |
| `container:exec(command, { timeout, environment, user, working_directory, stdin })` | `{ exit_code, stdout, stderr, truncated }`. A non-zero exit is a result. |
| `container:logs { tail }` | Last lines, stdout then stderr, at most 64 KiB. |
| `container:http(port, options)` | An HTTP client for that port. URLs are paths. Same request and response API as `ctx.http`. |
| `ctx.docker:compose(key, { services = { name = spec } } or { yaml, variables })` | A compose project handle with the same methods. `project:service(name)` returns one service handle. Services the project drops are removed, and their volumes stay. Service specs also take `depends_on` (names, or name to `"started"` or `"healthy"`). |
| `ctx.docker:list()` | Status of every container of the plugin. |
| `ctx.docker:allocation()` | `{ gpu, containers }`. `gpu` is true when the Docker host has an NVIDIA runtime. `containers` maps each allocation key to `{ cpu, memory_bytes }`. |
| `ctx.docker:park_exit(cooldown)` | Moves the provider's containers to another proxy exit and parks the current one. Returns false when they went direct. |

### Compose YAML

The `yaml` form reads a compose subset of at most 256 KiB:

- `${NAME}`, `$NAME`, `${NAME:-default}`, `${NAME-default}`, `${NAME:?message}` and `${NAME?message}` resolve from `variables` only.
- `$$` is a literal dollar sign.
- `version`, `name` and `x-*` keys are ignored.
- YAML aliases are not supported.
- Any other key raises with its path, for example `services.api.ports: publishing is not supported, use expose`.

| Compose key | Spec field |
|---|---|
| `image`, `build` (URL or `{ context, dockerfile }`, matched to a manifest build) | `image`, `build` |
| `command`, `entrypoint` (list, or string split like a shell) | `command`, `entrypoint` |
| `environment` (map or `NAME=value` list) | `environment` |
| `working_dir`, `user`, `read_only`, `restart` (`no`, `on-failure`) | `working_directory`, `user`, `read_only`, `restart` |
| `expose` | `ports` (TCP) |
| `healthcheck` (`test` as `[CMD, ...]`, `[CMD-SHELL, text]` or text; `interval`, `timeout`, `start_period`, `retries`, `disable`) | `health` |
| `depends_on` (list, or map with `condition: service_started | service_healthy`) | `depends_on` |
| `volumes` (`name:/path`, `name:/path:ro`, or `{ type: volume, source, target, read_only }`, names listed at the top level) | `volumes` |
| `deploy.resources.limits.memory`, `.cpus` | `memory`, `cpu` |
| `deploy.resources.reservations.devices` (`driver: nvidia`, `count`, `capabilities: [gpu]`) | `gpus` |
| `shm_size` | `shm` |

### Behavior

- **Sandboxing.** Containers run unprivileged with `no-new-privileges`, an init process, dropped `NET_RAW`, `MKNOD` and `AUDIT_WRITE`, and logs capped at 3 files of 10 MB.
- **Network.**
  - Containers sit on internal networks behind a router-managed egress sidecar.
  - Outbound traffic is checked against `hosts` and the public-address policy, then routed through the provider proxy configuration.
  - A refused host logs `Docker egress blocked` with `code = docker_egress_blocked`.
- **Images.**
  - Install, update and enable start preparing every declared image.
  - An update pulls tag-only references again.
  - Containers on images the new manifest no longer names are removed, and their volumes stay.
- **Stop and removal.**
  - The router stops every container on shutdown and on plugin or last-provider disable.
  - It removes every object of the plugin on uninstall.
  - Bring containers back in `lifecycle.start` or a job with `on_start`.
- **Waiting for hooks.** Calls wait for pending lifecycle hooks of the plugin.

Failures raise errors with `source = "docker"`:

| `reason` | Status | Meaning |
|---|---|---|
| `unconfigured` | 503 | No Docker host in Settings. |
| `unreachable` | 503 | The daemon does not answer. |
| `preparing` | 503 | The image is downloading or building. |
| `not_running` | 503 | Stopped, exited or unhealthy. |
| `gpu_unavailable` | 503 | The host lacks the GPUs. |
| `provider_disabled` | 503 | Every provider of the plugin is disabled. |
| `not_found` | 502 | Missing target or port. |
| `ownership_conflict` | 502 | A foreign object has the name. |
| `container_limit` | 502 | `limits.containers` is reached. |
| `registry_auth` | 502 | The registry refused the login. |
| `timeout` | 504 | The call ran out of time. |
| `daemon_error` | 502 | Any other daemon failure. |

## Logging

```lua
ctx.log:info("rate limited", { status = 429, credential_id = credential.id, wait = 30 })
```

`ctx.log:debug`, `:info`, `:warn` and `:error` take `(message, fields)`.
`print(...)` logs at `debug`, for quick tracing while developing.

- **The router attaches identity.** It adds `plugin`, `provider_id`, `type`, `operation` and, on requests, `model` and `token_id`.
- **Secrets are redacted.** String values of the credential data the call read that are 8 bytes or longer are replaced with `[redacted]` in messages and fields.
- **Field caps.** Fields cap at 32 keys and 2048 bytes per value.
- **Message style.** A message is one stable sentence per code site, present tense, no trailing period, no values, no provider name. A failing operation reads `<operation> fails`. An outcome reads as its state: `api key rejected`.

| Severity | Use for |
|---|---|
| `debug` | Attempts, probes, payloads, timings. |
| `info` | Expected progress and handled failover: cooled, retried, signed in. |
| `warn` | The user must act or loses a capability: key rejected, no balance. Also terminal client-caused failures. |
| `error` | Failures the user cannot fix: upstream 5xx, a broken stream after output. |

Standard field names: `status`, `code`, `credential_id`, `provider_id`, `model`,
`endpoint`, `event`, `count`, `job`, `attempt`, `reason`, `detail`, `wait`,
`latency_ms`, `exit`, `body` (capped at 1000 characters), `line`. The full
vocabulary lives in `docs/EVENT-KEYS.md`, which 3.0 renames to full words
across the router (`cred_id` becomes `credential_id`). The attempt loop already logs
attempts and verdicts: plugins add only what they alone know.

## Standard library

Every module comes from `require`. All functions are pure unless noted. They
work in dry-run.

| Module | Contents |
|---|---|
| `plugin` | Declarations. See [Manifest](#manifest). |
| `ui` | Builders and views. See [UI](#ui). |
| `errors` | Error constructors. See [Errors](#errors). |
| `attempt` | `attempt.default_policy` (the table in [Default policy](#default-policy)) and `attempt.policy(table)`, which returns a policy merged over it. |
| `http` | `http.cookie_jar(export)` (see [Cookie jars](#cookie-jars)) and `http.status_text(code)`, the standard reason phrase (`404` gives `"Not Found"`). |
| `json` | JSON. |
| `text` | String helpers and string buffers. |
| `bit` | Bitwise operations on 32-bit integers. |
| `regex` | RE2 regular expressions. |
| `time` | Clock, parsing, formatting, durations. |
| `encoding` | base64, hex, URL, form, UTF-8, binary, compression, CSV. |
| `crypto` | Hashes, HMAC, random, UUID, KDF, ciphers, signatures, keys. |
| `jwt` | JSON Web Tokens. |
| `oauth` | PKCE and token endpoint helpers. |
| `aws` | Signature Version 4 and event stream frames. |
| `openai`, `anthropic`, `gemini` | Protocol kits. See [Protocol kits](#protocol-kits). |

### `json`

| Function | Meaning |
|---|---|
| `json.encode(value, { pretty, sort_keys })` | Encodes. An empty table encodes as `{}`. A table with keys `1..n` only is an array. Functions, sparse arrays and mixed tables raise. |
| `json.decode(text)` | Decodes. JSON `null` becomes `nil`. Invalid text raises. |
| `json.array(table)`, `json.object(table)` | Forces the encoding of an empty or ambiguous table. |
| `json.null` | Encodes as `null` and keeps the key. |
| `json.merge(base, patch)` | Deep merge. `json.null` in `patch` deletes. Returns a new table. |

### `text`

| Function | Meaning |
|---|---|
| `text.trim(value)` | Removes leading and trailing whitespace. |
| `text.split(value, separator, { limit, plain })` | Array of parts. `separator` is a Lua pattern unless `plain = true`. `limit` caps the number of parts. |
| `text.join(parts, separator)` | Same as `table.concat` with a separator. |
| `text.starts_with(value, prefix)`, `text.ends_with(value, suffix)`, `text.contains(value, part)` | Plain substring tests. |
| `text.lines(value)` | Iterator over lines without terminators. Handles `\n` and `\r\n`. |
| `text.pad_left(value, width, fill)`, `text.pad_right(value, width, fill)` | Pads to `width` bytes. `fill` defaults to a space. |
| `text.truncate(value, bytes)` | Cuts at a UTF-8 boundary at most `bytes` long. |
| `text.template(pattern, variables)` | Fills `{name}` placeholders. A missing variable raises. |
| `text.slug(value)` | Lowercase ASCII words joined by `-`. |
| `text.random(length, alphabet)` | A cryptographic random string. `alphabet` defaults to `A-Z a-z 0-9`. |
| `text.buffer()` | A string buffer for building large strings in linear time. |

A buffer has `buffer:add(...)` (appends every argument, returns the buffer),
`buffer:add_line(text)`, `buffer:length()`, `buffer:result()` (the joined
string) and `buffer:clear()`. Its size counts against the state's memory.

```lua
local output = text.buffer()
for event in response:events("sse") do output:add(event:json().text) end
reply:text(output:result())
```

### `bit`

The LuaJIT BitOp interface on 32-bit integers. Results are signed 32-bit
values, as in LuaJIT.

| Function | Meaning |
|---|---|
| `bit.band(...)`, `bit.bor(...)`, `bit.bxor(...)` | And, or, exclusive or of all arguments. |
| `bit.bnot(x)` | Complement. |
| `bit.lshift(x, n)`, `bit.rshift(x, n)`, `bit.arshift(x, n)` | Logical left, logical right and arithmetic right shift by `n` (0 to 31). |
| `bit.rol(x, n)`, `bit.ror(x, n)` | Rotations. |
| `bit.bswap(x)` | Byte swap. |
| `bit.tobit(x)` | Normalizes a number to a signed 32-bit value. |
| `bit.tohex(x, digits)` | Hex string, `digits` defaults to 8, negative for uppercase. |

### `regex`

```lua
local pattern = regex.compile("try again in ([\\d.hms]+)")
local wait = pattern:match(body)            -- first group, or the whole match without groups
```

| Method | Meaning |
|---|---|
| `regex.compile(pattern, { case_insensitive, multiline, dot_all })` | RE2 syntax. Compiled patterns are cached per state. |
| `pattern:test(text)` | Boolean. |
| `pattern:match(text)` | Captures of the first match as values, or `nil`. |
| `pattern:find(text)` | `{ start, stop, groups = {...}, named = {...} }` or `nil`. |
| `pattern:find_all(text, limit)` | Array of match tables. |
| `pattern:replace(text, replacement)` | `$1` and `${name}` expand. `replacement` may be a function of the match table. |
| `pattern:split(text, limit)` | Array. |

### `time`

| Function | Meaning |
|---|---|
| `time.now()` | Unix seconds with milliseconds. |
| `time.monotonic()` | Seconds from an arbitrary start, for measuring. |
| `time.parse(text, format)` | Unix seconds. Formats: `"iso8601"` (default, RFC 3339), `"http"` (RFC 1123), `"unix"`, `"unix_ms"`, or a layout such as `"2006-01-02 15:04"`. Raises on bad input. |
| `time.format(seconds, format, { zone })` | Same formats. Default zone UTC. |
| `time.duration(value)` | Parses `"2m59.56s"`, `"250ms"`, `"1h2m"`, `"7d"` or a number into seconds. Returns `nil` for invalid input. |
| `time.format_duration(seconds)` | `"2m59s"`. |
| `time.sleep(duration)` | Blocks, at most the remaining deadline. Ends early on cancel. Not allowed in views. |

### `encoding`

| Function | Meaning |
|---|---|
| `encoding.base64.encode(bytes, { url, padding })`, `.decode(text)` | Standard or URL alphabet. `decode` accepts either alphabet, with or without padding. |
| `encoding.hex.encode(bytes)`, `.decode(text)` | Lowercase hex. |
| `encoding.url.encode(text)`, `.decode(text)` | Percent-encoding of one component. |
| `encoding.url.parse(url)` | `{ scheme, user, host, port, path, query = {...}, fragment }`. |
| `encoding.url.build(parts)` | Inverse of `parse`. |
| `encoding.url.join(base, path)` | Resolves a reference. |
| `encoding.form.encode(table)`, `.decode(text)` | `application/x-www-form-urlencoded`. |
| `encoding.utf8.length`, `.valid`, `.sanitize`, `.sub(text, i, j)`, `.codepoints` | UTF-8 aware helpers. `sanitize` replaces invalid bytes. |
| `encoding.bytes(text, i, j)`, `encoding.from_bytes(array)` | A string to an array of byte values and back. No value-count limit, unlike `string.byte` and `string.char`. |
| `encoding.binary.pack(format, ...)`, `.unpack(format, bytes, offset)` | Lua 5.3 `string.pack` formats: `<`, `>`, `b B h H i4 I4 i8 I8 f d s1 s2 s4 z x`. Returns values plus the next offset. |
| `encoding.gzip.compress(bytes, level)`, `.decompress(bytes)` | Also `encoding.deflate`, `encoding.zlib`, `encoding.brotli`, `encoding.zstd`. Decompressed output caps at 64 MiB. |
| `encoding.csv.decode(text, { separator, header })`, `.encode(rows, options)` | Rows as arrays, or as tables with `header = true`. |

### `crypto`

Every function that returns bytes takes a trailing `output` argument:
`"raw"` (default), `"hex"`, `"base64"`, `"base64url"`.

| Function | Meaning |
|---|---|
| `crypto.hash(algorithm, data, output)` | `"md5"`, `"sha1"`, `"sha224"`, `"sha256"`, `"sha384"`, `"sha512"`, `"sha3-256"`, `"sha3-512"`, `"blake2b-256"`, `"blake2b-512"`, `"crc32"`. |
| `crypto.sha256(data, output)` | Shortcut. Also `crypto.sha1`, `crypto.sha512`, `crypto.md5`. |
| `crypto.hmac(algorithm, key, data, output)` | HMAC over any hash above except `crc32`. |
| `crypto.random(length, output)` | Cryptographic random bytes, 1 to 4096. |
| `crypto.uuid()`, `crypto.uuid7()`, `crypto.uuid5(namespace, name)` | Version 4, 7 and 5 UUIDs. |
| `crypto.equal(a, b)` | Constant-time comparison. |
| `crypto.pbkdf2 { password, salt, iterations, length, hash }` | Key derivation. |
| `crypto.hkdf { secret, salt, info, length, hash }` | Key derivation. |
| `crypto.scrypt { password, salt, n, r, p, length }` | Key derivation. |
| `crypto.encrypt { cipher, key, nonce, data, aad }` | `"aes-128-gcm"`, `"aes-256-gcm"`, `"chacha20-poly1305"`, `"xchacha20-poly1305"`, `"aes-128-cbc"`, `"aes-256-cbc"` (PKCS#7), `"aes-128-ctr"`, `"aes-256-ctr"`. A missing nonce is generated. Returns `{ data, nonce, tag }` (AEAD tag appended to `data` too). |
| `crypto.decrypt { cipher, key, nonce, data, aad }` | Inverse. A failed authentication raises. |
| `crypto.sign { algorithm, key, data, output }` | `"rs256"`, `"rs384"`, `"rs512"`, `"ps256"`, `"ps512"`, `"es256"`, `"es384"`, `"ed25519"`. `key` is a PEM or JWK private key. |
| `crypto.verify { algorithm, key, data, signature }` | Boolean. `key` is a PEM or JWK public key. |
| `crypto.generate_key(kind)` | `"rsa-2048"`, `"rsa-4096"`, `"p256"`, `"p384"`, `"ed25519"`, `"x25519"`. Returns `{ private_pem, public_pem, public_jwk }`. |
| `crypto.ecdh { private_key, public_key }` | Shared secret for `p256`, `p384` and `x25519`. |
| `crypto.jwk_thumbprint(jwk)` | RFC 7638 thumbprint, base64url. |

### `jwt`

| Function | Meaning |
|---|---|
| `jwt.decode(token)` | `{ header, claims, signature }`. It does not verify. Use it to read `exp` from upstream tokens. |
| `jwt.sign(claims, { algorithm, key, key_id, header })` | `"hs256"`, `"hs384"`, `"hs512"` and every `crypto.sign` algorithm. `iat` is filled when absent. |
| `jwt.verify(token, { key, algorithms, audience, issuer, leeway })` | Returns claims or raises `errors.authentication`. |
| `jwt.expires_in(token)` | Seconds until `exp`, or `nil`. |

### `oauth`

| Function | Meaning |
|---|---|
| `oauth.pkce()` | `{ verifier, challenge, method = "S256" }`. |
| `oauth.authorization_url(base, { client_id, redirect_uri, scope, state, pkce, extra })` | A full authorization URL. |
| `oauth.token(http, url, parameters, { auth, client_id, client_secret })` | Posts a token request as a form. `auth` is `"body"` (default) or `"basic"`. Returns the decoded body. Raises `errors.authentication` with the upstream `error_description`. |
| `oauth.refresh(http, url, { refresh_token, client_id, client_secret, scope })` | `oauth.token` with `grant_type = refresh_token`. |
| `oauth.device_start(http, url, { client_id, scope, extra })` | Device authorization request. Returns `{ user_code, url, url_complete, device_code, interval, expires_in }`. |
| `oauth.device_poll(http, url, { client_id, device_code, client_secret })` | Token body, or `nil` while `authorization_pending`. `slow_down` raises the interval stored in the result. Other errors raise. |

`ui.device_login` combines `device_start` and `device_poll` into a ready
credential method.

### `aws`

| Function | Meaning |
|---|---|
| `aws.sign_v4 { method, url, headers, body, region, service, access_key, secret_key, session_token, time }` | Returns the headers to send. |
| `aws.event_stream.decode(bytes)` | Frames `{ headers, payload }`. Streams use `response:events("aws-eventstream")`. |
| `aws.event_stream.encode { headers, payload }` | One frame. |

## Protocol kits

Kits are [shared libraries](#shared-libraries) built into the router. They
hold the translation code that plugins used to copy. A plugin may use a whole
kit, parts of it, or none.

**Versioning.** Kits follow the plugin API version. A minor or patch router
release may add kit options and functions and fix behavior that contradicts
this document. A change to documented kit behavior waits for the next API
major. A plugin built against API 3.x therefore keeps its behavior on every
3.x router.

### `openai`

```lua
plugin.provider("groq", openai.provider {
  base_url = "https://api.groq.com/openai/v1",
  serves = { "chat", "transcriptions", "speech" },
  cooldown = "model",
  policy = {
    [498] = "upstream_fault",
    [429] = function(response, try) return try:cool(groq_wait(response), { reason = "rate limited" }) end,
  },
  request = function(body, request, ctx)
    body.reasoning_effort = map_effort(request)
    return body
  end,
  models = function(ctx, listed) return with_reasoning(listed) end,
  model_overrides = MODEL_OVERRIDES,
})
```

`openai.provider(options)` returns a provider declaration. Any field you set
yourself wins over the generated one, so `chat = function(...)` replaces the
kit chat handler.

| Option | Meaning |
|---|---|
| `base_url` | Required. A string, or `function(credential) return url end` when the host depends on the key, such as its region. Keyless calls pass `nil`. |
| `authentication` | `"bearer"` (default, `data.api_key`), `{ header = "x-api-key" }`, or `function(credential) return headers end`. |
| `credentials` | Default: one `ui.credential_form` with an `api_key` secret, named "API key". |
| `serves` | Handlers to generate. Default `{ "chat" }`. Add `"responses"` when the upstream serves `/responses` natively. |
| `cooldown`, `policy`, `proxies` | Passed to `ctx:attempt`. |
| `rate_limit_meters` | `true` declares the meters `requests` and `tokens` (scope `credential_model`) and fills them from the standard `x-ratelimit-limit-*`, `x-ratelimit-remaining-*` and `x-ratelimit-reset-*` headers. A table renames headers for upstreams with their own names. Default false. |
| `reported_cost` | `true` reads `usage.cost` from upstream bodies into `reply:usage { cost }`. Default false. |
| `request(body, request, ctx)` | Changes the upstream body before sending. |
| `max_tokens_field` | `"max_completion_tokens"` (default) or `"max_tokens"`: the name the upstream takes. The kit sends the client's limit under it. |
| `response(body, request, ctx)` | Changes a unary upstream body before it goes to `reply:response`. |
| `chunk(chunk, request, ctx)` | Changes or drops (`return nil`) a stream chunk. |
| `models` | `true` (default: `GET /models`), `false`, an array, or `function(ctx, listed)` that edits the listed cards. |
| `test_credential`, `test_model` | Generated from `GET /models` and a minimal generation, unless set. |

Building blocks:

| Function | Meaning |
|---|---|
| `openai.body(request, { drop, rename })` | The upstream chat body from a request. |
| `openai.chat(ctx, request, reply, options)` | The kit chat handler, for custom wrappers. |
| `openai.responses(ctx, request, reply, options)` | The kit responses handler. |
| `openai.responses_body(request, options)` | The upstream Responses body from a request. |
| `openai.read_responses(response, reply)` | Writes a streamed or unary Responses answer to `reply`. |
| `openai.observe_rate_limits(response, try, names)` | Records the `x-ratelimit-*` headers as meter readings. |
| `openai.headers(authentication, credential)` | The authentication headers of a credential. `authentication` takes the same values as the `openai.provider` option. |
| `openai.cards(listing)` | Model cards from a `/models` body, reading OpenRouter-style fields when present. |
| `openai.embeddings_result(body)` | The canonical embeddings result from an OpenAI body. |
| `openai.wait(response)` | Seconds from `Retry-After`, `x-ratelimit-reset-*` and "try again in" bodies. |

### `anthropic`

The Anthropic Messages API, in the same shape as `openai`.

`anthropic.provider(options)` takes every `openai.provider` option except
`max_tokens_field`, plus:

| Option | Meaning |
|---|---|
| `base_url` | Default `"https://api.anthropic.com/v1"`. |
| `version` | The `anthropic-version` header, default `"2023-06-01"`. |
| `beta` | Array of `anthropic-beta` values. |
| `authentication` | Default `{ header = "x-api-key" }` with `data.api_key`. `"bearer"` for OAuth tokens. |
| `thinking` | `function(request) return budget_tokens end`. Default maps `reasoning_effort` to a budget. |

| Function | Meaning |
|---|---|
| `anthropic.body(request, options)` | A Messages body from an OpenAI request. It moves system messages into `system`, turns tool calls and results into blocks, converts image and file parts, and sets `thinking` from `reasoning_effort`. `options.cache` adds cache breakpoints (`"auto"` or `false`). |
| `anthropic.read(response, reply)` | Writes a Messages response to `reply`, streamed (`message_start` to `message_stop`) or unary. It covers text, thinking, tool use and usage, cached tokens included. |
| `anthropic.chat(ctx, request, reply, options)` | The kit chat handler, for custom wrappers. |
| `anthropic.cards(listing)` | Model cards from a `/v1/models` body. |
| `anthropic.policy` | The attempt policy for Messages errors: `overloaded_error` (529) gives `upstream_fault`, and `rate_limit_error` gives `cool` with `retry-after`. |

### `gemini`

The Gemini `generateContent` API.

`gemini.provider(options)` takes every `openai.provider` option except
`max_tokens_field`, plus:

| Option | Meaning |
|---|---|
| `base_url` | Default `"https://generativelanguage.googleapis.com/v1beta"`. |
| `authentication` | `"api_key"` (default: `data.api_key` as `x-goog-api-key`), `"oauth"` (`data.access_token` with `credentials.refresh`), or `"service_account"` (`data.service_account` JSON, exchanged for a token through `jwt.sign` with `rs256`, cached until it expires). |
| `safety` | Safety settings sent with every request. Default: the least restrictive the API allows. |

| Function | Meaning |
|---|---|
| `gemini.body(request, options)` | A `generateContent` body: `contents`, `systemInstruction`, `tools` and `toolConfig`, `generationConfig` with `thinkingConfig` from `reasoning_effort`, and inline data for image, audio and file parts. |
| `gemini.read(response, reply)` | Writes a streamed (`streamGenerateContent?alt=sse`) or unary response to `reply`: text, thoughts, function calls and usage. |
| `gemini.chat(ctx, request, reply, options)` | The kit chat handler, for custom wrappers. |
| `gemini.cards(listing)` | Model cards from a `models` listing, with `serves`, token limits and modalities. |
| `gemini.policy` | The attempt policy for Gemini errors: `RESOURCE_EXHAUSTED` gives `cool` with the `RetryInfo` delay. |

## Shared libraries

A shared library is a Lua module that plugins import. Repositories publish
libraries next to plugins, so code that several plugins need lives once: a
sign-in flow for one vendor's accounts, a translator for an upstream format,
a bridge client.

### Writing a library

```lua
local library = require("library")
local text = require("text")

library.manifest {
  id = "example/bridge-client",
  version = "1.3.0",
  api = "3.0",
  description = "Client for asterisk-bridge containers.",
}

library.locales {
  en = { ["bridge-client.preparing"] = "The bridge is starting." },
}

local client = {}

function client.ensure(ctx, container, options) ... end
function client.chat(ctx, request, reply, options) ... end

return client
```

| Rule | Meaning |
|---|---|
| Manifest | `id` (`<owner>/<name>`, sharing the plugin id space), `version`, `api`, `description`, `license`, `homepage`. A library has no `hosts` and no `docker`. |
| Return value | The file returns its module: a table of functions and constants. `require` returns that value, frozen. |
| No context at load | The top level runs once per state, like a plugin's, with no services. Functions get `ctx` as an argument from the calling plugin. |
| Plugin permissions | Library code runs inside the plugin's state, with the plugin's `hosts`, Docker table, memory limit and storage. A library can never reach a host its plugin does not declare. |
| Views and locales | A library may declare views with `ui.view` and ship `library.locales`. Its locale keys must start with its name and a dot (`bridge-client.`), so they never collide. Plugin locales win when a plugin overrides a key. |
| Dependencies | A library may require other libraries with its own `libraries` table in the manifest. Cycles fail install. |
| Size | 1 MiB per library. A plugin with all its libraries is at most 4 MiB. |

### Using a library

```lua
plugin.manifest {
  id = "example/bridge",
  ...,
  libraries = {
    ["example/bridge-client"] = "^1.3",
    ["example/vendor-oauth"] = "~2.0.1",
  },
}

local bridge = require("example/bridge-client")
```

- **Ranges.** `libraries` maps a library id to a version range: `"1.3.0"` (exact), `"^1.3"` (1.3 or newer, below 2.0), `"~2.0.1"` (2.0.1 or newer, below 2.1) or `">=1.0 <3"`.
- **Built-in libraries.** The kits (`openai`, `anthropic`, `gemini`) and the standard library have short names without an owner. They always match the router's API and need no entry in `libraries`.
- **Declared means available.** `require` of a library missing from `libraries` raises, even when another plugin installed it.

### Resolution and locking

- **At install.** The router resolves every range to one exact version. It searches the repository the plugin came from, then the router's library cache. A local install takes libraries from the plugin's directory and from `llm-router-libraries/` beside it first.
- **The lock.** It records the resolved versions with their SHA-256 hashes in the plugin's install record. The plugin keeps exactly those library files until it is updated.
- **Side by side.** Two plugins may lock different versions of one library. Each state loads only its plugin's lock.
- **Approval.** The operator approves libraries with the plugin: the approval screen lists each library with its version and source.
- **Library updates.** A new library version within a plugin's range shows as an update of that plugin. Applying it re-resolves, runs the dry-run with the new library, and swaps only if the dry-run passes. A library update never applies without a plugin update.
- **Unresolvable ranges.** A range no repository can satisfy fails install with the range and the versions found.

### Repository layout

```
llm-router-plugins/
  index.json
  bridge.lua
  acme.lua
llm-router-libraries/
  bridge-client.lua
  vendor-oauth.lua
```

```json
{
  "title": "Acme store",
  "description": "Acme plugins",
  "plugins": ["bridge.lua", "acme.lua"],
  "libraries": ["bridge-client.lua", "vendor-oauth.lua"]
}
```

`llm-router plugin index <repository directory>` writes
`llm-router-plugins/index.json` from the files. It checks every manifest and
fails when a library range of a plugin matches no library of the repository.
`--title` and `--description` set the repository's display text; without them
the current values stay. The router reads the index to offer plugins and to
resolve libraries, and reads versions from the manifests. One repository may
publish several versions of a library under versioned file names
(`bridge-client@1.3.0.lua`). The index lists each file.

## Testing plugins

`llm-router plugin test acme.lua` runs `acme.test.lua` next to it; a
directory tests every plugin in it that has a test file, and `--run` picks
cases by name. Tests run offline:

- **Each case is a fresh router.** The plugin installs into an empty
  database with the real plugin, provider, credential and meter services.
  Libraries come from the same places as a local install.
- **HTTP goes to mocks.** A request no mock answers fails, and so does the
  case.
- **Time is frozen.** It moves only with `t:advance` and when the plugin
  sleeps, which returns at once. Credential expiry keeps wall-clock time.
- **Fake Docker.** Containers start missing, move through `created`,
  `running`, and `exited` in memory, and return healthy once started.
  `container:http(port)` routes requests to `http://<container>:<port>/...`
  (or `http://<service>:<port>/...` for a compose service) through `t.http`
  mocks, failing with `not_found` or `not_running` until the container is up.
- **The test file** may `require` `test`, `errors` and the
  [standard library](#standard-library). Plugin libraries and kits load only
  inside the plugin.

```lua
local test = require("test")

test.case("rotates a rate-limited key", function(t)
  t:credentials { { id = "a", data = { api_key = "k1" } }, { id = "b", data = { api_key = "k2" } } }
  t.http:on("POST", "https://api.acme.example/v1/chat/completions")
    :reply(429, { headers = { ["retry-after"] = "30" } })
    :reply(200, { json = { choices = { { message = { role = "assistant", content = "hi" } } } } })

  local result = t:chat("acme", { model = "acme-1", messages = { { role = "user", content = "hi" } } })

  t:equal(result.choices[1].message.content, "hi")
  t:equal(t:credential("a"):blocked().reason, "rate limited")
  t.http:expect_done()
end)

test.case("device login saves a credential", function(t)
  local view = t:open_view("acme", "device_login")
  t.http:on("POST", DEVICE_URL):reply(200, { json = { user_code = "ABCD", device_code = "x", interval = 5 } })
  view:click("start")
  t:contains(view:text(), "ABCD")
  t.http:on("POST", TOKEN_URL):reply(400, { json = { error = "authorization_pending" } })
  t:advance("5s")
  t.http:on("POST", TOKEN_URL):reply(200, { json = { access_token = "t" } })
  t:advance("5s")
  t:equal(view.saved_credential.access_token, "t")
end)
```

`provider` below is a provider key of the plugin. Where it is optional, the
plugin's only provider is meant. Providers are created on first use.

| Member | Meaning |
|---|---|
| `test.case(name, body)` | Declares a case. Names are unique. |
| `t:credentials(list)` | Adds credentials: `{ id, data, label, billing, expires_in, provider }`. `id` names the credential in the test. |
| `t:credential(id)` | A snapshot: `id`, `label`, `data`, `billing`, `disabled`, `disabled_reason`, `expires_at`, `status`, `blocks` (the live cooldowns: `{ model, group, reason, until }`), and `:blocked(model)`, the first live block (of any model when none is given) or nil. Exhausted limits are in `t:meter`. |
| `t:settings(table, provider)`, `t:switches(table, provider)` | The provider's settings, and the router's provider switches, for example `{ disable_failed_credentials = true }`. |
| `t.http:on(method, url)` | A mock. `url` is the full URL, matched without the query when it has none, or a Lua pattern over the full URL when it starts with `^`. `method` `"*"` matches any. `:reply(status, { json, body, headers, events })` queues an answer; `events` is a list of `{ event, data, id }` sent as a server-sent stream. `:fail(reason)` queues a transport fault: `timeout`, `connection_refused`, `connection_reset`, `dns_resolution`, `early_eof` or `network`. Each request takes the next answer of the first matching mock that has one left. |
| `t.http:expect_done()`, `t.http.calls` | Asserts every queued answer was used. `calls` lists `{ method, url, headers, body, json }` with lowercase header names. |
| `t:chat(provider, request, options)` | Calls `chat` and returns the response. `{ stream = true }` returns the chunks. |
| `t:responses(provider, request, options)` | Calls `responses`, or `chat` through the router's conversion. A stream returns `{ event, data }` items. |
| `t:embeddings`, `t:images`, `t:moderations` | `(provider, request)`: the handler's response. |
| `t:speech(provider, request)` | `{ audio, format }`; `audio` holds the raw audio. |
| `t:transcriptions(provider, request)` | `request` is `{ model, file, file_name, content_type, language, prompt, task, response_format }`; `file` holds the raw audio. |
| `t:models(provider)` | The provider's models as the router lists them: `name`, `display_name`, `context_window`, `max_tokens`, `supported_parameters`, `endpoints`, `reasoning`, `meter_group` and the other model fields of `/v1/models`. |
| `t:fetch_proxies(source)` | Runs a [proxy source](#proxy-sources)'s `fetch` and returns its `{ url, country }` rows. |
| `t:test_credential(id)` | `{ status, message, retry_after, sample }`. |
| `t:test_model(provider, model, family, input)` | The same; `family` defaults to `"chat"`. |
| `t:run_job(provider, job, reason)`, `t:lifecycle(provider, hook, detail)` | Runs a job (reason defaults to `"manual"`) or a lifecycle hook. `detail` is the version updated from for `update`, and the reason for `start` and `stop`. |
| `t:migrate(from_version)` | Marks the providers and credentials as migrated to `from_version` and runs the [data migrations](#data-migrations) up to the plugin's version. |
| `t:meter(meter, scope)` | The projected meter state, as `ctx.usage:meter` returns it, or nil. `scope` is `{ provider, credential, model, group, exit }`. |
| `t:request_record()` | What the last request reported besides the answer: usage, reported cost and meter consumption. |
| `t:open_view(provider, view, props)` | Opens a view where the provider shows it: a credential method, the settings, a settings page, the proxy section or a page. `props` takes `credential` (a reauth), `locale` and `params` (settings page path params). The driver has `:click(text_or_action)`, `:set(bind, value)` (fires `on_change`), `:text()`, `:tree()`, `:rows(table_key)`, `:close_modal()`, and the fields `saved_credential`, `toasts`, `effects`, `error` and `closed`. |
| `t:advance(duration)` | Moves the frozen clock and fires the view timers that come due on the way. |
| `t:equal(actual, expected, message)`, `t:contains(haystack, needle, message)`, `t:truthy(value, message)` | Assertions. Tables compare by content. `contains` takes a string and a substring, or a table and a value. |
| `t:raises(code, body)` | Runs `body`, which must raise an error with `code`, and returns the error. |

## Security

What a plugin can and cannot do, in one place. Each rule has its section.

| A plugin can | Limited by |
|---|---|
| Reach the hosts in its manifest `hosts` | Public addresses only, redirects rechecked, approved at install. See [HTTP](#http). |
| Run containers | Only images and builds in its manifest `docker`, approved at install. Containers have no privileges, no host paths, no published ports, and their traffic goes through the same host checks. See [Docker](#docker). |
| Read its providers' credentials | Request calls see only the credentials the router token allows. See [Credentials](#credentials). |
| Store data | Its own storage, invisible to other plugins. See [Storage](#storage). |
| Show UI | Declarative views only: no HTML, no scripts, link schemes checked. Bound values are validated on the server. See [UI](#ui). |
| Use memory and time | A memory limit per state, a timeout per call, cancellation. See [Memory](#memory) and [Limits](#limits). |

| A plugin cannot | Why |
|---|---|
| Load code at run time | No `load`, `loadstring`, `dofile`, `package`, or `require` beyond router modules and locked libraries. |
| Touch the file system, processes or the OS | No `io`, `os` or `debug` library. |
| Reach private networks | Loopback, private, link-local and similar ranges are blocked even with `hosts = { "*" }`. |
| See other plugins | Storage, cache, locks, events and states are per plugin. |
| Leak secrets into logs | Credential data values and secret settings are redacted from log lines. |
| Share credentials over router networks | Offers carry capacity only. See [Router networks](#router-networks). |
| Change what later calls see | Globals and library tables are read-only. Module locals live in one state only. |

Install and every update that widens `hosts`, `docker` or `libraries` need
the operator's approval. Turning `docker.limits.configurable` on, raising
allocation minima, or raising the default Docker budget also widens.
`hosts = { "*" }` marks the plugin unsafe and the dashboard keeps saying so.

## Limits

| Limit | Value |
|---|---|
| Plugin file | 1 MiB. A plugin with its libraries: 4 MiB. |
| Call timeout | requests: `"15m"`, tests: `"2m"`, jobs: their `timeout`, lifecycle: `"30s"`, view actions: `"30s"` default (`"1s"` to `"15m"`), view loaders: `"30s"`, proxy fetch: `"2m"`, dry-run and the top-level run of a new state: `"5s"` |
| State pool | `LUA_POOL_BUCKET_SIZE` idle states per provider, default 16. Running calls are not capped. |
| Memory | 128 MiB live heap per state (`LUA_STATE_MEMORY_LIMIT`), 16 MiB kept between calls (`LUA_STATE_RETAINED_LIMIT`), 256 MiB of idle states per plugin (`LUA_PLUGIN_IDLE_MEMORY_LIMIT`) |
| Idle states | closed after 5 minutes unused (`LUA_STATE_IDLE_TIMEOUT`), the most recently used one per enabled provider kept |
| Lua runtime | 1000 call frames, 262144 values on the value stack |
| HTTP | timeout `"1s"` to `"15m"`, body read into Lua `"32MiB"` default and `"64MiB"` maximum, line `"1MiB"`, 10 redirects, 8 parallel requests |
| WebSocket | 4 open per call, message `"16MiB"` |
| Storage | key and namespace 256 bytes, value `"1MiB"`, ttl up to `"90d"` |
| Cache | 64 MiB per plugin, entries evicted least recently used |
| Credentials | cool up to `"90d"`, status text 200 bytes, hooks 60 seconds per run, `on_delete` retried for 7 days |
| Meters | 32 per provider. History: every reading for 2 hours, hourly for 62 days, daily for 2 years, the same tiers as request metrics. |
| Migrations | 30 seconds per object, 10 minutes per step and provider |
| Jobs | 8 per provider, `every` from `"1m"` to `"1d"` |
| Views | state `"256KiB"`, 2000 nodes per render, depth 16, 8 timers, 32 sessions per login, 200 rows per loaded window, upload 128 GiB |
| Locales | 2000 entries per locale, key 128 bytes, value 1000 bytes |
| Logs | 32 fields, 2048 bytes per value |
| Crypto | random up to 4096 bytes, scrypt `n` up to 2^20, pbkdf2 iterations up to 10^7 |
| Compression | decompressed output `"64MiB"`, and never more than the state's free memory |
| Docker | `exec` output 1 MiB per stream, logs 64 KiB, files 1 MiB per spec, compose YAML 256 KiB, build context 512 MiB |

## API index

Every name the API offers, with the section that documents it. The LuaLS
stubs (`llm-router plugin stubs <directory>`) list the same names with their types, and
both come from one spec in the router, so a name cannot exist in one and not
the other.

### Modules

| Module | Members | Section |
|---|---|---|
| `plugin` | `manifest`, `provider`, `proxy_source`, `locales`, `page`, `migrations` | [Manifest](#manifest) |
| `library` | `manifest`, `locales` (in library files only) | [Shared libraries](#shared-libraries) |
| `ui` | `view`, `t`, `when`, `each`, `tab`, every widget in the catalog, `credential_form`, `settings_form`, `device_login`, `raw_json_form` | [UI](#ui) |
| `errors` | `invalid_request`, `context_length`, `authentication`, `payment`, `permission`, `model_not_found`, `rate_limit`, `quota`, `overloaded`, `timeout`, `unavailable`, `upstream`, `from_response`, `is`, `try`, `cancelled`, `traceback` | [Errors](#errors) |
| `attempt` | `default_policy`, `policy` | [Attempts](#attempts) |
| `http` | `cookie_jar`, `status_text` | [HTTP](#http) |
| `json` | `encode`, `decode`, `array`, `object`, `null`, `merge` | [`json`](#json) |
| `text` | `trim`, `split`, `join`, `starts_with`, `ends_with`, `contains`, `lines`, `pad_left`, `pad_right`, `truncate`, `template`, `slug`, `random`, `buffer` | [`text`](#text) |
| `bit` | `band`, `bor`, `bxor`, `bnot`, `lshift`, `rshift`, `arshift`, `rol`, `ror`, `bswap`, `tobit`, `tohex` | [`bit`](#bit) |
| `regex` | `compile` | [`regex`](#regex) |
| `time` | `now`, `monotonic`, `parse`, `format`, `duration`, `format_duration`, `sleep` | [`time`](#time) |
| `encoding` | `base64`, `hex`, `url`, `form`, `utf8`, `bytes`, `from_bytes`, `binary`, `gzip`, `deflate`, `zlib`, `brotli`, `zstd`, `csv` | [`encoding`](#encoding) |
| `crypto` | `hash`, `sha256`, `sha1`, `sha512`, `md5`, `hmac`, `random`, `uuid`, `uuid7`, `uuid5`, `equal`, `pbkdf2`, `hkdf`, `scrypt`, `encrypt`, `decrypt`, `sign`, `verify`, `generate_key`, `ecdh`, `jwk_thumbprint` | [`crypto`](#crypto) |
| `jwt` | `decode`, `sign`, `verify`, `expires_in` | [`jwt`](#jwt) |
| `oauth` | `pkce`, `authorization_url`, `token`, `refresh`, `device_start`, `device_poll` | [`oauth`](#oauth) |
| `aws` | `sign_v4`, `event_stream.decode`, `event_stream.encode` | [`aws`](#aws) |
| `openai` | `provider`, `headers`, `body`, `chat`, `responses`, `responses_body`, `read_responses`, `observe_rate_limits`, `cards`, `wait`, `embeddings_result` | [`openai`](#openai) |
| `anthropic` | `provider`, `body`, `chat`, `read`, `cards`, `policy` | [`anthropic`](#anthropic) |
| `gemini` | `provider`, `body`, `chat`, `read`, `cards`, `policy` | [`gemini`](#gemini) |
| `test` | `case` (in `.test.lua` files only) | [Testing plugins](#testing-plugins) |

### Objects

| Object | Members | Section |
|---|---|---|
| `ctx` | `kind`, `plugin`, `provider`, `route`, `session`, `event`, `locale`, `cancelled`, `deadline`, `t`, `http`, `attempt`, `credentials`, `proxies`, `storage`, `cache`, `lock`, `docker`, `events`, `jobs`, `log`, `usage`, `blobs` | [Context](#context) |
| `reply` | `text`, `reasoning`, `tool_call`, `tool_arguments`, `refusal`, `annotation`, `image`, `audio`, `logprobs`, `usage`, `consume`, `finish`, `chunk`, `response`, `event`, `result`, `choice`, `started` | [The reply writer](#the-reply-writer) |
| `try` | `credential`, `http`, `number`, `exit`, `probe`, `observe`, `ok`, `next_proxy`, `next_credential`, `cool`, `refresh`, `reject`, `upstream_fault`, `fail`, `retry` | [Attempts](#attempts) |
| `ctx.usage` | `observe`, `meter`, `convert` | [The usage service](#the-usage-service) |
| `ctx.blobs` | `from_data_url`, `fetch` | [Blob handles](#blob-handles) |
| `blob` | `id`, `size`, `mime_type`, `filename`, `sha256`, `hash`, `read`, `data_url`, `release` | [Blob handles](#blob-handles) |
| `ctx.credentials` | `usable`, `get`, `all`, `create` | [Credentials](#credentials) |
| credential | `id`, `label`, `data`, `created_at`, `expires_at`, `state`, `cool`, `reject`, `restore`, `stick`, `update`, `refresh`, `status`, `observe`, `billing` | [Credentials](#credentials) |
| HTTP client (`ctx.http`, `try.http`, `container:http`) | `request`, `get`, `post`, `put`, `patch`, `delete`, `head`, `with`, `all`, `rotate_proxy`, `websocket` | [HTTP](#http) |
| response | `status`, `ok`, `headers`, `header`, `header_values`, `body`, `json`, `lines`, `chunks`, `events`, `url`, `elapsed`, `exit` | [Response](#response) |
| socket | `send`, `receive`, `frames`, `close` | [WebSockets](#websockets) |
| cookie jar | `get`, `set`, `export`, `clear` | [Cookie jars](#cookie-jars) |
| `ctx.proxies` | `pool`, `pick`, `snapshot` | [Proxies](#proxies) |
| store (`ctx.storage(namespace)`) | `get`, `set`, `delete`, `update`, `increment`, `list`, `clear` | [Storage](#storage) |
| `ctx.cache` | `remember`, `forget` | [Cache](#cache) |
| `ctx.events` | `publish` | [Events](#events) |
| `ctx.jobs` | `trigger` | [Jobs](#jobs) |
| `ctx.log` | `debug`, `info`, `warn`, `error` | [Logging](#logging) |
| `ctx.docker` | `container`, `compose`, `list`, `allocation`, `park_exit` | [Docker](#docker) |
| container, compose project | `ensure`, `up`, `start`, `stop`, `remove`, `status`, `wait`, `exec`, `logs`, `put_blob`, `http`, `service` (projects) | [Containers](#containers) |
| `view` | `state`, `props`, `locale`, `t`, `reset`, `go`, `open_page`, `commit`, `reload`, `toast`, `open`, `close`, `save_credential`, `save_settings` | [The view object](#the-view-object) |
| regex pattern | `test`, `match`, `find`, `find_all`, `replace`, `split` | [`regex`](#regex) |
| text buffer | `add`, `add_line`, `length`, `result`, `clear` | [`text`](#text) |
| test case `t` | `credentials`, `credential`, `settings`, `switches`, `router_settings`, `http`, `chat`, `responses`, `migrate`, `meter`, `request_record`, `embeddings`, `images`, `speech`, `transcriptions`, `moderations`, `videos`, `models`, `fetch_proxies`, `test_credential`, `test_model`, `run_job`, `lifecycle`, `open_view`, `advance`, `equal`, `contains`, `raises`, `truthy` | [Testing plugins](#testing-plugins) |

### Declarations

| Declaration | Fields | Section |
|---|---|---|
| Manifest | `id`, `name`, `version`, `api`, `hosts`, `description`, `license`, `homepage`, `icon`, `docker`, `libraries` | [Manifest](#manifest) |
| Library manifest | `id`, `version`, `api`, `description`, `license`, `homepage`, `libraries` | [Shared libraries](#shared-libraries) |
| Provider | `icon`, `credentials`, `settings`, `proxy`, `pages`, `models`, `models_per_credential`, `model_overrides`, `meters`, `chat`, `responses`, `embeddings`, `images`, `speech`, `transcriptions`, `moderations`, `videos`, `test_credential`, `test_model`, `test_cooldown`, `jobs`, `lifecycle`, `billing`, `responses_state`, `media` | [Providers](#providers) |
| Credentials | methods (array part), `validate`, `refresh`, `label`, `concurrency`, `queue`, `billing`, `on_create`, `on_update`, `on_delete` | [Credentials](#credentials) |
| Settings | `view`, `pages`, `defaults`, `validate`, `on_change` | [Settings](#settings) |
| Meter | `title`, `description`, `unit`, `unit_title`, `scope`, `groups`, `window`, `hidden`, `exhaust`, `overage` | [Meters](#meters) |
| Meter observation | `used`, `limit`, `remaining`, `fraction`, `resets_at`, `resets_in`, `model`, `group`, `exit`, `exhausted`, `clear` | [Meters](#meters) |
| Pricing | `currency`, `input`, `output`, `cached_input`, `cache_write`, `audio_input`, `audio_output`, `request`, `image_output`, `second`, `tiers` | [Prices](#prices) |
| Migration step | `version`, `description`, `credentials`, `settings`, `storage`, `run` | [Data migrations](#data-migrations) |
| Proxy surface | `countries`, `direct_fallback`, `auto_pool`, `view` | [Proxies](#proxies) |
| Proxy source | `icon`, `every`, `fetch` | [Proxy sources](#proxy-sources) |
| Job | `every`, `on_start`, `timeout`, `run` | [Jobs](#jobs) |
| Lifecycle | `install`, `update`, `uninstall`, `start`, `stop` | [Lifecycle](#lifecycle) |
| View | `init`, `render`, `actions`, `data`, `close`, `secrets` | [A view](#a-view) |
| Model card | `name`, `display_name`, `description`, `serves`, `context_window`, `max_output_tokens`, `limits`, `input_modalities`, `output_modalities`, `parameters`, `reasoning`, `stream`, `max_messages`, `rank`, `pricing`, `meter_group` | [Models](#models) |
| Docker manifest | `images`, `builds`, `limits`, `allocation` | [Docker](#docker) |
| Container spec | `image`, `build`, `command`, `entrypoint`, `environment`, `working_directory`, `user`, `ports`, `volumes`, `files`, `health`, `restart`, `memory`, `cpu`, `gpus`, `shm`, `read_only`, `proxy_provider`, `depends_on` | [Containers](#containers) |

## Migration from 2.x

| 2.x | 3.0 |
|---|---|
| `--- @plugin`, `@author`, `@version`, `@plugin_api`, `@allow_host`, `@description`, `@license` | `plugin.manifest { id, name, version, api, hosts, description, license }` |
| `--- @require_api docker`, `@docker.*` | `docker = { images, builds, limits }` (its presence is the permission) |
| `llm_router.register(type, handlers)` | `plugin.provider(key, declaration)` |
| `llm_router.register_proxy_source(key, { fetch_proxies })` | `plugin.proxy_source(key, { fetch, every })` |
| `json` global, `llm_router.*` utilities | `require("json")`, `require("crypto")`, `require("encoding")`, ... |
| `complete`, `complete_stream`, `emit`, returned chat tables | `chat(ctx, request, reply)`, which only writes to `reply` |
| Zero `temperature`, `top_p`, `max_tokens` dropped | Every field the client sent is present, `0` included |
| `embed`, `generate_image`, `speech`, `transcribe`, `moderate` | `embeddings`, `images`, `speech`, `transcriptions`, `moderations` |
| Embeddings in OpenAI shape | `{ vectors, usage }` |
| `generate_video`, `poll_video`, `video_content` | `videos = { create, poll, content }` |
| `audio_b64`, `image_b64`, `mask_b64`, `video_b64` | Raw bytes: `audio`, `image`, `mask`, `data` |
| `request.model` (full id), `request.model_name` | `ctx.route.model_id`, `request.model` |
| `request.cache_key`, `request.session_id` | `ctx.session.cache_key`, `ctx.session.id` |
| `get_model_infos`, `model_specs` | `models`, `model_overrides` |
| Card `endpoints` paths, `rpm`/`tpm`/`rpd`, `max_tokens`, `streaming`, `supported_parameters` | `serves` families, `limits`, `max_output_tokens`, `stream`, `parameters` |
| Card `capabilities`, `endpoints` entry `responses` | Removed: derived from `parameters`, served by `chat` |
| `check_health`, `check_model` (tables), `quota_exceeded` | `test_credential`, `test_model` returning `healthy`, `limited`, `unhealthy` or `unknown` |
| `model_ref.endpoint` (`"vision"`, ...) | `model.family` plus `model.input` |
| `healthcheck_cooldown` (seconds) | `test_cooldown` (duration) |
| `validate_credentials(data)` | `credentials.validate(ctx, data)` (returns normalized data) |
| `initialize`, `deinitialize` with `reason` | `lifecycle = { install, update, uninstall, start, stop }` |
| `jobs.x = { interval_seconds, run_on_startup, timeout_ms }` | `jobs.x = { every, on_start, timeout }` |
| `return nil, { message, code, status, headers }` | `error(errors.<kind>(message, { retry_after }))` |
| `code = "not_found"` | `errors.model_not_found` |
| Error `param` validated, never rendered | `param` rendered in the envelope |
| `pcall` around router calls | `errors.try`, which re-raises `cancelled` and crashes |
| `json.decode` inside `pcall` | `response:json()`, or `errors.try(json.decode, text)` |
| Hand-written credential loops, `bench`, per-model cooldowns in storage | `ctx:attempt { cooldown = "model", policy = { ... } }` |
| `credentials.list/get` | `ctx.credentials:usable/get` |
| `credentials.disable`, `credentials.enable` | `credential:reject`, `credential:restore` |
| `credentials.park` | `try:cool` in an attempt, `credential:cool` in code without one. A spent quota is a [meter](#meters) reading |
| `credentials.unpark`, `credentials.parked` | None: a credential opens when its [cooldown](#cooldowns) ends or a reading shows something left |
| `credentials.stick` | `credential:stick` |
| `credentials.update` (jobs only, replaces data), token refresh in jobs | `credential:update(patch)` anywhere except lifecycle, declared `credentials.refresh` |
| Expired credentials hidden | Renewed through `credentials.refresh` |
| `http_client({ timeout_ms, proxy })`, `client:request({ method, url, ... })` | `ctx.http:with { timeout, proxy }`, `ctx.http:post(url, options)` |
| `(response, fault)` from `request` | Response, transport errors raise |
| Repeated headers joined with `, ` | `headers` holds the first value, `response:header_values(name)` all of them |
| Direct requests dial IPv4 only (contract rule) | A router network setting, not part of the contract |
| `client:stream { on_line, on_chunk, on_response }` | `stream = true`, `response:lines()`, `:chunks()`, `:events(format)` |
| `llm_router.multipart(parts)` | `multipart = { ... }` request option |
| Bodies read into Lua up to 32 MiB with no option | `max_body` up to `"64MiB"`. Larger payloads stream or pass through (`{ response = ... }`) |
| Grouped-join helpers around `table.concat` (kiro) | Plain `table.concat`, or `text.buffer()` |
| `string.byte(s, 1, -1)` and `unpack` over large inputs | `encoding.bytes`, `encoding.from_bytes` |
| Byte arithmetic with `%` and `math.floor` | `bit` and `encoding.binary` |
| No memory bound, large calls close their state | 128 MiB per state, 16 MiB kept between calls, idle states closed after 5 minutes |
| Unknown models sorted last | Card `rank` anchors |
| Quota and balance parks (`insufficient_quota` parks, per-pair cooldowns in storage, `quota_exceeded`) | [Meters](#meters) with readings: exhausted scopes skip until their reset |
| No cost data | Card `pricing`, `reply:usage { cost }`, billing kinds |
| Plugins served `/v1/responses` only through chat | A `responses` handler next to or instead of `chat` |
| Same catalog for every key | `models_per_credential` |
| Bridge account cleanup in jobs | Credential hooks `on_create`, `on_update`, `on_delete` |
| Hand-written data upgrades in `initialize` | `plugin.migrations` |
| One-request-per-account locks in storage | `credentials.concurrency` |
| Copied helper code between plugins | [Shared libraries](#shared-libraries) |
| `llm_router.proxies.require/query` with `pool`, `want` | `ctx.proxies:pick/snapshot` on the provider's pool, `ctx.proxies.pool` |
| `proxy_schema` | `proxy = { ... }` |
| `proxy = { default_countries, allow_direct_fallback, allow_auto_pool }` | `proxy = { countries, direct_fallback, auto_pool }` |
| `fetch_proxies` rows `{ protocol, host, port }` or `{ url }` | `fetch` rows `{ url, country }` only |
| `ctx.provider_config` | `ctx.provider.settings`. Router switches are not exposed |
| `ctx.flow_id`, `ctx.reason`, `ctx.job_name`, `ctx.run_reason` | View sessions, `ctx.event` |
| `llm_router.storage.set(scope, key, value, { ttl })` | `ctx.storage(namespace):set(key, value, ttl)` |
| `llm_router.docker.*` with keys | `ctx.docker:container(key, spec)` handles, `container:up` |
| `llm_router.log(severity, message, keys)`, `fatal`, `print` at info | `ctx.log:debug`, `:info`, `:warn`, `:error` with `(message, fields)`, `print` at debug |
| Log key `cred_id` | `credential_id` |
| `os.time`, `os.date` | `time.now`, `time.format` |
| `base64_encode`, `base64_decode`, `sha256_hex`, `uuid_v5`, `random_hex` | `encoding.base64`, `crypto.sha256(data, "hex")`, `crypto.uuid5`, `crypto.random(n, "hex")` |
| `credential_schema`, `auth_initiate`, `auth_step`, `form_action` | `credentials = { methods }`, views with actions |
| `config_schema`, `settings_schema` | `settings = { view, defaults, validate, on_change }` |
| UI node kinds and `flow`, numeric gap steps, button `variant` | `ui.*` builders, spacing role names, `style` plus `tint` |
| Per-type `locales`, exact-match translation, `en` and `ru` only | `plugin.locales`, explicit `ui.t` messages, any dashboard locale |
