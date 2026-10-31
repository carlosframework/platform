- **Round 2 finding 1: Closed by Paul’s ruling.** The latch and downgrade checks are removed; rollback remains unchanged ([plan:7](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:7)).
- **Round 2 finding 2: Still open.** HTTP creation gains the account lock, but lifetime recovery writes instance records without it ([lifetimes_recovery.go:80](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/lifetimes_recovery.go:80)). Finding 1 below.
- **Round 2 finding 3: Closed.** `RefuseSecretsAt(*os.File)` matches the existing descriptors; `buildPrepared` derives one from its open `os.Root` ([plan:614](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:614), [plan:629](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:629)).
- **Round 2 finding 4: Still open.** Reassignment, mixed aliases and forwarded skips are addressed, but interface staging calls remain outside the guard’s target definition ([plan:759](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:759)). Finding 2 below.
- **Round 2 finding 5: Closed.** The faulty release comparison disappears with the downgrade check ([plan:7](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:7)).
- **Round 1 P1-4: Closed for its previously identified publication sites under Paul’s ruling.** Task 5 refuses their raw-env writes and checks their open files directories ([plan:628](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:628)).
- **Round 1 P1-8: Still open.** The recovery writer preserves the fleet-key race described below.
- **Round 1 P2-9: Still open.** The guard still misses publication through an interface.

Reviewed rev 3 at `14cfdaeb`, unchanged at checkout `7f28c1c7`. Source inspection only; no files changed, subagents spawned, or tests run.

1. **P1 · Task 6: Lifetime recovery bypasses the account lock.**

   **Evidence:** [The plan:691](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:691) claims the HTTP create door is the only exec/rootfs record creator. However, [recovery:80](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/lifetimes_recovery.go:80) takes only app and hostname locks, then [recovery:233](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/lifetimes_recovery.go:233) calls `allocRecordLocked`, which [creates the record:431](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/lifetimes_create.go:431). Task 6 changes neither path.

   **Failure scenario:** A failed create leaves a pending allocation without a bucket record. Replacement checks the fleet and finds no instances. While replacement is parked after that check, recovery publishes the record without waiting for its account lock. The instance can launch and escrow under key A before replacement commits key B. Replacing A on the box then strands that escrow.

   **Fix:** Include allocation recovery in the same account exclusion, acquired before app and hostname locks. Add a witness through `recoverLifetimes` while replacement is parked after its membership check.

   **Fault family:** A sealing key must remain available for every ciphertext it protects. Continues R1 P1-8 and R2 finding 2.

2. **P2 · Task 7: Interface calls escape the publication guard.**

   **Evidence:** [The target definition:759](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:759) names concrete `Publisher` and `Prepared` methods. The existing [PlatformStager interface:12](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostfiles/relay.go:12) exposes `StagePlatform`.

   **Failure scenario:** Outside `hostfiles`, assign a publisher to `hostfiles.PlatformStager`, then call `StagePlatform(ctx, hostfiles.EnvItem, raw)`. Type information resolves that selector to the interface method. It is neither a listed concrete staging function nor a function-typed alias, so the stated guard misses it.

   **Fix:** Cover interface dispatch to staging methods, including equivalent local interfaces, and add an interface fixture. `go/packages` supplies the required type information; the target rule must require this check.

   **Fault family:** Guard coverage must follow every publication operation and its classification result.

3. **P2 · Task 1: The raw-secret predicate rejects legitimate app files.**

   **Evidence:** [The required table:225](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:225) marks `sub/shop.example.com.env` raw. Yet [the classifier rules:167](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:167) classify that file inside `<host>/` as App. Also, the string `host.env` cannot distinguish the platform item from an app entry with the same name. [Sync publication:159](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostfiles/sync.go:159) preserves app entry paths.

   **Failure scenario:** An app legitimately keeps either filename. The newer publisher uploads it, the detector reports a raw-secret regression, and the future copier refuses its backup.

   **Fix:** Give the predicate enough context to distinguish platform items from entry paths and their publication root. Align its table with the classifier’s reserved locations.

   **Fault family:** Secret classification must distinguish platform-owned locations from app-owned filenames.

4. **P2 · Task 5: Deleting sealed items erases the detector’s evidence.**

   **Evidence:** [RawAfterSealed:615](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:615) requires a sealed item still to exist. [Task 3:401](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:401) deletes absent sealed items, and [StagePlatformDelete:30](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostfiles/platform.go:30) removes their map entries completely.

   **Failure scenario:** After all three sealed items are deleted, an older publisher adds a raw item. `RawAfterSealed` returns nil, although publication previously crossed the sealing boundary.

   **Fix:** Preserve cutover evidence in the existing manifest using a platform item older publishers retain. Test sealing, deletion of every sealed item, and subsequent raw publication. This requires no additional request.

   **Fault family:** Regression detection needs persistent evidence of the sealing transition.

5. **P2 · Task 6: The race witnesses are not deterministic as specified.**

   **Evidence:** [The first witness:720](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:720) relies on no response after 100 ms. The second observes `after-claim-check`, which runs [before further validation:1777](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/apiinstances.go:1777), well before account-lock acquisition.

   **Failure scenario:** A broken implementation passes because the competing handler has not reached the contested section before the parked operation is released.

   **Fix:** Wait until the contender is queued on the account lock before releasing the first operation. The repository already provides [waitForWaiter:144](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/restore_test.go:144).

   **Fault family:** Concurrency witnesses must establish the contested ordering.

There is one remaining P1: incomplete account-lock coverage across creation and recovery. Refusing fleet-key replacement while pending allocations can create members would remove this case; cutting key replacement would also remove it. Extending Paul’s chosen lock to recovery preserves replacement. There is no fourth review round; Paul decides the disposition.

NOT READY