- **R1 P1-1 — resolved:** §3.2 requires a live overlay listing before a cached result causes a config change.
- **R1 P1-2 — resolved:** §3.3 reruns ownership-dependent mutations from a fresh flat listing, including minting after an apparently unchanged account stamp.
- **R1 P1-3 — resolved:** A planned canary mint forces the live pass, which discovers the retired pointer.
- **R1 P2-4 — resolved:** §3.5 invalidates the ledger after an upload error in both shippers.
- **R1 P2-5 — resolved:** §7 measures page requests and separately counts builds and live passes.

Reviewed against `44ed01f2cec4194e9a07e21aaeba46bb326d3b6e`. No files changed or tests run. No P1 findings.

1. **P2 — §3.3: The planning interface omits operations needed by the existing reconciliation code.**

   The proposed interface lists `Upsert`, `Delete`, `SetAccount` and `List`. Trash removal also calls `DeleteIfUnchanged` ([reconcile.go:263](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/domains/reconcile.go:263)), and its import-journal guard calls `ImportJournals` through a concrete registry parameter ([reconcile.go:1254](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/domains/reconcile.go:1254)). Auto-purge writes through the **store**, independently of that interface ([claim_purge_request.go:68](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/release/claim_purge_request.go:68)).

   **Scenario:** Implementing the named interface alone cannot run the existing trash-removal code. It also leaves the purge-request write outside the described recording mechanism. The overarching “record every mutation” rule is sufficient, but its implementation seam is incomplete.

   **Fix:** Include conditional deletion and journal reads in the interface or explicitly supply the journal snapshot. Define a separate recording seam for purge requests. Require a witness that planning performs zero registry or bucket writes.

   **Fault family:** Planning isolation; cached evidence may nominate work but must produce no mutations.

2. **P2 — §§3.2 and 7: Overlay request attribution contradicts the shared gate.**

   The hourly loop does **not** always find the gate due. `ReadGate` measures age since the most recent successful read, regardless of which caller performed it ([changewatch.go:233](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/release/changewatch.go:233), [changewatch.go:246](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/release/changewatch.go:246)).

   **Scenario:** A fast pass refreshes overlays at 12:45; the hourly pass at 13:00 skips its listing. Conversely, a fast pass reaching the age limit must list outside the adopt and hourly passes, contrary to §7’s “passes only” criterion. A correct implementation fails that criterion.

   **Fix:** Budget adopt separately, then count shared-agent listings by cause: first use, generation movement, maximum age, failure retry and mutation confirmation. Remove the guaranteed 24 hourly-loop listings and the caller-exclusive acceptance criterion.

   **Fault family:** Request-budget measurement; a shared cache’s refresh schedule cannot be attributed to one caller.

3. **P2 — §3.4: The trash sweep’s cooloff is 30 days, not three.**

   `ExpiredTrashApps` filters using `TrashCooloff` ([temporary.go:85](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/release/temporary.go:85)), defined as 30 days ([trash.go:34](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/release/trash.go:34)). Three days is the separate `TemporaryCooloff`.

   **Scenario:** A four-day-old marker remains ineligible for this sweep, contrary to §3.4’s timing explanation.

   **Fix:** Replace “3-day cooloff” with “30-day `TrashCooloff`”; preserve the existing eligibility check.

   **Fault family:** Purge eligibility; the two retention clocks must remain distinct.

4. **P2 — §6: The census scope is misstated.**

   The census explicitly excludes the console binary’s own packages ([census_scope_test.go:3](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/provision/census_scope_test.go:3)). It covers other packages this design changes, including `appconfig`, `release`, `host`, `dbreads`, `lease` and `s3meter`.

   **Scenario:** Preparing cards only for the stated domains/console changes leaves the other implementation slices without their required census updates.

   **Fix:** Require census cards for every changed unit and envelope reported by `make census-card` across the complete implementation; remove the claim that console-only changes are root-read units.

   **Fault family:** Review coverage; approval must cover the actual root-binary dependency scope.

Fix these P2s without another review round.

**READY AFTER FIXES**