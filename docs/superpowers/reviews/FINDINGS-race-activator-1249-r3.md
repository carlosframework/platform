Reviewed `3579a282f3e59e9b9e19949fc3a80d876d3160c9`, focusing on changes since round two.

No P1, P2, or P3 findings.

The round-two ownership problem is addressed: `setKnob` checks for an unowned running Service before registering a restore or writing the setting. Refusal leaves both untouched. The converted subtests establish their overrides before building their Services. I found no parallel test reaching `setKnob` in the call paths examined.

The dropped-entry watch is now reachable through the Service’s stop channel. Every resident lease watch uses that channel, initialized before the tracked Service is returned. `sync.Once` prevents duplicate closes. The wait includes short-lease one-shot stops; the subsequent production-goroutine join and Service synchronization precede restoration.

The remaining direct overrides match the brief’s exceptions: synchronous operations, mutex-protected seams, the explicitly joined HA recovery worker, or writes covered by an existing `setKnob` restore. I found no additional restore path violating the stated invariant.

Census verdicts:

| Unit or envelope | Verdict | Basis |
|---|---|---|
| `activator.go`, `type Service` | **APPROVE** | [Lines 1691–1699](/home/paulca/amadan.net/carlos/platform-race-activator-1249/internal/activator/activator.go:1691) add synchronization fields without adding input reads or authority. Production leaves `leaseWatchStop` nil and never waits on `leaseWork`. |
| `rootfs_service.go`, `Service.residentLeaseShort` | **APPROVE** | [Lines 983–1004](/home/paulca/amadan.net/carlos/platform-race-activator-1249/internal/activator/rootfs_service.go:983) retain the existing entry check, route reads, stop selection, and asynchronous execution. Each added count has a deferred decrement. The recorded `legacy` disposition remains appropriate. |
| Envelope `internal/activator` | **APPROVE** | Reviewed the fields above and [watch creation and execution, lines 902–967](/home/paulca/amadan.net/carlos/platform-race-activator-1249/internal/activator/rootfs_service.go:902). Watch accounting precedes launch and ends on every return. The added select case is disabled in production. No root input, termination check, or execution authority is broadened. |

Validation is limited to static review: `git diff --check` passed, but the seven targeted tests could not start because Go attempted to update `go.mod` on the read-only filesystem. Network restrictions also prevented reading amadan #1249; round history was taken from the checked-in briefs. No files were changed, reviewers spawned, or full suites run.

Round three has no P1 findings; the stopping rule ends this review here.

READY