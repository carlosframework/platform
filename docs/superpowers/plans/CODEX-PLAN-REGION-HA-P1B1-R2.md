- **r1.1 — Partly resolved, still P1:** the settle handles short delays, but multipart completion can outlast 60 seconds.
- **r1.2 — Resolved:** Task 3 fixes both retry predicates, updates fixtures, and adds a production-entry test.
- **r1.3 — Resolved:** `duplicateWake` and the acquire-time oracle make the replacement mutation catchable.
- **r1.4 — Partly resolved, still P2:** truth and eligibility are independent, but finalization can check liveness before a survivor’s settle timer has elapsed.
- **r1.5 — Resolved:** the drill bypasses graceful shutdown, checks non-marker ownership, observes expiry, and separates timing components.

Reviewed `region-ha-p1b1-takeover` at `c98b239bc601d4e999e0bf1be14f098d1719bf02`. No files changed, subagents spawned, or tests run.

1. **P1 — Tasks 1, 2, 4 and 5: the 60-second settle does not establish that outstanding replica uploads have finished.**

   The argument at [plan:22](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:22) assumes a fully received upload commits within seconds. The actual replica path uses the SDK’s multipart uploader: [replica_client.go:733](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/s3/replica_client.go:733), which calls `CompleteMultipartUpload` at [upload.go:888](/home/paulca/go/pkg/mod/github.com/aws/aws-sdk-go-v2/feature/s3/manager@v1.20.18/upload.go:888).

   AWS explicitly documents that this operation can take several minutes after receipt, sending whitespace while processing. An idle-request timeout therefore does not bound this operation. [https://docs.aws.amazon.com/AmazonS3/latest/API/API_CompleteMultipartUpload.html](https://docs.aws.amazon.com/AmazonS3/latest/API/API_CompleteMultipartUpload.html)

   **Failure scenario:** the old agent uploads all parts of an LTX file and sends the completion request, then dies. S3 has accepted the complete request and is still assembling the object. The replacement waits 60 seconds, acquires, and restores without that object. The old completion subsequently publishes into the same replica prefix. Its key contains transaction ranges, with no ownership generation or write condition ([replica_client.go:702](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/s3/replica_client.go:702)), so it can conflict with the replacement’s history.

   This applies both to a restarted agent and to a terminated box: closing the sender’s connection supplies neither an acknowledged abort nor a storage fence for an already accepted operation. Termination confirmation adds elapsed time, but establishes no upper bound on completion.

   Task 5 excludes this execution by making every late upload finish before `Settle` ([plan:214](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:214)). Consequently, its clean sweep would validate the assumed bound, not establish it.

   **Fix:** require generation-isolated storage with authoritative publication, or another enforceable storage fence, before enabling these acquisitions. Include an accepted multipart completion landing after takeover in the unmutated model. Keep both new acquisition rows disabled until that boundary is established.

   **Fault family:** I1, storage writes crossing ownership generations; carried from r1.1.

2. **P2 — Task 5: the final I5 check can still report a correctly refused takeover as stranded.**

   The confirmer’s settle starts at its **first evidence**, not at termination ([plan:125](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:125)). However, finalization advances time and then gives each survivor only one wake attempt ([plan:216](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:216)). The existing [world_test.go:537](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/sim/regionha/world_test.go:537) supplies no earlier confirmation attempts.

   **Failure scenario:** neither survivor queried the terminated owner during the random walk. After finalization’s advance, each first wake records its first evidence and correctly refuses pending settlement. I5 immediately fails, although another attempt after six ticks would succeed.

   **Fix:** after clearing faults and passing the independent visibility bound, give survivors a confirmation attempt, advance through settlement, then give them fault-free wake attempts before asserting I5. Keep this schedule independent of the mutated confirmer so `no-takeover` cannot suppress the check. Add a witness with no requests between termination and finalization.

   **Fault family:** liveness-oracle fairness and independence; carried from r1.4.

3. **P2 — Tasks 2, 4 and 6: the required drill measurements have no specified observation points.**

   Task 6 requires Describe counts from agent logs and each survivor’s first termination evidence ([plan:236](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:236)). Task 4 specifies only a successful-proof log after settlement and throttled error logs ([plan:183](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:183)). Task 2 specifies no logging or counters for actual Describe calls or `firstSeen`.

   **Failure scenario:** the drill records takeover time but cannot establish when that survivor first confirmed termination, or distinguish cached negative answers from repeated Describe requests. The required settle and request-rate measurements remain unverified.

   **Fix:** add observation points for actual Describe attempts and the first accepted termination evidence, including IID and timestamp, and specify how the drill collects them.

   **Fault family:** drill validity and recovery measurement.

The no-marker restore path checks out: acquisition preserves the classified view, [backend_exec.go:844](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/backend_exec.go:844) passes it to `restoreHA`, and [keep.go:70](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/hafresh/keep.go:70) refuses reuse without a marker. Database restoration is followed by clean files restoration, including the two file-based secrets, platform env, and wake state ([hawake.go:434](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/hawake.go:434), [hawake.go:605](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/hawake.go:605)).

The specified termination checks match the relevant identity/state checks in `Verify`; negative/error caching remains conservative. Old renewals are protected by the lock’s ETag. The existing same-box proof rejects hosts acquired by this process, while the control service restricts sweep access to the systemd main PID ([peer_edge.go:93](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/instancectl/peer_edge.go:93)). I found no additional console or CLI identity caller broken by Task 3.

No P3 findings.

This is round 2 of 3, with the storage-generation fault family unresolved in two consecutive rounds. Stopping rule 2 applies: the choices are an enforceable refusal gate, cutting these takeover paths, or establishing the invariant at one storage boundary with a witness. I recommend deferring both new rows pending that boundary, rather than another time-margin adjustment.

**NOT READY**