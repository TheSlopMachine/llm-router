# scripts/

Separate Go module for build/dev helpers. Never imported by the parent module, never added to `go.work`. Every `make` recipe invokes via `GOWORK=off`.

```
module github.com/TheSlopMachine/llm-router/scripts
```

Configuration flows one way: `.env` file, then `Makefile` vars → env → scripts. `make VAR=value` wins over the file. Scripts take no CLI flags.

## Scripts

| Script | Env | Called by |
|--------|-----|-----------|
| `initagents` | — | `make init-agents`; `make init` (via dep, links `.claude/skills -> ../.agents/skills`) |
| `init` | `HOST`, `PORT`, `NO_SKIP` | `make init`; `make start` / `make build` (via dep) |
| `start` | `HOST`, `PORT`, `ADMIN_PORT` (default `38082`, empty disables), `SCOPE` (`all`/`backend`, default `all`), `LOG_LEVEL` (default `info`), `DB_PATH`, `CACHE_PATH`, `EVENTS_PATH`, `EVENTS_RETENTION_DAYS`, `LUA_POOL_BUCKET_SIZE`, `LUA_STATE_MEMORY_LIMIT`, `LUA_STATE_RETAINED_LIMIT`, `LUA_PLUGIN_IDLE_MEMORY_LIMIT`, `LUA_STATE_IDLE_TIMEOUT`, `CONFIGURATION_FILE` (each empty by default: the development profile decides), `PID_FILE` (default `~/.local/state/llm-router/llm-router-frontend.dev.pid`) | `make start` / `make restart` (the backend runs through `llm-router daemon start` and is ready when start returns) |
| `stop` | `PID_FILE`, `SCOPE` (`all`/`backend`, default `all`) | `make stop` / `make restart` / `make clean` (backend: `llm-router daemon stop`, graceful; frontend: always killed) |
| `clean` | — | `make clean` (human-only: stop processes + clean ignored files except `.env` files and SQLite databases) |
| `restart` | same as `start` | `make restart` (builds first, then stop and start with the last start parameters) |
| `status` | `PID_FILE` | `make status` (backend through `llm-router daemon status`, frontend, ports) |
| `log` | `EVENTS_SEVERITY`, `EVENTS_ID`, `EVENTS_START`, `EVENTS_END`, `EVENTS_LIMIT` (`LINES` fallback, default `50`), `EVENT_FILTERS` (`"k=v bare-key !k !k=v"`), `FOLLOW` | `make log` |
| `logfrontend` | `LINES` (default `100`), `FOLLOW` | `make log-frontend` |
| `browser` | `URL` (default `http://HOST:PORT`) | `make browser` |
| `build` | `VERSION` (default: latest git tag, else `dev`), `PLATFORMS`*, `BUILD_WORKERS` (default: CPU count) | `make build` |
| `platforms` | `PLATFORMS`, no code | `make platforms` (the release workflow starts one build job per platform) |
| `install` | `VERSION` (default: latest git tag, else `dev`) | `make install` (human-only: host release binary into `~/.local/bin`, refuses when running) |
| `publish` | `TYPE=fix\|minor\|major` xor `VERSION=X.Y[.Z]`, `NOTES` (optional tag annotation) | `make publish` (clean tree, HEAD synced to origin/main and green in the `ci` workflow; CI builds on tag push) |
| `help` | static text (`help.txt`), no code | `make help` |
| `e2e` | `E2E_MODE` (`mock`/`live`, default `mock`), `E2E_PLUGINS` (default `all`), `E2E_TARGETS`, `E2E_SCENARIOS`, `E2E_STORE_DIR`, `E2E_ADMIN_URL`, `E2E_PUBLIC_URL`, `E2E_TIMEOUT` | `make e2e` (running stack, no restart; fails fast when nothing answers) |
| `debugmatrix` | `PLUGINS` (required), `OUTPUT` (required; leaf-only mkdir), `HARNESSES` (default all: `agy`, `claude`, `codex`, `opencode`), `DEBUG_MATRIX_TIMEOUT` (default `4m`), `DEBUG_MATRIX_WORKERS` (default `4`), `DEBUG_MATRIX_MODEL_PICK` (`best`/`cheapest`), `DEBUG_MATRIX_PROBES` (default all), `DEBUG_MATRIX_DOCKER_HOST`, `DEBUG_MATRIX_ADMIN_URL`, `DEBUG_MATRIX_PUBLIC_URL`, `AGY_VERSION`, `CLAUDE_VERSION`, `CODEX_VERSION`, `OPENCODE_VERSION` (default `latest`), `NO_SKIP` | `make debug-matrix` (running stack + Docker; isolated throwaway containers with wire-capture reverse proxy and Markdown reports in `OUTPUT`) |
| `mutation` | `MUTATION_PKG`, `MUTATION_DIFF`, `MUTATION_DRY_RUN`, `MUTATION_THRESHOLD`, `MUTATION_STATUSES`, `MUTATION_DIFF_STATUSES`, `MUTATION_MUTANT`, `MUTATION_TEST_SELECTION`, `MUTATION_OUTPUT`, `MUTATION_PLAN_OUTPUT` (writes the resolved packages as a JSON array of space-separated shards and exits), `MUTATION_SHARDS` (default `1`) | `make mutation-test` |
| `uploadplugins` | `UPLOAD_STORE_DIR` (relative to the repository root, default `../llm-router-store/llm-router-plugins`) | `make upload-plugins` (running stack, no restart): runs `llm-router plugin install <dir> --yes` from the dev binary `make start` builds, with the settings of the last start |
| `harness` | `HARNESS` (required: `antigravity`, `claude`, `codex` or `opencode`), `HARNESS_SCENARIOS` (default `all`), `HARNESS_PUBLIC_URL` (default `http://127.0.0.1:38081`), `ADMIN_PORT` (default `38082`), `HARNESS_RUN_ROOT` (default `~/.cache/llm-router/harness`), `HARNESS_PHASE_TIMEOUT` (default `5m`) | `make harness-test` (CI only, agents never run it: running stack with the `harness-mock` plugin uploaded, no restart; multi-scenario suite against public listener with ephemeral router tokens) |
| _(env)_ | `NO_SKIP` (`1`/`true`/`yes`/`on` disables caches) | `make init NO_SKIP=1` or `NO_SKIP=1 make init` |
| `vet` / `test` / `testrace` / `fcheck` | `PKG` (default `./...`; `scripts/`-relative patterns run inside the scripts module), `VET_GOOS` (target OS, default this machine) / `PKG` (default `./...`) / `PKG` (default `./...`) / — | `make go-vet` / `make go-test` / `make go-test-race` / `make check-frontend` |
| `sqlpolicy` | — | `make sql-policy-test` |
| `fmt` | `FMT_WRITE=1` writes, otherwise checks; `PATHS` narrows to space-separated root-relative files/dirs (default: whole tree) | `make go-fmt` / `make go-fmt-check` |
| `go-tidy` | — | `make go-tidy` |
| _(composite)_ | — | `make check-go` (`go-fmt-check` + `go-vet` + `sql-policy-test` + `go-test` + `scripts` tests), `make check-actions` (actionlint pinned as a `tool` in `scripts/go.mod`, with shellcheck on every `run:` script; `check-actions-deps` fails when shellcheck is missing, since actionlint would skip it silently; pyflakes stays off because no workflow runs Python), `make check` (`check-go` + `check-actions` + `check-frontend`) |

