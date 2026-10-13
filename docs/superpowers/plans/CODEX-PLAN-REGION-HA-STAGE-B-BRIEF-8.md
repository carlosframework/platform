# Astra round 8 brief: region HA stage B plan rev 5.2 (confirming)

**Review:** `docs/superpowers/plans/2026-10-10-region-ha-1b-next-stage-b.md` rev 5.2 (3a9309d6). It answers your round 7 (`CODEX-PLAN-REGION-HA-STAGE-B-R7.md`).

- **Ruling 80: completions are retried from the claim record.**
  - **What the pass finds:** every pass finds any serving claim whose `completed_relocation` names this box and is not marked `Discharged`. It no longer reads the registry hold.
  - **Order:** discharge, then hold release (both only while the row is still held for the op), then the owned-fence lift, then the mark, last.
  - **Recovery:** every step is idempotent.
  - **Test:** `TestRelocatePassFinishesACompletionFromItsRecord`, through `RelocationRuntime.once`. It covers a failed discharge, a failed mark CAS, a lift that never ran, and a restart after the hold release.
- **Ruling 81: one barrier for every start.**
  - **Shared code:** a single `hostclaim.completionBarrier`, used by `RelocationStartGuard` and by the shared `StartGuard`. The line in `StartGuard` is N13, asked of the claim session as C12.
  - **What waits:** moves, deletes, purges and placements all wait on an undischarged completion.
  - **Exemptions:** a completion box on `lost`, and a failover citing that box's fence.
  - **Test:** `TestMoveSuccessorWaitsForTheCompletedDischarge`.

**Judge:**
1. Are both findings closed?
2. Can the barrier wedge a host when the completion box is alive but its pass never runs? For example, its region HA flag goes off, or the agent is stopped for good. Is there an operator path out?
3. Can C12 affect anything when region HA is off?
4. Anything new?

Give findings P1/P2/P3 with file:line, then a verdict: ready to build, or not.
