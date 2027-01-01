# AGENTS.md

Rules for AI agents in `llm-router/`. Every rule here is absolute.

## Project

`llm-router` is a single-binary OpenAI-compatible LLM routing gateway: Go backend (`cmd/`, `internal/`, `providers/`), embedded Svelte 5 SPA (`web/`), embedded SQLite.

- `ModelId = provider/model` routes to a backend under token allow-list and credential gates.
- Provider backends are single-file Lua plugins in the `plugins` table; Go backends exist only for `custom` and `virtual`.
- Change the shallowest layer that owns the behavior.

## Routing table

Facts live in one owning file each. Read the owner before editing:

| Need | Owner |
|---|---|
| Code map, request flow, dashboard error codes | `docs/BACKEND.md` |
| Plugin API contract and manifest spec | `docs/PLUGIN-API.md` |
| Event metadata keys and filter syntax | `docs/EVENT-KEYS.md` |
| Make targets and script variables | `make help` (`scripts/help.txt`), `scripts/README.md` |
| UI i18n keys and translation rules | `web/src/lib/i18n/README.md` |
| Release history | `docs/CHANGELOG.md` |

Project skills live under `.agents/skills/<name>/SKILL.md`: `backend-go` (Go/SQLite/tests), `frontend-svelte` (Svelte 5/FUI/i18n), `lua-plugins` (Lua contract/store reissue), `runtime-debugging` (`make log`/`/v1`/e2e), `writing-docs` (docs/prose/anti-slop), `git-commit` (explicit commits only), `release-workflow` (changelog/tags/pushes).

## Principles

1. **Quality over diff size**: Pick the right design even if the refactor is large; never leave a defect class behind a local guard.
2. **Check net size**: Simplifications must leave less code or a clear justification; read `git diff --stat` before finishing.
3. **One knowledge, one owner**: Search for existing helpers and docs before adding new ones; extend the single owner.
4. **Fix the class, not the instance**: Solve the shared root cause so no caller can hit the bug.
5. **Fail closed**: Surface unknown or failed states as errors; never default to success or swallow failures.
6. **Ask, do not guess**: Understand the concept before editing. A user question is not permission to act: answer in words and change nothing.

## Naming, strings, and comments

Applies to every string an agent writes: identifiers, UI text, CLI help/output, errors, logs, comments, docs, commits, and PR descriptions.

- **Full words in identifiers**: Use full words across code, tests, scripts, config, logs, and errors (`repository`, `arguments`, `parameters`, `options`, `dependencies`, `implementation`, `authentication`/`authorization`, `configuration`, `request`, `response`). Allowed: `id`, `url`, `http`, `json`, `uuid`, `min`, `max`, `avg`, `i`/`j` in short loops, `x`/`y` in math, `stdin`/`stdout`/`stderr`, `ctx`, and language-mandated or wire-compatible names.
- **Name the concept, never the feature list**: Titles, headings, buttons, and labels name the single primary thing (`Models`, `Proxy pool`, `Refresh`), never `"Models with Auto-Sort, Filtering, and Virtual Routing"`. Chat replies may list secondary details for the developer; the UI, CLI, and README must not cram them into headings or labels.
- **User intent, never backend side effects**: UI labels and hints state what the user does (`Refresh models`), never internal side effects (`"Pressing Refresh also updates virtual models"`), unless warning about an irreversible risk.
- **One fact, one home (no grep-spraying)**: Update only the single owning doc or section when behavior changes. Delete or shorten stale mentions elsewhere; never paste session context across grep matches or narrate `"now also..."` in permanent docs.
- **Comments explain why, never what or when**: Comment invariants, non-obvious ordering, concurrency rules, and external constraints. Never narrate obvious code or session history (`// added to fix...`). Update or delete stale comments in the same change.
- **Zero AI slop**: Short, plain, ASCII-only sentences; no filler, promotional adjectives, synonym chains, casual slang (`blow up`, `wire`, `sweep`, `spin up`, `juice`, `nuke`, `hack`, `magic`), em dashes, self-summaries, or invented numbers/baselines. Load `writing-docs` for docs, `README.md`, release notes, PR descriptions, or prose rewrites.

## Session start and commands

Check the OS, active shell, and working directory at session start. Do not assume shell defaults from memory.

The `Makefile` is the entry point (`make <target> VAR=value`, never shell-prefixed `VAR=value make`). Use direct commands only where no target covers the operation.