`make go-test PKG=./internal/services/router/` scopes the run; `make go-vet PKG=./internal/services/router/...` scopes vet; `make go-fmt PATHS="internal/server scripts/e2e"` formats only those trees. Unscoped `go vet` covers the root and `scripts` modules; unscoped `go test` covers the root module. Both skip `.workspace`, `node_modules`, `build`, `.git`.

`*` required (fatal when blank). The rest fall back to dev XDG defaults (`localhost`, `38080`, `~/.local/share/llm-router/llm-router.dev.sqlite3`, `~/.local/state/llm-router/llm-router.dev.pid`). The dev backend listens on fixed `38081` (`shared.DevBackendPort`).

## Dev vs publish

- **Init** (`make init-agents`, `make init`): `init-agents` creates `.claude/skills` (`../.agents/skills`) without Bun or network access. `init` runs `init-agents`, `bun install`, `swag` (`web/openapi.yaml` from `internal/**/*.go`), `generate:api-types` (`web/src/lib/generated/api-types.ts`), dev embed stub (`internal/dashboard/build/web.tar.zst`, created only when missing), zstd-compressed Docker gateway payloads, and zstd-compressed snapshots of the public data files (`internal/services/*/snapshot/*.zst`, gitignored): the Veritas model ranking, the OpenRouter price list and the ECB exchange rates (`scripts/shared/snapshots.go`). Safe to re-run and safe for agents.
- **Dev** (`make start` → `init`, then `start`): refuses to run if the pidfile shows a still-alive backend/frontend (run `make stop` first); a stale pidfile pointing at dead processes clears automatically. Then spawns the backend + `bun run dev` detached with JSON pidfile `{backend,frontend,vitePort}`. Vite serves user `PORT` (dashboard SPA, proxied to the public backend `:38081`); the backend also serves the admin listener on `127.0.0.1:ADMIN_PORT` (default `38082`, same JSON API without authentication, no dashboard) with `DEV_UI_REDIRECT=http://HOST:PORT`, so any navigation hitting the backend directly redirects to vite instead of serving the placeholder stub. Vite proxies `/api` and `/v1` → public backend `:38081`. Legacy `WEB_PORT`/`API_PORT`/`NO_AUTH` are ignored.
- **Build** (`make build` → `init`, then `build`): `vite build` packed into `internal/dashboard/build/web.tar.zst`, fresh public data snapshots (a failed download fails the build), then multi-platform `go build` (`-trimpath -buildvcs=false`, `-ldflags "-s -w -buildid= ..."`, `CGO_ENABLED=0`, pinned architecture flags) embeds it (without `DEV_UI_REDIRECT`, so the redirect never fires), zips with `archive/zip` at `flate.BestCompression`, hashes with `crypto/sha256`. `BUILD_WORKERS` platforms build at once. The first failure stops the running builds. `VERSION` prefers env, then the latest git tag, then `dev`; missing git degrades to `dev`/`unknown` commit with a warning, never a failure.
- **Install** (`make install` → `init`, then `install`, human-only): same frontend and version pipeline as `build` through shared release helpers, but compiles the host platform only and places `llm-router` (`llm-router.exe` on Windows) into `~/.local/bin`, replacing any previous install. Refuses when the installed app is running. Unix installs warn with shell setup steps when the directory misses `PATH` and never edit shell files; Windows registers the per-user `PATH` once when missing.
- **Publish** (`make publish` → `publish`, no build): verifies a clean tree with `HEAD == origin/main` and asks `gh` for the `ci` workflow runs of `HEAD`: it refuses while none succeeded, so a commit is tagged only after its CI passed. It then bumps the latest tag (`fix`: `Z+1`; `minor`: `Y+1`, short `vX.Y`; `major`: `X+1`, short `vX.0`) or takes forced `VERSION`, then creates and pushes the annotated tag. CI builds the release on tag push. Tags are the source of truth; without git or tags the command fails.

