---
name: writing-docs
description: Documentation ownership, change propagation, comment standards, and anti-slop writing rules across docs, UI copy, CLI output, errors, logs, and comments. Use when writing or editing docs, README, comments, release notes, user-facing strings, PR descriptions, or removing AI-generated prose patterns.
---

# Writing and Documentation

Applies to every string surface: docs, README, comments, UI text, CLI help/output, error messages, logs, release notes, PR descriptions, and chat replies. For the full marker-and-fix stop list when auditing prose, read [references/slop-checklist.md](references/slop-checklist.md).

## Documentation ownership

Update docs in the same change as the code. Use present simple for current state and past simple for history.

| File | Owns | Never holds |
|---|---|---|
| [README.md](../../../README.md) | Product pitch, install, first run | Internals, flags covered by `help` |
| [docs/BACKEND.md](../../../docs/BACKEND.md) | Current code map and where changes go | History, plugin contract details |
| [docs/PLUGIN-API.md](../../../docs/PLUGIN-API.md) | Complete self-contained plugin reference | Version history, removed features |
| [docs/EVENT-KEYS.md](../../../docs/EVENT-KEYS.md) | Every event key, meaning, filter example | Message text templates |
| [docs/CHANGELOG.md](../../../docs/CHANGELOG.md) | Dated release entries in past simple | Current-state documentation |
| [scripts/README.md](../../../scripts/README.md), [scripts/help.txt](../../../scripts/help.txt) | Every script variable and make target | Implementation notes |

- New service, table, pipeline step, or change type: update `docs/BACKEND.md`.
- New, renamed, or removed event key: update `docs/EVENT-KEYS.md`.
- New make target or variable: update `scripts/help.txt` (verify with `make help`) and `scripts/README.md`.
- User-visible or behavioral fix, feature, or breaking change: update `docs/CHANGELOG.md` following `release-workflow`.
- `docs/PLUGIN-API.md` describes only the current contract; examples must match verbatim code shapes and run as written.
- Before finishing any doc edit, re-read the whole file and grep for stale identifiers, flags, or API names.

## Three failure modes to block

### 1. No grep-spraying or session-context leakage

When behavior changes, update only the single doc or section that owns that fact. Delete or simplify stale mentions elsewhere; never paste session-specific notes into every file a grep finds, and never narrate diffs (`"now also..."`) inside permanent docs.

- BAD: Updating 10 mentions across README, UI hints, and comments with `"Now also updates virtual models on import."`
- GOOD: One sentence in `docs/BACKEND.md`; unrelated mentions stay silent or drop stale claims.

### 2. No backend side effects in user-facing strings

User-facing text (UI, CLI, errors, README, release notes) answers only what this is, what to do, or what happened. Mechanics stay in `docs/BACKEND.md` or code comments. Omit doc paragraphs for constraints the binary enforces with a clear error; put irreversible warnings in one line at the point of action.

- BAD (UI): `"Refresh (also updates virtual models and clears cached capabilities)"`
- GOOD (UI): `"Refresh"`

### 3. No feature-cramming in titles and labels

Name the primary concept `A` rather than enumerating minor sub-details `B, C, D, E, F` in headings, titles, or labels. Chat replies to the developer may list all details; user-facing titles must not.

- BAD (UI/doc heading): `"Models with Auto-Sort, Capability Badges, Search, and Virtual Routing"`
- GOOD (UI/doc heading): `"Models"`

## Code comment standards

- Comment non-obvious invariants, ordering dependencies, concurrency rules, and external workarounds ("why", never "what").
- Never narrate obvious code (`// increment counter`), restate function names, or record session history (`// fixed bug where...`, `// previously returned nil`).
- Update or delete stale comments in the same change. Leave zero commented-out code or `TODO` notes.

## Epistemic honesty

Classify every substantive claim as one of four types:

1. From data or code you read: state plainly, no hedging.
2. Computed on an assumption: state the assumption in the same sentence.
3. Judgment: mark as an assessment and give the basis, or cut it.
4. Gap: state what is missing once, calmly.

Never invent specifics, numbers, examples, or baselines for liveliness. Every rating or threshold needs a named baseline or must be cut. Hedge once on the actual limitation instead of smearing qualifiers across every sentence.

## Anti-slop mechanics and prose

- One idea per sentence. Short sentences. Do not chain clauses with dashes, semicolons, or parentheses.
- No em dashes (U+2014). Use ASCII only (`-`, `...`). Keep consistent straight quotes.
- Sentence case in headings (except UI titles/buttons following `web/src/lib/i18n/README.md`). Bold only where a reader would get lost without it.
- Do not turn connected prose under four points into bold-label bullet lists (`**Item**: ...`).
- Never end with a "Conclusion", "In summary", or "Overall" recap section, or a paragraph-closing sentence that explains what the paragraph just said. End where substance ends.
- Strip all filler ("It is worth noting", "In order to", "basically", "simply", "comprehensive", "robust"), synonym chains, vague attributions ("experts note"), copula avoidance ("serves as" -> "is"), synonym cycling (repeat the real noun), mechanical connectives ("Additionally,", "Moreover,"), fake casualness ("Here's the thing:"), and casual slang (`blow up`, `wire`, `sweep`, `spin up`, `juice`, `nuke`, `hack`, `magic`).
- Avoid "clean slop" uniformity in longer prose and PR descriptions: allow at most one aphoristic one-liner per text, drop "That's not X. That's Y." frames, vary sentence lengths, and leave open questions open instead of wrapping with a bow. (Structured specs, tables, and runbooks stay uniform.)
