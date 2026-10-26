- **R1 P1 — Detached work escapes the drain: partly resolved.** Workers are counted, but status can miss a worker that starts during its scan.
- **R1 P1 — Ambiguous mode write: resolved.** Every failed write clears the cached state and ETag.
- **R1 P2 — Begin performs the status scan: resolved.** Begin and cancel return transition results directly.
- **R2 P1 — Abort hides a running upload: partly resolved.** The counter survives abort, but the sampling race below remains.

1. **P1 — Drain can report zero while an upload is writing (§3a.2).**

   `hostsStatus` samples the worker count at [hostsused_window.go:83](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_window.go:83), before scanning records. An existing import can subsequently start its counted worker at [apiinstanceimport.go:461](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/apiinstanceimport.go:461).

   **Failure scenario:** open the window with an import awaiting upload. Pause status before its record scan, after it sampled zero workers. Start the upload, let it pass its record recheck, and block its snapshot PUT at [apiinstanceimport.go:616](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/apiinstanceimport.go:616). Abort the import, then resume status. The scan excludes the aborted seed, producing zero drain counts while the PUT remains outstanding. Complete uses the same sampling at [hostsused_inventory.go:417](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_inventory.go:417).

   **Fix:** detect worker starts across the scan—for example, validate a worker-start generation and current count under the counter’s mutex, retrying or refusing when the generation changes. Add a real-door witness with the ordering above. The existing witness starts the worker before status, so misses this race.

   **Fault family:** drain completeness—zero must mean no admitted creation or movement remains.

2. **P1 — Census fingerprints still describe the original Task 5 commit (census bookkeeping).**

   The console and provision fingerprints at [plan14-root-reads-nearest-region-b.tsv:11](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/provision/testdata/plan14-root-reads-nearest-region-b.tsv:11) still match `58873885`. Recomputing the census’s hashing algorithm against the reviewed commit gives:

   | Package | Recorded prefix | Actual prefix |
   |---|---|---|
   | `internal/console` | `cfe2313b` | `9e7b9452` |
   | `internal/provision` | `5d5186ec` | `c48a7af3` |

   **Failure scenario:** `TestPlan14RootReadCensus` rejects these mismatches through [plan14_root_reads_test.go:658](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/provision/plan14_root_reads_test.go:658), blocking the required gate.

   **Fix:** regenerate the proposal against the final code and obtain the required independent approval for the changed envelopes.

   **Fault family:** census approval must cover the code being merged.

These P1s have different causes. Refusing activation while seed/import work can still start, or cutting that feature, would remove the drain case if enforced atomically with admissions. Neither addresses the stale census. Round 3 exhausts this review’s budget; another round requires Paul’s approval.

The four targeted regression tests could not start because the read-only sandbox blocked Go’s work-directory creation. The reviewed Go files passed formatting checks. No files changed, no subagents spawned, no full suites ran, and `GOCACHE` remained unset.

**NOT READY**