| Target | Use |
|---|---|
| `make init-agents` | Link `.claude/skills -> ../.agents/skills` (offline, no Bun required) |
| `make init` | Run `init-agents`, install `web/` deps, regenerate OpenAPI/API types, build Docker gateway payload, download public data snapshots (`NO_SKIP=1` forces) |
| `make check-go` | Run `go-fmt-check`, `go-vet`, `sql-policy-test`, root `go-test`, and `scripts/` tests |
| `make check-frontend` | Check layout spacing rules and run `svelte-check` |
| `make check-actions` | Lint `.github/workflows` with actionlint and shellcheck |
| `make check` | Run `check-go`, `check-actions` and `check-frontend` |
| `make go-vet` / `make go-test` / `make go-test-race` | Scoped static checks (`PKG=`), race tests, or `go-fmt` / `go-tidy` |
| `make mutation-test` | Run Gremlins mutation tests (`MUTATION_PKG=`, `MUTATION_DIFF=`) |
| `make start` / `make restart` / `make stop` / `make status` | Dev stack lifecycle and state |
| `make log` / `make log-frontend` | Query structured backend events (`EVENT_FILTERS=`, `EVENTS_SEVERITY=`, `EVENTS_LIMIT=`) or frontend log |
| `make e2e` | Run black-box e2e tests on running stack (`E2E_MODE=`, `E2E_PLUGINS=`, `E2E_TARGETS=`, `E2E_SCENARIOS=`) |
| `make debug-matrix` | Run isolated Docker harness-router-plugin diagnostic matrix (`PLUGINS=`, `HARNESSES=`, `OUTPUT=`) |
| `make upload-plugins` | Install sibling store plugins with the dev binary's `llm-router plugin install` (`UPLOAD_STORE_DIR=`) |

- `check-frontend-deps`, `check-build-deps`, `check-actions-deps` (shellcheck) and `check-publish-deps` (`gh` signed in) are internal prerequisites.
- `make harness-test` is CI-only; agents never run it.
- **Human-only targets**: `browser`, `build`, `install`, `clean`. Ask the human to run them and paste output.

### Full command output

Run every long-running command (tests, builds, type checks, installs, linters, format checks, `make init`, `make e2e`, `make mutation-test`) once with full output. Never pipe it into `tail`, `head`, `grep`, `sed`, `awk`, `Select-Object`, `Select-String`, `Where-Object`, or discard streams (`>/dev/null`, `2>/dev/null`, `>$null`). Pipes hide root errors, mask failing exit codes, and force reruns. Read saved output files directly, and narrow work with native selectors (`PKG=`, `EVENT_FILTERS=`, `go test -run`). Pipes remain fine on fast, cheap lookups (`git log | head`).

## Guardrails

1. Never kill processes outside `make stop` / `make restart`.
2. Never delete database files; ask the human if a database is corrupt.
3. Never run destructive git (`reset`, `checkout -f`, `clean`, force-push, `amend`). `git stash` is allowed only for a clean-tree baseline run and must be popped right after.
4. Commit only when explicitly asked (`git-commit`). Push, tag, or run `make publish` only after explicit human approval in chat (`release-workflow`). A request to release or publish ("релизь", "публикуй") is that approval: push `main`, wait for CI, run `make publish`, never tag by hand and never ask again. Dependencies release before their dependents, and a change is not done while a dependent points at an unreleased dependency: ask for approval of the whole chain instead of stopping.
5. Never litter the repo (`*.log`, `*.pid`, `*.tmp`, binaries, scratch notes); put temporary verification files in an external scratch directory and remove them when done.
6. Never build or start the app outside `Makefile` targets (`go run .`, `go build`, `bun run dev`, `nohup`).
7. Never create or patch files via shell redirections (`>`, `>>`, heredocs) or inline script writers (`python -c`). Use file edit tools.
8. Never fall back silently, match errors by string, patch null-shape API bugs in the UI with `??`/`?.`, or leave dead/commented code.

## Edit and verification discipline

- After completing any user-visible or behavioral fix, feature, or breaking change, update `docs/CHANGELOG.md` using the `release-workflow` skill (check the latest `v*` git tag, always write unreleased items under `## Unreleased (vX.Y.Z)`, never edit a `## Done` section, and upgrade the unreleased version in place if scope widens: patch -> minor -> major; rename to `## Done (YYYY-MM-DD, vX.Y.Z)` only when releasing). Skip for pure doc, skill, test, or behavior-neutral internal changes.
- Re-read the target region before every edit, batch edits per file, and inspect imports immediately after deleting code.
- Review `git diff` of every modified file before moving on. Leave zero `TODO`s, draft notes, or reasoning asides.
- Verify changes before finishing (on Windows run every `make` target natively, never through WSL's `C:\Windows\System32\bash.exe`):
  - Go changes: `make check-go` (plus `make go-test-race` for concurrency changes).
  - Frontend changes: `make check-frontend`. When a browser tool is available, also open `localhost:38080` (start the dev stack if stopped), try signing in with dev password `123`, and verify the rendered UI. Skip browser verification only if `123` does not work, and explicitly tell the user you could not verify it in the browser.
  - Workflow changes (`.github/`): `make check-actions`.
  - Cross-stack changes: `make check`.
  - Handler/wire-type changes: `make init`.
  - Request-path changes (`router`, `proxypool`, `virtual`, `luaplugin`, `api/v1`, `errors`): run `make restart` then `make e2e`. If the dev stack is stopped, start it with `make restart` and run `make e2e`; never skip e2e because the server is not running.
