Reviewed `region-ha-p1b1-takeover` at `c5e8bde0a2601a9fe01dffa8edf2ae79ef2dde23`. No files changed, subagents spawned, or tests run.

1. **P1 — Tasks 1 and 4: takeover does not fence outstanding data uploads.**

   The new rows permit immediate acquisition after termination or the same-box proof ([plan:80](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:80)). The conditional write protects `lock.json`, but replication uses the ordinary replica client without a lease-generation fence ([lease.go:429](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/lease/lease.go:429)). Its LTX keys contain transaction ranges, and uploads carry no write precondition ([replica_client.go:702](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/s3/replica_client.go:702)). Files publication checks the manifest’s ETag, independently of the lease ([publisher.go:291](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/hostfiles/publisher.go:291)).

   **Failure scenario:** an old process sends an upload, then dies before receiving its result. The replacement acquires and restores before that upload commits. The old upload subsequently changes the replica or manifest after restoration; an LTX upload can collide with the replacement’s transaction range. Process death and empty cgroups do not establish that a remote request has settled. S3 provides no atomic relationship between updates to these separate keys. [https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html](https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html)

   **Fix:** specify storage fencing for both replica and manifest publication before enabling these rows—for example, generation-isolated data with authoritative conditional publication. Add a witness that delays an already-sent upload until after takeover and restore. Old lease renewals themselves are protected by the lock ETag; that protection must extend to data.

   **Fault family:** I1, storage writes crossing ownership generations.

2. **P1 — Task 3: an incomplete initial identity can permanently disable HA acquisition.**

   Task 3 requires all identity fields and changes the retry loop’s completion condition ([plan:138](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:138)), but the production caller starts that loop only when `self.IID == ""` ([agent.go:232](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/host/agent.go:232)).

   **Failure scenario:** the initial document supplies an instance ID but omits account or region—the partial-document case Task 3 explicitly tests. Every HA acquire refuses, yet no retry starts, even when IMDS subsequently returns a complete document. Testing `haSelfRetry` directly misses this.

   The existing retry test also supplies only `instanceId`; under the proposed completion condition it times out unless updated ([haself_test.go:73](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/host/haself_test.go:73)).

   **Fix:** use the same completeness predicate when starting and completing retries. Add a production-entry test covering partial initial identity followed by complete identity, and update the existing retry fixture.

   **Fault family:** identity admission and recovery liveness.

3. **P1 — Task 5: `early-retake-own-process` cannot produce its promised I1 failure in the existing model.**

   The plan requires dropping only `AcquiredHere` to produce “two awake entries on one box” ([plan:196](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:196)). However:

   - The remaining proof still requires the slice to be empty ([actions_test.go:17](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/sim/regionha/actions_test.go:17)).
   - Requests do not acquire while an entry exists ([actions_test.go:822](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/sim/regionha/actions_test.go:822)).
   - `startWake` overwrites the single entry for that host ([actions_test.go:289](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/sim/regionha/actions_test.go:289)).
   - The write oracle compares box identity and PID, not acquisition generation ([invariants_test.go:80](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/sim/regionha/invariants_test.go:80)).

   **Failure scenario:** the required mutation remains undetected, so Task 5’s “every rule caught alone” gate cannot pass through the stated mechanism.

   **Fix:** explicitly model a retained old lease/publisher while tenant processes are absent, permit the second acquire attempt, and distinguish acquisition generations in the write oracle. Alternatively, test the forbidden acquisition directly with an I3 oracle. Specify a witness reachable under the single mutation.

   **Fault family:** simulation fidelity at the acquisition-generation boundary.

4. **P2 — Task 5: I5 counts unsuccessful opportunities as proof of stranding.**

   The plan injects describe errors on 10% of calls, then declares a host stranded after every survivor has attempted a wake ([plan:192](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:192)).

   **Failure scenario:** every survivor’s attempt receives an injected error; correct refusal is reported as an I5 violation. With no survivors, “every surviving box” is vacuously satisfied. Also, if I5 reads the mutated confirmation function, `no-takeover` can suppress its own oracle precondition. Existing finalization neither supplies takeover attempts nor defines these distinctions ([world_test.go:537](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/sim/regionha/world_test.go:537)).

   **Fix:** define termination visibility independently of the mutated confirmer, require an eligible survivor, clear transient faults, and supply completed fault-free wake attempts before checking I5.

   **Fault family:** liveness-oracle fairness and independence.

5. **P2 — Task 6: graceful shutdown can bypass both intended drill cases.**

   Steps 4–5 use ordinary EC2 stop and terminate operations while expecting a held, non-marker lock ([plan:212](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/docs/superpowers/plans/2026-10-27-region-ha-p1b1-takeover.md:212)). These operations attempt graceful OS shutdown. [https://aws.amazon.com/about-aws/whats-new/2025/07/amazon-ec2-skip-os-shutdown-option-during-stop-terminate/](https://aws.amazon.com/about-aws/whats-new/2025/07/amazon-ec2-skip-os-shutdown-option-during-stop-terminate/)

   The agent calls `svc.Shutdown` ([agent.go:1107](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/host/agent.go:1107)); a successful HA stop publishes a release marker ([activator.go:4498](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/activator.go:4498)). A survivor may therefore acquire legitimately before termination confirmation. The stop drill’s “never taken” assertion can fail on correct behavior, and the takeover drill can exercise marker acquisition instead.

   The five-minute stop observation also cannot guarantee “held, then refused”: the lease TTL is fifteen minutes ([lease.go:40](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/lease/lease.go:40)).

   **Fix:** explicitly bypass graceful shutdown within the approved disposable-box scope; verify C owns a non-marker lock before and after fault injection. Observe through its recorded expiry to test expired refusal. Record termination confirmation and restore duration separately: §9.8 describes estimates, not an unconditional three-minute guarantee.

   **Fault family:** drill validity and recovery measurement.

The no-marker restore path itself checks out: the acquired view reaches `restoreHA`, `DecideKeep` rejects a missing marker, and restoration replaces the database, files, platform env and wake state ([backend_exec.go:844](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/backend_exec.go:844), [hawake.go:434](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/hawake.go:434), [hawake.go:605](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b1/internal/activator/hawake.go:605)). No P3 findings.

**NOT READY**