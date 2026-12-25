---
name: frontend-svelte
description: Svelte 5 runes, FUI design system, visual consistency, layout spacing, state, and i18n rules for the llm-router SPA. Use when creating, editing, or reviewing files under web/.
---

# Frontend Svelte

Frontend layout and module map live in [docs/BACKEND.md](../../../docs/BACKEND.md). Complete i18n key rules live in [web/src/lib/i18n/README.md](../../../web/src/lib/i18n/README.md).

`web/` is a client-only Svelte 5 + Vite SPA built on `@fuckyouryan/fui`. Never add SSR, SvelteKit, `if (browser)` guards, `hydratable`, or experimental async features.

## Visual consistency and UX restraint

- Inspect clean sibling cards before designing a view (for Settings: `AppearanceCard`, `CalendarCard`, `BudgetsCard`, `UpdateCard`, `DataCard`, `DockerCard`). Match their hierarchy, label scale, action placement, loading/empty states, `confirmAt` usage, and error banners.
- **Two layout levels (never mix them)**:
  - Top-level page regions use `Header` -> `Section` -> `Card`/`List`/`Table`. Use `Section` `count` only when the number is actionable (like pending updates), never as decoration.
  - Groups inside a `Card` (such as Settings cards) use `Form` -> `Field` with small field labels and controls left-aligned directly under each label. Never nest `Section` or collapsible `Card` inside another `Card`, and never stack extra subtitles under a heading.
- **Keep one item's status and actions together**: Put an item's status `Chip` in `ListRow` `accessories` and all of its actions together in `ListRow` `trailing`. Never scatter status in one corner and actions in another.
- **Zero filler copy**: Headings, field labels, and buttons name the single primary concept (`Backup`, `Cache`, `Clear Cache`), never a feature checklist (`"Models with Search and Auto-Sort"`). Never add explanatory sentences beside self-explanatory labels and buttons (`"Save or restore..."`, `"Remove cached..."`, `"Use this page to..."`), and never add filler text just to push a button to the right edge.
- **No leaked mechanics**: Never explain backend side effects in UI labels or hints (`"Refresh"`, never `"Refresh also resyncs virtual models"`), unless warning about an irreversible action inside a confirmation dialog.
- Never mask broken backend `null` contracts with `??` or `?.` chains. Fix the backend response shape instead.
- Code comments explain why (non-obvious state lifetimes, DOM invariants), never what the markup or runes obviously do.

## Svelte 5 reactivity

- Use `$state` only for reactive values; use `$state.raw` for large reassigned-only payloads such as API responses.
- Use `$derived` or `$derived.by` for computed values instead of `$effect`. Deriveds are writable and re-evaluate when dependencies change. Treat `$props()` as reactive and derive from them with `$derived`.
- Never write to a `$state` variable inside an `$effect` that reads it, directly or through a helper. Guard flags and `untrack()` do not fix this. Never stack a second guarded `$effect` to stabilize the first. Re-check every touched `$effect` before finishing a `.svelte` edit.

```svelte
<!-- DON'T: reading and writing state inside $effect -->
$effect(() => {
  if (types.length && !typeKey) {
    untrack(() => { typeKey = types[0] })
  }
})

<!-- DO: derive computed values -->
let typeKey = $derived(types[0] ?? '')

<!-- DO: set one-time defaults when data arrives (or use createListResource) -->
onMount(async () => {
  types = await fetchTypes()
  if (types.length) typeKey = types[0]
})

<!-- DO: notify parent by listing dependencies explicitly and untracking only the callout -->
$effect(() => {
  void a; void b; void c
  untrack(() => notifyParent(a, b, c))
})
```

- Replace `$effect` escape hatches with the native tool: `{@attach ...}` for DOM or third-party library lifecycles (instead of `use:action`), event handlers or function bindings for user actions, `createSubscriber` for external event sources, and `$inspect` or `$inspect.trace(label)` for debugging.
- Use modern Svelte 5 syntax only: `onclick={...}`, `<svelte:window>` / `<svelte:document>` for global listeners, `{#snippet}` / `{@render}`, keyed `{#each items as item (item.id)}` with unique IDs (never index; avoid destructuring items that are mutated), `<DynamicComponent>`, `style:--token={value}`, `createContext` instead of `setContext`/`getContext`, `$state` classes instead of stores, and clsx-style `class` arrays/objects instead of `class:`. Avoid `#key` just to rerun `<script>` setup.

## UI patterns and FUI first

