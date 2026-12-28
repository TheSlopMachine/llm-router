---
name: runtime-debugging
description: Dev stack troubleshooting, structured event log queries, /v1 error triage, and black-box e2e testing. Use when inspecting the running stack, querying make log, calling /v1, or running make e2e.
---

# Runtime Debugging and E2E Testing

Event metadata filter keys are listed in [docs/EVENT-KEYS.md](../../../docs/EVENT-KEYS.md). Error mappings live in `internal/errors` (`errors.ToAPIError`).

## Closed debug loop

Follow this order: state and logs, then direct reproduction, then fix, restart, and e2e.

1. Check stack state and recent logs together: `make status && make log EVENTS_LIMIT=100` (add `EVENT_FILTERS="..."` for targeted triage).
2. Send one direct HTTP request per affected path.
3. Fix the code, then restart and run scoped e2e in one pass: `make restart && make e2e` (mock plugins), or `make restart && make e2e E2E_MODE=live E2E_PLUGINS=<name>` for a store plugin.
4. Repeat the direct HTTP checks on the restarted stack.

## Dev listeners and auth

- Public listener (`HOST:PORT`, default `localhost:38080`): Vite serves the SPA and proxies `/api`, `/v1`, `/v1beta`, and `/v1internal` to the backend on `HOST:38081`. `/v1` requires `Authorization: Bearer <token>` and `/api/llm-router/*` requires a session cookie; a `401` without them is expected. The dev dashboard password is `123` (a fresh dev database prints its generated password once). When verifying the UI with a browser tool, try `123` first; skip browser verification only if `123` fails, and explicitly tell the user you could not verify it.
- Admin listener (`127.0.0.1:ADMIN_PORT`, default `38082`): loopback JSON API only, no auth required. Never enable `ADMIN_PORT` outside local dev.
- Development builds serve `net/http/pprof` on the admin listener (`127.0.0.1:38082`). The public listener and Vite do not. Release builds do not register it. Heap: `GET /debug/pprof/heap?gc=1`. Goroutine dumps: `GET /debug/pprof/goroutine?debug=1` and `debug=2`.
- When runtime facts require the human's own instance, ask for exact commands and outputs (for example: "Please run `make status` and `make log LINES=200`, and paste both outputs.").

## Event logs (`make log`)

- Filter natively using metadata keys in `docs/EVENT-KEYS.md`: `make log EVENT_FILTERS="code=rate_limit" EVENTS_LIMIT=500`.
- Never pipe `make log` into `grep`. Message text is not filterable via `EVENT_FILTERS`; use `/api/events` directly when needed.
- Entries below `LOG_LEVEL` never persist, so missing `debug` lines on an `info` stack prove nothing.

## `/v1` failure codes

- Wrong provider: `provider_not_found`
- Disabled or missing model: `model_not_found`
- No usable credential: `no_credential`, `credential_not_allowed`
- Upstream failure: `upstream_error`, `timeout`, `rate_limit`, `payment_required`

## Black-box e2e suite (`make e2e`)

- `make e2e` targets the running stack and never restarts it. Run `make restart` after code edits before running e2e.
- `make e2e` runs the mock plugins in `test/e2e/plugins/` by default. `E2E_MODE=live` runs store plugins against real upstreams.
- In live mode, accounts come from the dev database, never env. Missing credentials skip a plugin rather than failing it.
- Model matrix policy: `quota_exceeded`, `payment_required`, `rate_limit`, `not_found`, and `model_unavailable` fall through to the next model; `invalid_request_error` fails the check, since the router may have built a bad request; `auth_error` fails only when all credentials fail; exhaustion skips with a reason.
- Streams assert chunk delivery and `[DONE]` / `message_stop` terminators, dashboard chat asserts non-empty `choices`, and unary calls assert non-empty content.
- Diagnose failures from debug logs: `make e2e E2E_MODE=live E2E_PLUGINS=<name> LOG_LEVEL=debug`.
- If e2e fails after your change, reproduce on a clean baseline first (scoped run, temporary `git stash` on a clean tree, or separate worktree) before fixing.
