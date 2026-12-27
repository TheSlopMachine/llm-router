# =============================================================================
# Makefile - llm-router dev tasks  (launcher for scripts/)
# =============================================================================

# Project .env supplies defaults when present.
# Command-line VAR=value wins over the file.
ifneq (,$(wildcard .env))
include .env
endif

VERSION    ?= dev
NO_SKIP    ?= 0
export NO_SKIP

PLATFORMS ?= windows/amd64 windows/386 windows/arm64 linux/amd64 linux/386 linux/arm64 linux/arm darwin/amd64 darwin/arm64 freebsd/amd64 freebsd/386 freebsd/arm64
BUILD_WORKERS ?=
BUILD_ASSETS_ONLY ?=
BUILD_SKIP_ASSETS ?=

HOST      ?= localhost
PORT      ?= 38080
ADMIN_PORT ?= 38082
SCOPE     ?= all
URL       ?= http://$(HOST):$(PORT)
LOG_LEVEL ?= info
DB_PATH   ?=
CACHE_PATH ?=
EVENTS_PATH ?=
EVENTS_RETENTION_DAYS ?=
LUA_POOL_BUCKET_SIZE ?=
LUA_STATE_MEMORY_LIMIT ?=
LUA_STATE_RETAINED_LIMIT ?=
LUA_PLUGIN_IDLE_MEMORY_LIMIT ?=
LUA_STATE_IDLE_TIMEOUT ?=
CONFIGURATION_FILE ?=
PID_FILE  ?=
PKG       ?= ./...
MUTATION_PKG ?=
MUTATION_DIFF ?=
MUTATION_DRY_RUN ?=
MUTATION_TEST_SELECTION ?=
MUTATION_THRESHOLD ?=
MUTATION_STATUSES ?=
MUTATION_DIFF_STATUSES ?=
MUTATION_MUTANT ?=
MUTATION_OUTPUT ?=
MUTATION_PLAN_OUTPUT ?=
MUTATION_SHARDS ?=
E2E_MODE  ?=
E2E_PLUGINS ?=
E2E_TARGETS ?=
E2E_SCENARIOS ?=
E2E_STORE_DIR ?=
E2E_ADMIN_URL ?=
E2E_PUBLIC_URL ?=
E2E_TIMEOUT ?=
HARNESS   ?=
HARNESS_SCENARIOS ?= all
HARNESS_PUBLIC_URL ?=
HARNESS_RUN_ROOT ?= ~/.cache/llm-router/harness
HARNESS_PHASE_TIMEOUT ?= 5m
PLUGINS   ?=
HARNESSES ?=
OUTPUT    ?=
DEBUG_MATRIX_TIMEOUT ?=
DEBUG_MATRIX_WORKERS ?=
DEBUG_MATRIX_MODEL_PICK ?=
DEBUG_MATRIX_PROBES ?=
DEBUG_MATRIX_DOCKER_HOST ?=
DEBUG_MATRIX_ADMIN_URL ?=
DEBUG_MATRIX_PUBLIC_URL ?=
AGY_VERSION ?=
CLAUDE_VERSION ?=
CODEX_VERSION ?=
OPENCODE_VERSION ?=
export HOST PORT ADMIN_PORT SCOPE URL VERSION PLATFORMS BUILD_WORKERS BUILD_ASSETS_ONLY BUILD_SKIP_ASSETS LOG_LEVEL DB_PATH CACHE_PATH EVENTS_PATH EVENTS_RETENTION_DAYS CONFIGURATION_FILE PID_FILE PKG
export LUA_POOL_BUCKET_SIZE LUA_STATE_MEMORY_LIMIT LUA_STATE_RETAINED_LIMIT LUA_PLUGIN_IDLE_MEMORY_LIMIT LUA_STATE_IDLE_TIMEOUT
export MUTATION_PKG MUTATION_DIFF MUTATION_DRY_RUN MUTATION_TEST_SELECTION MUTATION_THRESHOLD MUTATION_STATUSES MUTATION_DIFF_STATUSES MUTATION_MUTANT MUTATION_OUTPUT MUTATION_PLAN_OUTPUT MUTATION_SHARDS
export E2E_MODE E2E_PLUGINS E2E_TARGETS E2E_SCENARIOS E2E_STORE_DIR E2E_ADMIN_URL E2E_PUBLIC_URL E2E_TIMEOUT
export HARNESS HARNESS_SCENARIOS HARNESS_PUBLIC_URL HARNESS_RUN_ROOT HARNESS_PHASE_TIMEOUT
export PLUGINS HARNESSES OUTPUT DEBUG_MATRIX_TIMEOUT DEBUG_MATRIX_WORKERS DEBUG_MATRIX_MODEL_PICK DEBUG_MATRIX_PROBES DEBUG_MATRIX_DOCKER_HOST DEBUG_MATRIX_ADMIN_URL DEBUG_MATRIX_PUBLIC_URL
export AGY_VERSION CLAUDE_VERSION CODEX_VERSION OPENCODE_VERSION

