- R2 P1-1 — **resolved:** recovery entry points serialize and recheck readiness before processing holds.
- R2 P2-2 — **resolved:** `CreateGrant` enforces the open-grant limit inside its transaction.
- R2 P2-3 — **resolved:** settlement receives its caller’s context, with cancellation tests.
- R2 P2-4 — **resolved:** L5 now reaches `OpenHold` after revocation and tests its transactional guard.

1. **P1 — Tasks 11 and 13: drain can replace queued actual usage with an at-hold charge.**

   The lifecycle retains an entry in `s.pumps` until settlement commits ([plan:250](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:250)). Drain settles every remaining entry as `exit` **before** flushing the queue ([plan:1385](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:1385)).

   **Failure scenario:** the vendor finishes with usage below the hold, but its settlement fails and is queued. Drain reaches its deadline while that entry remains in `s.pumps`. Storage recovers; `settle(exit)` commits first and charges the full hold. Retrying the known usage cannot correct it. This violates the requirement to retain and retry usage figures ([spec:1320](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1320)).

   **Fix:** distinguish unfinished upstreams from completed requests awaiting settlement. Preserve an already selected outcome; synthesize `exit` only for an unfinished upstream without one. Test drain with queued `usage` and queued `vendor_refused`, restoring storage before the final flush and asserting the original charge.

   **Fault family:** completed settlement outcomes must survive retries and shutdown unchanged.

2. **P1 — Task 13: failed recovery can undo draining and reopen admission.**

   Successful recovery preserves a concurrent `draining` transition, but a failed step unconditionally sets `starting` ([plan:273](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:273)). A subsequent recovery from `starting` can reach `ready`.

   **Failure scenario:** pause recovery during a store call; run `Drain`, which sets `draining`; release the store call with an error. Recovery resets the state to `starting`. A subsequent recovery call or sweeper tick succeeds and opens admission after shutdown began, contradicting Drain’s stated guarantee ([plan:1383](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:1383)).

   **Fix:** under `reg.mu`, permit the failure transition only from `recovering` to `starting`; preserve `draining`. Add this interleaving and assert that later recovery calls cannot restore readiness.

   **Fault family:** draining is a terminal readiness state.

3. **P2 — Tasks 11–13: the lifecycle table’s universal byte assertion contradicts its refusal cases.**

   Every row must leave the client’s byte counter unchanged since its event ([plan:284](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:284)). Yet L1, L3 and L4 require a 401 or 503 response after that event ([plan:293](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:293)).

   **Failure scenario:** correct revalidation sends the required refusal envelope, increasing the counter and failing the shared assertion.

   **Fix:** make byte expectations specific to each row. Refusal rows must assert their response; cut rows must assert no further delivery from the appropriate cut boundary.

   **Fault family:** test assertions must distinguish refusal responses from cut streams.

4. **P2 — Task 11: L2 lacks the ordering needed to require “nothing dialled.”**

   L2 starts `CutWhere` while registration holds `reg.mu`, then releases registration and expects no vendor dial ([plan:294](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:294)). Nothing makes the waiting cut run before admission proceeds to the hold and send.

   **Failure scenario:** registration unlocks; admission reaches `Send` before the cutter runs. The eventual cut correctly finds the flight, but the test fails its no-dial assertion.

   **Fix:** also pause at `beforeSend`, wait for `CutWhere` to return, then release the pump. Alternatively, permit a pre-cut dial and assert termination and actual-usage settlement.

   **Fault family:** concurrency witnesses must establish the ordering their assertions require.

The two P1s have different causes: settlement-outcome replacement and reversal of terminal readiness. Refusing recovery re-entry after draining removes the second. Restricting exit settlement to unfinished upstreams removes the first; neither requires cutting task tokens or cut-and-drain.

**NOT READY**