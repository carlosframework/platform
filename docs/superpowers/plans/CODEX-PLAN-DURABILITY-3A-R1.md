Round 1 of 3, against `cdeccd08`. Source inspection only; no files changed or tests run.

1. **P1 · Task 4: A missing key disables mint protection.**

   **Evidence:** The [eligibility rule](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:447) excludes rows without `EscrowKey` or `FilesStore`, while [the mint rule](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:439) lets every other non-HA host mint. A nil guard permits minting in [ensureAdminToken](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/admintoken.go:217) and [ensureInstanceKey](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/instancekey.go:521).

   **Failure:** A rebuilt box has a valid bucket escrow but no usable secrets key. Instead of refusing restoration, it mints replacement secrets. Scheduled ticks also fall back to minting because `SecretsEscrowed` returns false.

   **Fix:** Separate eligibility from readiness. For an eligible host, missing key/store must refuse restore, mint and first launch. Test this through launch, backfill and scheduled-token wiring with an existing escrow.

   **Fault family:** Minting requires affirmative bucket evidence; unavailable protection must fail closed.

2. **P1 · Task 4: The ledger can restore stale secrets without detecting supersession.**

   **Evidence:** [The plan](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:468) opens a readable ledger without consulting storage. [OpenBaseline](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostfiles/publisher.go:132) trusts those bytes, and an unchanged [Commit](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostfiles/publisher.go:276) makes no request.

   **Failure:** Manifest B commits, then the agent crashes before replacing ledger A. After the local env is lost, restoration installs A’s secrets. Publishing those same bytes is unchanged relative to A, so no compare-and-swap detects B. A stale ledger lacking a secret can likewise authorize another mint before the eventual publish discovers the conflict.

   **Fix:** Keep ledger-only operation for unchanged sweeps. Refresh the bucket manifest before restoring missing files or deciding to mint, and reconsider the mint decision after supersession. Add crash-between-commit-and-ledger tests.

   **Fault family:** A cached publication baseline is not authoritative recovery or mint evidence.

3. **P1 · Task 4: First launch can use different secrets from its first escrow.**

   **Evidence:** [The prescribed order](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:473) reads `instanceEnvLayer`, then separately calls `publishEscrow`, which reads disk again. [instanceEnvLayer](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/replicakey.go:56) returns a captured map. HA already detects this race through [its acknowledgement check](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/hasecrets.go:234).

   **Failure:** First launch captures key A; an edit replaces the env with B; escrow commits B; the child receives A. Data written under A has no escrow containing A.

   **Fix:** Capture the own-env bytes once, publish and acknowledge those exact bytes, and derive the launch map from that capture. Test replacement between capture and publication.

   **Fault family:** First-launch secrets must equal the acknowledged escrow.

4. **P1 · Tasks 3 and 5: Legacy publishers can still upload plaintext after cutover.**

   **Evidence:** The [older-reader test](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:396) covers only an empty local env. An older binary can [keep a valid local copy](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/hawake.go:426), skip the missing-secret guard, and [publish the env raw](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/hafiles.go:398). Task 5 also [explicitly exempts raw publishers](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:575); [claim registration remains switch-enabled](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/host/claimfiles.go:215).

   **Failure:** Roll back a box after a clean sealed release: its local env survives, and the older publisher writes raw secrets again. Separately, enabling a parked claim/moves path still permits raw publication.

   **Fix:** Establish an enforced publisher release floor before cleanup, including rollback handling. Refuse parked publication paths before their first write until converted. Add an older-binary witness with a valid kept env and negative tests for the parked switches.

   **Fault family:** Sealed cutover must exclude every plaintext publisher.

5. **P1 · Tasks 2, 3 and 6: Raw-object cleanup is incomplete and breaks retained restores.**

   **Evidence:** [RetireRaw](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:292) returns objects named by the opened manifest; [Task 3 deletes them immediately after commit](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:371). Every changed body gets a [new immutable object key](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostfiles/publisher.go:164). Restore [fetches that exact key](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostfiles/restore.go:324), without a version ID.

   **Failure:** Earlier raw env/trio objects remain current, readable objects after cleanup, so the copier still encounters plaintext. Conversely, deleting the latest raw objects makes retained pre-cutover manifests unrestorable. A crash after committing retirement but before deletion also loses the automatic cleanup list; reopening sees no raw entries.

   **Fix:** Specify a durable, restartable migration covering historical and abandoned raw objects, with a policy that preserves the retained restore window. Require verified sealed replacements before destructive retirement. Test multiple raw revisions and crashes at each cleanup boundary before closing #477.

   **Fault family:** Secret-object retirement must preserve recoverability and account for every plaintext object.