BUN_MIN := 1.2
GO_MIN  := 1.27.1
BUN     := bun

.PHONY: help check-frontend-deps check-build-deps check-actions-deps check-publish-deps go-tidy go-fmt go-fmt-check init-agents init start stop restart status browser log log-frontend clean build platforms install publish go-vet go-test go-test-race mutation-test sql-policy-test check-frontend check-go check-actions check e2e upload-plugins harness-test debug-matrix

help:
	@cat scripts/help.txt

check-frontend-deps:
	@printf '[>] Checking frontend deps (bun >=$(BUN_MIN))...\n'
	@if ! command -v $(BUN) >/dev/null 2>&1; then printf '[FAIL] bun not found (requires >=$(BUN_MIN) https://bun.sh)\n' >&2; exit 1; fi
	@_bun_ver=$$($(BUN) --version 2>/dev/null | sed -E 's/^v//'); \
	 if [ -z "$$_bun_ver" ]; then printf '[FAIL] cannot parse bun version (%s)\n' "$$($(BUN) --version 2>/dev/null)" >&2; exit 1; fi; \
	 if [ "$$(printf '%s\n%s\n' "$$_bun_ver" "$(BUN_MIN)" | sort -V | head -n1)" != "$(BUN_MIN)" ]; then printf '[FAIL] bun >=$(BUN_MIN) required, found %s\n' "$$_bun_ver" >&2; exit 1; fi; \
	 printf '[OK] bun v%s\n' "$$_bun_ver"
	@printf '[OK] Frontend deps OK\n'

check-build-deps:
	@printf '[>] Checking build deps (bun >=$(BUN_MIN), go >=$(GO_MIN))...\n'
	@if ! command -v $(BUN) >/dev/null 2>&1; then printf '[FAIL] bun not found (requires >=$(BUN_MIN) https://bun.sh)\n' >&2; exit 1; fi
	@_bun_ver=$$($(BUN) --version 2>/dev/null | sed -E 's/^v//'); \
	 if [ -z "$$_bun_ver" ]; then printf '[FAIL] cannot parse bun version (%s)\n' "$$($(BUN) --version 2>/dev/null)" >&2; exit 1; fi; \
	 if [ "$$(printf '%s\n%s\n' "$$_bun_ver" "$(BUN_MIN)" | sort -V | head -n1)" != "$(BUN_MIN)" ]; then printf '[FAIL] bun >=$(BUN_MIN) required, found %s\n' "$$_bun_ver" >&2; exit 1; fi; \
	 printf '[OK] bun v%s\n' "$$_bun_ver"
	@if ! command -v go >/dev/null 2>&1; then printf '[FAIL] go not found (requires >=$(GO_MIN) https://go.dev/dl/)\n' >&2; exit 1; fi
	@_go_ver=$$(go version 2>/dev/null | awk '{print $$3}' | sed 's/^go//'); \
	 if [ -z "$$_go_ver" ]; then printf '[FAIL] cannot parse go version (%s)\n' "$$(go version 2>/dev/null)" >&2; exit 1; fi; \
	 if [ "$$(printf '%s\n%s\n' "$$_go_ver" "$(GO_MIN)" | sort -V | head -n1)" != "$(GO_MIN)" ]; then printf '[FAIL] go >=$(GO_MIN) required, found %s\n' "$$_go_ver" >&2; exit 1; fi; \
	 printf '[OK] go %s\n' "$$_go_ver"
	@printf '[OK] Build deps OK\n'

# actionlint skips shellcheck when it is missing, so a missing shellcheck
# would pass the lint silently.
check-actions-deps:
	@printf '[>] Checking workflow lint deps (shellcheck)...\n'
	@if ! command -v shellcheck >/dev/null 2>&1; then printf '[FAIL] shellcheck not found (https://github.com/koalaman/shellcheck#installing)\n' >&2; exit 1; fi
	@printf '[OK] shellcheck %s\n' "$$(shellcheck --version | sed -n 's/^version: //p')"

# publish asks GitHub whether CI passed on HEAD before it tags.
check-publish-deps:
	@printf '[>] Checking publish deps (gh, signed in)...\n'
	@if ! command -v gh >/dev/null 2>&1; then printf '[FAIL] gh not found (https://cli.github.com)\n' >&2; exit 1; fi
	@if ! gh auth status >/dev/null 2>&1; then printf '[FAIL] gh is not signed in: run gh auth login\n' >&2; exit 1; fi
	@printf '[OK] gh signed in\n'

