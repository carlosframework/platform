- **R1 P1-1 — resolved:** lease supervision covers every rootfs entry; unwatched starts are refused.
- **R1 P1-2 — resolved:** the declared-process selector survives all six hops.
- **R1 P1-3 — resolved:** cleanup owners retain their names and gain role parameters.
- **R1 P1-4 — resolved:** Task 4 updates all three checked consumers.
- **R1 P1-5 — partly resolved:** refusal and CLI timing are corrected; the replacement witnesses remain unbuildable as specified.
- **R1 P2-6 — partly resolved:** ordinary-session accounting is correct; fleet-run accounting still omits a required read.
- **R1 P2-7 — resolved:** 401 rows, 397 live, four struck, two pending.
- **R2 P1 — partly resolved:** the deadline and activation timeline is corrected; the prescribed witness setup crosses inaccessible package boundaries.
- **R2 P2 — partly resolved:** index and serial requests are counted correctly; Task 16’s new total remains incomplete.

Static review of `981322d3c8cde479f854a83ec9989cd814b7a623`. No files edited or tests run. `GOCACHE` remained unset.

1. **P1 — Task 16: neither real-CLI expiry witness can compile in the prescribed package.**

   **Evidence:** [plan:1891](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1891) requires real `followRun`, `runAPI` and `runTerm` together with `useLifetimesClock` and a watch pass. The task places these tests in `internal/console` and runs that package ([plan:1768](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1768), [plan:1910](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1910)). However, `followRun` belongs to root’s `package main` ([run.go:440](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/run.go:440)); the clock helper belongs to console’s test package ([lifetimes_cutover_test.go:45](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/console/lifetimes_cutover_test.go:45)).

   **Failure scenario:** Implementing either witness in `apirunsbox_test.go` produces undefined CLI identifiers. Moving it to root instead makes the console clock, watch and sweep controls inaccessible. No bridging harness is specified.

   **Fix:** Specify a compilable harness before implementation: place the CLI witnesses in root-package tests and provide narrowly scoped, build-tagged console test controls for the shared clock, watch and sweep. Update the files list and test commands accordingly. Preserve both deterministic winner cases.

   **Fault family:** Witness buildability — tests must reach the actual implementation through valid package boundaries.

2. **P2 — Task 16: the fleet-run budget omits the relay’s `request.json` GET.**

   **Evidence:** [plan:1797](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1797) totals only the grant PUT, pickup, finish and result PUT. Yet pickup explicitly reads `request.json` ([plan:1864](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1864)); `ReadRequest` performs a store GET ([store.go:33](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/runs/store.go:33)).

   **Failure scenario:** Even an uncontended successful relay exceeds the stated 12 judged or 10 legacy requests.

   **Fix:** Add that GET: the listed relay operations total **13 judged and 11 legacy** beyond chunks. Explicitly exclude existing follow, audit and acknowledgment traffic from this subtotal, or account for it separately. Task 10’s **21/18** totals are correct.

   **Fault family:** PF-22 — request accounting must cover actual store calls.

3. **P2 — Task 10: the cross-restart no-redial claim is false before `PickupBy`.**

   **Evidence:** [plan:1201](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1201) claims a restarted agent finds an expired grant. But `seen` is an in-memory map, and the worker dials an unseen, valid grant before its pickup deadline ([plan:1485](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1485), [plan:1496](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1496)). Verification expires it only after that deadline ([grant.go:124](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-6/internal/interactive/grant.go:124)).

   **Failure scenario:** A session attaches and ends early during draining. Its marker and grant remain pending cleanup. An agent restarted before `PickupBy` loses `seen` and can dial again.

   **Fix:** Limit the no-redial claim to the current agent and expired grants. Explicitly require rejection of ended ids at the hub, with a restart-before-deadline witness proving no second launch.

   **Fault family:** Session replay suppression across agent restarts.

The outstanding P1 has one cause: the missing cross-package test harness. Up-front cutover refusal already applies and cannot fix it. Cutting the fleet relay would remove these witnesses; specifying the harness is the narrower remedy.

NOT READY