- R1 P1, ratchet merges and regeneration: **resolved** for the reported cases; decreases no longer fail, updates only lower, and increases require an explicit reason.
- R1 P2, aggregate counts versus new offences: **resolved** through site records and reviewed allowance transfers.
- R1 P2, database measurement boundary: **partly resolved**; type-based coverage still excludes existing database forms.
- R1 P2, batch ordering: **resolved**; request cancellation and remaining production deadlines precede structural work.
- R1 P2, edge seam census classification: **resolved**.
- R1 P2, comment deletion incentive: **resolved**.
- R1 P2, growth figures and counting definitions: **resolved** for the reported discrepancies.

Reviewed `732d32ba2214bab824fa6791f0a09b5238e5f465` against `c4b44c34`. The production source is unchanged between those commits. No files changed; no builds, tests, or subagents ran. Network restrictions prevented access to discussion #1123, so its reports and issue claims remain unverified.

No P1 findings.

1. **P2 — Part 2: the database metric still misses existing database operations.** Carried from R1.

   **Invariant:** database operations remain measurable regardless of receiver spelling, interface narrowing, or package placement.

   The definition at [plan:173](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:173) includes module interfaces only when they offer the corresponding `...Context` method. Its named example, `sqlQueryer`, declares **only** `QueryRow` at [billingpayments_store.go:73](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/billingpayments_store.go:73). Consequently, the proposed rule misses the existing `q.QueryRow` calls, including line 88.

   Transaction acquisition has a related gap. `Store.db` is a `sqlHandle`, whose contextual transaction method is `BeginTx`, not `BeginContext` ([store_gate.go:110](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/store_gate.go:110)). The literal counterpart rule therefore misses `s.db.Begin()`. Prepared statements are also omitted: the receiver at [registry.go:2874](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/registry/registry.go:2874) is `*sql.Stmt`, which is neither among the listed SQL types nor a type defined in this module.

   **Fix:** define one database-operation classifier covering SQL method signatures, narrow interfaces, `*sql.Stmt`, and the explicit `Begin`→`BeginTx` mapping. Require fixtures for these existing examples and equivalent calls after package extraction.

   This is the second round in the same measurement-boundary fault family. Under [AGENTS.md:54](/home/paulca/amadan.net/carlos/platform-code-health-plan/AGENTS.md:54), do not continue with successive receiver-list patches. Recommend the rule’s centralized-invariant option; the alternatives are to reject unsupported forms explicitly or defer this metric.

2. **P2 — Batch 4: extracting shared console dependencies is incorrectly classified as outside the census.**

   **Invariant:** census scope follows changed production source, regardless of which consumer motivates the change.

   [Plan:101](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:101) exempts items 3–5 as console work. Item 3, however, extracts definitions from activator and edge into a shared leaf package.

   These are not exclusively console definitions. The console calls `edge.FleetArmVerdict` at [apiinstances.go:449](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/console/apiinstances.go:449); its implementation at [fleetforward.go:322](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/edge/fleetforward.go:322) contains routing eligibility decisions. The root command package imports edge at [commands.go:16](/home/paulca/amadan.net/carlos/platform-code-health-plan/commands.go:16). Likewise, the console’s activator helpers come from root-linked production files.

   Extracting those definitions changes census-covered source and potentially adds a root-linked package. Whole-file coverage is explicit at [census_scope_test.go:125](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/provision/census_scope_test.go:125).

   **Fix:** classify item 3 as census-touching. Its short spec should determine whether the proposed `moved` class applies or ordinary unit and envelope proposals are required. Keep the console-only context and store work independent of that dependency.

3. **P2 — Part 2: the scanner’s build configuration omits ordinary production source.**

   **Invariant:** a production file must not escape the ratchet because a test configuration substitutes another file.

   [Plan:157](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:157) specifies loading with `rootrunner,carlos_cutover_witness`. But [departure_queue_default.go:1](/home/paulca/amadan.net/carlos/platform-code-health-plan/internal/host/departure_queue_default.go:1) uses `!rootrunner`; the tagged implementation replaces it.

   A scanner using only the specified configuration never sees that production file. New host `context.Background()` calls there, for example, would evade the advertised host metric.

   **Fix:** measure the union of ordinary production and tagged configurations, deduplicating shared source sites. Add a fixture proving that an offence in a `!rootrunner` file is counted. State explicitly whether other supported operating systems are covered or remain outside the initial ratchet.

4. **P3 — Part 2: transfer and exception wording needs one consistent contract.**

   [Plan:135](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:135) permits `MOVE` to create a destination identity, while lines 147–153 say the command cannot add sites and CI requires a `# raised:` annotation for every addition. The completion criterion at [plan:258](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:258) also says records are “never raised,” despite the explicit exception mechanism.

   **Fix:** document how CI recognizes a valid transfer and distinguish transferred allowances from approved increases. Align the completion criterion with that policy.

5. **P3 — Batch 3 and Batch 4: remove duplicated tasks and label the historical size estimate.**

   The prober and host deadline tasks appear twice at [plan:72](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:72) and line 80. The “78k lines” statement at [plan:107](/home/paulca/amadan.net/carlos/platform-code-health-plan/docs/superpowers/plans/2026-11-16-go-code-health.md:107) matches the older audit baseline: direct-package, non-test Go files total 77,538 lines at `5b6d5374`, versus 89,626 at `c4b44c34`.

   **Fix:** keep each deadline task once and label the size estimate with its baseline or update it.

The test-only scanner remains outside the census as proposed. The corrected fatal-call, sleep, and function-growth figures reproduce against the named commits. The monthly reporting branch resolves R1’s P3. The monthly and quarterly cadence is bounded on paper; scanner runtime and shared-machine resource use remain unmeasured, so retain the first-run measurement requirement.

This round has no P1, so the stopping rule ends review here. Address the P2s without reopening review, subject to the repeated-family decision above; retain P3s as follow-ups.

READY AFTER FIXES