## E2E (`make e2e`)

Drives all public request paths, authentication/token rules, multi-turn dialogue mutations, rewinds, image attachments, negative validation, and safety-filter scenarios black-box against the running dev stack, with no restart: fails fast when nothing answers (`make start` first, `make restart` after code changes). In `E2E_MODE=mock` (default), deterministic mock plugins under `test/e2e/plugins/` are installed and cleaned up automatically. In `E2E_MODE=live`, plugin names discover from `E2E_STORE_DIR` (relative to the repository root; each file is named after its provider key); missing credentials skip keyed plugins, non-backend plugins skip, and external quota/payment/rate/unavailable outcomes fall through or skip with reason. Exit 0 means clean.

Plugins run in parallel, and each plugin's checks run one after another, so no upstream sees more than one suite request at a time. Each check has an `E2E_TIMEOUT` budget (default 60 s) that covers every model it tries and every retry. A check past its budget fails as `timed out`, and the model that used the budget skips its later checks. After two timed out checks the whole provider stops: its models often share one account or page. The 60 s default comes from 586 passing checks: 99% ended within 44 s. Image checks run only on models whose input modalities include images, and tool checks only on models that declare tools. Checks try a provider's models from the bottom of its list up: with "Sort models automatically" on, the bottom holds the models ranked lowest, which are often cheaper.

## Caching (`NO_SKIP`)

`init` caches three steps and skips them when up to date:

- `bun install` — skipped when `web/node_modules` is newer than `web/bun.lock` + `web/package.json`.
- OpenAPI — `swag` (`web/openapi.yaml` from `internal/**/*.go`) skipped when `openapi.yaml` is newer than all `internal/**/*.go`; `generate:api-types` (`web/src/lib/generated/api-types.ts`) skipped when newer than `openapi.yaml`.
- Public data snapshots: each is skipped when younger than a day.

`NO_SKIP=1` (also `true`/`yes`/`on`, case-insensitive) disables these caches and forces the full generation. Reads from env only. `export NO_SKIP` in `Makefile` makes `make init NO_SKIP=1` and `NO_SKIP=1 make init` equivalent; `NO_SKIP=0`/unset is the default (skipping allowed).

## Strictness

No fallbacks. Missing required env, any `git` / `swag` / `api-types` / `vite build` failure is fatal. `stop` waits up to 30s for the admin listener first, then asks for graceful shutdown with a 45s wait, recorded `ADMIN_PORT` else env, skipped when disabled; then follows the kill path: one graceful `SIGTERM` on unix, direct force-kill on Windows (`TerminateJobObject`, fallback `TerminateProcess`); the frontend is always killed, never asked; survivors keep the pidfile and exit 1.
