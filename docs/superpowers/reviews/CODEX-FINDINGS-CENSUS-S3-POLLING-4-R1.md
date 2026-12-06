Round 1/3, commit `b63f48a7b5296ad256b855e165c04f94d44bedba`, against `583fac44f`.

| Unit | Verdict and evidence |
|---|---|
| `retentionPass` | **APPROVE** — deletion still requires all protections when candidates exist; subtracting extra protections preserves eligibility. [retention.go:87](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/host/retention.go:87), [retention.go:448](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/host/retention.go:448). |
| `ReconcileConfig` | **APPROVE** — new fields default to the existing full scan; no new read source. [reconcile.go:247](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/reconcile.go:247). |
| `DirStore.Open` | **APPROVE** — hook is unset in production; existing path validation and open remain. [store.go:534](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/release/store.go:534). |
| `forwardView.retirements` | **APPROVE** — skipped hosts retain their forward rows; existing link and dispute protections remain. [forward.go:163](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/forward.go:163). |
| `Reconcile` | **APPROVE** — selection preserves applicable validation; filtered scans cannot certify departures, and skipped hosts cannot trigger retirement. [reconcile.go:1565](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/reconcile.go:1565), [reconcile.go:2638](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/reconcile.go:2638). |
| `passMayFilter` | **APPROVE** — admission, pending departures, and summary errors force full scans. Accepted-legacy disposition fits these agent-side reads. [reconcile_filter.go:180](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/host/reconcile_filter.go:180). |
| `reconcileSerializedAuth`, new location | **APPROVE** — serialization and existing hooks remain; admission gains a coverage check. Accepted-legacy disposition remains appropriate. [reconcile_filter.go:54](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/host/reconcile_filter.go:54). |
| `ReconcileConfig.passSelector` | **APPROVE** — reads existing route and journal state; either read failure selects everything. No store reads or writes added by the selector. [reconcile_judgeselect.go:104](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/reconcile_judgeselect.go:104). |
| `agent.go:reconcileSerializedAuth`, old location | **APPROVE** — accounted relocation: the old declaration is removed, with its reads separately inventoried and reviewed at the new location. [reconcile_filter.go:54](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/host/reconcile_filter.go:54). |

| Envelope | Verdict and evidence |
|---|---|
| `internal/activator` | **APPROVE** — locked inspection of existing replica policy and fence state; no authority added. [replicadeploy.go:115](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/activator/replicadeploy.go:115). |
| `internal/host` | **APPROVE** — replica holders remain selected, whole-set gates require full coverage, and retention retains deletion protections. The moves idle change matches the specified exception. [reconcile_filter.go:231](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/host/reconcile_filter.go:231), [movespass.go:1355](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/host/movespass.go:1355). |
| `internal/provision` | **APPROVE** — unread bodies remain selected; selected records retain record-before-slot observation and validation. No new root-followed input source. [judgeselect.go:89](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/judgeselect.go:89), [reconcile.go:1343](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/reconcile.go:1343). |
| `internal/release` | **APPROVE** — all three read methods use the optional test hook; production reads remain unchanged. [store.go:499](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/release/store.go:499). |
| `internal/rollout` | **APPROVE** — accessor covers notes, outcomes, and activator state without retaining `replicaMu` across the activator call. [replicas.go:118](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/rollout/replicas.go:118). |

Record-write census verdicts:

- **APPROVE Task 1** — walk remains read-only; fixture writers remain test support. [inventory:18](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/s3_polling_4_task1_census_test.go:18).
- **APPROVE Task 2** — record-key construction and write conditions remain intact; removal gains protection. [inventory:21](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/provision/s3_polling_4_task2_census_test.go:21).
- **APPROVE Task 7** — migration retains locked re-observation, admission, and absent-slot checks before writing. [lifetimes_migrate.go:526](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-4/internal/console/lifetimes_migrate.go:526).

Findings: **P1: none. P2: none. P3: none.**

Validation limitation: targeted census tests could not start because the read-only sandbox blocked Go’s build directory. No full suites ran; no files were edited. Approval is based on source review.

**READY**