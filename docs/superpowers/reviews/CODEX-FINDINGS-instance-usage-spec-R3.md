Reviewed `a7d04abc1955e49e6d303e4a5b52ed649de0cc73`, round 3 of 3.

| Round-2 finding | Disposition |
|---|---|
| R2-1 — pre-`from` counts | **Resolved:** whole-month boundaries exclude pre-`from` date objects; partial answers are removed. |
| R2-2 — missing serving boxes | **Removed by the cut:** absent counts no longer support a completeness claim. |
| R2-3 — overlapping writers’ seals | **Removed by the cut:** no seals remain. |
| R2-4 — shared shards and bounds | **Partly:** app isolation is resolved; sizing and read-cost claims still need correction below. |
| R2-5 — restart-hour seal | **Removed by the cut.** |
| R2-6 — transient verification advances `from` | **Resolved:** pending verification suspends answers without moving the boundary; actual activation changes are distinguished. |
| R2-7 — omitted census reads | **Resolved:** the flush’s new reads, writers, validation and effects are explicitly inventoried. |

No P1 findings.

1. **P2 — §§5–6: the writer-expiry rule lacks the metadata needed to implement it.**

   **Problem and evidence:** [§5:236](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:236) retains writers seen within 48 hours, but the [stored shape at §6:285](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:285) contains only random writer IDs and random batch IDs. Neither records when another writer was last seen.

   **Failure scenario:** A new overlapping writer cannot distinguish an expired marker from one whose successful PUT has an acknowledgement outstanding. Guessing that an unfamiliar marker is expired can remove it while preserving its counts; the original writer’s retry can then add that batch again.

   **Fix:** Specify a persisted timestamp and conservative expiry rule, or retain all writer markers in each date object. Given the bounded writing period for a date, retaining them avoids this extra mechanism. Include marker retention in T5.

   **Fault family:** Batch deduplication and retry-state retention.

2. **P2 — §§5–6, T5: checking bucket age at the tick does not guarantee when its PUT lands.**

   **Problem and evidence:** [§5:255](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:255) checks age against the tick and claims this keeps every write before settlement. [T5:483](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:483) requires the same guarantee while explicitly simulating delayed landings. The store’s conditional PUT checks an ETag, not an expiry time ([store.go:1142](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/release/store.go:1142)).

   **Failure scenario:** A still-eligible write starts before the deadline, returns an uncertain result, and lands after D+2 midnight. If the object has not changed, its ETag condition still passes. A cached absence or earlier body can then remain visible until cache expiry.

   **Fix:** State the horizon as a limit on initiating/retrying writes, and acknowledge that an outstanding write may land later. Remove the absolute landing-time assertion from T5. The lower-bound contract already tolerates the resulting temporary undercount; completeness need not return.

   **Fault family:** Write timing and settled-cache assumptions.

3. **P2 — §§6, 13, T9: the size threshold and daily read estimate are overstated.**

   **Problem and evidence:** [§6:326](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:326) and [T9:504](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:504) treat 9,000 rows as fitting within 1 MiB without bounding hostname length or counter width. An in-memory serialization of the proposed shape with 9,000 valid-length, 144-character hostnames produced **2,133,120 bytes**.

   [§13:599](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:599) also budgets roughly 300 GETs/day for hourly polling. However, cached entries expire after six hours ([usagedays.go:228](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/usagedays.go:228)), and sufficiently old dates are never retained ([usagedays.go:259](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/usagedays.go:259)). The unchanged economics pass does not refresh this new family.

   **Failure scenario:** Even with small objects and no eviction, six boxes near the end of a 31-day month require roughly **984 GETs/day**: 288 for unsettled dates plus four reads of 174 settled objects. Oversized objects or older months require repeated full-month reads.

   **Fix:** Make sizing conditional on an explicit fixture, test long hostnames and wide counters, and budget for six-hour expiry, cache capacity, oversized bodies and historical months. Preserve the one-object-per-app layout.

   **Fault family:** Storage size and reader bounds.

No P3 findings. No files were changed or full test suites run. Apply these P2 corrections without another review round, subject to the existing census and sensitive-change checks.

**READY AFTER FIXES.**