6. **P1 · Task 1: The classifier’s ordered rules fail its required tests.**

   **Evidence:** [Rule 2](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:131) immediately classifies non-dot nested names that do not belong to the host as `App`. [belongsTo](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/layout/extras.go:54) returns false for `launch.run.json` and `launch.gen.7.json`. The [required test](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:164) expects `Never`; rule 6 is unreachable for them.

   **Failure:** Implementing the stated first-match rules fails the test. It also marks launch descriptors containing environment values as publishable; [writeLaunchFor](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/prepare.go:338) includes `Env`.

   **Fix:** Apply the nested platform-name checks before the generic nested `App` fallback.

   **Fault family:** Platform metadata must be excluded before default app classification.

7. **P1 · Tasks 2 and 6: The existing sealing guard rejects the implementation.**

   **Evidence:** Task 2 [requires a new `appconfig.SealBound` call](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:331). The existing module-wide [allowlist](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/sealkey_guard_test.go:89) contains no hostfiles caller, and [the test reports every unapproved use](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/sealkey_guard_test.go:481). The plan never updates it.

   **Failure:** The prescribed implementation fails `TestOnlySealKeyForBuildsSealers` in CI.

   **Fix:** Include a narrowly scoped, independently reviewed allowlist entry for the escrow sealing funnel and run this targeted guard during Task 2.

   **Fault family:** New sealing authority must satisfy the existing module-wide guard.

8. **P1 · Tasks 3 and 4: Fleet key replacement can orphan the new escrows.**

   **Evidence:** Escrows use [the fleet’s current secrets key](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:22). Replacement is blocked through [fleetHasSealedValues](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/fleetsecretskey.go:121), which calls [appSealedVars](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/console/fleetsecretskey.go:349). That function reads configuration bundles, environments and overlays, not files escrows.

   **Failure:** A fleet app has no configuration secrets but does have escrowed instance keys. Key replacement is allowed. After the old private key and local files are lost, the escrow cannot be restored.

   **Fix:** Include escrow ownership in key-retirement protection, or conservatively refuse replacement while such escrows may exist. Test replacement with an escrow and no configuration secrets.

   **Fault family:** A sealing key must remain available for every retained ciphertext it protects.

9. **P2 · Task 5: The proposed guard does not prove that each staging call is classified.**

   **Evidence:** [The guard rule](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:559) inventories enclosing functions and checks for a `pubclass` reference. Adding an unclassified `Stage` inside an already listed function passes that rule. It also omits `(*hostfiles.Prepared).Stage` and `StagePlatform`, although [buildPrepared uses those methods](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/host/movesfiles.go:250).

   **Failure:** A new raw-trio staging call inside `publishEscrow` is accepted because the function already references `pubclass`. Prepared publication can escape the inventory entirely.

   **Fix:** Check each staging operation’s relationship to the classifier, covering both publisher types. Add fixtures for an unclassified call inside an approved function, an ignored classifier result, a nil skip through a variable, and prepared staging.

   **Fault family:** Guard coverage must follow each publication operation and its classification result.

10. **P2 · Task 4: The sweep violates the one-minute deadline and can starve hosts.**

    **Evidence:** [The plan acknowledges four minutes for 252 hosts](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:25). [The sweep always starts in host order and stops after 32 publications](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md:536), while [the spec requires publication within a minute](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:1162).

    **Failure:** A burst exceeding 64 changed hosts misses the deadline. If the first 32 hosts change every interval, later hosts can remain deferred indefinitely.

    **Fix:** Use fair scheduling and sufficient bounded throughput to meet the deadline. Test a large burst and continuously changing early hosts.

    **Fault family:** Bounded publication work must still provide bounded waiting time.

NOT READY