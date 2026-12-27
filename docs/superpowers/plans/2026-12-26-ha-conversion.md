# HA Conversion (Slice 2) Implementation Plan

> **Status, 2026-12-26: not approved. Do not build from this.** The third and last review found 13 serious problems, among them a late claim after an ordinary release deletes the lock, a second box waking the instance unseen, and late writes to the shared backup location. The approach has to be decided again first.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An operator converts one existing instance to HA where it is, while it is asleep, and loses nothing.

**Architecture:** The app is never stopped for a conversion. The instance's own box waits until the instance has been asleep for 20 minutes, then checks and publishes everything HA needs while wakes still work as usual. The switch at the end takes seconds: the box holds new wakes, claims the lock, checks that nothing changed, and replaces its claim with a clean HA release marker. If anybody woke the instance in the meantime, the conversion ends and nothing has changed.

**Tech Stack:** Go, `internal/lease`, `internal/hostfiles`, `internal/provision`, `internal/activator`, `internal/host`, the console's `routeDecl` table, `clireg`, the `internal/sim/regionha` simulation.

**Spec:** `docs/superpowers/specs/2026-12-26-ha-conversion-and-moves-design.md` (sections 4, 5.2, 5.3; slice 2 in section 8), with the changes below.

## What this changes in the approved design

Two review rounds on the first version found 30 serious problems. Most came from converting an instance that is running: stopping it, holding its lease through the proof, and starting it again if anything failed. The offline move and the ordinary wake already have safe parts for everything else. So:

| Design | Here |
|---|---|
| §5.2 stops a running instance once | It converts only a sleeping one, and never stops the app. A running one answers "in use, try again later" |
| §5.2 step 4 replaces an older local database | Any difference between the box and the bucket is a refusal |
| §4 R1: a new field in the lock names the operation and the lock it replaced | The claim's owner names it: `ha-convert:<id>`. Every release already refuses to wake through a lock somebody else holds. The lock it replaced was absent or free, so there is nothing to put back |
| §4 R2: replacing a worker needs EC2's word | Not needed. No app runs during a conversion, and only one of two conditional writes to the lock can win |
| §5.2 step 9 keeps the reservation after the switch | One write sets `ha: true` and clears the reservation |

**The cost:** an instance that is never asleep for 20 minutes can't convert with this slice. If the dev trial or the flagship's counts show that matters, a planned stop is a later slice on top of this one.

## Global Constraints

- **No confirmed write is lost.** Before the switch, nothing the instance uses has been changed, locally or in the bucket, apart from its files manifest.
- **A conversion never uploads, replaces or deletes a database.**
- The lock is the only authority. No claims (`hostclaim`). Every lock write is conditional on the exact version read.
- Never write an unclean marker.
- No override for files HA can't store.
- It runs only for accounts listed in `CONSOLE_HA_CONVERT_ACCOUNTS` (unset: nobody), until §5.4 is met.
- A conversion starts only when every box in the region publishes `ha-convert-1`.
- File names, hosts and app names come from customers: escaped on a terminal, only under a JSON key named `untrusted`, never in an alert's subject.
- Public repo: fixtures use `example.com` and `shop`. No real name or count anywhere.
- CLI text, help, refusals and docs go through copy review before they are written into files. No em dashes in copy.
- Pass `ctx` down; no `time.Sleep` in tests. Commit subjects under 80 characters. Stage files by name.

## The protocol

**Reserve.** The console writes `Move{Kind: "ha-convert", ID, State, Sealer: <box>}` on the record. `Move` is an old field, so an older console keeps it, and the doors that refuse during a move already refuse. Two states:

- `ha-converting`: the box named in `Sealer` works.
- `ha-convert-ending`: an operator gave up, or the box did. Any capable box of the region may finish it.

**Prepare** (minutes, wakes allowed):

