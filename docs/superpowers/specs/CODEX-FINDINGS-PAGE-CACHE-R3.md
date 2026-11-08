- **R2-1 — partly resolved, remains P1.** Publication is fenced on both home and far boxes; waiter delivery still permits the failure below.
- **R2-2 — resolved.** The durable opt-in mark disables LRU lookup, including entries stored before opt-in.
- **R2-3 — resolved.** The edges-file flag and host-scoped first renewal provide bootstrap without asset declarations.
- **R2-4 — resolved.** Declared asset prefixes explicitly take precedence.

Reviewed commit `4e634b3b1ac8bfe79b1013a69639db823c099402` on `design-edge-page-cache` against the merged authorities. No files changed, subagents spawned or tests run. R2-5’s compression correction is also resolved.

1. **P1 — §§6.1, 6.2, 7.2 and 8.3–8.4: far waiters can receive a cleared response after the lease expires.**

   **Problem and evidence:** The index’s `Lookup` checks lease validity, but `Join` checks only whether the flight is fenced. It explicitly gives a fenced flight’s response to existing waiters ([design:381](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:381)). Expired-lease renewal is specified for hits, leaving a miss joining an unfinished fill without that gate ([design:577](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:577)).

   **Failure scenario:** With `L = 5 s`, a far fill obtains an acknowledgement for `/post` just before the home clears it at `t = 0`; its body is delayed. The far lease expires before `t = 5`. At `t = 6`, another request misses and joins the unfinished, unfenced fill. The delayed clear reaches the far box at `t = 7`, fencing that fill. At `t = 8`, publication correctly fails, but §6.1 delivers the old response to existing waiters—including the request arriving after `t + L`. These timings fit the inherited 10-second waiter timeout and 60-second fill deadline ([assetcatch.go:39](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/assetcatch.go:39), [assetcatch.go:193](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/assetcatch.go:193)).

   §6.2 instead requires fenced waiters to make their own requests ([design:426](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:426)). That contradicts the central index contract; it does not establish one safe rule for the builder.

   **Concrete fix:** Keep waiter delivery inside the index’s validity checks. Require a current lease before joining an existing far flight, and deliver shared results only through `Lookup`. A refused or fenced fill sends waiters through their own requests; only its original requester may retain the in-flight response exception. Reconcile §§6.1, 6.2 and 7.2 accordingly, and add the timeline above to the simulation. Existing asset coalescing already shares only admitted entries ([assetcatch.go:85](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/assetcatch.go:85)).

   **Fault family:** **I1 — clears must fence pending publications and shared delivery.** The publication fix works, but the explicit waiter exception bypasses it.

No additional P2 or P3 findings.

**Builder questions, ranked**

1. Which fenced-waiter contract governs: §6.1’s shared response or §6.2’s independent retry? Use independent retry consistently on home and far boxes, with lease validation covering joins and waiter delivery.

Round 3 exhausts the review budget; another round requires Paul’s approval.

**NOT READY**