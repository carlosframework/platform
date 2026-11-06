# CARLOS Platform docs site: plan index

**Spec:** `docs/superpowers/specs/2026-11-06-docs-site-design.md` (approved by
Paul 2026-11-06).

The spec is several projects in one: site foundations, the Start here
content, the tutorials (each with its own example app), the guides, and the
CLI reference. Each plan below produces something shippable on its own.

Plans 1 and 2 are written in full (Plan 1 done 2026-11-06). Paul reviews a clickable mockup at the end of
its Task 1, and that review decides the layouts the later plans build. Each
later plan is written when the one before it lands, from the spec plus the
mockup review notes (`docs/superpowers/notes/2026-11-06-docs-mockup-review.md`,
written in Plan 1 Task 1).

| Plan | Scope | Spec sections | Depends on |
|---|---|---|---|
| 1. Mockup and foundations | the clickable mockup; the website's JavaScript rule (D4); the docs sync as its own release step | §4, D4, §11 steps 2 and 7 (rule) | nothing |
| 2. Structure and components | the new nav and section structure in `docs/site/nav.json` and the website templates; today's pages moved into it with redirects; the diagram and step-through components; search | §5, §4 (diagrams), §9 (links) | Plan 1 mockup review |
| 3. CLI reference | one page per command group; usage and flags generated from the CLI's own FlagSets; the flags gate; anchors and redirects for every heading the changelog links | §7 (CLI), §9 | Plan 2 |
| 4. Start here | Why CARLOS, How it works (system map + four step-throughs), Security and why, the feature tour; full copy review with Paul (D8) | §5.1, D2, D3, D8 | Plan 2 |
| 5. Launch tutorials, first wave | T1 quickstart (with the D9 fork), T7 install (from the website's self-host page), T8 when things go wrong; their example apps and drift tests | §6 | Plans 2 and 4 |
| 6. Launch tutorials, second wave | T2 per-customer SaaS, T4 static site, T5 one-off prospect site, T6 project manager dashboard; revise T3 Rails | §6 | Plan 5 |
| 7. Guides | one guide or reference entry for every feature area in §8 not covered by Plans 3 to 6; the page-to-place audit of §5 closed | §5.3, §8 | Plan 3 |

The API reference fills in from the public v1 API project, which has its own
design (D5).
