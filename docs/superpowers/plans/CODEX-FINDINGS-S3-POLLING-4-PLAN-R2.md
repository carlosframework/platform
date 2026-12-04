Reviewed `9cf11c5fc3c1fc72b80ecccaa1f57ce0c3ea46ac`, round **2 of 3**. Read-only; no files changed, subagents spawned, or tests run.

| Round-one finding | Status |
|---|---|
| R1-1 — Test import cycle | **Resolved:** private and external tests are separated. |
| R1-2 — `pending` name clash | **Resolved:** accessor removed; production inventory requests follow non-complete departure rows. |
| R1-3 — Seed-sweep tuple order | **Resolved.** |
| R1-4 — Inventory equality oracle | **Resolved:** selected-plus-retained records are now accounted for. |
| R1-5 — Repeated `PruneEligible` reads | **Resolved:** one call, with its result reused. |
| R1-6 — Retention baseline seam | **Partly resolved:** baseline works; skipped-host projection remains incorrect for shared hostnames. |
| R1-7 — Central certification | **Resolved:** the identified gates delegate to `Coverage.Certifies`, with behavioral tests. |
| R1-8 — Diagnostic oracle | **Partly resolved:** direction is constrained, but allowed aggregate diagnostics cannot pass its matching rule. |

1. **P1 — Task 1’s helper exceeds the release-importer ratchet.**

   [Plan:46](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:46) introduces `judgediff.go` importing `internal/release`. The scanner distinguishes test files by the `_test.go` suffix and counts other files’ imports at [scan_test.go:406](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/codehealth/scan_test.go:406). Test-only callers do not exempt the helper.

   The current source has 66 importing packages, matching the [allowance of 66](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/.amadan/code-health.tsv:2229). This adds package 67, so Task 9’s mandatory `make code-health` fails.

   **Fix:** Keep concrete store construction in caller test files and inject it through interfaces or factories, following `requestwitness`’s dependency arrangement.

   **Fault family:** Test-helper dependencies satisfy repository gates.

2. **P1 — Task 2 requires a duplicate warning that today’s reader does not emit.**

   [Plan:116](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:116) requires `TestReconcileDuplicateHostAcrossRegions` to produce a duplicate log and `unread` for one in-scope and one remote record sharing a host.

   With two valid legacy records, the remote record exits at [reconcile.go:1422](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/reconcile.go:1422), before the duplicate check at [reconcile.go:1450](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/reconcile.go:1450). Today that pair produces neither the duplicate warning nor its `unread` entries. The specified assertion fails; changing production behavior to satisfy it would violate fixed-state equivalence.

   **Fix:** Assert both keys are judged and the cross-region outcome matches today. Test the duplicate warning separately with two in-scope records.

   **Fault family:** Deterministic witnesses preserve existing scope semantics.

3. **P2 — Task 8 can inject failures into selected records. Carry-forward R1-6.**

   [Plan:261](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:261) defines skipped hosts as hosts belonging to apps with empty preliminary eligibility sets. That omits the shared-host exclusion already present in Task 1’s `Coverage.SkippedHosts`.

   If app A has an empty set and app B has prunable versions, records in both apps can name host H. H enters the proposed failure set through A, but B still observes H at [retention.go:316](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/host/retention.go:316). Injecting H’s slot failure therefore affects selected work and contradicts the assertion that the optimized run never reads it.

   **Fix:** Subtract every host read by retained apps from retention’s skipped-host set. Add this two-app witness and verify the failure keys are absent from the optimized run’s reads.

   **Fault family:** Differential failures affect only skipped observations.

4. **P2 — Tasks 1 and 5 cannot accept the approved aggregate warning difference. Carry-forward R1-8.**

   [Plan:70](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:70) requires every disappearing line to name a skipped key or host. Task 5 explicitly allows the aggregate “some records could not be read” warning to disappear, but [runsweep.go:107](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/console/runsweep.go:107) names neither.

   With one skipped, unmarked record whose slot fails, the baseline emits that warning and the filtered run does not. The prescribed oracle rejects this approved difference despite its allowlisted pattern.

   **Fix:** Give allowances explicit pass/app conditions alongside per-record matching. Add a positive aggregate-warning test and negative tests for the same warning under disallowed conditions. Preserve rejection of unexpected filtered-run messages.

   **Fault family:** Diagnostic oracle accepts exactly G2’s exceptions.

5. **P2 — Tasks 2, 4 and 7 omit required differential outputs.**

   The acceptance contract requires ingress publications, returned errors and selected-record diagnostics at [spec:185](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:185). However:

   - Task 2’s [outcome at plan:117](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:117) omits HA ingress publications and callback errors.
   - Task 4’s [outcome at plan:169](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:169) compares only the idle answer.
   - Task 7’s [outcome at plan:237](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:237) omits logs and the returned error from [lifetimes_migrate.go:475](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/console/lifetimes_migrate.go:475).

   These comparisons can pass despite regressions in explicitly promised outputs.

   **Fix:** Add those observations to each outcome, with the same narrowly conditioned diagnostic allowances.

   **Fault family:** Differential coverage includes every promised observable outcome.

6. **P3 — Task 7’s three-slot count needs an explicit measurement boundary.**

   [Plan:236](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/docs/superpowers/plans/2026-11-27-s3-polling-4.md:236) expects three slot GETs for three pre-lifetime candidates while retaining their locked rechecks. Each admitted candidate is observed again at [lifetimes_migrate.go:500](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/console/lifetimes_migrate.go:500), before migration’s further reads.

   **Fix:** State that three counts only the initial selection walk; measure subsequent migration reads separately.

   **Fault family:** Request witnesses measure the intended operation.

**NOT READY**