Use `@fuckyouryan/fui` parts before writing custom markup or CSS:

| Need | Use |
|---|---|
| Loading content | `Table loading` or `List loading` to keep shape; `ProgressView` when shapeless; never "Loading..." text |
| Confirm destructive or costly action | `confirmAt(anchor, { title, run })` at the clicked control |
| Delete a row or card | `DeleteButton` |
| Row with glyph, title, subtitle, status, trailing actions | `ListRow` inside `List` |
| Top-level page section (not inside `Card`) | `Section` |
| Sub-groups and labelled controls inside `Card` | `Form`, `FormRow`, `Field` |
| Status with glyph | `Label` |
| Described single choice | `ChoiceList` |
| Bulk actions over picked rows | `SelectionBar` |
| Coloured state or legend mark | `StatusDot` |
| Relative timestamp | `RelativeTime` inside `Text` |

- Adding an item to a list opens a modal (`openFormModal`) with only an Add button on the page. Never place an inline form under a list.
- Action alignment depends on where the action lives:
  - Right-align slot-owned actions (`Header primary`, `Section actions`, `Card` `footer`, `ListRow trailing`).
  - Left-align controls inside a `Field` directly under their `Field` label (including button groups like `Import`/`Export` or `Clear Cache`). Never push `Field` buttons to the right edge with a `<Text grow>` spacer.
- Put picker item counts in the option `badge`, never in the label text.
- Use `TextField secure` for masked non-login fields so browsers do not autofill. Only the login form uses `type="password"`.
- Generic reusable UI primitives belong in FUI. Components that know `llm-router` domain types stay in `web/src/components/domain/` or the page's `components/` folder.

## Changing FUI

The router builds from published FUI, never from a local checkout or manual edits inside `web/node_modules/@fuckyouryan/fui`. A FUI change requires both steps (this has standing approval; do not wait to be asked):

1. In the FUI repository: commit, push `main`, and run `./publish.sh` so `latest` moves remotely.
2. In `web/`: run `bun update @fuckyouryan/fui` so `web/bun.lock` pins the pushed commit, then run `make init NO_SKIP=1` and `make check-frontend`.

Report the new FUI version and pinned commit in your final message.

## Motion, typography, and layout

- Animate screen changes through FUI only: `Swap key={value}`, `TabPanel active`, `transition:reveal`, and keyed `animate:move`. FUI widgets (`Modal`, `Section`, `Card`, `Table`, `List`, `Banner`, `Toasts`, drawer) animate themselves.
- Never import `svelte/transition`, add custom `@keyframes`, or write duration literals. CSS transitions use `--fui-dur-*` and stop under `prefers-reduced-motion`.
- Render text via `Text` (`variant`, or `size` from `xs` to `2xl` and `weight`). Never write `font-size`, `font-weight`, or numeric `size`.
- FUI owns spacing (`spacing="tight|default|group|section|none"`, `padding`). `make check-frontend` rejects `gap=`, `pad=`, `padX=`, `padY=`, `truncate`, `lines=`, `break`, `--fui-space-*`, and numeric `padding`/`margin`/`gap` CSS literals. Fix wrong default spacing in FUI, not on the page.
- Control sizes come from the container (`controlSize`). Layout dimensions go through FUI props (`width`, `maxWidth`) or `--app-*` tokens in `web/src/app.css`.
- Keep styles scoped. `:global` may appear only under a component's own class (`.wrap :global(.cell)`), never bare.

## State, errors, and i18n

- Store browser preferences with `Persisted` from `web/src/lib/persisted.svelte.ts`. Never call `localStorage` directly.
- Branch on dashboard errors using `errorCode(e)` from `web/src/lib/errors.ts`, never on error message text.
- Show failed loads with a `Banner` in the affected section, and failed actions with `toast.error`. Both display `getErrorMessage(e)`.
- UI text uses `t`, `tx`, `n`, and `tb` from `web/src/lib/i18n.svelte`. Add or delete keys together across `web/src/lib/i18n/types.ts`, `en.ts`, and `ru.ts`. Never pass raw English or dynamic strings to `t`, and always format counts with `n()` for Russian pluralization. Use ASCII only (`...`, `-`).

## Verification

- Run `make check-frontend` after every frontend change.
- When a browser tool is available, open `localhost:38080` (start the dev stack if stopped), try signing in with dev password `123`, and visually verify the changed views against sibling cards instead of trusting `svelte-check` alone. Skip browser verification only if `123` does not work, and explicitly report to the user that you could not verify the UI in the browser.
