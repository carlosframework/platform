- R2 P1-1 — **resolved**: recovery records `publish_due` before attempting publication, preserving retries after failed GETs or PUTs.
- R2 P1-2 — **resolved**: individual resume errors no longer prevent authority publication.
- R2 P2-3 — **resolved**: the end-to-end test now connects `Reader.Run` to the real gateway cutter.

1. **P1 — Tasks 4–5: disabled rows cannot reach `done` through the specified publication mechanism.**

   **Evidence:** The projection selects only `enabled = 1` rows ([plan:548–553](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:548)). Publication completes only rows whose `op` that projection read ([plan:590–594](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:590)).

   **Failure scenario:** Disable successfully removes the bundle variable and publishes an object without the credential, but its disabled row was excluded from the projection. It remains in `publish`, so rename and move remain refused. The new isolation test’s requirement that disabled B reaches `done` cannot hold ([plan:911–920](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:911)).

   **Fix:** In the projection transaction, separately capture pending `(lifetime, op, phase)` values, including disabled rows. After successful publication, complete those captured operations with matching lifetime, op and phase. Test ordinary disable and recovery through completion.

   **Fault family:** Successful revocation must complete its durable lifecycle.

2. **P1 — Tasks 6–8: the planned door tests contradict the existing authorization gate and its test harness.**

   **Evidence:** The plan expects service credentials to receive 404 ([plan:1025–1028](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:1025), [plan:1239–1242](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:1239)). An empty role set instead returns 403 before invoking the handler ([authcli.go:523–546](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/authcli.go:523)). The existing closed-door walk requires that 403, lacks a `{alias}` substitution, and pins its count to 123 ([svcroutes_test.go:1912–1947](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/internal/console/svcroutes_test.go:1912)).

   **Failure scenario:** Correctly registered inference doors fail the new 404 assertions. Adding the price door to `closedDoors` also fails the existing walk on its unresolved `{alias}`; adding the doors invalidates its fixed count.

   **Fix:** Expect the existing closed-door 403 in HTTP tests; retain handler-level person checks. Explicitly update the wildcard substitutions and count as doors land.

   **Fault family:** Authorization witnesses must match the production admission path.

3. **P1 — Task 4: the new simulation requires obligations to be recorded before the planned mechanism records them.**

   **Evidence:** Ordinary table changes are detected by `inferenceDueTx`, without their writers raising the counter ([plan:605–611](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:605)). The simulation makes SQL changes separate steps, sets its model’s `owed` on every trigger, and requires `owed ⇒ publish_due > 0` after every step ([plan:718–734](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:718)).

   **Failure scenario:** Immediately after a successful publication leaves `publish_due = 0`, a simulated SQL disable changes the projection. Before any tick calls `inferenceDueTx`, assertion 2 fails against the specified implementation. Advancing the clock past the re-sign deadline has the same mismatch.

   **Fix:** Distinguish an outstanding logical obligation from its recorded counter. Require ordinary changes and elapsed deadlines to be recorded after the tick’s detection transaction; require explicit recovery/publication-phase obligations at their commits. Preserve the next-tick retry checks.

   **Fault family:** The simulation must model the mechanism’s actual transaction boundaries.

4. **P2 — Task 11: the new streaming phase omits upstream completion and settlement.**

   **Evidence:** Step 5 holds the vendor stream, verifies the client cut, then cancels only the reader ([plan:1401–1409](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:1401)). Step 7 subsequently asserts the balance ([plan:1417](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/plans/2026-11-30-inference-plan-4-console.md:1417)). The approved contract keeps the upstream running and money held until settlement ([spec:1281–1290](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/inference-spec-2/docs/superpowers/specs/2026-09-21-platform-inference-design.md:1281)).

   **Failure scenario:** The final balance includes an outstanding hold or a later timeout settlement from this additional request, and the harness leaves upstream work running.

   **Fix:** After proving the client was cut without releasing the vendor, release it, wait for settlement, refresh the heartbeat, and include both requests’ charges in the final assertion. Ensure cleanup also releases it on test failure.

   **Fault family:** End-to-end witnesses must finish asynchronous work before asserting settled money.

The P1s have separate causes: lifecycle completion, authorization-test compatibility, and simulation timing. An upfront refusal does not remove them while preserving ordinary disable and recovery. Cutting those operations would remove required functionality. Round 3 is exhausted; a fourth review requires Paul’s approval.

**NOT READY**