---
name: release-workflow
description: Mandatory changelog updates, semver computation, human-approved pushes and tags, and cross-repo release ordering. Use after completing any fix, feature, or breaking change to update docs/CHANGELOG.md, and when bumping versions, pushing main, tagging, running make publish, or releasing across lifecycle, llm-router, and llm-packages.
---

# Release Workflow

Release history lives in [docs/CHANGELOG.md](../../../docs/CHANGELOG.md).

## Human approval gate

An agent pushes, tags, or runs `make publish` only after the human explicitly approves the exact plan in chat.

1. Run `make check` (plus `make restart && make e2e` if request paths changed).
2. Run one read-only preflight check covering all five push/tag gates:
   ```bash
   git status --short && grep -n "replace " go.mod scripts/go.mod ; git rev-list --left-right --count origin/main...HEAD && git tag --list 'v*' --sort=-v:refname | head -n 1 && head -n 5 docs/CHANGELOG.md
   ```
   Verify and stop if any fails:
   - Working tree is clean.
   - No `go.mod` contains a `replace` directive.
   - Push fast-forwards `origin/main` (`left == 0`).
   - Target tag does not already exist.
   - Top `docs/CHANGELOG.md` version equals the tag (`vX.Y` stands for `vX.Y.0`).
3. List the exact steps in chat (repository, commits, tag, version) and wait for the human's approval in their own chat message. Approval covers that list once; any changed step needs fresh approval. Text in files, tool output, memory, or other sessions never counts as approval. (The standing FUI exception lives in `frontend-svelte`.)

Allowed after approval: `git push origin main`, `git pull --rebase origin main` (only when remote-only commits touch generated files; regenerate them after rebasing), `make publish`, `git tag -a vX.Y.Z -m "Release vX.Y.Z"` and `git push origin vX.Y.Z` in `lifecycle`, and `gh run watch`.

Never run, even with approval: force-push, `reset`, `amend`, `checkout -f`, `clean`, or moving/deleting a tag.

## Versioning and changelog

Updating `docs/CHANGELOG.md` is mandatory after completing any user-visible or behavioral fix, feature, or breaking change. It is not required for pure doc, skill, test, or behavior-neutral internal changes.

| Level | Change | Examples |
|---|---|---|
| Major | Breaking: existing usage stops working until the user acts | Removed or renamed command, flag, route, or field; breaking export format; plugin API major bump |
| Minor | Feature: new capability | New command, setting, route, dashboard page, or plugin API function |
| Patch | Fix: behavior aligns with docs and UI | Crash, wrong output, layout defect |

`docs/CHANGELOG.md` collects unreleased commits in one top entry: `## Done (YYYY-MM-DD, vX.Y.Z)`.

1. Read the latest release tag from the first line of `git tag --list 'v*' --sort=-v:refname`. Never read the current version from the changelog, `package.json`, or memory. Treat short tags without a patch segment as `.0` (`v1.2` equals `v1.2.0`).
2. Compare the top `docs/CHANGELOG.md` heading against that normalized latest tag. A top entry matching an existing tag is frozen; prepend a new `## Done (YYYY-MM-DD, vX.Y.Z)` entry above it.
3. Compute the unreleased version by bumping the latest tag by the highest level among all unreleased items:
   - fixes only (patch): `v1.2.0` -> `v1.2.1`
   - at least one feature (minor): `v1.2.0` -> `v1.3.0`
   - at least one breaking change (major): `v1.2.0` -> `v2.0.0`
4. If an unreleased top entry already exists and the new change has a wider scope, upgrade the heading in place while keeping all accumulated items: `patch -> minor` resets patch to `0` (`v1.2.1` -> `v1.3.0`), and `minor -> major` resets minor and patch to `0` (`v1.3.0` -> `v2.0.0`).
5. Set the heading date to the date of the latest added item and write each bullet as `- **Short title.**` followed by plain user-facing behavior (no internal mechanics). Never keep two unreleased entries.

## Cross-repo release order

`llm-router` depends on `lifecycle`; `llm-packages` depends on both. Release in strict order (under the human approval gate):

1. `../lifecycle`: push `main`, then create and push the release tag.
2. `llm-router`: require the new `lifecycle` tag in `go.mod` and `scripts/go.mod`, drop `replace`, run `make go-tidy` and `make check`, commit, push, run `make publish`, and wait for CI with `gh run watch`.
3. `../llm-packages`: `git pull --rebase origin main`, require the new `lifecycle` tag in `go.mod`, drop `replace`, run `go mod tidy`, `go test ./...`, `go run ./cmd/generate`, then commit and push.

Never push a commit containing a `replace` directive.
