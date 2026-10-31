Reviewed rev 2 at `4a7540cea5b2836133406285718d61066723c00f`, round 1 of 3. No files changed, subagents spawned, or tests run. Section 4.2’s live facts were assessed only for internal consistency.

### P1

1. **§5.6, §8 — A stale heartbeat does not fence the old box.**

   `restore-box` admits replacement once the old edges file is 15 minutes old ([design:547](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:547)). An agent can stop publishing while its tenant processes remain alive. New box prefixes separate box-wide replicas, but instance locks and `files/0/` remain shared. HA explicitly refuses another owner’s expired lock without termination proof ([acquire.go:93](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hafresh/acquire.go:93)).

   **Failure:** restore proceeds during a partition; the original box resumes alongside its replacement. Section 8’s instruction to stop it when the regional API returns leaves that interval open.

   **Fix:** require an enforceable administrative fence before enabling replacement writers, including a provider-neutral manual procedure. Explicitly reject group-box restore and require a distinct replacement reference. Restore must also hold the agent and snapshot publisher stopped until installation finishes.

   **Fault family:** replacement admission must prove exclusive execution authority.

2. **§5.5–§5.6, §8 — Restoring copied HA locks into another region strands hosts.**

   The copier copies whole buckets, current versions included, and region recovery seeds those objects into new buckets ([design:502](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:502), [design:661](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:661)). An acquired HA lock still names the old instance. Its replacement can confirm termination only in its **own account and region** ([confirm.go:27](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/termfence/confirm.go:27)).

   **Failure:** an Ireland host was awake when copied. Recovery in another region cannot prove its old owner terminated, so it remains refused after lease expiry. Simply omitting the lock also fails: HA acquisition refuses an absent lock over a populated prefix ([ha.go:99](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/lease/ha.go:99)).

   **Fix:** define an offline, fenced recovery operation that installs valid coordination state for restored data. Preserve ordinary HA acquisition rules; do not weaken termination checks.

   **Fault family:** restored data must have coordination state usable by its new execution authority.

3. **§5.1, §5.3 — Multi-database replication leaves the single-database HA recovery proof unchanged.**

   The design adds every instance database under one lease, while saying HA’s release-marker rule remains unchanged ([design:310](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:310), [design:418](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:418)). That proof carries one TXID and one database identity ([lock.go:16](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hafresh/lock.go:16), [keep.go:86](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hafresh/keep.go:86)); HA restore restores only `p.dbPath` ([hawake.go:434](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/hawake.go:434)).

   **Failure:** a secondary database changes after release, but the primary database and host-files digest still match. The old keep decision accepts it. After total disk loss, local discovery also cannot reconstruct the secondary database inventory.

   **Fix:** specify a durable database inventory, distinct replica subprefixes, whole-set restore, and a release/keep proof covering every member and membership change. Retain `ActivatorLeased()` as the box-wide exclusion, including resident rootfs instances.

   **Fault family:** positive-proof recovery must cover the complete replicated database set.

4. **§5.3 — Reusing HA publication does not cover all promised files.**

   The reused publisher opens only `<instance-dir>/<host>/` ([hafiles.go:371](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/hafiles.go:371), [harecord.go:29](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/activator/harecord.go:29)). The layout code explicitly preserves sibling trees such as `<host>-blobs` in the instance directory ([extras.go:16](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/layout/extras.go:16)). Additionally, `hostfiles` skips individual files over 64 MiB ([manifest.go:21](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostfiles/manifest.go:21)).

   **Failure:** a nested host’s sibling blob tree, or a 100 MiB upload, survives locally but has no restorable copy. Publishing every 15 minutes never closes either gap.

   **Fix:** define the complete file inventory for flat and nested layouts, including sibling trees. Provide streaming/chunked publication for supported large files and explicit coverage failures for unsupported entries before declaring a host durable.

   **Fault family:** every promised durable file must belong to a restorable publication set.

5. **§5.5, §9 — Daily discovery leaves a gap in the one-hour offsite recovery promise.**

   “Changing prefixes” are copied every 15 minutes, but everything is discovered only daily ([design:509](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:509)). No mechanism identifies a newly active prefix between full listings. The existing change index does not cover data-bucket replicas or tenant-store writes ([changeindex.go:50](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/release/changeindex.go:50)).

   **Failure:** a previously inactive instance starts writing, or a new store receives uploads just after discovery. Those bytes can remain uncopied until the following day while the known changing prefixes remain current.

   **Fix:** require bounded discovery of every eligible bucket and prefix within the recovery window. Choose and budget either complete rotating scans or a durable change feed, including its fallback. Copier freshness must measure that complete coverage.

   **Fault family:** offsite discovery latency must fit the promised recovery-point objective.

6. **§5.5 — A completed object-copy pass is not necessarily a restorable checkpoint.**

   The design specifies LIST, ETag/size comparison, GET and PUT, but no consistent publication boundary ([design:509](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:509)). A file manifest references immutable payload objects, which restore must fetch ([restore.go:323](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostfiles/restore.go:323)).

   **Failure:** the copier lists a prefix; an app then publishes a new payload and replaces its manifest. An unconditional GET copies the new manifest, but the earlier listing omitted its payload. The pass can finish with an unrestorable manifest. Object lock preserves those incomplete bytes without repairing them.

   **Fix:** pin mutable source versions or use conditional reads, copy and verify each manifest’s complete dependency set, and advance a destination recovery checkpoint only after that set exists. Define `--at` against completed checkpoints and retain an earlier valid checkpoint through failed passes.

   **Fault family:** an advertised recovery point must contain a complete, internally consistent object set.

