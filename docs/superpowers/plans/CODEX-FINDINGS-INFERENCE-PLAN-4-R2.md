- R1 P1-1 — **partly resolved**: changed-content retries work; failed forced recovery can still lose its retry trigger.
- R1 P1-2 — **resolved**: production startup and cancellation coverage added.
- R1 P1-3 — **resolved**: the worker acquires its holding before resuming writes.
- R1 P1-4 — **resolved**: worker inventories added; host-claim doors explicitly excluded and tested.
- R1 P1-5 — **resolved**: shared signer validators run before commit.
- R1 P2-6 — **resolved**: matching hibernating acknowledgements are no longer adopted.
- R1 P2-7 — **resolved**: enabling a completed, drifted app refuses without changing incarnation.
- R1 P2-8 — **resolved**: separate fixtures now isolate both projection predicates.

1. **P1 — Tasks 4 and 7: failed forced recovery still suppresses its retry.**

   **Evidence:** Recovery forces publication but persists no corresponding pending flag ([plan:997–1007](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:997)). Worker triggers remain content difference, age, or unfinished app operations ([plan:575–588](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:575)).

   **Failure scenario:** Snapshot immediately after publishing an empty app set; enable an app afterwards; restore the snapshot and recover. The recovered projection equals the snapshot’s `published_hash`, and there are no local retirees. If recovery’s forced Put fails, the next tick has neither `dirty`, `stale`, nor `unsettled`. It remains quiet until the 15-minute threshold, leaving the post-snapshot credential authorized in the bucket.

   **Fix:** Persist a publication obligation covering forced recovery as well as content changes. Clear it only after successful fenced publication. Test this empty-retiree, unchanged-hash recovery failure through the next worker tick.

   **Fault family:** Durable publication intent must survive failed writes. This carries forward R1 P1-1 at P1.

2. **P1 — Tasks 4–5: a failed app resume can block deployment-wide authority publication.**

   **Evidence:** The Held state sequences resume before publication and routes errors to Failed ([plan:584–594](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:584)). Disable unsets the bundle before publishing ([plan:759–780](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:759)). The referenced unset path propagates bundle-read errors; malformed JSON fails that read ([appconfig/store.go:73–85](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/appconfig/store.go:73)).

   **Failure scenario:** Disable an app whose bundle is malformed. Its credential leaves the tables, but unset fails. Every worker tick retries the same failed resume before reaching publication. The old credential remains authorized until expiry, and unrelated apps lose service when periodic re-signing also stops. `TestInferenceDisableRetiresFirst` manually publishes before resume, bypassing this worker ordering.

   **Fix:** Separate authority publication from individual bundle-cleanup failures. With a valid holding, publish the current table projection even when an app’s cleanup remains pending; retain and report that cleanup error. Run orphan cleanup before resume selection. Test a permanently failing bundle through actual worker ticks.

   **Fault family:** Per-app delivery failures must not block global revocation or lease renewal.

3. **P2 — Task 11: the end-to-end harness omits the running reader’s revocation connection.**

   **Evidence:** The harness advances authority exclusively through `ReadOnce` ([plan:1250–1278](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:1250)). That interface deliberately supplies no cutter and skips every cut ([authority plan:465–467](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-2-authority.md:465)).

   **Failure scenario:** The production `Reader.Run(ctx, gateway)` connection can be missing or broken while this test still passes: fresh requests see the replaced authority map, but existing streams are never exercised.

   **Fix:** Add a controlled running-reader phase with the real gateway as cutter. Hold a vendor stream open, disable its app through the console, and assert that the reader’s next iteration cuts delivery. Keep `ReadOnce` for the deterministic fold checks.

   **Fault family:** End-to-end witnesses must exercise production lifecycle connections.

**NOT READY**