go-tidy:
	@go mod tidy
	@cd scripts && GOWORK=off go mod tidy

go-fmt:
	@cd scripts && FMT_WRITE=1 GOWORK=off go run ./fmt

go-fmt-check:
	@cd scripts && GOWORK=off go run ./fmt

# Link .claude/skills -> ../.agents/skills (no Bun or network required).
init-agents:
	@cd scripts && GOWORK=off go run ./initagents

# Initialize dev dependencies, generated API artifacts, and .claude/skills -> ../.agents/skills.
init: init-agents check-frontend-deps
	@cd scripts && GOWORK=off go run ./init

ifeq ($(SCOPE),backend)
start:
	@cd scripts && GOWORK=off go run ./start
else
start: check-frontend-deps init
	@cd scripts && GOWORK=off go run ./start
endif

stop:
	@cd scripts && GOWORK=off go run ./stop

restart:
	@cd scripts && GOWORK=off go run ./restart

# E2E harness: run the request paths and dialogue scenarios against the
# running dev stack (no restart; run `make start` first, `make restart` after
# code changes). Runs the mock plugins by default; set E2E_MODE=live for
# real upstreams from the plugin store.
e2e:
	@cd scripts && GOWORK=off go run ./e2e

# Install every plugin in the store dir into the running dev stack with
# `llm-router plugin install --yes` from the dev binary (installed versions skip).
upload-plugins:
	@cd scripts && GOWORK=off go run ./uploadplugins

# Validate one CLI harness through the router against the running stack. HARNESS
# selects claude, codex or opencode. The harness-mock plugin must be uploaded first.
# CI-only: agents never run this (live CLIs, admin listener, long runtime).
harness-test:
	@cd scripts && GOWORK=off go run ./harness

# Run isolated Docker harness-router-plugin diagnostic matrix against the running
# stack and write Markdown reports to OUTPUT. Requires Docker, PLUGINS and OUTPUT.
debug-matrix:
	@cd scripts && GOWORK=off go run ./debugmatrix

status:
	@cd scripts && GOWORK=off go run ./status

log:
	@cd scripts && MSYS_NO_PATHCONV=1 GOWORK=off go run ./log

log-frontend:
	@cd scripts && GOWORK=off go run ./logfrontend

browser:
	@cd scripts && GOWORK=off go run ./browser

clean:
	@cd scripts && GOWORK=off go run ./stop
	@git clean -fdX -e .env -e .env.dev -e .env.local -e '*.sqlite*'

ifeq ($(BUILD_SKIP_ASSETS),1)
build:
	@cd scripts && GOWORK=off go run ./build
else
build: check-build-deps init
	@cd scripts && GOWORK=off go run ./build
endif

# Print PLATFORMS. The release workflow starts one build job per entry.
platforms:
	@echo $(PLATFORMS)

install: check-build-deps init
	@cd scripts && GOWORK=off go run ./install

# Publish cuts and pushes the next release tag (TYPE=fix|minor|major or
# VERSION=X.Y[.Z]). Tags are the source of truth. CI builds on tag push.
# Requires a clean tree with HEAD synced to origin/main and passed in CI.
publish: check-publish-deps
	@cd scripts && GOWORK=off go run ./publish

go-vet:
	@cd scripts && GOWORK=off go run ./vet

go-test:
	@cd scripts && GOWORK=off go run ./test

go-test-race:
	@cd scripts && GOWORK=off go run ./testrace

mutation-test:
	@cd scripts && GOWORK=off go run ./mutation

sql-policy-test:
	@cd scripts && GOWORK=off go run ./sqlpolicy

check-frontend: check-frontend-deps
	@cd scripts && GOWORK=off go run ./fcheck

# Run all Go checks across root and scripts modules (fmt, vet, sql-policy, tests).
check-go: go-fmt-check go-vet sql-policy-test go-test
	@cd scripts && GOWORK=off go test ./...

# Lint GitHub Actions workflows, run: scripts included, with the actionlint
# pinned in scripts/go.mod. No workflow runs Python, so pyflakes stays off.
check-actions: check-actions-deps
	@printf '[>] Linting GitHub Actions workflows...\n'
	@cd scripts && GOWORK=off go tool actionlint -shellcheck=shellcheck -pyflakes= ../.github/workflows/*.yml
	@printf '[OK] actionlint clean\n'

# Run all Go, workflow and frontend verification checks.
check: check-go check-actions check-frontend