### P2

7. **§5.4 — Removing claim requirements does not make host-env escrow suitable for fixed boxes.**

   The proposed edits concern required variables ([design:453](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:453)). However, `Fetch` unconditionally stamps `CARLOS_BOX_REFERENCE=group` ([hostenv.go:335](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostenv/hostenv.go:335)); the allowlist also excludes fleet, tunnel and other box-specific settings ([hostenv.go:50](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/hostenv/hostenv.go:50)).

   **Failure:** restoring a fixed platform box through this path gives it group identity or omits settings needed for its role.

   **Fix:** specify explicit fixed/group modes and a per-box settings scope. Name which excluded settings are restored separately.

   **Fault family:** configuration recovery must preserve the box’s role and identity class.

8. **§5.6 — Fleet boxes lack the registry snapshot required by restore-box.**

   Restore step 4 requires the dead box’s latest registry snapshot ([design:554](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:554)). That publisher explicitly skips fleet boxes ([snapshot_loop.go:194](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/host/snapshot_loop.go:194)).

   **Failure:** an owner possesses the fleet key and database replicas but cannot follow the documented registry-restore step.

   **Fix:** define fleet recovery from its box-wide registry replica, or add an appropriately scoped fleet snapshot. State its storage location and owner-authorized access path.

   **Fault family:** every supported box kind needs a named source for each restore prerequisite.

9. **§5.2, Q6(a) — Remembering the previous change counter does not fully close freshness detection.**

   The proposed improvement compares today’s replica with the previous source watermark ([design:366](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:366)). The current watermark reads only the main database header; the code documents that WAL-only progress can make a stale replica appear current ([check.go:129](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/lease/check.go:129)).

   **Failure:** replication stops while writes accumulate in an uncheckpointed WAL. Successive drills observe the same source counter and continue passing.

   **Fix:** define a WAL-aware freshness witness, or conservatively report freshness unknown when currency cannot be proved. Describe Q6(a)’s remaining limitation without choosing another option for Paul.

   **Fault family:** restore integrity must not be presented as proof of replication currency.

10. **§5.2, §5.4–§5.6 — Scheduled proof does not cover the operator archive or offsite copy.**

    Operator archives have only a manually invoked check mode and explicitly no alert ([design:470](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:470)). Offsite restoration appears as a rehearsal, without a recurring schedule ([design:578](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:578)).

    **Failure:** the weekly archive refresh is forgotten, or the encrypted destination becomes unreadable while copying still succeeds. Neither condition necessarily alerts.

    **Fix:** schedule archive checks with overdue/failure notification and recurring offsite-only restore/decryption drills. Keep their failure delivery outside the console box, without placing the offsite private key on the copier.

    **Fault family:** every claimed recovery source needs recurring proof and an independent failure signal.

11. **§5.5, §9 — Encrypted copies cannot use raw source/destination ETag and size equality.**

    The copier compares ETag and size, then encrypts destination objects ([design:509](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:509), [design:525](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:525)). Ciphertext has different bytes and size. Existing mirroring already uses receipts when source and destination ETags differ ([mirror.go:111](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/internal/lease/mirror.go:111)).

    **Failure:** unchanged objects repeatedly appear changed, causing repeated GETs and uploads and invalidating §9’s “per new or changed object” budget.

    **Fix:** persist source identity/version and destination ciphertext identity in acknowledged copy receipts. Include receipt operations in the request budget.

    **Fault family:** incremental-copy accounting must compare source identities across encryption.

12. **Q5(a) — A compromised copier can still read plaintext from AWS.**

    Q5(a) says holding only the public key means a compromised copier can read nothing it copied ([design:758](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:758)). The copier retains source GET authority and receives unsealed databases and objects before encryption ([design:492](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:492)).

    **Failure:** an attacker controlling the copier reads source plaintext or intercepts it before sealing.

    **Fix:** describe the actual guarantee: the public key cannot decrypt existing destination ciphertext. Source-read authority and plaintext processing remain trusted. The recommendation can remain unchanged.

    **Fault family:** encryption claims must match the copier’s full capabilities.

13. **§6 — The implementation order puts recovery late and separates prerequisites incorrectly.**

    Escrow is step 5, although it uses files publication delivered at step 7; restore-box and its rehearsal wait until step 8. The copier is also declared independent of everything before it ([design:623](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/durability/docs/superpowers/specs/2026-10-23-durability-design.md:623)).

    **Failure:** separate plans either duplicate publication machinery or leave escrow incomplete. Several substantial changes land before anyone can demonstrate box recovery.

    **Fix:** move a minimal fenced restore and rehearsal alongside early escrow work. Deliver the necessary publication foundation with escrow, then expand file coverage. Distinguish the copier’s independent development from its readiness dependencies.

    **Fault family:** each implementation slice must deliver usable behavior with its prerequisites satisfied.

`#284` slice A remains an ordering dependency, as the design already states; it does not independently block this design review. Q3 correctly discloses the regions currently left uncopied.

**NOT READY**