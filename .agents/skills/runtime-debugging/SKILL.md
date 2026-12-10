---
name: runtime-debugging
description: Dev stack troubleshooting, structured event log queries, /v1 error triage, and black-box smoke testing. Use when inspecting the running stack, querying make log, calling /v1, or running make smoke-test.
---

# Runtime Debugging and Smoke Testing

Event metadata filter keys are listed in [docs/EVENT-KEYS.md](../../../docs/EVENT-KEYS.md). Error mappings live in `internal/errors` (`errors.ToAPIError`).

## Closed debug loop

Follow this order: state and logs, then direct reproduction, then fix, restart, and smoke.

1. Check stack state and recent logs together: `make status && make log EVENTS_LIMIT=100` (add `EVENT_FILTERS="..."` for targeted triage).
2. Send one direct HTTP request per affected path.
3. Fix the code, then restart and run scoped smoke in one pass: `make restart && make smoke-test SMOKE_PLUGINS=<name>`.
4. Repeat the direct HTTP checks on the restarted stack.

## Dev listeners and auth

- Public listener (`HOST:PORT`, default `localhost:38080`): Vite serves the SPA and proxies `/api`, `/v1`, `/v1beta`, and `/v1internal` to the backend on `HOST:38081`. `/v1` requires `Authorization: Bearer <token>` and `/api/llm-router/*` requires a session cookie; a `401` without them is expected. A fresh dev database prints its generated password once.
- Admin listener (`127.0.0.1:ADMIN_PORT`, default `38082`): loopback JSON API only, no auth required. Never enable `ADMIN_PORT` outside local dev.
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

## Black-box smoke harness (`make smoke-test`)

- `make smoke-test` targets the running stack via the admin listener and never restarts it. Run `make restart` after code edits before running smoke.
- Accounts come from the dev database, never env. Missing credentials skip a plugin rather than failing it.
- Model matrix policy: `quota`, `payment`, `rate`, `not_found`, and `invalid_request` advance to the next model; `auth` fails the plugin; exhaustion skips with a reason.
- Streams assert chunk delivery, dashboard chat asserts non-empty `choices`, and unary calls assert non-empty content. A unary-only failure with passing streams indicates empty upstream text.
- Diagnose failures from debug logs: `make smoke-test SMOKE_PLUGINS=<name> LOG_LEVEL=debug`.
- If smoke fails after your change, reproduce on a clean baseline first (scoped run, temporary `git stash` on a clean tree, or separate worktree) before fixing.
