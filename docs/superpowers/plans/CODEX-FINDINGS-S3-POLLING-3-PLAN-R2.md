Reviewed `921963e44b3cfc212c055115421b880b3c26cb38` (plan rev 2), round 2.

1. **R1-1 — ADDRESSED.** Task 6 now acknowledges only pre-pass generations and ports the write-during-pass regression test. [Plan:163](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/plans/2026-11-27-s3-polling-3.md:163)
2. **R1-2 — ADDRESSED.** Task 3 specifies single counted boundaries, pagination, change-index operations, and conditional/batch deletes. [Plan:94](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/plans/2026-11-27-s3-polling-3.md:94)
3. **R1-3 — NOT ADDRESSED completely; P2 remains.** Unconditional wiring and the named constructors are covered, but Litestream’s in-process replica clients still bypass both options. CARLOS constructs them in [endpoint.go:133](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/lease/endpoint.go:133); they construct uninstrumented S3 clients at [replica_client.go:455](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/third_party/litestream/s3/replica_client.go:455) and `:610`. Task 1 needs an injectable meter option for those constructors and coverage in its guard.
4. **R1-4 — ADDRESSED.** Cache entries use the GET-returned ETag, with an interleaving test and failed-read protection. [Plan:185](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/plans/2026-11-27-s3-polling-3.md:185)
5. **R1-5 — ADDRESSED.** Task 4 adds the separate rebuild witness, two boxes, and separate alerts pins. [Plan:108](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/plans/2026-11-27-s3-polling-3.md:108)
6. **R1-6 — NOT ADDRESSED completely; P2 remains.** Whole-branch census coverage is fixed. However, [Plan:198](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/plans/2026-11-27-s3-polling-3.md:198) still permits tests of only touched packages instead of `make test`. That omits the mandatory all-package tests, formatting check and tagged vet. Remove that alternative; [AGENTS.md:247](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/AGENTS.md:247) requires the full gate.

**New problem — P2: Task 4’s bare `DirStore` fixture exercises a different listing path from production.**

[Plan:108](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/plans/2026-11-27-s3-polling-3.md:108) requires witnesses on `DirStore`, but it deliberately does not implement `BucketListDirs`. Consequently, [reconcile.go:3417](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/reconcile.go:3417) performs one flat `List("apps/")`; S3 takes the directory walk with per-account and per-app listings. The record-view rebuild also branches on this capability at [recordview.go:463](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/recordview.go:463). The resulting pins would miss regressions in production’s listing path.

**Fix:** Use a test adapter embedding `*release.DirStore` and implementing `BucketShapedListDirs() bool { return true }`, preserving its other optional interfaces. Assert that the witnesses take the bucket-shaped path. Keep ordinary `DirStore` unchanged.

**Fault family:** Witnesses must exercise production’s optional-interface paths.

No P1 remains. Apply the P2 corrections without reopening the review, per the stopping rule. No files changed or test suites run.

**ACCEPT**