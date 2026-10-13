# Astra round 7 brief: region HA stage B plan rev 5.1 (confirming)

**Review:** `docs/superpowers/plans/2026-10-10-region-ha-1b-next-stage-b.md` rev 5.1 (b313a50c). It answers your round 6 (`CODEX-PLAN-REGION-HA-STAGE-B-R6.md`). The new rulings are 75–79.

1. **Fence ownership.** The activator gains `FenceAndStopAs(ctx, host, gen, owner)` and `LiftFenceAs`. A held fence counts as the caller's only if it was installed with that same owner at that same generation, and this is checked under the lock that installs it. Fences live only in the activator process, so a marker that survives a restart matches no fence. A restart test runs against a foreign fence at a lower and at an equal generation.
2. **Marker write.** The owner is written before the fence goes in. If the write fails, nothing is installed, and the retry re-writes it. The journal sweep keeps a completed op's journals until its discharge is marked.
3. **Successor before discharge.** The completed-relocation record gains a `Discharged` flag, set by `MarkCompletedDischarged`. `RelocationStartGuard` refuses a start from that box until the flag is set. The one exception is a failover that cites the completed box's termination fence. Tests cover hostclaim, the worker and the host hold release.
4. **Worker authorization.** `Worker.ConvertLanding` runs `Worker.Step`'s self-check (enrollment, active, region, not fenced) and requires a landing into the worker's region. No-mutation tests cover unauthorized callers.

Also: Task 10b (R5-3) is now a named task, mandatory before activation, and checklist item 18 is reworded to say so.

**Judge:**
1. Are all four findings closed?
2. Can the `Discharged` gate wedge a host? For example: the discharge never happens because the box died. Is the termination-fence exception then the right escape, and is it complete?
3. Is anything new introduced?

Give findings as P1/P2/P3 with file:line, then a verdict: ready to build, or not.
