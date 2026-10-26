Round 1 dispositions:

- **P1 1 — Partly resolved:** unfinished seed records are counted, but abort can hide a running upload.
- **P1 2 — Resolved:** `hostsTransition` clears cached state and ETag on every failed write.
- **P2 — Resolved:** begin, cancel and close-fleet return their transition result without the status scan.

**P1 — Terminal seed state does not prove the detached worker has finished (Task 5, §3a.2).**

**Fault family:** drain completeness — zero must mean no admitted creation or movement remains.

`seedEnded` excludes aborted and rolled-back seeds from the drain at [hostsused_window.go:129](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_window.go:129). However, the import abort handler writes `aborted` without waiting for the upload at [apiinstanceimport.go:875](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/apiinstanceimport.go:875).

**Failure scenario:** an upload passes its record recheck and pauses inside `putSnapshot` at [apiinstanceimport.go:615](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/apiinstanceimport.go:615). Abort succeeds; then `begin` opens the window. With the create handler finished, its allocation settled and the seed now excluded, all drain counts can be zero. Scanning can start while the detached upload can still write its snapshot. The subsequent record transition may fail, but that happens after the data write. `complete` uses these same insufficient counts at [hostsused_inventory.go:411](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_inventory.go:411).

The new witness inserts seed states directly; it never runs an upload concurrently with abort, so it misses this case ([hostsused_window_test.go:237](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-b-review/internal/console/hostsused_window_test.go:237)).

**Concrete fix:** retain drain accounting for detached workers through their last write, independently of record state, while preserving record-based accounting across restarts. Add a real-door witness that blocks the snapshot PUT, aborts, opens the window, and verifies that drain and completion remain blocked.

This repeats round 1’s P1 fault family, so the review stops under the brief and stopping rule 2. Before another fix, choose between refusing window entry while detached work remains, cutting detached seed/import support from this slice, or enforcing worker-lifetime accounting centrally with a guard test. I recommend the central accounting approach.

The three named regression tests could not start: the read-only sandbox prevented Go from creating its work directory. `GOCACHE` was unset. No files changed, no subagents spawned, and no full suites ran. The remaining review scope was not completed after the mandatory stop.

**NOT READY**