1. The box has watched the instance asleep, without a break, for 20 minutes. S3 refuses a request signed more than 15 minutes ago, so nothing an earlier run sent can still land.
2. List the replica: `L1`. Restore from it into scratch and compare with the local database. Check that a first generation can start from it.
3. Check the files and secrets as the readiness report does. `FenceManifest` the files manifest, publish files, secrets and wake state, read them back. Note a fingerprint of the tree: `T1`.

**Switch** (seconds, wakes held at this box, given up after 20 s):

4. Fence the host as `ha-convert:<id>`. Still asleep without a break since step 1, and no process.
5. **Claim** the lock: owner `ha-convert:<id>`, expiring in 15 minutes. Read the lock first, then the record, which must still say `ha-converting` with this id. A live lock, an HA lock, or `ha-convert-ended:<id>` ends the conversion.
6. List again and look at the tree again: `L2 == L1`, `T2 == T1`, and the manifest is still the one published.
7. **Switch:** replace the claim with a clean HA marker, conditional on the claim's ETag. **The point of no return.**
8. **Stamp:** one record write sets `HA: true` and clears `Move`. Write the local release record, then lift the fence.

**End without converting.** First the lock, then the record. Replace whatever the lock is (absent, free, or this conversion's claim) with `ha-convert-ended:<id>`, already expired; then clear `Move`. Any wake takes an expired lock, and a late claim or switch from this conversion loses to it. If somebody holds a live lock, the instance is awake: the worker itself may clear `Move` when it has no claim whose answer it is still missing, and any other box tries again until the lock is free. If the lock is an HA marker, the switch won: go to step 8 instead.

**After a crash,** the record and the lock say everything:

| Lock | Record | What to do |
|---|---|---|
| anything ordinary | `ha-converting` | Start again at step 1, or end |
| this conversion's claim | `ha-converting` | End |
| HA marker | either state | Step 8, by any capable box of the region |
| anything else | `ha-convert-ending` | End |
| any | no `Move`, or another id | Nothing. Remove scratch, lift the fence |

A box that wakes the instance between steps 7 and 8 is safe already: `acquireClassified` meets the marker and treats the host as HA from then on.

## Review Focus

1. The switch is sent, its answer is lost, and the worker or another box ends the conversion: exactly one of the two writes wins, and everyone follows the one that did (Tasks 1 and 6).
2. A visitor or a scheduled job wakes the instance at any step (Tasks 4 and 6).
3. The local database differs from the bucket, or the bucket also holds an older-format backup (Task 2).
4. Secrets, files or schedules change between the publish and the switch (Tasks 3 and 6).
5. The box is gone for good, halfway through (Tasks 6 and 7).

---

### Task 1: The claim, the switch and the end

**Files:**
- Create: `internal/lease/haconvert.go`, `internal/lease/haconvert_test.go`

**Interfaces:**
- Consumes: `tombstoneLeaser`, `readView`, `putLock`, `hafresh.MarkerBody`
- Produces:

```go
const ConvertClaimTTL = LeaseTTL // 15 minutes

// ConvertClaim is a claim this process holds. It renews nothing.
type ConvertClaim struct{ /* id, bucket, prefix, region, etag, generation, expires */ }
func ClaimForConvert(ctx context.Context, bucket, prefix, region, id string, stillReserved func(context.Context) (bool, error)) (*ConvertClaim, error)
func (c *ConvertClaim) SwitchToHA(ctx context.Context, m hafresh.Marker) error
type ConvertEnd int // ConvertEnded, ConvertSwitched
func EndConvert(ctx context.Context, bucket, prefix, region, id string) (ConvertEnd, error)
var ErrConvertEnded, ErrConvertUnreserved, ErrConvertLost, ErrConvertBusy error
```

- [ ] **Step 1: Failing `TestClaimForConvert`.** Absent lock: created with If-None-Match. Expired lock, a lifted tombstone included: replaced on its ETag. `*HeldError`: a live lock of anyone, this conversion's own claim included. `*HALockError`: an HA or generations lock, or an unknown field. `ErrConvertEnded`: this id's ended lock, expired as it is. `stillReserved` is called after the read and before the write; false is `ErrConvertUnreserved` with nothing written. A lost answer is settled by reading: our claim, or somebody else's lock.
- [ ] **Step 2: Failing `TestSwitchToHA`.** One write conditional on the claim's ETag, of a marker that is `Clean`, `Finalized`, not `Settled`, with `Box`, `IID`, `Lifetime`, `TXID` and `FilesGen` set. Refused with nothing written: any of those empty, or less than 5 minutes left on the claim. After a lost answer it reads the lock: the marker is success; its own claim, the same write again; anything else, `ErrConvertLost`.
- [ ] **Step 3: Failing `TestEndConvert`.** Absent, free or this id's claim: replaced by `ha-convert-ended:<id>` at `liftedExpiry`. This id's ended lock: nothing to do. An HA marker: `ConvertSwitched`, nothing written. A live lock of anyone else (the instance is awake): `ErrConvertBusy`, nothing written. It never returns `ConvertEnded` while a claim of this id could still be switched or written.
- [ ] **Step 4: Failing race test `TestConvertRaces`.** Claim, switch and end by two workers, with every write delayed past every other write, dropped, or landing after its answer was lost; and an ordinary acquire and release (which deletes the lock) at any point. After all writes land: a marker exists if and only if `SwitchToHA` or a later `EndConvert` said so, and never one that landed after an ordinary acquire that followed the claim.
- [ ] **Step 5: Failing old-reader test:** the acquire, `Tombstone` and `LockState` of the release before (its bytes are in `testdata`) treat the claim as held and the ended lock as free.
- [ ] **Step 6: Implement; run** `go test ./internal/lease -run 'Convert|Tombstone'`. Expected: PASS. `TestSwitchToHAHasOneCaller` parses the repo: only `internal/host/haconvert.go` calls it. **Commit.**

### Task 2: The database proof

**Files:**
- Create: `internal/lease/dbdigest.go`, `internal/lease/convertproof.go`, and a test for each

**Interfaces:**
- Consumes: `ProveRestoreAt`, `PlanStart`, `isV3BackupKey`, the current-object listing `MirrorStore` uses
- Produces:

```go
type ReplicaListing struct{ /* key -> size, ETag, last modified; the lock left out */ }
func ListReplica(ctx context.Context, bucket, prefix, region string) (ReplicaListing, error)
func (l ReplicaListing) Equal(o ReplicaListing) bool
type DatabaseProof struct{ TXID uint64; Listing ReplicaListing }
func ProveSleepingDatabase(ctx context.Context, dbPath, scratch, bucket, prefix, region string) (DatabaseProof, error)
var ErrNeverOpened, ErrDatabaseDiffers, ErrHistoryUnusable error
```

- [ ] **Step 1: Failing `TestDatabaseDigest`.** `databaseDigest(ctx, path)` hashes page size, page count and every page of a database with no WAL. It leaves out header bytes 24 to 27 and 92 to 99 (SQLite's change counter and version stamp) and the lock page at 1 GiB. 200 seeded databases (page sizes 512 to 65536, `VACUUM`, auto-vacuum, blobs, deletes), replicated and restored: equal. A changed byte: different when included, equal when left out. One sparse database past 1 GiB.
- [ ] **Step 2: Failing `TestProveSleepingDatabase`.** It lists, copies the local database and WAL to `scratch`, folds the WAL into the copy, restores the newest position beside it, compares the two, and lists again. Proved only when both listings are equal and the digests match. `ErrDatabaseDiffers`: older, ahead, or different local content, and a local database that is missing. `ErrNeverOpened`: none on either side. The originals stay byte for byte the same, and a store that fails every write passes. A storage or disk error is an ordinary error, never a verdict. Scratch is empty afterwards.
- [ ] **Step 3: Failing `TestProveHistory`.** `ErrHistoryUnusable`: any older-format backup (`isV3BackupKey`) in the place, even beside a good one; a `head.json` or a generation folder; whatever `PlanStart` refuses at this TXID, whether or not the box uses generations; a planned file over 5 GiB.
- [ ] **Step 4: Failing `TestProofMatchesBothWakes`.** 100 seeded histories (compactions, snapshots, retention). For each one proved, a restore as a fixed box does it and a generation start as a group box does it both give the same digest.
- [ ] **Step 5: Implement; run** `go test ./internal/lease -run 'DatabaseDigest|ProveSleeping|ProveHistory|ProofMatches'`. Expected: PASS. **Commit.**

### Task 3: The files, secrets and schedules proof

**Files:**
- Create: `internal/hasurvey/survey.go` and its test (moved from `internal/host/hareadiness.go`), `internal/hostfiles/prove.go`, `internal/hostfiles/prove_test.go`, `internal/activator/haconvertfiles.go` and its test
- Modify: `internal/host/hareadiness.go`

**Interfaces:**
- Consumes: `FenceManifest`, `newHostFiles`, `hostFiles.Final`, slice 1's survey
- Produces:

```go
// internal/hasurvey: slice 1's whole check: the files, what is beside them, the secrets' files.
func Instance(ctx context.Context, dir, host string) (hostfiles.Survey, error)

// internal/hostfiles
func Prove(ctx context.Context, s release.Store, in ProveInput) error // reads the manifest and every object back
type ProveInput struct {
	Prefix, Gen string
	Dir     *os.File
	Skip    func(rel string, isDir bool) bool
	Secrets map[string][]byte
	Seal    *ItemSealer
	Wake    WakeState
}
type MismatchError struct{ Reason, Path string } // Path is untrusted

// internal/activator
type ConvertFiles struct{ Gen, ManifestETag, Tree string }
func (b *ExecBackend) PublishForConvert(ctx context.Context, rt registry.Route) (ConvertFiles, error)
func (b *ExecBackend) ConvertFilesUnchanged(ctx context.Context, rt registry.Route, f ConvertFiles) (bool, error)
```

- [ ] **Step 1: Failing secrets test.** The local secrets and the backup are compared before anything is published. Refused, with nothing written: a secret that differs; one on only one side; `CARLOS_ADMIN_TOKEN` or `CARLOS_INSTANCE_KEY` missing after the launch's own order of precedence; a backup that can't be opened.
- [ ] **Step 2: Failing `TestProve`.** It holds nothing larger than one file. Refused: a file changed, added or removed since the publish; a different permission bit; an object missing or altered; a secret or any part of the wake state that differs; another manifest generation.
- [ ] **Step 3: Failing `TestProveAgreesWithRestore`:** 300 seeded trees from the survey's generator, each published. Proved if and only if a `Restore` gives the same tree.
- [ ] **Step 4: Failing `TestPublishForConvert`.** The order is survey, `FenceManifest`, publish, prove, and a second survey. A write held back since before the fence, made against the manifest it saw then, fails its condition, even when every file was already published. `ConvertFilesUnchanged` is false after any change of a name, size, mode, inode, modification or change time, of a secret, of the wake state, or of the manifest's ETag.
- [ ] **Step 5: Failing `TestPublishLeavesAnOrdinaryInstanceAlone`:** after a publish and no switch, the next ordinary wake and the secrets sweep behave as if it had never happened.
- [ ] **Step 6: Implement,** moving the survey without changing what slice 1 reports. **Run** `go test ./internal/hasurvey ./internal/hostfiles`, `go test ./internal/host -run HAReadiness`, `go test ./internal/activator -run ForConvert`, and darwin and windows builds. Expected: PASS. **Commit.**

### Task 4: Asleep without a break, and holding a wake

**Files:**
- Create: `internal/activator/asleep.go`, `internal/activator/converthold.go`, and a test for each
- Modify: `internal/activator/activator.go` (where an entry starts and ends; `ServeHTTP`)

**Interfaces:**
- Consumes: `FenceAndStopAs`, `LiftFenceAs`, `noteHeldAdmissible`
- Produces:

```go
type SleepMark struct{ /* opaque: changes at every wake, stop or agent start */ }
func (a *Service) Asleep(host string) (since time.Time, mark SleepMark, ok bool)
func (a *Service) FenceAsleep(ctx context.Context, host, owner string, mark SleepMark) error // ErrWoken; never stops anything
func (a *Service) LiftAsleep(host, owner string) bool
```

- [ ] **Step 1: Failing `TestAsleep`.** `since` is the later of the agent's start and the end of the last complete stop. Not ok while an entry exists in any state, a stop is unproven, a release command, probe, restore, checkpoint or layout step runs for the host, or the host's slices hold a process. A wake that fails, and one too short to notice, both change the mark.
- [ ] **Step 2: Failing `TestFenceAsleep`.** Under one lock: installed only when `mark` still holds and nothing else fences the host. Otherwise `ErrWoken` or `ErrFenceHeld`, with nothing installed. It never calls the stop path.
- [ ] **Step 3: Failing hold tests.** While fenced this way, a request, a scheduled job and a worker start wait instead of getting the maintenance page: 30 s, 64 per instance, 1,024 per box, then today's answer. They go on when the fence lifts, converted or not. A client that hangs up frees its place.
- [ ] **Step 4: Implement; run** `go test ./internal/activator -run 'Asleep|ConvertHold|Fence'`. Expected: PASS. **Commit.**

### Task 5: The reservation

**Files:**
- Create: `internal/provision/haconvert.go`, `internal/provision/haconvert_test.go`, `internal/provision/movekinds_test.go`
- Modify: `internal/provision/{provision,signin_record}.go`, and the sites the test finds

**Interfaces:**
- Produces: `MoveKindHAConvert = "ha-convert"`; states `HAConverting = "ha-converting"`, `HAConvertEnding = "ha-convert-ending"`; `func (m *MoveState) Converting() bool`; transitions `HAConvertStart(id, box, by string, now time.Time)`, `HAConvertEnd(id string)`, `HAConvertClear(id string)`, `HAConvertStamp(id string)`, each `func(*Record) error`

- [ ] **Step 1: Failing transition table.** Start refuses unless `HABlockers` is empty and `HA` is false. End goes from `ha-converting`; Clear only from `ha-convert-ending`, with `HA` untouched. Stamp goes from either state, sets `HA`, clears `Move`, and must pass `ValidateShape`. None of them changes `move_seq`, `region` or `last_move`. A repeat with the same id changes nothing; another id is refused.
- [ ] **Step 2: Failing `TestMoveKindsAreDecided`.** Parse every non-test file for a use of a record's `Move` that isn't behind `Offline()`, `Legacy()` or `Converting()`. Each file and function must be in the test's list with what it does for a conversion: refuses, skips it, or treats the instance as at rest. In particular: no move worker, page or hold acts on one; wakes, routing and deploys go on as at rest; a sign-in gate, its finisher included, a move, `run`, a copy, a restore, an import, a purge and a retirement are refused or put off.
- [ ] **Step 3: Failing old-reader test:** the record of a conversion, read and written back by the previous release's `Record` type, keeps `Move` whole; its move doors refuse it.
- [ ] **Step 4: Implement; run** `go test ./internal/provision ./internal/dbreads` and `go test ./internal/console ./internal/host -run 'Move|Signin|Purge|Retire'`. Expected: PASS. Register the new writers in the record-write census. **Commit.**

### Task 6: The worker

**Files:**
- Create: `internal/haconversion/report.go`, `internal/host/haconvert.go`, and a test for each
- Modify: `internal/host/agent.go`, `internal/host/edgesfile.go` (`ha-convert-1`)

**Interfaces:**
- Consumes: Tasks 1 to 5; `writeHARecord`, `lease.ObligationStoreReady`, `haContained`
- Produces: `func (w *haConvertWorker) pass(ctx context.Context, recs []provision.Record)`; the report at `control/ha-conversions/<id>/<box>.json`:

```
{v, id, box, iid, phase, reason, ready_at, held_ms, local_txid, bucket_txid, at, untrusted:{app,host,path}}
phase: waiting, preparing, switching, converted, refused
reason: awake, woken, recent, db-differs, history, never-opened, secrets, changed, pool, lease-store,
        files-store, replication, disk, timeout, lost, ended, and the readiness report's file words
```

- [ ] **Step 1: Failing order test `TestConvertSteps`** over the S3 fixture and a fake process backend: the eight steps of the protocol, in that order, one conversion at a time per box. Before step 1: `lease.ObligationStoreReady()`, a complete box identity, `haContained`, room on the disk for two copies of the database.
- [ ] **Step 2: Failing refusal tests,** one per reason. Each ends the conversion (lock, then record), the report says why, and the instance's next wake gives the same database, files, secrets and schedules. `awake` and `recent` name the time to try again.
- [ ] **Step 3: Failing `TestConvertMeetsAWake`.** A visitor and a scheduled job arrive before, during and after every step. Before the fence they are served as usual and the conversion ends as `woken`. After it they wait, then are served, with every write kept. The fence is lifted within 20 s whatever the store does.
- [ ] **Step 4: Failing `TestConvertCrash`.** A fault point after every step and on both sides of every conditional write. A new worker over the same disk and bucket, and one on another box with only the bucket, each follow the crash table: before the switch the instance ends ordinary, from the switch on HA, with every write either way. The worker looks at once when the agent starts, before the host can wake.
- [ ] **Step 5: Failing `TestConvertedWake`.** On a fixed box `DecideKeep` says `kept` and no database, change file or app file is downloaded. On a group box the first generation starts at the marker's TXID. On a second box, with the first gone, the database, files, secrets and schedules equal the originals.
- [ ] **Step 6: Failing page test:** `db-differs` and `secrets` page an operator once, with no customer text in the subject.
- [ ] **Step 7: Implement; run** `go test ./internal/haconversion` and `go test ./internal/host -run HAConvert`. Expected: PASS. **Commit.**

### Task 7: The console's doors

**Files:**
- Create: `internal/console/haconversion.go` and its test
- Modify: `internal/console/routedecls.go`, `internal/console/server.go`, `cmd/console/main.go`, `parity/parity.tsv`

**Interfaces:**
- Consumes: Task 5's transitions, Task 6's report, `haReadinessOf` (slice 1)
- Produces: `POST`, `GET` and `POST …/abort` on `/api/cli/apps/{account}/{app}/instances/{host}/ha-conversion`, system operators only, no service role

- [ ] **Step 1: Failing start tests.** 202 only when: the account is in `CONSOLE_HA_CONVERT_ACCOUNTS` and not suspended; the region has HA on; the readiness join says `ready`; every box in the region publishes `ha-convert-1` and the same `secrets_key_fp`; exactly one box reports the instance, and it may serve its pool. Each failure is its own sentence. The start holds the sign-in guard, so a gate committed but not yet on the record refuses it. A second start answers with the conversion already under way.
- [ ] **Step 2: Failing status and abort tests.** Status joins the record, the last report and `ha`. Abort only writes `ha-convert-ending`. It works with the box gone, and the answer then depends on the lock: ended, or converted. The console drives nothing: with it stopped, a conversion reaches its end.
- [ ] **Step 3: Failing page test:** a conversion not ended 30 minutes after its start pages an operator once.
- [ ] **Step 4: Implement; run** `go test ./internal/console -run 'HAConversion|Parity|Doors|Suspend'`. Expected: PASS. **Commit.**

### Task 8: The simulation

**Files:**
- Create: `internal/sim/regionha/conversion_test.go`
- Modify: `internal/sim/regionha/{actions,world,invariants,rules,witness}_test.go`, `internal/sim/regionha/expected-outcomes.txt`

- [ ] **Step 1:** Add ordinary instances and the protocol to the world, using the real decisions of Task 1: prepare, claim, switch, stamp, end, abort; ordinary wakes and sleeps, whose release deletes the lock; agent and box crashes, lost answers, late writes to the lock, the manifest and the replica, and boxes joining and leaving at any step.
- [ ] **Step 2:** Add the invariants: never two copies running; no confirmed write lost, except a box's unsynced tail when it dies; no unclean marker from a conversion; every conversion ends; at rest an instance is ordinary with `ha: false`, or has an HA lock and `ha: true`.
- [ ] **Step 3:** One rule and one witness per safeguard, each caught when removed: 20 minutes asleep; the second listing; the manifest fence; the record read between the lock's read and the claim; the switch on the claim's ETag; the ended lock written before the record is cleared.
- [ ] **Step 4: Run** the default seeds and `mutate.sh` for the new rules, once, with `nice -n 19`. Then 100 instances across the seeded worlds with a crash at every step. Expected: no violation, every new rule CAUGHT. **Commit.**

### Task 9: The command

**Files:**
- Create: `system_haconvert.go`, `system_haconvert_test.go`, `docs/ha-conversion-runbook.md`
- Modify: `system.go`, `docs/site/cli.md`, `parity/parity.tsv`, `parity/cli.tsv`, `testdata/clireg-golden.jsonl`

**Interfaces:**
- Produces: `carlos system ha-convert start|status|abort --account A --app P --host H [--json]`

- [ ] **Step 1: Copy review** for the help, one sentence per refusal and phase, the warning at start (there is no way back), the pages and the docs section. Apply the result byte for byte.
- [ ] **Step 2: Failing tests** on canned answers: `start` asks for confirmation (`--yes` skips it), then follows to the end and prints how long wakes were held; Ctrl-C stops watching and says the conversion continues; an instance in use exits 1 and names the time to try again; exit 0 only when converted; untrusted text escaped; an older console's 404 says what is needed.
- [ ] **Step 3: Implement,** re-record the golden help (`-record -base <commit>`), `make parity-doc`, write the runbook: a database that differs, secrets that differ, a dead box, a conversion that doesn't end.
- [ ] **Step 4: Run** `go test . -run 'HAConvert|SystemVerb|CLIGolden'` and `go test ./internal/docsite ./internal/parity/...`. Expected: PASS. **Commit.**

### Task 10: Review, then see it work on dev

- [ ] **Step 1:** The changed packages' tests once, `make code-health`, darwin and windows builds. The root-read census: `make census-card`, then the proposal, claims and overlay as in AGENTS.md. CI runs the full suite on amadan.
- [ ] **Step 2:** Astra reviews the whole branch with Review Focus, at most three rounds, stopping at the first with no P1, and gives the census verdict. Every P1 and P2 fix starts with a failing test.
- [ ] **Step 3:** Ask Paul for the merge, then for the dev release.
- [ ] **Step 4:** Ask Paul before turning HA on in dev's UK region, which is an infrastructure change. Read the plan before any apply.
- [ ] **Step 5:** On a test app of ours in dev's UK region, with files, a secret and a schedule: convert it, with a visitor arriving during the switch. Compare database, files, secrets and schedules before and after. Measure the wait from outside.
- [ ] **Step 6:** Kill the agent, the box and the console at each step on test apps. Then convert every one of our own dev instances that reads `ready`, and count those that are never asleep for 20 minutes.
- [ ] **Step 7:** Terminate the box holding a converted instance and see it come back complete on another.
- [ ] **Step 8:** Clean up the test apps. The flagship gets the code only on Paul's go, with `CONSOLE_HA_CONVERT_ACCOUNTS` unset.
