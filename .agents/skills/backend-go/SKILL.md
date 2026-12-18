---
name: backend-go
description: Go backend, SQLite/GORM, migrations, API contracts, and Go test rules for llm-router. Use when creating or modifying Go code under cmd/, internal/, providers/, or scripts/.
---

# Backend Go

Code map, request flow, and error-code rules live in [docs/BACKEND.md](../../../docs/BACKEND.md). Event log keys live in [docs/EVENT-KEYS.md](../../../docs/EVENT-KEYS.md). Change the shallowest layer that owns the behavior.

## Architecture and layering

- Handlers (`internal/dashboard`, `internal/api/v1`) only parse input, enforce auth/scope, call one domain service method, and render responses. Never place business rules or direct SQL queries in handlers.
- Services (`internal/services/*`) own domain rules and transaction boundaries.
- `internal/repository` owns typed SQLite queries. Reuse existing domain/repository helpers before writing new ones.

## Transactions and SQLite

- One public domain method owns one GORM transaction (`Handle.Transaction`). Never nest transactions across callee layers.
- Use typed GORM conditions only. Raw SQL outside the maintenance allowlist fails `make sql-policy-test`.
- Persisted derived values are frozen. Changing a stored function's output semantics requires a numbered migration and a stability test.
- Migrate stored shapes explicitly via numbered migrations in the owning registry (`RegistryDatabase`, `RegistryCache`, `RegistryEvents`). Never reuse version numbers. `Up` is forward-only, and history goes to `schema_migrations`.

## Concurrency, contracts, and errors

- Synchronize shared state explicitly, honor `ctx.Done()`, and never leave orphaned goroutines.
- Fix data contracts where data is born, never in the frontend or at display time. Schema-promised arrays and objects must never serialize as `null` (return `[]` or `{}`).
- Define sentinel errors in `internal/errors` and match with `errors.Is` or `errors.As`. Never match errors by string.
- Wrap returned errors with `%w` and lowercase unpunctuated full-word context. Never silently discard non-cleanup errors.
- Dashboard errors the UI branches on must follow the `docs/BACKEND.md` procedure for dashboard error codes.
- After changing dashboard handlers or wire types, run `make init` to regenerate `web/openapi.yaml` and `web/src/lib/generated/api-types.ts`. Never hand-edit generated files.

## Logging, naming, and comments

- Event keys must be `snake_case` full words registered in `docs/EVENT-KEYS.md`. Never interpolate machine data into log message text.
- `scripts/` is a separate Go module (`scripts/go.mod`) invoked with `GOWORK=off`. Never import `scripts/` from the root module and never add it to `go.work`.
- Names must not lie. Rename symbols when their meaning changes. Use full words in all new and modified identifiers (see `AGENTS.md`).
- Comment only non-obvious invariants, ordering, concurrency rules, or external constraints; exported Go doc comments start with the symbol name when needed. Never narrate obvious code or session history (`// added for...`), and never leave dead or commented-out code.

## Verification

- Run `make check-go` (runs `go-fmt-check`, `go-vet`, `sql-policy-test`, root `go-test`, and `scripts/` tests in one pass).
- Iterate on one package with `make go-test PKG=./internal/...` or `make go-vet PKG=./internal/...`, then finish with `make check-go`.
- Concurrency changes: also run `make go-test-race`.
- Request-path changes (`router`, `proxypool`, `virtual`, `luaplugin`, `api/v1`, `errors`): run `make restart && make e2e`. If the dev stack is stopped, start it with `make restart` and run `make e2e`; never skip e2e because the server is not running.
- Ship tests for runtime-only risks in the same change (for example, route changes plus `mux_test.go`).
