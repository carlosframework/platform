# Census proposal: claim-step8-readiness

Status: RULED (platform-1e, 2026-10-20): accepted as proposed. Overlay `internal/provision/testdata/plan14-root-reads-claim-step8-readiness.tsv`, loaded last (after `claim-guard-umask`), every row `rev3=census-ruling-claim-step8-readiness`. The 9B8 addendum is `internal/provision/claim_step8_readiness_census_test.go`. No accepted-legacy row is added, so the seal stands.

## What changed

Dev cohort-1 step 8 readiness (Paul's approval of 2026-10-19; controller rulings R1 to R5):

- **R1 (S1).** `carlos system claims run` gains `backfill-collect` and `backfill-adopt` on the trusted signer. Collect writes the signed collecting plan at `control/hosts-backfill.json`, create-only, freezing every instance record the bucket lists (`hostops.Apps`, `hostops.Records`, the census's own listing). Adopt advances it to adopting under If-Match through the existing `hostops.Backfill.Publish`, which now takes each host's box and region from the one box whose signed census report names it, then reads the plan back through `Backfill.VerifyAdopting`, the adopters' own acceptance. The migration census reports an ordinary legacy route row as the box's route installation of its frozen record, so adoption can name this box.
- **R2 (S2).** The migration census classifies leo's real tree: the window's `/dev/null` masks (only with `journal-migrate --window`, only for the twelve window units, only with each original held), the edge's certificate cache and the box's own files (in the classes every claim census shares), a reported route installation's instance directories, program file and live link, and a frozen record's retained leftovers with no row and no claim. A refusal names the path.
- **R3.** journal-migrate's public floor directories and install-control's retry directory are made with `mkdirAllExact` (#317), so a umask 077 shell leaves them 0755.
- **Found by the witness.** A box with no legacy journal directory (leo) failed the import: the copy named each missing file while the identity said `absent`. `MigrateLegacy` now treats both as nothing to import.

Ruling 6: every new or widened entry is reached only from claim-mode code (`TestStep8CensusChangesReachOnlyClaimMode` pins the callers): journal-migrate refuses without `CARLOS_HOST_CLAIM`, the root migration runs only inside it, the shared census classes are read only by the claim assembly, root's claim inventory startup and the migration, and the retry directory is prepared only with a census or claim units on. The backfill phases run only from `claims run` on the signer.

## Units (root-read census)

| Unit | Change | Class | Executing identity |
|---|---|---|---|
| `internal/claimactivation/runner.go` `Runner.Run` | two phases and their one allowed key | authority F,G,J4 (as ruled for claim-step6-artifacts) | `carlos system claims run`, explicit operator CLI, uid 0 on the trusted signing host |
| `internal/claimactivation/backfill.go` `backfillReady` | new | authority F,G,J4 | the same signer CLI. Reads the published floor; refusal only |
| `internal/host/claimjournal_migration.go` `RunSystemJournalMigrate` | `--window`, checked before any write; declaration digest only | authority G,J4 (as ruled in p3) | `carlos system journal-migrate`, offline operator CLI, uid 0 |
| `internal/host/rootmigration_census.go` `rootMigrationCollector.collect` | reports legacy route rows | authority G,J4 (as ruled in p3) | the same, uid 0 |
| `internal/host/rootmigration_census.go` `legacyRouteRow` | new | authority G,J4 | the same, uid 0. Reads an agent-written registry row while the agent is stopped and masked. A match only nominates this box for its frozen record's adoption, which the adopter checks again against the signed census digests and the committed domain claim |
| `internal/host/rootmigration_production_linux.go` `migrateRootClaimAuthority` | wiring: routes, the migration classes, the floor directories | authority G,J4,E3 (as ruled in p3) | offline root migration, uid 0 |
| `internal/host/claimcensus_migration_linux.go` `claimMigrationSharedPaths` | new | authority G,J4 | offline root migration, uid 0. Refusal-only classification |
| `internal/host/claimcensus_migration_linux.go` `verifyMigrationWindow`, `rootPrivateEntry` | new | authority G,J4 | `carlos system journal-migrate`, uid 0. Lstat and Readlink of the window and the window units; refusal only |
| `internal/host/rootupdates_runtime.go` `prepareRootRetryUnitDirectory` | `mkdirAllExact` before the public open | authority E3 (as ruled in p3) | root claim and adoption controllers, and `install-control`, uid 0 |
| `internal/hostbox/migration_census_linux.go` `CheckMigrationRoots` | a refusal names its root and path | authority G,J4 (as ruled in p3) | offline root migration, uid 0 |
| `internal/hostbox/journalmigration_linux.go` `JournalService.MigrateLegacy` | an absent legacy directory imports nothing | authority C,J2,J4 (as ruled, root-input) | offline root migration, uid 0 |

Envelopes re-pinned: `internal/claimactivation`, `internal/host`, `internal/hostbox`, `internal/hostops`. New helpers with no read site of their own (`claimBoxDataCensus`, `hostInstallationPaths`, `prepareRootFloorDirs`, `verifyJournalMigrateWindow`, `listBackfillHosts`, `readSignedPlan`, `backfillCollect`, `backfillAdopt`, `Backfill.VerifyAdopting`) are envelope only.

## 9B8

| Unit | Class | Why |
|---|---|---|
| `internal/hostops/backfill_publish.go` `Backfill.Publish` | nonrecord (re-reviewed) | its one Put, of the backfill manifest under its etag, is unchanged; it now copies box and region from the census before it |
| `internal/claimactivation/backfill.go` `Runner.backfillCollect` | nonrecord (new) | its one Put is the create-only manifest through the runner's checkedStore, which admits only `control/hosts-backfill.json` for the phase; it reads records and writes none |
| `internal/host/claimcensus_migration_linux.go` `hostInstallationPaths` | key-site (new) | the `instances` literal names a host's nested data directory for the census; no record key |

## Rows carried over

Every re-pinned row keeps its class and task exactly; only the bases add what changed.

## backfill-done

Status: RULED (platform-1e, 2026-10-20): accepted as proposed, in the same overlay and 9B8 addendum (no new file, no new seal). Claim trial Option B (Paul's D1 of 2026-10-20): leo stays empty, the dev console stays claims-off through the window, and a new signer phase goes straight from `collecting` to `done`. No adoption, no abandon or recover phase, no plan fields, no #312 code, no inventory code. `backfill-adopt` stays in the binary unchanged.

- `carlos system claims run` gains `backfill-done` (`Runner.backfillDone`, mirroring `backfillAdopt`, dry run included). It refuses up front through `backfillReady` and the plan check, then calls the new `hostops.Backfill.Done` under the plan's etag.
- `Backfill.Done` refuses, each condition separately: the etag is not `collectingETag`; the envelope does not verify; the phase is not `collecting`; the live record listing (`Apps`, `Records`) is not the plan's hosts by key, etag and acquisition; `control/hosts/` lists anything; any listed app has `admission.json`; any roster box with a census key lacks a report for the reservation that verifies as the census verifies it, captured no earlier than the plan, listing zero installations. Boxes with no census key are skipped and returned as unreported. With no keyed report at all it refuses. It then fills the reporting boxes' digests, writes `done` under If-Match, reads it back byte for byte, and requires `CheckCreateFreeze` to return nil.
- `ProductionAuthority.census` is accepted-legacy and is not touched. Done uses `verifyCensusReport`, a line-for-line copy of census's per-box check; `TestDoneVerifiesReportsAsTheCensusDoes` holds the two together over 18 report variants.
- A zero-host plan (the trial deletes every dev record before the window) is `"hosts":{}` and passes collect, the migration census, journal-migrate `--window` and done.

Ruling 6: the phase is reached only from `claims run` on the trusted signer. `TestStep8CensusChangesReachOnlyClaimMode` now also scans the module's non-test sources and pins `Backfill.Done` (a three-argument `Done` call) to `Runner.backfillDone`, `backfillDone` to `Runner.Run`, and `verifyCensusReport` to `Backfill.Done`. No box, console or agent path calls them, and a claims-off or no-census box sees no change.

| Unit | Change | Class | Executing identity |
|---|---|---|---|
| `internal/claimactivation/runner.go` `Runner.Run` | re-pinned: the `backfill-done` case and its one allowed key, `control/hosts-backfill.json` | authority F,G,J4 (unchanged) | `carlos system claims run`, explicit operator CLI, uid 0 on the trusted signing host |
| `internal/hostops/backfill_publish.go` `Backfill.Done` | new | authority F,G,J4 | the same signer CLI, its only caller. Reads the plan, roster, record listing, `control/hosts/`, admissions and keyed census reports; one If-Match write of the plan as done; adopts and installs nothing |

Envelopes re-pinned: `internal/claimactivation`, `internal/hostops`. New helpers with no read site of their own (`Runner.backfillDone`, `verifyCensusReport`) are envelope only. `internal/host` changes are tests only.

9B8: `internal/hostops/backfill_publish.go` `Backfill.Done`, nonrecord (new). Its one Put is the backfill manifest rewritten as done under the collecting etag, through the runner's checkedStore; it reads records, claims, admissions and census reports and writes none of them.

## Fix round 1

Status: RULED (platform-1e, 2026-10-20): accepted as proposed. Astra's review of `claim-empty-cohort-done` blocked the merge on two findings, and platform-1e ruled the fixes. The re-pins are in a new overlay, `internal/provision/testdata/plan14-root-reads-claim-empty-cohort-fix1.tsv`, loaded last and marked `rev3=PROPOSED-claim-empty-cohort-fix1`. The 9B8 re-pin is in `internal/provision/claim_empty_cohort_fix1_census_test.go`. No accepted-legacy row is added, so the seal stands.

- **F1: `Backfill.Done` could finish with a record it never listed.** Done now lists the records a second time, immediately before its If-Match write, after every report has been fetched and verified. If that listing is not `p.Hosts`, it refuses with `ErrDoneRecords` and writes nothing. After the write and the readback it lists them a third time. A change there returns `ErrDoneRecordsChanged`, which wraps `ErrDoneRecords`, so `claims run` puts the existing records refusal in front of it. No new human-facing string. All three listings use the new `doneRecords` (`Apps`, then `Records` per app, the comparison collect uses). The If-Match covers only the plan, so this narrows the window but cannot close it. The trial closes it by stopping the dev console (`console.service`, owned by platform-d8) from 8.1b to 8.2b, which stops its record writes.
- **F2: the umask repair could not be reached on a rerun.** `rootMigration.run` now calls a required `prepareFloors` hook under its lock and quiesce, before `guardReady`. That is before the first floor read. Production wires the hook to `prepareRootFloorDirs`. A missing directory is made with `mkdirAllExact`. An existing `guard/moves` or `guard/seeds` is repaired to 0755 only when it is a real directory owned by root:root, reached from `/` with `O_NOFOLLOW` at every component. A symlink, a file or another owner refuses and is left as it was. `ready` still calls it before opening the floors.

Ruling 6: `prepareRootFloorDirs` is still called only from `migrateRootClaimAuthority`. `TestStep8CensusChangesReachOnlyClaimMode` also pins `prepareRootFloorDirsOwned` to `prepareRootFloorDirs` and `repairRootFloorDir` to `prepareRootFloorDirsOwned`. `Backfill.Done`'s callers are unchanged. A claims-off or no-census box sees no change.

| Unit | Change | Class | Executing identity |
|---|---|---|---|
| `internal/hostops/backfill_publish.go` `Backfill.Done` | re-pinned: the second and third record listings | authority F,G,J4 (unchanged) | `carlos system claims run backfill-done`, explicit operator CLI, uid 0 on the trusted signing host |
| `internal/host/rootmigration.go` `rootMigration.run` | re-pinned: the required `prepareFloors` hook, before `guardReady` | authority G,J4 (unchanged) | `carlos system journal-migrate`, offline uid 0 |
| `internal/host/rootmigration_production_linux.go` `migrateRootClaimAuthority` | re-pinned: `prepareFloors` wired to `prepareRootFloorDirs` | authority G,J4,E3 (unchanged) | offline root migration, uid 0 |
| `internal/host/rootmigration_production_linux.go` `repairRootFloorDir` | new: Lstat, then an `O_NOFOLLOW` walk from `/`, Fstat, and Fchmod to 0755 only for a root:root directory | authority G,J4 | `carlos system journal-migrate`, offline uid 0 |

Envelopes re-pinned: `internal/host`, `internal/hostops`. The new `doneRecords` and `prepareRootFloorDirsOwned` have no read site of their own, so they are envelope only.

9B8: `internal/hostops/backfill_publish.go` `Backfill.Done`, still nonrecord (re-reviewed). The new listings only read. Its one Put, of the backfill manifest under the collecting etag, is unchanged.

## Fix round 2

Status: RULED (platform-1e, 2026-10-20): accepted as proposed. Astra's re-review of `claim-empty-cohort-done` found F1 resolved. It found one new MEDIUM in F2's repair: `repairRootFloorDir` made a missing floor directory with the pathname `mkdirAllExact`, which follows an ancestor symlink, before its `O_NOFOLLOW` walk, and that walk checked the owner only of the final directory. The controller ruled a descriptor walk shared with `consoleDir`. The re-pins are in a new overlay, `internal/provision/testdata/plan14-root-reads-claim-empty-cohort-fix2.tsv`, loaded last and marked `rev3=PROPOSED-claim-empty-cohort-fix2`. No accepted-legacy row is added, so the seal stands.

- **The shared walk.** `walkNoFollowDir` (new, `internal/host/nofollowdir_linux.go`) is `consoleDir`'s walk moved out unchanged. It opens the caller's base, `/` in production, then each name beneath it with `O_NOFOLLOW|O_DIRECTORY`. The caller's check sees every directory before anything beneath it is opened or made. A missing name is made, only where the caller allows it, by `Mkdirat` then `Fchmodat` to 0755 beneath the checked parent, and the parent is fsynced. The name is then opened again with `O_NOFOLLOW`.
- **`consoleDir`** keeps its own check (root-owned, not group or other writable, other-searchable; the last exactly 0755 root:root). It allows creation at every component when asked, as before, so its behaviour is the same. Its row loses the open and Openat sites to `walkNoFollowDir` and keeps its class.
- **`repairRootFloorDir`** has no pathname `Lstat` or `mkdirAllExact` now. It walks from `/` with `walkNoFollowDir`, and every directory from `/` to `guard/` must be a real directory owned by root and not writable by group or others before anything is made. Only then is a missing `guard/moves` or `guard/seeds` made by `Mkdirat` beneath the checked `guard/`. It is opened with `O_NOFOLLOW`, must be a directory owned by root:root, and is Fchmodded to 0755. A symlink or a missing directory on the way, an untrusted ancestor, or a floor directory that is a symlink, a file or another owner's refuses with nothing made or changed. `mkdirAllExact` stays for guard-arm's own directories.

Ruling 6: `prepareRootFloorDirs` is still called only from `migrateRootClaimAuthority`. `TestStep8CensusChangesReachOnlyClaimMode` also pins `walkNoFollowDir` to `consoleDir` and `repairRootFloorDir`. A claims-off or no-census box sees no change.

| Unit | Change | Class | Executing identity |
|---|---|---|---|
| `internal/host/activation_artifacts_linux.go` `consoleDir` | re-pinned: its walk moved unchanged into `walkNoFollowDir`; its checks and its Fstat stay | authority G,J4 (unchanged) | `claims install-console`, explicit box installer, uid 0 |
| `internal/host/nofollowdir_linux.go` `walkNoFollowDir` | new: `consoleDir`'s walk, shared | authority G,J4 (its callers' class) | uid 0 callers only: `consoleDir` and `repairRootFloorDir` |
| `internal/host/rootmigration_production_linux.go` `repairRootFloorDir` | re-pinned: every ancestor checked through `walkNoFollowDir` before `Mkdirat` of the leaf, then `O_NOFOLLOW`, Fstat, Fchmod; no `Lstat`, no `mkdirAllExact` | authority G,J4 (unchanged) | `carlos system journal-migrate`, offline uid 0 |

Envelope re-pinned: `internal/host`. `prepareRootFloorDirsOwned` gains the walk's base as a parameter and has no read site of its own.

9B8: no record write changes.

## Harness census

Status: RULED (platform-d8, 2026-10-20): accepted as proposed (H1 to H4); Astra approved 8a313548..5efe8763 with no findings. platform-1e had left; platform-d8 ruled. platform-d8's deployment harness stopped 8.2 twice on 2026-10-20, each time on box state with no installation behind it. It would stop the same way on dev.

- `opt` entry `pointer-digests/bab/claimtrial/edge.digests`: root's #253 ratchet (`release.RootRatchetDir`).
- `units` entry `.claims-activation.lock`: install-control's lock (`activationLock`). Step 8.2 runs install-control before journal-migrate, so this lock is always present.

The edge's ratchet under the data root (`release.EdgeRatchetDir`) was the stop before both. The trial ruled it a B2 move-aside (#324).

The fix classifies all three as box state the census keeps. The re-pins are in a new overlay, `internal/provision/testdata/plan14-root-reads-claim-harness-census.tsv`, loaded last and marked `rev3=PROPOSED-claim-harness-census`. It adds no accepted-legacy row, so the seal stands.

- **Ratchets.** Both directories are shared trees: directories and regular files only, so a symlink anywhere in either refuses.
  - A mark is one file per channel (`<acct>/<app>/<channel>.digests`). Marks are never cleared and never adopted.
  - Root and the agent each read both trees. Moving either tree aside would weaken #253 for every channel it holds, and moving both would reset it. Keeping them is the only safe answer for a populated box, and this closes #324's code half.
- **Activation lock.** It is a shared regular file for that exact name in the unit directory root only. The same name in a drop-in directory still refuses.
  - The lock stays where it is. Unlinking a flocked file would let a second installer lock a fresh inode beside the first, and moving it would let an older binary lock the old place.
  - `activationLock` now names it through the constant `activationLockName`. The value is unchanged.

Ruling 6: `claimGlobalSharedPaths` is reached only from the claim assembly, root's empty-installation census and the migration census. A claims-off or no-census box sees no change.

| Unit | Change | Class | Executing identity |
|---|---|---|---|
| `internal/host/activation_install_linux.go` `activationLock` | re-pinned: the lock name is the constant | authority G,J4 (unchanged) | explicit operator CLI, uid 0 |
| `internal/host/claimcensus.go` `claimUnitCensus` | re-pinned: adds `CensusFile(".claims-activation.lock")` | authority C,G,J4 (unchanged) | root installation admission controller, uid 0 |

`claimOptCensus` and `claimBoxDataCensus` have no read site of their own (envelope only). Envelope re-pinned: `internal/host`.

9B8: no record write changes.

Tests: `TestMigrationCensusKeepsRatchetsAndActivationLock` reproduces each harness refusal verbatim when its class is removed (mutation-checked one class at a time). `TestMigrationCensusRefusesOutsideLeosClasses` gains four cases:

- a symlink in root's ratchet;
- a symlink in the edge's ratchet;
- the lock replaced by a link;
- the lock inside a drop-in directory.

## Own child

Status: RULED (platform-d8, 2026-10-20): accepted as proposed (O1 to O4). Astra approved 5efe8763..e2c006d2 with no findings. The harness's fourth 8.2 stop was `/proc/<pid>/task/<pid>: service: permission denied`. It comes from the retired-generation kernel census, which journal-migrate runs after the migration census. The census refused journal-migrate's own service-user registry child: uid 989, with journal-migrate as its parent. The root-task rule accepts a non-root task only inside a service whose ExecStart selects the running binary, and from an SSM or ssh root shell the child is in none. The quiesce scan had the same defect (G7, fixed at 465c3a08).

The re-pins are in a new overlay, `internal/provision/testdata/plan14-root-reads-claim-own-child.tsv`, loaded last and marked `rev3=PROPOSED-claim-own-child`. It adds no accepted-legacy row, so the seal stands.

- **The rule.** `generationKernel` gains `parent`. When it is set, a non-root, non-kernel task whose `/proc` stat ppid equals it passes the root-task rule.
- **What still applies.** The child is not trusted:
  - its mount and pid namespaces must equal the census's own;
  - its exe, cwd, root, descriptors, mappings and mounts pass every reference check;
  - the closing stat re-read must give the same start time.
- **Who sets it.** Only journal-migrate does, through the context value `generationCensusParentKey`, holding its own pid. Every other caller of `productionGenerationKernelCensus` passes zero, so the rule is exactly as before. The registry child runs the same pinned binary, spawns nothing, and is waited for on cleanup (Astra's quiesce review).
- **One parser.** `procStatParent` parses the ppid after the last `)` and is shared by `procParent` (the quiesce scan) and the census, so the two own-child rules cannot drift.

Ruling 6: only `migrateRootClaimAuthority` sets the parent, and it runs only in claim migration.

| Unit | Change | Class |
|---|---|---|
| `internal/host/rootgeneration_kernel_linux.go` `generationKernel.task` | the own-child pass for the root-task rule, untrusted | authority E2 (unchanged) |
| `internal/host/rootgeneration_kernel_linux.go` `type generationKernel` | adds `parent` (declaration) | authority E2 (unchanged) |
| `internal/host/rootgeneration_census_linux.go` `productionGenerationKernelCensus` | passes `generationCensusParent(ctx)` (declaration) | authority E2 (unchanged) |
| `internal/host/rootmigration_production_linux.go` `migrateRootClaimAuthority` | sets the parent to its own pid | authority G,J4,E3 (unchanged) |
| `internal/host/claimjournal_migration_linux.go` `procParent` | parse moved into `procStatParent` | authority C,G,J4 (unchanged) |

Envelope re-pinned: `internal/host`. 9B8: no record write changes.

Tests:

- `TestPlan14GenerationCensusAcceptsOwnChildOnly` accepts a uid 989 child of the parent when its service lookup fails, which is the harness's case. It refuses with no parent and with another parent. With the right parent, it still refuses on any of these:
  - an exe on the retired binary;
  - a descriptor or mapping into it;
  - a foreign mount namespace;
  - a bound tree mount.

  With the rule removed, the accept case fails with the harness's exact error.
- `TestProcStatParent` covers comms containing `)` and newlines, and malformed lines.

## Ack refresh

Status: ACCEPTED (G10 fix, 2026-10-20). Ruled by platform-d8, accepted; the overlay is marked `rev3=census-ruling-claim-ack-refresh`. The harness's first claim-mode create on a freshly activated box never completed. The console's one in-request `Complete` ran before the box's ack, and its only retry is recovery at `started_at + 5 min`. The box's ack carried its first lease's 90 s expiry and was write-once, so every recovery saw an expired ack, got `ErrPending`, and the create stayed `creating`. Separately, the agent's regional worker pinned the roster-wide revision at startup, so the create's own actor hold stopped it with `ErrChanged` until the agent restarted.

The re-pins are in a new overlay, `internal/provision/testdata/plan14-root-reads-claim-ack-refresh.tsv`, loaded last and now marked `rev3=census-ruling-claim-ack-refresh`. It adds no accepted-legacy row, so the seal stands.

- **The hostclaim rule.** `AcknowledgeExecution` lets an existing ack be replaced only by one with the same op, enrollment, boot and controller, a lease ETag and a strictly later expiry. Byte-identical is still `ErrAckAlreadyApplied`. Anything else is still `ErrWrongState`, including an undecodable previous ack.
- **The box refresh.** `acknowledgeOperation` hands an existing ack to `refreshAcknowledgement`. Once fewer than `ackRefreshBefore` (60 s, two-thirds of the lease TTL) remain, it writes a refreshed ack from the controller's current `Ready` state, under the same checks as the first ack.
- **Same controller.** The root broker rotates the controller token on every renewal, so the slot that wrote the first ack identifies the controller, not the current token. The refreshed ack keeps the first ack's `ControllerID` and carries the current lease ETag and expiry. A restarted agent opens a new slot and leaves the old ack to expire.
- **The regional check.** `claimRegionalEnrollment.VerifyRegional` compares the fresh actor with the startup actor field by field, ignoring only `Revision`. `productionClaimRoster.Actor` now also sets the row's `QuarantineRevision` on the actor, from the same roster read. That count only grows, so a box quarantined and readmitted since startup still never matches. `claimBoundIdentity` still pins the revision and is unchanged.

Ruling 6: the refresh runs only in the claim participation loop (claims on, agent mode). `sameVerifiedActor` is called only from `VerifyRegional`, pinned in `TestStep8CensusChangesReachOnlyClaimMode`. Only the claim roster adapter sets `QuarantineRevision`; every other actor leaves it zero.

| Unit | Change | Class |
|---|---|---|
| `internal/host/rootexecution_client.go` `productionClaimLocal.acknowledgeOperation` | hands an existing ack to the refresh (declaration) | authority C (unchanged) |
| `internal/host/rootexecution_client.go` `productionClaimLocal.refreshAcknowledgement` | new: extends this controller's own ack (declaration) | authority C (new row, acknowledgeOperation's class) |
| `internal/host/claimproduction.go` `productionClaimRoster.Actor` | the actor carries `QuarantineRevision`; same two reads | authority C,G,J4 (unchanged) |

Envelopes re-pinned: `internal/host`, `internal/hostbox`, `internal/hostclaim`. 9B8: no record write changes; `TestPlan9B8RecordWriteCensus` passes unchanged.

Tests:

- `TestClaimAckRefreshCompletesCreateThroughRecovery` runs the production create through the real hostops controller, authority and control writer on a test clock. The console's in-request `Complete` gets `ErrPending`. The box acks 15 s in and keeps the ack usable at every 30 s tick, and recovery passes before five minutes leave the op and its registration alone. At `started_at + 5 min + 1 s` the create registration is expired but listed, both effects are complete and the hold is present. One recovery pass completes the create: the claim is serving with a stamp, and the sweep then settles the registration. With the first ack only, recovery gets `ErrPending` and the create stays stuck, as on the harness.
- `TestClaimAckRefreshLeavesOtherControllersAlone` covers a refresh not yet due, a restarted controller, another boot, a lease that did not renew, a journalled ack naming another enrollment, op or controller, and a lease for another incarnation.
- `TestClaimAckRefreshProductionClient` runs against the real root broker and RootClient. It waits for one real renewal, confirms the token rotated, and checks that the refreshed ack keeps the first controller ID.
- `TestAcknowledgeExecutionExtendsOnlyTheSameLease` covers each hostclaim refusal.
- `TestSameVerifiedActorIgnoresOnlyRevision`, `TestClaimRegionalEnrollmentSurvivesRosterRevision` and `TestClaimRegionalEnrollmentFieldChanges` cover the regional check, on the production roster adapter for the revision bump and a quarantine and readmission.

## Roster binding

Status: PROPOSED (roster binding build, tasks 1 to 7 at 7103ee07, 2026-10-20), awaiting a ruling. The design is `design-roster-revision-holds.md`, rev 3 plus section 7 (B1 to B4). Installed claim state was stamped with, and compared against, the roster's write counter. Every hold, activation, enrollment attempt and role change bumps that counter, so ordinary roster traffic refused claim work. Installed state now binds to `hostactors.BoxBinding`: a digest of the deployment's binding facts and this box's row identity and state. It moves on a quarantine, readmission, re-enrolment, floor publish, home-region change or census-key bind, and on nothing else.

The re-pins are in a new overlay, `internal/provision/testdata/plan14-root-reads-roster-binding.tsv`, loaded last and marked `rev3=census-ruling-roster-binding`. RULED (platform-d8, 2026-10-20): accepted with conditions at baf278a4 (roster-binding-census-review2.md), all met at 52ac5c5a; Astra approved 52ac5c5a. It adds no accepted-legacy row, so the seal stands.

- **No new read.** The binding is computed from the roster object that `productionClaimRoster.Actor` and `verifyClaimCleanupEnrollment` already read and verify. Root's startup binding comes from the existing startup read. So every changed unit keeps its class, task and identity; only its basis, sites and digest move.
- **Root's two identities (R2).** Root's inventory actor is now a fresh `Identity.Verify` on every call. The startup actor pins only the census and supplies `startupBinding`.
- **Receipts (N1, B2).** A stop receipt's `directory_revision` is the roster numeral persisted in the fence target (`FenceTarget.RosterRevision`), so the v0.28.4 console's bound still holds. The binding goes in a new `binding` field. A fence without a numeral is refused before any drain or kill.
- **Obsolete state (N3, B1, B3).** At root startup, a pending inventory or rebind intent stamped under another binding than the startup binding is settled through the guard's `SettleObsoleteRootInventory` (fix round 1; the build first used `AbandonRootInventory`), never replayed. The installation stays quarantined and is marked settled: only startup's migration census inspects it. A journaled cold handover whose successor is stamped under another binding is settled through the new fenced `SettleObsoleteColdHandover`, never resumed. Every cold handover, new or replayed, first passes the fresh successor admission.
- **Recovery (R3).** A predecessor inventory is reused only when it carries today's binding.
- **Folded from Ack refresh.** That overlay's `productionClaimRoster.Actor` row (the actor carries `QuarantineRevision`) is superseded: the field is gone and the binding covers it. The row is re-pinned here. The Ack refresh overlay stays loaded where it is, and its other two rows are unchanged.
- **New units** take the class of the callers that execute them. `var openRootMigrationState` is the only one with a read: the `rootstate.Open` of the migration directory, moved unchanged out of its two callers into a variable so tests can stand in for the root-owned directory. It takes both callers' tasks. The others are declarations with no read, pinned so a later change is reviewed.

Ruling 6: a claims-off or no-census box never builds a claim assembly or claim owners. So it computes no binding, compares none, writes no fence and no receipt, and settles nothing. `TestStep8CensusChangesReachOnlyClaimMode` now scans the whole module and pins these callers:

- `BoxBinding` is called only from `productionClaimRoster.Actor` and `verifyClaimCleanupEnrollment`. The design also named `recoverRootInventoryStartup`, but that function takes the startup actor's binding and does not compute one.
- `productionClaimRoster` is built and `verifyClaimCleanupEnrollment` called only in `ProductionClaimOwnerProvider.OpenClaimOwners`. `OpenClaimOwners` is called only from `OpenProductionClaimAssembly` and `migrateClaimJournalsWith`, both claim mode.
- `SameBinding` is called only at four claim-mode sites: `claimRegionalEnrollment.VerifyRegional`, `claimBoundIdentity`, `ClaimOwnerBindings.claimEvidenceCoordinator` and `servingParkRoot.prepareOrCommitServingReboot`. The design named six; the scan finds these four calls, and the reboot preparation also stores the `Bound()` actor at its prepare and commit sites, which the N2 witness covers.
- The cold handover's `Admit` is set only in `ClaimRootHTTP.coldHandover`, and `Obsolete` only in `ClaimRootHTTP.RecoverPending`, never in a literal. `SettleObsoleteColdHandover` is called only from `ColdHandover.settleObsolete`.
- `obsoleteIntent` is called only from `RecoverPending` and `recoverRootInventory`, and `settleObsoleteIntent` only from `recoverRootInventory`. `claimRootHTTP` and `rootStopCoordinator` are called only from `NewProductionRootClaimStop`.

The `sameVerifiedActor` pin was dropped in phase A, with the function.

Changed units, re-pinned at their existing class:

| Unit | Change | Class | Executing identity |
|---|---|---|---|
| `internal/host/claimproduction.go` `productionClaimRoster.Actor` | the actor carries `BoxBinding` of its row from the same verified read (folded from Ack refresh) | authority C,G,J4 (unchanged) | whoever opens claim owners: the claim assembly (agent uid carlos, or root instance-control uid 0) or journal-migrate (uid 0) |
| `internal/host/claimcleanup_identity.go` `verifyClaimCleanupEnrollment` | the cleanup actor carries its row's binding from the same startup read | authority C,G,J4 (unchanged) | as above |
| `internal/host/claimassembly.go` `ClaimAssembly.Build` | the install and census pins are the binding | authority C,G (unchanged) | agent uid carlos; root instance-control uid 0 |
| `internal/host/claimconstruction.go` `OpenProductionClaimAssembly` | the launch owner's fence target carries the binding and `RosterRevision` | authority C,E3,J4 (unchanged) | root controller and service UID |
| `internal/host/claimfilesseed_select.go` `inspectFilesSeed` | the actor must carry a binding | authority C,J4 (unchanged) | the claim assembly's process |
| `internal/host/claimhandover_recovery.go` `claimCrossBoxHandover.installRecoveryInventory` | predecessor reused only at today's binding (R3); successor stamped with it | authority C,G,J1 (unchanged) | the claim assembly's process |
| `internal/host/claimrecovery_remote.go` `claimCrossBoxHandover.installRecoveryRemote` | the rebind request's successor carries the binding | authority C,J1 (unchanged) | agent uid carlos, through root's socket |
| `internal/host/claimjournal_proof.go` `legacyJournalProof` | the match tuple digests the receipt's `binding` | authority C,G,J4 (unchanged) | journal-migrate and the offline root migration, uid 0 |
| `internal/host/claimlaunch_root.go` `ClaimLaunchRoot.startRecorded` | fresh binding equals the launch target's stamp | authority E1,E2,E3 (unchanged) | root claim, migration or adoption controller uid 0 |
| `internal/host/claimroleassembly_linux.go` `ClaimRoleAssembly.PrepareState` | local wake compares the binding | authority C,J1 (unchanged) | agent uid carlos; root validates |
| `internal/host/claimservinghandover.go` `ClaimRootHTTP.validateServingHandover` | binding equality for prior and successor | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimservinglegacy.go` `validateServingLegacyStop` | the request carries `RosterRevision`; none is refused | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimservinglegacyroot_linux.go` `servingParkRoot.retainLegacyNoProcess` | binding equality | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimservingparkroot_linux.go` `servingParkRoot.withRootInstallation` | the actor must carry a binding | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimservingreboot_prepare_linux.go` `servingParkRoot.prepareOrCommitServingReboot` | persists `Bound()`, rereads with `SameBinding` (N2) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimstop.go` `ClaimStopCoordinator.FenceAndStop` | numeral from the persisted fence, binding field; no numeral refused before any kill | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimstop.go` `ClaimStopCoordinator.witnessNoProcess` | numeral and binding from the witness target | authority C,G,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimstop_writers.go` `ClaimStopCoordinator.WritersStopped` | requires `roster_revision`, copied into the target | authority C,G,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimwakestop.go` `ClaimAssembly.collectCapturedStop` | binding fallback; the launch record's numeral, else the actor's counter | authority C,G,J4 (unchanged) | agent uid carlos |
| `internal/host/rootexecution_authority.go` `ClaimRootHTTP.executionAuthority` | carries the fresh binding | authority C,E2,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/rootinventory.go` `ClaimRootHTTP.commitRootInventoryPending` | stamp equals the fresh `InventoryActor`'s binding | authority E2 (unchanged) | root instance-control uid 0 |
| `internal/host/rootinventory.go` `ClaimRootHTTP.recoverRootInventory` | obsolete intents settled, never replayed (N3) | authority C,E1 (unchanged) | root instance-control or root participation/update, uid 0 |
| `internal/host/rootrecovery_rebind.go` `ClaimRootHTTP.rebindRecoveryInventory` | successor and predecessor at the fresh binding (R3) | authority C (unchanged) | root instance-control uid 0 |
| `internal/host/rootmigration_evidence.go` `readMigrationStop` | matches on `binding`; carries the numeral into `RosterRevision` | authority G,J4 (unchanged) | journal-migrate, offline operator, uid 0 |
| `internal/hostbox/coldhandover.go` `ColdHandover.Run` | runs `Admit` first, for new and replayed handovers (N5, B1) | authority C,J2,J4 (unchanged) | root claim, migration or adoption controller uid 0 |
| `internal/hostbox/coldhandover.go` `ColdHandover.Recover` | skips settled journals; settles obsolete ones (B3) | authority C (unchanged) | root instance-control uid 0 |
| `internal/hostbox/coldhandover.go` `type ColdHandover` | adds `Admit` and `Obsolete` (declaration) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimassembly.go` `NewProductionRootClaimStop` | assembly moved into the two helpers below (declaration) | authority C,E2 (unchanged) | root instance-control uid 0 |
| `internal/host/claimhandover_transport.go` `ClaimRootHTTP.serveColdHandover` | uses `coldHandover` (declaration) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimlaunch_authority.go` `ClaimLaunchRoot.authorize` | fresh binding equals the target's stamp (declaration) | authority D,E2 (unchanged) | root instance-control uid 0 |
| `internal/host/claimretire_transport.go` `ClaimRootHTTP.RecoverPending` | fresh admission and obsolete settlement for cold handovers (declaration) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimretire_transport.go` `type ClaimRootHTTP` | adds `startupBinding` (declaration) | authority E1 (unchanged) | root instance-control uid 0 |
| `internal/host/claimservinglegacyroot_linux.go` `servingParkRoot.validateLegacyRootEvidence` | binding equality (declaration) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimservingpark_transport.go` `ClaimRootHTTP.serveServingPark` | the actor must carry a binding (declaration) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimservingparkroot_linux.go` `servingRootStops` | binding equality (declaration) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimservingparksource_linux.go` `servingParkStateDirectory` | the inventory's stamp equals the binding (declaration) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimservingreboot_prepare_linux.go` `servingParkLedger.observeRebootPreparation` | the bound actor must carry a binding (declaration) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimservingreboot_prepare_linux.go` `type servingParkRebootAuthority` | comment only (declaration) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/claimstop_recovery.go` `ClaimStopCoordinator.RecoverStopped` | numeral required before any kill; receipt numeral and binding (declaration) | authority C,J4 (unchanged) | root instance-control uid 0 |
| `internal/host/rootinventory_startup.go` `recoverRootInventoryStartup` | its read moved into `openRootMigrationState`; fresh `InventoryActor`, `startupBinding` (now a declaration) | authority C,G (unchanged) | root control startup and system recovery uid 0 |
| `internal/host/rootmigration_startup.go` `verifyRootMigrationStartup` | its read moved into `openRootMigrationState` (now a declaration) | authority G,F,J4 (unchanged) | root instance-control startup and recovery uid 0 |

New units, at the class of their callers:

| Unit | What it is | Class | Executing identity |
|---|---|---|---|
| `internal/host/rootmigration_startup.go` `var openRootMigrationState` | the migration directory's read-only `rootstate.Open`, moved from its two callers | authority C,F,G,J4 (both callers' tasks) | root instance-control startup and recovery uid 0 |
| `internal/host/claimassembly.go` `ClaimAssembly.rootStopCoordinator` | root's stop coordinator, moved (declaration) | authority C,E2 (`NewProductionRootClaimStop`'s) | root instance-control uid 0 |
| `internal/host/claimassembly.go` `ClaimAssembly.claimRootHTTP` | root's handler: fresh `InventoryActor`, `startupBinding` (declaration) | authority C,E2 (`NewProductionRootClaimStop`'s) | root instance-control uid 0 |
| `internal/host/claimhandover_transport.go` `ClaimRootHTTP.coldHandover` | the operation cold handover with `Admit` (declaration) | authority C,J4 (`serveColdHandover`'s and `RecoverPending`'s) | root instance-control uid 0 |
| `internal/host/claimhandover_transport.go` `ClaimRootHTTP.admitColdSuccessor` | fresh successor admission (declaration) | authority C,J4 (as above) | root instance-control uid 0 |
| `internal/hostbox/coldhandover.go` `ColdHandover.settleObsolete` | settles an obsolete journaled handover (declaration) | authority C (`Recover`'s) | root instance-control uid 0 |
| `internal/hostguard/coldhandover.go` `Guard.SettleObsoleteColdHandover` | the fenced guard settlement (declaration) | authority C (`settleObsolete`'s) | root instance-control uid 0 |
| `internal/host/rootinventory.go` `ClaimRootHTTP.obsoleteIntent` | compares a stamp with `startupBinding` (declaration) | authority C,E1,J4 (`recoverRootInventory`'s and `RecoverPending`'s) | root instance-control uid 0 |
| `internal/host/rootinventory.go` `ClaimRootHTTP.settleObsoleteIntent` | settles an obsolete intent through `SettleObsoleteRootInventory` (declaration; fix round 1, replacing `AbandonRootInventory`) | authority C,E1 (`recoverRootInventory`'s) | root instance-control uid 0 |
| `internal/host/claimstop.go` `stopReceiptNumeral` | the receipt numeral from the fence target (declaration) | authority C,G,J4 (its three stop callers', and its fourth caller `verifyRetirementReceipt`, claimretire_transport.go:200; class unchanged) | root instance-control uid 0 |
| `internal/host/claimstop.go` `receiptRosterRevision` | parses a receipt numeral (declaration) | authority G,J4 (`readMigrationStop`'s) | journal-migrate uid 0; the agent's transport check also uses it |
| `internal/host/claimservinghandover.go` `servingPriorBinding` | binding equality, replacing `servingPriorRevision` (declaration) | authority C,J4 (the removed row's) | root instance-control uid 0 |

Removed: `internal/host/claimservinghandover.go` `servingPriorRevision` (`@remove`; renamed `servingPriorBinding`). `TestPlan14RootInputInventoryCoverage` reads only the overlays up to activation-tools, where seed's row for it still stands, so it carries a PROPOSED exemption naming the rename. The census owner may prefer another way to retire that row.

Envelopes re-pinned: `internal/host`, `internal/hostactors`, `internal/hostbox`, `internal/hostguard`.

9B8: the design expected no change. Six key-site units changed source, each because it compares or produces an installation stamp: `installRecoveryRemote`, `servingParkStateDirectory`, `executionAuthority`, `commitRootInventoryPending`, `recoverRootInventory` and `rebindRecoveryInventory`. Their kinds and class are unchanged, and none writes an instance or sidecar record. They are re-pinned in `plan14ClaimRosterBindingWriteCensusInventory`, on top of the merged inventory, and the test now uses it. B3's `SettleObsoleteColdHandover` is not a record write in 9B8's sense. It rewrites the guard's own host-local record (`recordDir.write`) and, through its callback, the cold handover journal; neither is an instance or sidecar record in the deployment store. The scanner does not see it, as it does not see the siblings that make the same guard write (`BeginColdHandover`, `CompleteColdHandover`, `AbandonColdHandover`). Plan 14 pins it.

Tests: the build's witnesses are listed in the phase reports (L0 to L7, N1 to N5). For the census: `TestPlan14RootReadCensus`, `TestPlan14RootInputInventoryCoverage`, `TestPlan9B8RecordWriteCensus` and `TestStep8CensusChangesReachOnlyClaimMode` pass. A mutation that adds a `SameBinding` call outside the four sites fails the ruling 6 test.

### Roster binding, fix round 1

Status: RULED with the rest of Roster binding (`rev3=census-ruling-roster-binding`). Four code-review findings were fixed; the same overlay is updated in place.

1. **Settled installations stay inspectable.** Startup settlement now uses the new `Guard.SettleObsoleteRootInventory`, which leaves the record quarantined and marked settled. Only the migration census reads a settled record (`RootAuthority.readView` with `census`, view marked `Settled`); every execution read still refuses it. An interrupted commit that already landed is recorded as that commit would have recorded it. `verifyRootMigrationStartup` skips a settled first install that never got an inventory, and its floor check goes through the new `var rootMigrationStartupFloors`.
2. **Target stamp checked.** `commitRootInventoryPending` refuses a non-empty target stamp that differs from the validated inventory stamp, before any intent. `obsoleteIntent` takes one stamp, validated evidence only.
3. **Numeral bound.** `FenceAndStop` and `witnessNoProcess` call the new `ClaimStopCoordinator.boundRosterRevision`: 0 < n <= `VerifiedRosterRevision`, which `rootStopCoordinator` binds to the new `claimCleanupEnrollment.rosterRevision` (root's own signed-roster read, quarantined or not; the fresh identity when there is no cleanup enrollment).
4. **B1 witness.** Test only.

Changed units, re-pinned at their latest class: `recoverRootInventory`, `settleObsoleteIntent`, `obsoleteIntent`, `commitRootInventoryPending`, `verifyRootMigrationStartup`, `FenceAndStop`, `witnessNoProcess`, `rootStopCoordinator`, `type ClaimStopCoordinator`, and in hostguard `Guard.locked`, `Guard.AbandonRootInventory`, `Guard.CommitRootInventoryArtifacts`, `Guard.RebindRootInventory`, `RootAuthority.read`, `RootAuthority.write`, `RootAuthority.viewLocked`, `RootAuthority.MigrationInstallations` (each sets, clears or reads the settled mark; `MigrationInstallations` now lists settled records instead of refusing, which journal-migrate's collector refuses again in fix round 2).

New units, at their callers' class:

| Unit | What it is | Class |
|---|---|---|
| `internal/hostguard/root.go` `Guard.SettleObsoleteRootInventory` | the settlement write (host lock, exact intent) | authority C,E1 |
| `internal/hostguard/rootview.go` `RootAuthority.readView` | viewLocked's read plus the census exception | authority C,G,J4 |
| `internal/host/rootinventory.go` `ClaimRootHTTP.inventoryIntentApplied`, `rebindIntentUnapplied` | whether the interrupted commit landed | authority C,E1 |
| `internal/host/rootmigration_startup.go` `var rootMigrationStartupFloors` | the floor check's test seam | authority G,F,J4 |
| `internal/host/claimstop.go` `ClaimStopCoordinator.boundRosterRevision` | the numeral bound | authority C,G,J4 |
| `internal/host/claimcleanup_identity.go` `claimCleanupEnrollment.rosterRevision` | root's fresh signed-roster read (one `Read`) | authority C,G,J4, root-input kept C,G |

9B8: `commitRootInventoryPending` and `recoverRootInventory` re-pinned again; kinds and class unchanged. Ruling 6 now also pins the callers of `openRootMigrationState` (its two), `rootMigrationStartupFloors`, `SettleObsoleteRootInventory` and `boundRosterRevision`.

### Roster binding, fix round 2

Status: PROPOSED with the rest of Roster binding. The superseded-claim abandonment (`Guard.AbandonRootInventory`, reached from `recoverRootInventory`) now ends in the same terminal state as an obsolete-intent settlement. It keeps its exact-intent and fresh-claim checks, reconciles a landed commit through the same `applied` callback, and leaves the record quarantined and settled. Before, it left a quarantine the startup census refused on every restart. Both entry points now share the new `Guard.resolveRootInventory` (authority C,E1, a declaration with no read of its own). Re-pinned: `recoverRootInventory` (also in 9B8; kinds and class unchanged), `AbandonRootInventory`, `SettleObsoleteRootInventory`.

Census review 2 conditions (folded into fix round 2):

- **Condition 1.** `rootMigrationCollector.collect` (journal-migrate, G,J4) consumes `MigrationInstallations` too, and would have admitted a settled installation the claim still names as a live local item. It now refuses any `Settled` view with `ErrFenced` (`refuseSettledInstallations`, new, G,J4), as `MigrationInstallations` refused every quarantined record before. Startup's `verifyRootMigrationStartup` still inspects them. Re-pinned: `collect` at G,J4.
- **Condition 2.** The overlay header and the two entries above now name `SettleObsoleteRootInventory`.
- **Recommended (a).** `rootStopCoordinator` no longer falls back to `Identity.Verify`: without a cleanup enrollment the bound stays nil and every stop refuses. Its row's "no read" now holds. The lifecycle rootrunner fixture, whose owners open no cleanup enrollment, sets the bound itself.
- **Recommended (b).** Ruling 6 also fails on any production reassignment of `openRootMigrationState` or `rootMigrationStartupFloors`.
- **Condition 3** (the `inputExemptions` tag) is left for the ruling.

## Router cache

Status: RULED (platform-d8, 2026-10-20): census-ruling-claim-router-cache, accepted as proposed. Astra approved 27303f54.

At 8.2 the harness's G10 re-run (2026-10-20, 23:25Z) stopped with `migration census: data entry "system/router/v0.28.15/carlos" is not classified`.

**Cause.** A normal `carlos system update` leaves the agent's router cache, `<data>/system/router/<version>/carlos` (`systemCachePath`), in place until the agent's next hourly observe forgets it. A migration window can start inside that hour.

**Fix.** `claimBoxDataCensus` now keeps the agent's whole system update directory (`systemDataDir`, `system/router`) as a shared tree: directories and regular files only, and a symlink refuses. The existing file rule for `requested.json` stays.
- **Root reads.** Root already walks the cache beneath the data dir (`openBeneath` over `systemCacheParts`) and checks it against the release's signed sums before use.
- **Not an installation artifact.** The cache is box state, and nothing the census adopts or imports.

**Census.** `claimBoxDataCensus` has no read site of its own, so this is envelope only: overlay `plan14-root-reads-claim-router-cache.tsv` re-pins `internal/host`. The seal stands, and 9B8 has no change.

**Ruling 6.** Only claim-mode census callers reach `claimBoxDataCensus`.

**Tests.**
- `TestMigrationCensusKeepsRouterCache` accepts a cache file and refuses a symlinked one.
- With the class removed, it reproduces the harness's exact error.

## Fresh install

Status: PROPOSED (rev3=PROPOSED-claim-fresh-install). Fix round 2 follows Astra's review of 4dd4c436 (MERGE: block, one P2).

The harness's first claim-mode create on leo (G10, 2026-10-21) reached serving at 08:42:03Z, but leo never installed it. Each pass, the agent logged `provision: claim install claimtrial2.dev.harness.test: hostbox: selected authority changed`. Root's inventory stayed at revision 1 with no route entry, and no registry row was written.

**Cause.** The unit-shape refusal refused with `ErrChanged` whenever the host had no registry row. `productionClaimUnitShapePolicy` adds that refusal to every production claim policy. A fresh install has no row until `registerRemote`'s second `work.With` writes it, and the policy runs on every `work.With` before that. So every fresh claim install refused before its route entry reached root. The non-remote `Reconciler.Install` path refused the same way. The binding witnesses used an allow-all policy and never ran the refusal.

**Fix (round 1, 4dd4c436).** With no row, the refusal checked an empty route for the host, as `rootClaimRestartShape` does. Astra found that this admitted all empty-identity work on a host whose row was gone, not just the install. In particular, a timer delivering to its cached route could register a producer and run `MarkTimerFired` after the route was removed.

**Fix (round 2).** Only the installation's own work may go on without a row.
- **The mark.** `Reconciler.installWithWork` marks the work it selects as installation work (`hostbox.Selection.Installation`). The mark lives in an unexported field that only `hostbox` can set, on a copy of the work `SelectAt` returned. This is the path to `registerRemote` and to the local `ownedRow` write.
- **Why not a context key.** A context key would miss the policy calls that matter. The install closures capture the caller's context, not `installWithWork`'s: `registerRemote`'s `work.With` calls use `installRemote`'s `ctx`, and `Reconciler.Install`'s use `Install`'s. The mark rides on the selected work, so it reaches every `With` on that work and nothing else.
- **The decision.** `claimUnitShapeCheck` is the refusal's decision, split out of `claimUnitShapePolicy`, which now passes it `s.Installation()`. Without the mark, a missing row refuses with `ErrChanged` as before 4dd4c436. With it, the check reads an empty route for the host.
- **Still refused.** The shape and binding reads are unchanged. A configured shape or a saved unit binding refuses: through `checkClaimUnitShape` in instance-control and adopt modes, and root's `boundInputs` in agent mode. A row for another host refuses. `registerRemote` still refuses to recreate a row its inventory records as materialized.

**Census.** Overlay `plan14-root-reads-claim-fresh-install.tsv` is loaded last and updated in place.
- `claimUnitShapePolicy` keeps no read of its own. It is removed (`@remove`), and its reads are pinned on `claimUnitShapeCheck` at the same class and task (authority, E2).
- `Reconciler.installWithWork` is re-pinned at its existing class (authority, C). Its reads are unchanged.
- The `internal/host` and `internal/hostbox` envelopes are re-pinned.
- No accepted-legacy row, so the seal stands. 9B8 has no change.

**Ruling 6.** No new caller. The refusal is reached only from the production claim policy, as before. Only `installWithWork` sets the mark.

**Production callers and the checks that refuse a host whose row is absent for another reason** (retired, deleted or mid-retirement). This is the census owner's owed confirmation, taken from Astra's caller table with lines at this commit. The timer row is updated to round 2.

| Caller | Where | What refuses a host whose row is absent for another reason |
|---|---|---|
| Registration | `ProductionClaimOwnerProvider.OpenClaimOwners` adds the refusal (host/claimproduction.go:217); `OpenProductionClaimAssembly` composes it (host/claimconstruction.go:414) | n/a |
| Main consumer | `ClaimAssembly.Build` hands the policy to the shared `WorkSource` (host/claimassembly.go:165) | per operation, below |
| Fresh or retried installation (the only marked work) | `Reconciler.installWithWork` | The claim gate: serving, no operation, `Exec` is this box, not lost (hostbox/reconcile.go:196); a deleting, purging or releasing claim refuses. The record ETag (hostbox/reconcile_adapter.go:75). The guard's retired-stamp refusal (hostguard/root.go:174). `registerRemote` refuses an absent row its inventory records as materialized (hostbox/inventory_registration.go:187). The shape and binding refusal still refuses a configured shape or saved binding |
| Ordinary serving wake, config and release effects | `WorkSource` work with a nonempty identity | `claimInputPolicy` refuses a missing row (host/claimproduction.go:270). The unit-shape refusal refuses it too (unmarked). Cold wake also rereads the route |
| Move and relocation work | `WorkSource` work | Operation, phase, executor and input checks. Held actions require the operation's hold. The unit-shape refusal refuses a missing row (unmarked) |
| Timer mutation | `MutateTimer` | Requires a current, owned route (hostbox/timer_registration.go:73). The unit-shape refusal refuses a missing row (unmarked) |
| Timer delivery and bookkeeping | `ClaimTimerDelivery` (host/claimtimer.go:40), `Runner.record`'s `MarkTimerFired` (schedule/runner.go:640) | **Round 2:** the unit-shape refusal refuses a missing row, because timer work is never marked. `TestClaimTimerRefusedAfterRouteRemoval` witnesses this |
| Root restart requests | `rootRestartRequests` | The unit-shape refusal refuses a missing row (unmarked). It also requires a retained installation, canonical record and verified running-unit identity (host/rootrestart_requests.go:123) |
| Root held-release work | reuses the assembly policy (host/movesheldrelease_production.go:72) | The independent authority recheck requires a current row (host/movesheldrelease_root.go:481) |
| Admin token mint | `claimAdminTokens` (host/claimproduction.go:182) | Uses a separate base policy and never calls this refusal |
| Stop, delete, retirement | Fence, stop-evidence and exact-inventory paths | Never obtain authority through this policy |

**Tests.**
- `TestClaimFreshInstallUnderProductionPolicy` runs an L2-style fresh remote install through root's real `commitRootInventory`, under the production policy (`hostbox.Policy` with the hold policy, `.WithRefusals(productionClaimUnitShapePolicy(...))`). It fails on 27303f54, and when the nil-row admission or `installWithWork`'s mark is removed.
- `TestClaimTimerRefusedAfterRouteRemoval` selects a timer for an installed serving host and keeps its cached route, then removes the route. The claim, installation, timer row and producer all stay valid. It asserts:
  - no producer registration;
  - no `MarkTimerFired`;
  - an unchanged timer row.

  A control run, with the route present, delivers and records. The test fails on 4dd4c436 and when the mark check is dropped.
- `TestClaimUnitShapePolicyFreshInstall` covers instance-control mode:
  - ordinary work through the production policy refuses every missing row;
  - the installation's own work passes with no shape and no binding, or with no binding store;
  - the installation's work refuses a configured shape (`ErrUnsupported`) and a saved binding, with or without the shape;
  - a row for another host refuses, and matching rows pass, for both kinds of work.
- `TestClaimUnitShapePolicyFreshInstallAgentReader` covers agent mode. Ordinary work never reaches root's reader without a row. The installation's work sends it `Route{Host}`, and root's `boundInputs` passes or refuses as above.
- `TestInstallationWorkMarksOnlyTheInstallationsSelection` (hostbox): the mark is set only on `installWithWork`'s copy of the selected work.
- The binding witnesses (the `claim_binding_*` L2/L3 worlds and the assembly-wired agent) run the production policy instead of allow-all, and pass.
