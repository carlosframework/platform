Reviewed rev 2 at `fdb783cd0050c4aa9e8d278e349865fcc5aac32c`, round 2. Read-only; no files changed.

| Round 1 finding | Result |
|---|---|
| 1. Whole-reader failure gates | **ADDRESSED** — full judging retained when the identified gates control work. |
| 2. Marker-free apps and orphan cleanup | **ADDRESSED** — housekeeping passes remain unchanged. |
| 3. Duplicate seed hosts without snapshots | **ADDRESSED** — any seed or snapshot triggers the full walk. |
| 4. Judged `appNames` attribution | **ADDRESSED** — reader remains unchanged. |
| 5. Selection before judge retries | **ADDRESSED** — G2 explicitly concedes same-read detection of racing changes. |
| 6. Missing retained readers | **ADDRESSED** — alias counting and the per-app instances API are listed. |
| 7. Differential evidence | **ADDRESSED** — independent resets, broader comparisons and deterministic witnesses added. |

New findings:

1. **P1 — Import journals need selection even when their route row is gone.**

   **Invariant: filtering preserves import-journal refusal before destructive cleanup.** [Rule 2](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:68) covers local route rows, but journals can outlive those rows. This is an explicitly supported case in [seedrollback_test.go:846](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/seedrollback_test.go:846).

   Consider a journal whose route is absent, with one decodable, lifetime-valid record in another region, an empty `Channel`, and an aborted seed. Its app has no other selected record; no departure or ingress scan runs. None of rules 1–8 selects it.

   Today the empty-channel check sets `protect[host]` before scope filtering at [reconcile.go:1389](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/reconcile.go:1389). That protection makes `journalRecord` refuse the journal at [seedreconcile.go:523](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/seedreconcile.go:523).

   Under the filter, that protection disappears. The journal’s separate lifetime read accepts the record without checking its channel at [seedrollback.go:370](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/seedrollback.go:370). The aborted seed then starts rollback, including removal of the import’s marked local data despite the missing route at [seedrollback.go:149](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/seedrollback.go:149).

   **Required:** Explicitly select hosts named by import journals, including journals without route rows, and include their apps in rule 6. Add this deterministic case and compare journal transitions, fences and cleanup calls.

2. **P2 — The diagnostic-equivalence requirement contradicts the new idle filters.**

   **Invariant: the acceptance oracle matches the promised behavior.** G2 still promises identical refusals and errors, and [§4](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-4-design.md:147) compares logged refusals.

   With no seeds or snapshots and one unreadable slot, today’s seed sweep calls `jobFailed` at [seedsweep.go:213](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/seedsweep.go:213). That produces `JobFailed`; without the error, the job becomes `JobOK` at [jobs.go:220](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/jobs.go:220). Rev 2 skips the slot entirely, so this difference survives even with an unchanging store. Non-housekeeping run-sweep warnings and retention refusal logs have the same mismatch.

   **Required:** Explicitly document the diagnostic and job-status exceptions for skipped reads, and encode them in the oracle while preserving comparisons for actionable work.

**NOT READY**