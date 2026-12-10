# Anti-Slop Checklist and Stop Lists

Run this check when editing docs, README copy, or long prose. Keep one plain question in mind for every flagged hit: what concrete fact is being stated here? If none, delete the phrase rather than paraphrasing it.

## Repo-banned words and habits

- Filler: `It's worth noting`, `Please note`, `Note that`, `In order to`, `As you can see`, `basically`, `simply`, `High-level description:`, `comprehensive`, `robust`.
- Casual or vague slang (code, comments, commits, logs, docs): `blow up`, `wire`, `sweep`, `spin up`, `juice`, `nuke`, `hack`, `magic`.
- Formatting: no em dashes (U+2014), no curly quotes mixed with straight quotes, no title-case prose headings, no emoji in technical docs, no `---` horizontal rules before headings, no leaked chat debris or `[TODO]` placeholders.

## Rhetorical patterns to cut

| Category | Markers | Fix |
|---|---|---|
| Inflated significance | `stands as a testament`, `plays a vital/key role`, `underscores importance`, `pivotal moment`, `cannot be overstated` | Replace with numbers, dates, or direct consequences; delete if no fact exists |
| Promotional tone | `boasts a`, `rich history`, `cutting-edge`, `seamlessly`, `effortlessly`, `wide range of` | Neutral concrete statement |
| Negative parallelisms | `not just X, but Y`, `It's not X, it's Y`, `prioritizing X rather than Y` | State Y directly with evidence; omit X |
| Forced rule of three | `fast, simple, and reliable`; `plan, track, and analyze` | Pick the exact items that actually exist |
| Superficial `-ing` analysis | `..., highlighting/ensuring/reflecting/showcasing ...` | Split into two sentences: fact, then concrete consequence (or cut) |
| Vague attributions | `experts argue`, `observers note`, `widely regarded as` | Name the exact source, file, or test, or drop the claim |
| Didactic disclaimers | `it's important/crucial to note`, `keep in mind that` | Delete the opener, keep the fact |
| AI vocabulary clusters | `delve`, `tapestry`, `landscape` (abstract), `intricate`, `meticulous`, `garner`, `bolster`, `foster`, `interplay`, `underscore` | Use plain words (`explore`, `detailed`, `support`, `show`) |
| Copula avoidance | `serves as`, `stands as`, `marks`, `features`, `refers to` (in definitions) | Use `is`, `are`, `has` |
| Synonym cycling | Rotating labels (`the gateway`, `the routing layer`, `the proxy service`) | Repeat the exact noun or use a clear pronoun |
| Mechanical connectives | Sentence-initial `Additionally,`, `Moreover,`, `Furthermore,`, `Consequently,`, `When it comes to` | Use `and`, `but`, `so`, or start with the next thought |
| Fake casualness | `Honestly,`, `Here's the thing:`, `Let's be real`, `Spoiler:` | Delete and state the thought plainly |
| Self-summary / wrap-up | `In summary`, `Overall`, `Despite these challenges...`, closing moral | Delete; end on the last real fact or next action |
| Empty merisms | `from startups to enterprises`, `from concept to launch` | Name the actual supported targets |
| Overgeneralized sourcing | Pluralizing one example into `reviewers note` or `multiple cases` | State the exact count |
| Clean slop | Paragraph-closing aphorisms, `That's not X. That's Y.`, clipped fragment pairs, uniform confidence | Keep at most one punchy close; flatten the rest; leave slack where appropriate |

## Portable phrase check

Run on markdown or prose files before finishing (works with standard POSIX `grep -E`; `make go-test PKG=scripts/shared` checks U+2014 em dashes and skill links automatically):

```bash
grep -nE 'not just|not only|important to note|worth noting|Additionally,|Moreover|Furthermore|delve|tapestry|testament|serves as|stands as|boasts|In summary|Overall,|That\.s not |Here\.s the thing|spin up|blow up|nuke|magic' <file>
```

## Final audit

1. Every concrete detail traces to code, tool output, or user input.
2. Every threshold or norm cites its baseline.
3. No paragraph ends by restating itself.
4. No stale symbol names, flags, or removed APIs remain (grep to verify).
5. Titles and UI labels name the primary concept without cramming minor details or backend side effects.
6. Endings check: no closing bow where substance has already ended.
