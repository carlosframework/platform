Static review of `25b12960cf50e931c09efc27ac7cb1af5c984c98`, round 2/3. No files edited or tests run. `GOCACHE` remained unset.

- **R1 P1-1 — resolved:** the watch covers every rootfs entry; both loss callers handle one-shots; unwatched starts are refused.
- **R1 P1-2 — resolved:** `Process` survives all six hops, while the audit retains resolved argv.
- **R1 P1-3 — resolved:** removal owners retain their names; the added detector entries are permitted growth.
- **R1 P1-4 — resolved:** Task 4 updates all three checked consumers and runs their gates.
- **R1 P1-5 — partly resolved:** refusal and no redial remove the impossible pickup retry, but the replacement witness requires an impossible CLI exit time.
- **R1 P2-6 — partly resolved:** setting and judge reads are counted; automatic change-index requests remain missing.
- **R1 P2-7 — resolved:** independently recounted 401 rows: 397 live, four struck, two pending.

1. **P1 — Task 16: the queued-run cutover witness cannot pass against the existing CLI.**

   **Evidence:** [plan:1827](docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1827) requires exit 3 at t0+61s, before activation at t0+70s. However, [run.go:535](run.go:535) calls `expire` before reporting an unpicked queued run. That is a POST ([run.go:336](run.go:336)), which the draining gate refuses ([lifetimes_cutover.go:149](internal/console/lifetimes_cutover.go:149)). A 503 does not satisfy the successful-expiry condition at [run.go:545](run.go:545), so following continues.

   **Failure scenario:** Execute the specified timeline through the real CLI and gate. At t0+61s the run remains queued and the CLI has not exited; the witness fails. After activation, the CLI’s expiry retry can also beat the sweep.

   **Fix:** Keep the cutover refusal and no-redial behavior. Require the CLI to remain following during draining, then exit 3 after a terminal expiry lands following activation. Either allow the CLI or sweep to win, or hold the CLI’s expiry request to test the sweep deterministically. Correct the deadline claim at [plan:1730](docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1730).

   **Fault family:** Cutover recovery — reporting “did not start” requires a terminal expiry transition. This remains outstanding from R1 P1-5.

2. **P2 — Task 10: the request budget still omits production store requests.**

   **Evidence:** [plan:1171](docs/superpowers/plans/2026-10-24-rootfs-apps-6-interactive.md:1171) conflates the serial bump with the change-index write. They are separate. Deployment stores enable automatic index bumps ([store.go:950](internal/release/store.go:950)); successful scoped mutations invoke another GET/conditional PUT ([changeindex.go:179](internal/release/changeindex.go:179), [changeindex.go:141](internal/release/changeindex.go:141)). The explicit serial bump itself also performs GET/PUT ([serial.go:51](internal/release/serial.go:51)).

   **Failure scenario:** An ordinary successful session performs two record PUTs, a grant PUT and a grant DELETE. Those four scoped mutations add four index GET/PUT pairs absent from the budget.

   **Fix:** Count those eight requests separately from the serial GET/PUT pair, and describe index and serial CAS retries separately.

   **Fault family:** PF-22 — request accounting must cover actual store calls. This remains outstanding from R1 P2-6.

NOT READY