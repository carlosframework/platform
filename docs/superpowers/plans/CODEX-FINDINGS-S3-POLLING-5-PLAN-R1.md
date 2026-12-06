Round 1 of 3. Reviewed rev 1 against spec rev 4 and the current code. No files changed or tests run.

1. **P1 — Tasks 5–6: isolate the plan’s route slice before live reconciliation.**

   The proposed `planApps` passes `routes` into the existing reconciliation steps, then Task 6 reuses those steps for the live pass. Those steps mutate the slice: account stamping changes its elements at [reconcile.go:219](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/domains/reconcile.go:219), and deletion compacts its backing array at [reconcile.go:245](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/domains/reconcile.go:245).

   **Failure:** planning a stamp changes an unstamped route’s in-memory account without updating the registry. The live pass then sees the expected account and skips `SetAccount`. Planned deletions can also overwrite entries the live pass needs. A recording registry alone does not isolate these effects.

   **Fix:** clone the route slice inside `planApps`; obtain fresh registry rows before live replay. Test that planning leaves both the registry and its input slice unchanged, including stamping and deletion fixtures. **Fault family:** plan isolation and index-derived effects.

2. **P1 — Task 4: the loader signature change breaks callers outside `SyncExec`.**

   [Plan:110](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:110) adds an argument and a fourth return value, while leaving root `Sync` untouched. Existing callers include [sync.go:242](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/appconfig/sync.go:242), [reach.go:162](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/appconfig/reach.go:162), and [reach_test.go:617](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/appconfig/reach_test.go:617); their calls expect the current argument and result counts.

   **Failure:** implementing the specified signature within Task 4’s listed files leaves `appconfig` uncompilable.

   **Fix:** preserve the existing loader API through a wrapper and introduce a separate indexed loader, or explicitly migrate every caller with a nil index and ignored cache result. Preserve their current per-pass listing behavior. **Fault family:** shared API compatibility.

3. **P1 — Task 5: the purge callback and its proposed argument have incompatible types.**

   [Plan:138–140](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:138) declares a callback taking context, account, app and time, then passes `release.RequestClaimAutoPurge` directly. That function additionally requires a `release.Store`, as verified at [claim_purge_request.go:23](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/release/claim_purge_request.go:23).

   **Failure:** the specified `reconcileApps(..., release.RequestClaimAutoPurge)` call does not compile.

   **Fix:** include the store in the callback signature or explicitly pass a closure binding `s`. Also replace the journal placeholder with `ImportJournals() ([]registry.ImportJournal, error)`, matching [importjournal.go:123](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/registry/importjournal.go:123). **Fault family:** mutation-seam type compatibility.

4. **P1 — Tasks 1 and 7: required behavior conflicts with existing test assertions.**

   Task 1 appends groups to `Line`, but [meter_test.go:242](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/s3meter/meter_test.go:242), [meter_test.go:285](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/s3meter/meter_test.go:285), and [meter_test.go:307](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/s3meter/meter_test.go:307) require exact strings ending before those groups. Task 7 makes an idle prune perform zero directory listings, while [logretention_test.go:146](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/host/logretention_test.go:146) requires one.

   **Failure:** correct implementations of these tasks fail their prescribed verification commands.

   **Fix:** explicitly update these existing expectations alongside the new tests. Retain the meter’s old-prefix assertion and change the idle prune pin to zero. Add `logretention_test.go` to Task 7’s files. **Fault family:** test expectations incompatible with intended behavior.

5. **P2 — Task 4: confirmation defers work instead of performing the spec’s live resolution.**

   [Plan:119–123](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:119) explicitly skips the route until the next pass when confirmation disagrees. [Spec:209–216](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/specs/2026-11-28-s3-polling-5-tier1-design.md:209) requires re-resolving against the live set and acting on that result.

   **Failure:** confirmation discovers an overlay that changes the pending render, but the pass leaves the old file instead of delivering the live result. The proposed test enforces this divergence.

   **Fix:** make confirmation supply the live host set and re-resolve affected routes in the same pass; skip on read failure. Change the test to assert the resulting file, restart and acknowledgement. **Fault family:** live confirmation and convergence.

6. **P2 — Tasks 1, 6 and 9: the counting-store harness cannot express the proposed witness.**

   Task 6 requires an `apps-flat` page count. However, [requestcount.go:61](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/release/requestcount.go:61) classifies solely by key, and [requestwitness.go:33](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/release/requestwitness/requestwitness.go:33) enumerates only the six existing classes. The host witness adapter also lacks `ListTop` at [request_witness_test.go:37](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/host/request_witness_test.go:37).

   **Failure:** the existing fixture takes the flat fallback, while an `apps-flat` lookup cannot detect those requests. Changing SDK middleware alone does not fix either problem.

   **Fix:** specify a counting `TopLister` test adapter, distinguish flat and delimiter listings in the counter, and extend the witness classes and affected pins. Include a positive cold-build count so zero cannot pass through missing instrumentation. **Fault family:** request-measurement coverage.

7. **P2 — Task 5: its “nothing to do” fixture remains eligible for auto-purge.**

   [Plan:142](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:142) requires the same fixture—including an auto-purge-eligible app—to produce no mutations after one real reconciliation. But [reconcile.go:291–299](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/internal/domains/reconcile.go:291) invokes the purge request on every eligible pass. Creating the request does not remove the tombstone or complete the purge.

   **Failure:** the recording callback still records a purge intent after the real pass, contradicting the test’s expected empty result.

   **Fix:** use a separate converged fixture without outstanding purge eligibility. Test repeated eligible purge requests separately, preserving today’s behavior. **Fault family:** plan-mode fixture convergence.

8. **P2 — Tasks 4, 6 and 9: several explicit spec behavior tests are missing.**

   The plan’s test lists at [plan:114](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:114) and [plan:166](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/plans/2026-12-01-s3-polling-5-tier1.md:166) omit explicit indexed tests for overlay delivery after a lost bump, ordinary overlay deletion, delivered-bump canary retirement, and trashed-canary retirement. These are required by [spec:500–517](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-5/docs/superpowers/specs/2026-11-28-s3-polling-5-tier1-design.md:500).

   **Failure:** listing-count tests can pass while the refreshed data is not applied correctly. Task 9 checks only the warm-idle table, so it does not recover these omissions.

   **Fix:** add the behavior cases explicitly, asserting file contents or final registry state; compare each domains mutation case with the flat pass. **Fault family:** safety regression coverage.

P3: none.

**NOT READY**