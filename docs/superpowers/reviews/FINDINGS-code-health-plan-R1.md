Reviewed round 1 at `7977edd904c8dcabfccc2fdda5a417d6b295db5e`, against local baseline `c4b44c34`. No files changed; no builds, tests, or subagents run. Discussion #1123 was inaccessible because network access is blocked, so its reports and external issue claims remain unverified.

1. **P1 — Part 2: the ratchet does not protect gains across merges or record regeneration.**  
   **Invariant: an accepted baseline cannot increase, and merged code must match it.**

   [Plan lines 99–108](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:99) specify comparison against the branch’s own record and a command that rewrites it. They specify neither comparison with an accepted baseline nor integration handling.

   Two branches can each remove a different sleep, changing the same record from 100 to 99. Both pass independently. Git can merge their identical record edits without conflict, leaving 98 sleeps against a record of 99: the required decrease check then fails on main. The repository explicitly gates the branch tip and checks main afterward ([AGENTS.md:185](/home/paulca/amadan.net/carlos/platform-code-health-plan/AGENTS.md:185)). Separately, rewriting the record upward would satisfy the described equality check.

   **Fix:** define a lower-only update command, reject unauthorized baseline increases against the accepted base, and specify how combined changes are regenerated and gated before landing. Include the two-independent-decreases scenario in the ratchet’s acceptance checks.

2. **P2 — Part 2: aggregate counts cannot enforce the proposed rules for new code.**  
   **Invariant: removing an old offence must not authorize a new one.**

   The record is per metric/package ([plan:101](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:101)), while the rules prohibit new CLI fatalities and new test sleeps ([plan:141](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:141)). Removing one old call and adding one elsewhere passes the count check. Counts alone also cannot identify the “new offences” promised at line 105.

   Package splits create another problem: existing sleeps transferred into a new package become new offences there, despite no increase overall. Allowing unrestricted initial records would instead permit evasion.

   **Fix:** distinguish aggregate trend metrics from site-level prohibitions. Record grandfathered sites where “no new ones” is intended, and define reviewed identity transfers for moves, renames and package splits without increasing the inherited allowance.

3. **P2 — Part 2: the database metric lacks a reliable measurement boundary.**  
   **Invariant: the metric follows database operations, regardless of receiver spelling or package placement.**

   [Plan:117](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:117) names `db.Query`/`QueryRow`/`Exec`. Existing calls also use `tx` and a `sqlQueryer` interface: [billingpayments_store.go:72](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/billingpayments_store.go:72), [line 88](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/billingpayments_store.go:88), and [line 176](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/billingpayments_store.go:176). `Begin()` at line 170 is another context-free database operation.

   A receiver-name scan misses these; an unrestricted selector-name scan counts unrelated APIs. Limiting coverage to `internal/console` also makes the proposed `consoledb` extraction appear to fix calls merely by moving them.

   **Fix:** define the database types/interfaces and operations covered, including transaction acquisition. Use type information or a documented conservative syntax rule with fixtures covering these existing forms. Carry coverage into extracted packages. Specify import-alias handling, build-tag coverage and generated/fixture exclusions for the scanner generally.

4. **P2 — Batch ordering: request cancellation is unnecessarily behind structural work.**  
   **Invariant: operational fixes should not wait for unrelated dependency cleanup.**

   [Plan:75–87](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:75) puts console request contexts after the census extension and two package extractions. The current connection limit is indeed one ([store.go:122](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/store.go:122)); request handlers call store methods without passing their request context ([oppeople.go:102](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/oppeople.go:102), [line 127](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/oppeople.go:127)). Those paths can be improved in place.

   Batch 3 also contains existing unbounded production calls—[upstreamdial.go:16](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/edge/upstreamdial.go:16), [systemunits.go:327](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/host/systemunits.go:327), and [unitsettle.go:75](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/host/unitsettle.go:75)—while batch 2 includes test-speed cleanup.

   **Fix:** bring a bounded request-cancellation slice forward, and prioritize the remaining production deadline gaps ahead of sleep cleanup. Make `moved` a dependency of relocations that require it, not of every structural or cancellation change.

5. **P2 — Batch 2: the edge sleep branch is incorrectly labelled census-free.**  
   **Invariant: production test seams retain the normal census review.**

   [Plan:50](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:50) proposes a seam for `holderHeaderSuspectAfter` but labels the branch “no (tests).” The constant and timer construction are production code at [forwardha.go:509–521](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/edge/forwardha.go:509). Changing them changes the production envelope; the scanner fingerprints whole in-scope files ([census_scope_test.go:182](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/provision/census_scope_test.go:182)).

   **Fix:** mark the branch census-required if it adds that seam, with the normal independent approval. Retain “no” only for a strictly test-file-only implementation.

6. **P2 — Part 2: physical-line ratchets reward deleting useful explanation.**  
   **Invariant: readability and safety documentation must not be sacrificed to satisfy a size metric.**

   [Plan:118–119](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:118) allows oversized functions/files only to shrink, and [line 145](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:145) requires splitting a growing one. Adding a safety explanation to an unchanged oversized function would fail, while deleting comments would count as improvement. This codebase puts meaningful authority explanations immediately beside implementation, for example [apiinstances.go:1573](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/apiinstances.go:1573).

   **Fix:** exclude blank and comment-only lines from the blocking metric. Keep physical length as a report, and require meaningful decomposition rather than accepting comment removal as structural improvement.

7. **P2 — Introduction and metric table: some quantitative claims are inaccurate or lack a counting definition.**  
   **Invariant: baseline comparisons use the same reproducible measurement.**

   [Plan:16–18](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:16) says all three longest functions grew by 100–200 lines. Comparing function-body spans at the two named commits gives:

   | Function | `5b6d5374` | `c4b44c34` | Growth |
   |---|---:|---:|---:|
   | `Reconcile` | 1,255 | 1,275 | 20 |
   | `handleAPIInstanceCreate` | 1,081 | 1,242 | 161 |
   | `runAgent` | 1,090 | 1,222 | 132 |

   Current declarations are at [reconcile.go:1460](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/provision/reconcile.go:1460), [apiinstances.go:1578](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/apiinstances.go:1578), and [agent.go:275](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/host/agent.go:275).

   The stated 999 fatalities and 1,019 sleeps reproduce literal text-occurrence counts, which include non-call text; [cli.go:49](/home/paulca/amadan.net/carlos/platform-code-health-plan/cli.go:49) is one such comment.

   **Fix:** correct the growth claim and label historical text counts as estimates. Generate the authoritative baseline with the final scanner and record its scope and counting definitions.

8. **P3 — Monthly pass: “read-only” conflicts with lowering records.**

   [Plan:152–157](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:152) promises a read-only session, then directs it to lower records. Under a functioning exact-match ratchet, an unlocked decrease on main is also a gate failure to investigate.

   **Fix:** make the pass report discrepancies and propose a separate reviewed repair branch. Treat unexplained drift as a failed invariant.

The test-only `internal/codehealth` package is outside the census as proposed: scope derives from production dependency files, not test imports ([census_scope_test.go:43–79](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/provision/census_scope_test.go:43)). A single parsing pass is a reasonable approach, but gate runtime remains unmeasured.

The monthly and quarterly cadence does not itself contradict the stopping rules; the plan explicitly retains them. Keep each audit and verification bounded, reuse existing caches, and measure scanner cost before claiming the hour budget. A `moved` design must preserve dispositions, reviewer approval and J4 witness obligations; current removal handling is not a safe substitute for that contract.

NOT READY