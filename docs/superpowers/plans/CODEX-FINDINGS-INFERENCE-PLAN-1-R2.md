- R1 P1-1 — resolved: writes and flushes now have token-bounded deadlines.
- R1 P1-2 — resolved: failed admission releases its reservations.
- R1 P1-3 — resolved: authority revalidation and registration serialize against `CutWhere`.
- R1 P1-4 — resolved: settlement retains the flight until the handler finishes.
- R1 P1-5 — resolved: durable first-byte recording precedes delivery.
- R1 P1-6 — resolved: client cancellation ends the handler while the pump continues.
- R1 P2-7 — resolved: renewal checks the deadline without waiting for sweeping.
- R1 P2-8 — resolved: recorded Pi fixtures are a required conformance task.

1. **P1 — Task 13: confirmation and sweeping can run recovery concurrently with live traffic.**

   [Plan:1332](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:1332) makes confirmation clear the restore flag and then run recovery. [Plan:1335](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:1335) independently makes the sweeper run recovery once that flag clears. No exclusive initialization transition is specified.

   **Failure scenario:** pause confirmation after clearing the flag; let the sweeper recover and mark ready; admit a request and record its first byte; resume confirmation. Its `OpenHolds` pass now settles that live request as `restart`. First-wins settlement prevents its eventual actual usage from correcting the charge, and releases its account slot prematurely.

   **Fix:** serialize all recovery entry points, recheck readiness inside that serialization, and complete recovery exactly once before opening admission. Add the interleaving above, asserting that the live request settles only on its actual usage.

   **Fault family:** startup recovery must never process holds belonging to live traffic.

2. **P2 — Task 10: the open-grant limit lacks atomic enforcement.**

   [Plan:1052](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:1052) checks the count before `CreateGrant`, without specifying serialization across creations for the same app. The separate count API is at [plan:684](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:684).

   **Failure scenario:** with 1,999 open grants, two simultaneous mints both pass the count and create grants, reaching 2,001. Both fit within the mint-rate limit. The sequential test at [plan:1125](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:1125) misses this.

   **Fix:** serialize count-and-create per app, or enforce the configurable limit inside the creation transaction. Test concurrent mints competing for the final place.

   **Fault family:** concurrent creation must preserve the per-app open-grant limit.

3. **P2 — Tasks 11 and 13: settlement cannot receive its caller’s context.**

   [Plan:1157](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:1157) defines `settle(o)` without a context, although recovery, sweeping and draining call it with their own cancellation bounds. This conflicts with [AGENTS.md:364](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/AGENTS.md:364).

   **Failure scenario:** cancellation of recovery or expiry of the drain deadline cannot cancel an outstanding settlement database call through this interface.

   **Fix:** use `settle(ctx, outcome)`. Pumps pass their independent lifetime context; recovery and drain pass theirs. Queue retries use an explicitly bounded server context. Add a cancellation test through `faultLedger`.

   **Fault family:** caller cancellation must reach database operations.

4. **P2 — Task 11: L5 does not exercise the transactional revocation check it claims to protect.**

   [L5, plan:284](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:284) completes revocation before entering the hold. But [plan:1170](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:1170) skips the hold when `cutCh` is closed.

   **Failure scenario:** deleting `OpenHold`’s revoked check still leaves L5 refusing before the database call, so L5 cannot detect the mutation assigned to it at [plan:1232](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-1-core.md:1232).

   **Fix:** add a pause after the cut check but before entering `OpenHold`; complete revocation there, then resume. Assert the database refusal and prove that removing its revoked check fails this test.

   **Fault family:** the revocation guard needs a witness that actually reaches it.

**NOT READY**