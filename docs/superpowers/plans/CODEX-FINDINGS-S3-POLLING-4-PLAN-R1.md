Reviewed commit `61327f93c0a9084042f98604a28ab38b388f295e`, round 1 of 3. Read-only; no files changed, subagents spawned or tests run.

1. **P1 — Task 1’s test layout creates an import cycle.**

   [Plan:71](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:71) puts tests of private `selectJudged` and `readAllRecordsJudged`, plus the `judgediff.Run` test, in the same file. That file must use `package provision`. But the helper’s interfaces explicitly import `provision.Coverage` at [plan:66](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:66), producing `provision → judgediff → provision` during test compilation. Restricting imports to `_test.go` does not prevent this.

   **Fix:** Keep private unit tests in `package provision`; put helper-dependent differential tests in separate `package provision_test` files, with any necessary test bridges. Alternatively, make the helper independent of `provision`.

   **Fault family:** Buildable test dependency graph.

2. **P1 — Task 3’s `pending()` method conflicts with an existing field.**

   [Plan:128](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:128) requires `departureInventoryNudges.pending()`. `inventoryNudger` already declares `pending time.Time` at [changeindex.go:219](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/host/changeindex.go:219). Go cannot declare that method alongside the field; calling the existing field also cannot compile.

   **Fix:** Specify a distinct, mutex-protected accessor such as `hasPending()`. Define whether it covers only queued requests or also a request already consumed by `begin()`, which clears the field at line 293 before the requested reconcile runs.

   **Fault family:** Buildable agent-gate interface.

3. **P1 — Task 6 binds the completeness boolean as the unreadable-host map.**

   The new signature returns `(recs, complete, unreadable, cov, err)` at [plan:59](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:59), but Task 6 specifies `recs, unreadable, _, cov, err := …` at [plan:213](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:213). The unchanged consumer indexes `unreadable[host]` at [seedsweep.go:227](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/console/seedsweep.go:227). It would index a boolean and fail compilation.

   **Fix:** Use `recs, _, unreadable, cov, err := …`.

   **Fault family:** Reader/walk return-value contract.

4. **P1 — Task 3’s differential test requires inventory records to match when they legitimately differ.**

   [Plan:139](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:139) compares snapshot records and permits only the completeness difference. However, [departure_inventory.go:72](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/departure_inventory.go:72) builds records from the published families; an incomplete publication adds only previously known records at line 81.

   With fresh inventories, no admission or departure pending, and one selected local record plus one skipped remote record, the filtered snapshot contains only the local record. The full snapshot contains both. The prescribed equality fails despite correct filtering. With prior inventory, filtering can instead retain an old remote entry that a full pass removes.

   **Fix:** Specify the expected selected-plus-retained inventory explicitly. Compare downstream admission and departure decisions, and test fresh inventory, retained stale entries, and the subsequent full refresh.

   **Fault family:** Differential oracle matches incomplete-inventory semantics.

5. **P2 — Task 8 adds bucket reads for every app with prunable versions.**

   [Plan:243](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:243) calls `PruneEligible` preliminarily, then calls it again through today’s path. Each invocation lists releases, channels and tags and reads channel/tag bodies: [prune.go:48](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/release/prune.go:48), [prune.go:59](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/release/prune.go:59), [tag.go:61](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/release/tag.go:61). Today retention calls it once.

   An app with a nonempty preliminary set therefore repeats those reads, violating the plan’s “No new bucket reads anywhere” constraint. The existing idle witness has no releases and cannot catch this case.

   **Fix:** Specify how eligibility evidence is reused within the pass without weakening deletion checks. Add request-count witnesses for nonempty preliminary sets, including one where extra protections ultimately prevent every deletion.

   **Fault family:** Request-budget preservation.

6. **P2 — Task 8’s differential test cannot force retention’s optimization off.**

   The shared seam affects only `selectJudged` ([plan:57](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:57)). Retention’s optimization returns before reading records; its remaining reader directly invokes `Observe` at [retention.go:316](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/host/retention.go:316). Neither path reaches `selectJudged`.

   Consequently, both differential runs skip `settingsProtected` for an empty preliminary set. They compare the optimized behavior with itself, and retention supplies no skipped-host coverage for failure injection.

   **Fix:** Add an explicit retention baseline path or pass-level test seam. Define retention’s skipped-host projection and prove that the baseline reads those slots while the optimized run omits them.

   **Fault family:** Independent differential baseline.

7. **P2 — The plan does not implement its promised single certification mechanism at every named gate.**

   [Plan:33](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:33) requires admission and HA ingress to use the shared mechanism. Task 3 instead reconstructs it using `!rep.Filtered` ([plan:130](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:130)); no task changes [haingress.go:77](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/haingress.go:77). The proposed guard checks only whether a returned value is assigned to `_`, so naming or logging coverage passes without using it for certification.

   Existing full-pass triggers protect these paths, but the promised central enforcement against a future filtered caller is absent.

   **Fix:** Route these gates through `Coverage.Certifies`, directly or through a report method that delegates to it. Test the certification behavior, including forced filtered ingress, rather than merely checking variable assignment.

   **Fault family:** Whole-set certification has one enforcement point.

8. **P2 — The log oracle suppresses more than the approved diagnostic differences.**

   [Plan:67](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:67) removes every line naming a skipped key or host. That also hides a new, forbidden refusal or action diagnostic emitted by the filtered run. The spec requires accepting exactly the permitted differences and failing on others ([spec:193](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:193)).

   **Fix:** Allowlist the expected disappearing diagnostics with their triggering conditions and direction. Compare all remaining lines, and add a negative test proving that an unexpected filtered-run message about a skipped host fails.

   **Fault family:** Diagnostic-oracle completeness.

**NOT READY**