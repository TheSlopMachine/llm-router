---
name: git-commit
description: Stage changes and create a Conventional Commits commit. Use ONLY when the user explicitly asks to commit changes or invokes git-commit.
---

# Git Commit

Create a Conventional Commits commit from the user's stated intent and current diff. Never auto-commit during other work without an explicit user request.

Target 2 tool calls in the common case (inspect, then stage + commit + verify), adding a 3rd call only to read an unfamiliar diff.

## Procedure

1. **Inspect in one command**:
   - Run `git status --short --branch && git diff --cached --stat && git diff --stat && git log --oneline -5`.
   - For a user-visible or behavioral `fix`, `feat`, or breaking (`!`) change, confirm `docs/CHANGELOG.md` covers the change (in the current diff or already in the top unreleased entry). If missing, update it following `release-workflow` before staging (or report the gap if committing pre-staged changes only).
   - Stop if no changes exist ("nothing to commit").
   - Stop and ask the user if on a detached HEAD (`HEAD (no branch)`), if unresolved conflict markers exist, or if unrelated changes are already staged in the index (never run `git reset`).
   - Skip reading the full diff if all target changes were authored or read in this session; otherwise read `git diff --cached` or `git diff -- <paths>` for unfamiliar files before composing the message.

2. **Compose Conventional Commits message** (`type(scope?): subject`):
   - Allowed `type`: `feat`, `fix`, `docs`, `style`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`, `revert`.
   - Omit `scope` unless obvious from the diff and recent `git log` (lowercase, no spaces).
   - `subject`: imperative mood, lowercase start, no trailing period, <= 72 chars. Summarize what and why, not file names.
   - Add `-m "<body>"` only when the subject is not self-sufficient.
   - Carry zero AI attribution (`Co-Authored-By`, `Generated with`, or similar trailers).

3. **Stage, commit, and verify in one command**:
   - Inspect every modified and untracked (`??`) path from step 1 before staging. Never stage `.env*`, secrets, credentials, SQLite database files, or unrelated changes. Use `git add -A` only when the user asked to commit everything and every path in `git status` was verified safe.
   - Run `git add -- <paths> && git commit -m "<subject>" && git status --short` (omit `git add` when target files are already staged; add `-m "<body>"` only when needed).
   - Never use `git commit -a`, `--no-verify`, `--amend`, `rebase`, `reset`, force-push, or `push` (pushing belongs to `release-workflow`).
   - If `git commit` fails (hooks, GPG, empty message), report the error verbatim and stop.
   - Report the commit hash and message (from `git commit` output) and any files left unstaged or untracked (from `git status --short`).
