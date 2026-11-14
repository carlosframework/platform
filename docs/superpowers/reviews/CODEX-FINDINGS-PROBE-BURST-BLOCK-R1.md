Reviewed `4c6416787..374bcff00711d247235b7bab0425e3c5ac6f11d8`, round 1.

No P1 findings.

**P2 — Notice workers: a stale snapshot can prune a newly created peer.**

At [burst_notice.go:400](/home/paulca/github.com/carlosframework/platform-probe-burst-block-491/internal/edge/burst_notice.go:400), `burstPeerCurrent` reads the snapshot before acquiring `n.mu`, then prunes every peer using that snapshot.

Failure scenario: a worker captures a snapshot without Betty and pauses. The home map adds Betty; `sendBurstNotices` acquires `n.mu`, reads the newer snapshot and creates Betty’s worker and queue (lines 266–278). The paused worker resumes and prunes Betty using its older snapshot (lines 400–403). Betty’s queued notices are dropped as `Gone` despite her remaining eligible.

Fix: acquire `n.mu` before reading the home-map snapshot, matching `sendBurstNotices`. Add a deterministic concurrency test covering this ordering.

Fault family: peer reconciliation must not apply an older snapshot after newer peer creation. Fix within this round; no further review round required.

No P3 findings.

Census verdicts:

- **`internal/edge`: approve.** Read `burst_notice.go` lines 252–305 and 362–494, including the new check and its dispatch caller; also the changed tests and guard comments. The change adds no tenant-controlled root reads or execution paths and preserves signing and transport checks. The P2 concerns erroneous notice loss.
- **`internal/edgeguard`: approve.** Read [catalogue.go:114](/home/paulca/github.com/carlosframework/platform-probe-burst-block-491/internal/edgeguard/catalogue.go:114), lines 114–170, and the changed lookup test. Promotion changes the existing rule’s mode without adding input paths. Existing catalogue, static-file, fleet and record-only checks remain in place.

`git diff --check` passed. Targeted tests could not start: the read-only sandbox denied Go’s build-directory creation. No files changed; no full suites run.

**READY AFTER FIXES**