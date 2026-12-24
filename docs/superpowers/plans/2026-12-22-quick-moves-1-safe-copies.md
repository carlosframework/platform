# Quick Moves Slice 1: Safe Copies Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An offline move can no longer leave a copy that later replaces newer data, it restores the database once instead of twice while the app is stopped, and it reports the true pause.

**Architecture:** The target box, not the first wake, restores the staged replica once while the row is held, and keeps the checked file. Only at open, when a move can no longer go back, does it copy the replica into the app's own location and put the file in place. Each move stages into its own prefix, which no wake reads. An aborted move never touches the target's own location, so there is nothing there to delete.

**Tech Stack:** Go, S3 through `lease.MirrorStore`, Litestream (vendored), SQLite. Tests use `leasetest`'s S3 server and the existing `landWorld` and `sealWorld` fixtures.

**Spec:** `docs/superpowers/specs/2026-12-22-quick-region-moves-design.md`, §5.1, §5.2, §5.9 (the true pause only) and §8 slice 1.

## Global Constraints

- One writer: the tombstone and the lease stay the only authority. **No claims.**
- Nothing after the stop may refuse a move that lands today, except a move between boxes on different releases, and that is refused before anything goes offline.
- Nothing in this slice deletes from an instance's own location, except the mirror that fills it at open, as the first wake does today.
- No tenant or customer names in code, tests, copy or docs. The repo is public.
- User-facing strings are in the copy table below. **None is written into a file until Paul has approved it through copy-review.** Reasons and errors shown by `status` count.
- Leave `GOCACHE` at its default. Targeted tests only (`go test ./internal/host -run X`). In the sandbox the build cache is read-only, so compile outside it.
- `lease` and `host` tests that open unix sockets fail in the sandbox. That is not a code failure.
- Commit subjects under 80 characters. End each commit with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`.
- Review: Tasks 3 to 5 each get their own Astra review (production storage). Tasks 1 and 6 are covered by the whole-branch review. At most three rounds, and stop at the first with no P1.

## Copy to approve before Task 1

| ID | Where | String |
|---|---|---|
| QM-1 | the old move door, 409 | `Moves are not enabled on this console.` (already approved for the CLI) |
| QM-2 | stage report error: target has an old staged copy | `the region it moves to already holds a staged copy of <host> from another move. an operator has to look at it first` |
| QM-3 | stage report error and seal refusal: source has a staged copy from an earlier move | `<host> has a staged copy in its own region from an earlier move. an operator has to look at it first` |
| QM-4 | page subject: files kept after an abort | `<host> went back without its files` |
| QM-5 | page body for QM-4 | `The offline move <id> of <host> was aborted, and <box> does not have the files the move sealed. They are kept in the target region's bucket at <prefix>. Put them back before the app is used.` |
| QM-6 | target report at open: this box never placed the database | `this box did not open the move. it may have been rebuilt since the landing` |
| QM-9 | the landing's `db` item: the target location has region HA data | `the target region already has region HA data for this instance. moves do not support that yet` |
| QM-10 | stage report error and seal refusal: the backup can't be restored | `the backup of <host> cannot be restored as it is, so it cannot be moved. see the offline move runbook` |
| QM-11 | the start door, 409: a start with no stage | `stage <host> first, with carlos move offline stage --host <host> --to <region>. nothing went offline` |

## Review Focus

1. **The agent restarts between filling the location, placing the database and releasing the row.** The next pass opens the instance with its data. Task 3, step 1.
2. **The target box is lost just as the move opens.** If its location isn't filled yet, it lands the move again before it serves, and never starts on an old or empty copy. Task 3, step 1.
3. **The target box is lost after the app has served there.** It is an ordinary lost box (see "Changed by Paul" below). The staged copy never replaces the newer data. Task 3, step 1.
4. **The disk fills during the restore on the target.** The landing waits and says so, the source is untouched, and no partial file is ever placed. Task 3, step 1.
5. **Deletes at finish fail part way.** Finish waits and retries, and the instance keeps serving. Task 3, step 1.

## Files

| File | Responsibility |
|---|---|
| Create `internal/host/movesoffline_place.go` | Restore once at landing; fill the location and place the file at open. Keeps `movesoffline_land.go` (1,939 lines) from growing |
| Modify `internal/host/movesoffline_{land,seal,stage}.go`, `movesoffline.go`, `movespass.go` | Call the above, and use the new prefix |
| Modify `internal/moves/offline.go` | Replica prefix, the promoted record, new report field |
| Modify `internal/provision/reconcile.go` | A missing row at open is minted held |
| Modify `internal/console/apiinstancemove.go`, `apiinstancemove_offline.go`, `createleftovers.go` | Doors, capability, leftovers |
| Modify `internal/provision/offline_move.go` | When the app first answered |
| Modify `internal/moves/offlinerun/{doors,run}.go`, `move.go` | CLI fixes, and how long ago the app first answered |

---

### Task 1: The old door and the CLI (#1093, #1094, #1095)

**Before merging:** a customer platform's router is the one named caller of the old door. Its owners confirmed on 2026-12-22 that the switch for it is off in production and staging, so nothing starts a move there. Ask again if this merges after a release of theirs.

**Files:**
- Modify: `move.go:318-336`, `internal/moves/offlinerun/doors.go` (`ClassifyStatus`, `answerOf`)
- Modify: `internal/console/apiinstancemove.go:437-600` (delete `legacyHandleAPIInstanceMoveRequest`), `:614-618`
- Test: `move_test.go`, `internal/moves/offlinerun/doors_test.go` (create if absent), `internal/console/apiinstancemove_test.go`

**Interfaces:**
- Produces: `func offlineMovePath(acct, app, host string) string` in `move.go`. It returns `apiPath(acct, app, "/instances/"+url.PathEscape(host)+"/move/offline")`, plus whatever query `apiPath` adds.

- [ ] **Step 1: Write the failing tests**

```go
// move_test.go: one case for each verb, once with --account and once with --account-id.
func TestOfflineVerbsReachTheOfflineDoorByAccountID(t *testing.T)
// For status, stage, start, seal, flip, open, finish, abort and nudge, assert:
//   req.URL.Path == ".../instances/<host>/move/offline" + tail
//   req.URL.Query().Get("exact") == "<sqid>" with --account-id, "" with --account

// doors_test.go
func TestAnAnswerThatIsNoOfflineViewIsUnreadable(t *testing.T)
// answerOf(Exchange{Status: 202, Body: []byte(`{"state":"","region":"uk"}`)}, true) == Answer{}
// answerOf(Exchange{Status: 202, Body: []byte(`{"id":"mv_a","state":"offline-staging","new":true}`)}, true) == Answer{Accepted: true, ID: "mv_a"}
// ClassifyStatus(Exchange{Status: 200, Body: []byte(`{}`)}, nil) gives StatusRefused

// apiinstancemove_test.go
func TestTheOldMoveDoorStartsNothingWithPhase1Off(t *testing.T)
// POST .../move {"region":"uk"}: 409, error == "Moves are not enabled on this console.", record's Move == nil
// With a legacy move already on the record: GET, cut and DELETE still answer as before
```

- [ ] **Step 2: Run them.** `go test . ./internal/moves/offlinerun ./internal/console -run 'TestOfflineVerbsReach|TestAnAnswerThatIsNo|TestTheOldMoveDoor'`. Expected: FAIL.
- [ ] **Step 3: Implement.** Build the offline path before `apiPath` adds its query. Tails (`/stage`, `/seal` and so on) are joined to the path part too, so change `m.send` and its callers to insert a tail before any `?`. In `answerOf`, a 2xx whose `State` is empty is `Answer{}`. In `ClassifyStatus`, a 200 whose `State` is empty is `StatusRefused`. The old door answers 409 with QM-1 after its gate, for every role.
- [ ] **Step 4: Port the tests that started a legacy move through the door.** Use `provision.SetRecordMove(ctx, store, acct, app, host, provision.MoveRequest(region, now))` as the fixture. Delete tests that only checked the deleted handler's own refusals, and list each one in the commit body.
- [ ] **Step 5: Run** `go test . ./internal/moves/offlinerun ./internal/console -run 'Move|Offline|Signin'`. Expected: PASS.
- [ ] **Step 6: Commit** `moves: close the old move door and fix --account-id`.

---

### Task 2: dropped

It built a note and a function that removed a promoted copy after an abort. Two reviews found the same fault family (a late delete meets a newer copy), so Paul chose to fill the location only at open (2026-12-22). The code is da3ba128d and b740d98b4, reverted here. Slice 4 may reuse parts, and must sign every delete at one fixed time (`lease.StagingMirror.DeleteAt`).

---

### Task 3: Restore once at landing, and fill the location at open

**Files:**
- Create: `internal/host/movesoffline_place.go`
- Modify: `internal/host/movesoffline_land.go:140-230` (open), `:241-300` (revert), `:1078-1130` (`db`); `internal/host/movesoffline.go` (`offlineHold`, `withOfflineHolds`); `internal/provision/reconcile.go:138-152,2153-2165`; `internal/moves/offline.go`
- Test: `internal/host/movesoffline_place_test.go`, `internal/host/movesoffline_land_test.go`, `internal/provision/reconcile_test.go` or its nearest hold test

**Interfaces:**
- Consumes: `lease.MirrorPrefix`, `lease.Restore(ctx, dbPath, bucket, prefix, region) (bool, error)`, `lease.CheckDB(path) error`, `sameListing`, `replicaPosition`, `cfg.refuseGenerationsMove`, `putOfflineCreateOnly`.
- Produces:

```go
// internal/moves/offline.go
type OfflinePromoted struct { V int; Op, Host, Box string; FinalTXID uint64; At time.Time } // snake_case JSON
func OfflinePromotedKey(host, op string) string // control/offline-moves/<host>/<op>/promoted.json, "" for a bad host or op

// internal/provision/reconcile.go
HoldMissing func(rec Record) (status, op string, ok bool) // ReconcileConfig: asked only when the box has no row

// internal/host/movesoffline_place.go
func (r *landRun) restoreOnce(ctx context.Context, stagedPrefix string) error  // leaves the checked file at r.warmFile()
func (r *landRun) warmFile() string                                            // <OfflineParkDir(…, OfflineParkVerify)>/restored.db
func (r *landRun) promoteReplica(ctx context.Context, st lease.MirrorStore, stagedPrefix string) error
func (w *movesWorker) placeDatabase(host, op string, rt *registry.Route) error // rename, then sync both directories
func placedMarker(dataDir, host, op string) string                             // <OfflineParkDir(…, OfflineRoleTarget)>/placed
```

**Each move stages into its own prefix (moved here from Task 4).** Any wake with no local database copies `moves/<host>/` over the live location, whatever the promoted record says, so the staged copy has to be somewhere no wake reads first.
- `func OfflineReplicaPrefix(host, op string) string` is `OfflineArchivePrefix(host, op) + "replica/"`, and `""` when that is `""`. Stage, seal and landing use it. The record needs no new field, because the prefix follows from the move's id.
- `offlineTargetOpen` deletes nothing in the bucket. `offlineFinishLift` deletes `OfflineArchivePrefix(host, id)`, which covers the replica and the archive, after it lifts the tombstone. An error keeps the report unwritten, so finish waits.
- Abort and unstage delete `OfflineArchivePrefix` and, for a move staged by an older release, `moves/<host>/`, as today.

**Why the promoted record.** Before it exists, the host's own location may be empty or hold an old stay, and nothing has served from it: the staged copy decides. Once it exists, the location holds this move's data and the app may have written more: the location decides, and the staged copy is never copied over it again.

**The `db` item, in order.** A staged copy that differs from the seal, a replica with nothing to restore, a file that doesn't decode, or a failed `CheckDB` fails the landing, as today, so the move goes back by itself. Only an ended context, a storage or network error, or a disk error is a wait, and the move's own time limit ends it:
1. If the promoted record exists: OK, with no restore. One that can't be read is a wait.
2. The staged listing and position equal the seal's (as today).
3. `refuseGenerationsMove` on this box's own location, so it is refused while the move can still go back. The reason is `lease.ErrGenerationsMove`'s own text, which a stage already shows.
4. If the last report has `db` OK for this listing and `warmFile()` exists: OK.
5. `restoreOnce`: remove the verify directory, restore from the **staged** prefix to `warmFile()+".partial"`, run `CheckDB`, remove its `-wal` and `-shm`, sync, and rename to `warmFile()`.

The landing writes nothing to the host's own location.

**Open, with the row still held and every item OK:**
1. If there is no promoted record: take the location's ordinary lease (`lease.Acquire`; held by someone else is a wait), as today's wake holds it, and release it before the hold. Under it, `promoteReplica` (`MirrorPrefix` from the staged prefix to the host's own location, both in this box's bucket, no receipts; a deferred object is a wait; the result passes `sameListing` and ends at the seal's position). Then write the promoted record, create-only. Then `placeDatabase`: refuse if anything is at the row's path, and rename `warmFile()` there.
2. If there was one already: place nothing. The first wake restores from the location. That is one more restore, only after a crash or a rebuild.
3. Write and sync `placedMarker`, then release the hold, as today.

A pass that finds the row already ready reports `opened` only if `placedMarker` exists. Otherwise it returns QM-6 and leaves the archive alone.

**Changes by hand on the target box** (Paul, 2026-12-24). From `stage` until `finish` is accepted, nobody changes the
box's hibernate bucket or prefix, puts its registry back from an older copy, or adds the instance's route by hand. The
box doesn't detect them, and the instance could carry on from an older database or without some timers. The runbook
says so, and what to do if it has happened. The second branch review found these cases (P1-1 to P1-3 and part of
P1-4). A refusal in the box was offered and not chosen.

**A ready row at open** (after the first branch review). The hook below is now `HoldByRow`: it is asked about a row the
box has too, and a ready row on a disk without the move's marker is held until `promoted.json` names this box's location.

**A missing row at open** (changed by Paul, 2026-12-23). `promoted.json` decides, read by reconcile's `HoldMissing`, which is asked only when there is no row:
- it names this box's location: the row is minted ready, as for any lost box, and the database comes from there. The app's files are not put back;
- there is no record: the row is minted held, and the box lands the move and opens it;
- it can't be read, or names another place: nothing is minted this pass.

The marker says `placed` before the release and `opened` straight after it. A row that comes back held on a disk marked `opened` is refused and reported `failed`, for a person. A first version landed a rebuilt target again after it had served. Two review rounds failed on it, so it was cut.

**Revert:** also remove the verify directory. There is nothing to remove in the bucket's own location.

- [ ] **Step 1: Write the failing tests**

```go
func TestLandingRestoresOnce(t *testing.T)
// count restores from landing to the end of the first wake: exactly 1. The wake reports a warm cache,
// countRows == 20, and the wake lists nothing under moves/

func TestLandingWritesNothingToTheHostsOwnLocation(t *testing.T)
// seed data-uk's instances/<host>/ with an older stay's replica: byte for byte the same at landing, at landed,
// and after an abort from either

func TestOpenPlacesTheRestoredDatabase(t *testing.T)
// after open: the file is at rt.DBPath, the verify directory is gone, the location equals the seal's listing,
// promoted.json names this move

func TestOpenSurvivesACrashAtEveryPoint(t *testing.T)
// crashAt("restored","promoting","promoted","placed","marked","released"), then restart and tick:
// the row is ready, the first wake has 20 rows, the report's phase is opened

func TestLandingWaitsWhenTheRestoreCannotFinish(t *testing.T)
// make the verify directory unwritable: db is a wait and not failed, nothing is at rt.DBPath, state stays offline-landing.
// make it writable again: it lands

func TestTargetRebuiltAtOpenLandsAgain(t *testing.T)
// lw.rebuildTarget() at offline-open, before its open pass, with an older stay's replica at the location:
// the row is minted held, never ready without the files, then opens with 20 rows and the source's files

func TestTargetRebuiltAfterServingKeepsTheNewerData(t *testing.T)
// open, wake, write rows 20 to 30, replicate, then rebuildTarget() with the record still at offline-open:
// it opens again and the wake has 30 rows

func TestARowAlreadyReleasedIsNotHeldAgainAtOpen(t *testing.T)
// three more reconcile passes at offline-open after the release: the row stays ready

func TestTargetRebuiltAfterItOpenedOpensAgain(t *testing.T)
// the same, but the box lost after the opened report and before finish: the archive is still there, QM-6, 30 rows

func TestOfflineMoveWritesNothingUnderTheHostsOwnStagingPrefix(t *testing.T)
// across stage, seal, land, open and finish: no put ever has the prefix "moves/<host>/"

func TestFinishDeletesTheMovesObjectsAndRetries(t *testing.T)
// fail the third delete: no lifted report, the state stays offline-finishing, the row stays ready.
// tick again: moves/@offline/<host>/ is empty and the report is lifted

func TestAReadyRowThisBoxDidNotOpenIsNotReported(t *testing.T)
// a ready row at offline-open with no placedMarker: the phase is never opened, the error is QM-6, the archive is still there
```

- [ ] **Step 2: Run** `go test ./internal/host -run 'LandingRestoresOnce|LandingWrites|OpenPlaces|OpenSurvives|LandingWaits|TargetRebuilt|AlreadyReleased|DidNotOpen'`. Expected: FAIL.
- [ ] **Step 3: Implement.** Add the crash points above through `landCrash`.
- [ ] **Step 4: Update the tests that expected promotion at the first wake** (`movesoffline_land_test.go:868-891`, `movesoffline_e2e_test.go:1058`), and those that pin `activator.MovesPrefix(offHost)` for offline moves in `movesoffline_{seal,stage,land,e2e}_test.go`, to `moves.OfflineReplicaPrefix(offHost, offID)`. The archive tests still expect only archive objects outside `replica/`.
- [ ] **Step 5: Run** `go test ./internal/host -run Offline` and `go test ./internal/provision -run 'Hold|Reconcile'`. Expected: PASS.
- [ ] **Step 6: Commit** `moves: restore a moved database once, before open`.

---

### Task 4: Refuse leftovers and mixed releases before the stop (#2055)

**Files:**
- Modify: `internal/host/movesoffline_stage.go:177`; `movesoffline_seal.go:375`; `movesoffline.go:51`; `movesoffline_stage.go:57`; `edgesfile.go:299`
- Modify: `internal/console/apiinstancemove_offline.go:504` (`offlineCapable`) and the console's twin of the stage capability; `createleftovers.go:111,328,348`
- Test: the `_test.go` files beside them, and `internal/host/movesoffline_dataloss_test.go` (create)

**Interfaces:**
- Consumes: Task 3's `moves.OfflineReplicaPrefix`.

**Rules**
- **Refusals before anything goes offline.** A stage round first lists `moves/<host>/` in the target bucket (QM-2) and in its own bucket (QM-3). Any object refuses the round. The seal repeats both checks before its tombstone.
- **Mixed releases:** `capOfflineMove1` becomes `capOfflineMove2 = "offline-move-2"` and `capOfflineStage1` becomes `capOfflineStage2 = "offline-stage-2"`. Boxes stop publishing the old names, so an older console refuses them too. The existing "runs an older release" sentences are kept.
- **Creates and transfers:** where `createleftovers.go` checks `MovesPrefix(host)`, it also lists `moves/@offline/<host>/` and refuses on any key containing `/replica/`. (`replicaPrefixesHoldData` can't be reused: it needs the move's id.) A start for a move that staged there itself is exempt, as `ownStaging` is today.

- [ ] **Step 1: Write the failing tests.** Take `rebuildTarget`, `openAndServe`, `wakeAndLoseTheBox` and the control cases from `offline-move-landing-data-loss:internal/host/movesoffline_dataloss_test.go`. Leave out its legacy-move test: Task 1 closed that door.

```go
func TestALeftoverStagedReplicaNeverReplacesANewerOne(t *testing.T)
// every delete under moves/@offline/ fails, 10 rows are written after open, then the local database is lost:
// the next wake has 30 rows

func TestStageRefusesALeftoverInEitherRegion(t *testing.T)
// one object under moves/<host>/ in the target bucket: the stager's phase is failed with QM-2, and nothing is copied
// the same in the source bucket: QM-3
// planted after staging, before the seal: the seal refuses with no tombstone taken

func TestAMoveCanBeRetriedAfterALateAbort(t *testing.T)
// abort at landed with the target down, bring it back, move again: the second move lands with countRows == 20

func TestOldAndNewBoxesDoNotMoveTogether(t *testing.T)
// console: a box publishing only offline-move-1 at either end gives 409 with the "runs an older release" sentence, no record write

func TestACreateRefusesAnOfflineMovesLeftovers(t *testing.T)
// console: an LTX file under moves/@offline/<host>/mv_x/replica/0000/ refuses a create of that name
```

- [ ] **Step 2: Run** `go test ./internal/host ./internal/console ./internal/moves -run 'Leftover|OldAndNew|LateAbort'`. Expected: FAIL.
- [ ] **Step 3: Implement** the rules above.
- [ ] **Step 4: Change the capability names** in `offline_move_e2e_test.go` and the console and host tests.
- [ ] **Step 5: Run** `go test ./internal/host -run Offline` and `go test ./internal/console ./internal/moves/... -run 'Offline|Leftover|Create'`. Expected: PASS.
- [ ] **Step 6: Commit** `moves: refuse leftovers and mixed releases before the stop`.

---

### Task 5: An abort never deletes the only copy of the files

> **Changed 2026-12-23 (Paul).** An abort never deletes the sealed archive, whatever the source box
> has. The stager and the sealer delete only the staged replica. Whether the box still has the files
> decides only the page (QM-4, QM-5), and never blocks the abort. There is no `ArchiveKept` and no
> `sourceHasSealedFiles` answer to record. Slice 4's clean-up removes the archive. Where the text
> below differs, this wins.

**Files:**
- Modify: `internal/host/movesoffline_seal.go:1234` (`offlineSealRevert`), `internal/moves/offline.go` (`OfflineReport`)
- Test: `internal/host/movesoffline_dataloss_test.go`

**Interfaces:**
- Produces: `OfflineReport.ArchiveKept string` (`json:"archive_kept,omitempty"`), and `func (w *movesWorker) sourceHasSealedFiles(rec provision.Record, seal *moves.OfflineReport) bool`.

**Rule.** The files are here when the env file's sha256 equals the seal's `EnvSHA256` and, if the seal's `FilesEntries > 0`, the files directory exists. If the seal has no env file, the directory alone decides. With no seal there is nothing to keep. Read paths through `offlineFilesOf`, so nested sources work. When the files are not here:
- delete only `OfflineReplicaPrefix`, and keep the archive, timers and env report;
- still finish the abort;
- **page delivery:** a page that fails to send is retried on a box with Phase 1 off too (`OfflineCapable`), and a delivered one stops keeping the box from idling once its move is over. Today only Phase 1 boxes do either, so this also fixes the lost-stop page;
- set `ArchiveKept`, and page once with QM-4 and QM-5 through `w.firePage`.

- [ ] **Step 1: Write the failing tests.** Take `rebuildSource`, `runAborts`, `revertSource`, `requireTheFilesExist`, `TestOfflineSealedMoveKeepsTheFilesEitherWay` and `TestOfflineAbortAfterALostSourceKeepsTheFiles` from the same branch, and add:

```go
func TestAbortWithTheFilesThereStillDeletesTheArchive(t *testing.T)
// an intact source: moves/@offline/<host>/ is empty, ArchiveKept == "", no page
func TestAPageThatFailedIsSentAgainWithPhase1Off(t *testing.T)
// the pager fails once: the page is sent on a later pass, after a restart too, and exactly once.
// once the move is over and the page delivered, movesIdle is true again
func TestAbortAfterALostSourcePagesOnce(t *testing.T)
// three passes: one page, with subject QM-4, and ArchiveKept is the archive prefix in each report
```

- [ ] **Step 2: Run** `go test ./internal/host -run 'KeepsTheFiles|FilesThere|PagesOnce'`. Expected: FAIL.
- [ ] **Step 3: Implement** the rule.
- [ ] **Step 4: Run** the same command, then `go test ./internal/host -run 'OfflineSealRevert'`. Expected: PASS.
- [ ] **Step 5: Commit** `moves: an abort keeps the archive if the files are gone`.

---

### Task 6: The true pause

**Files:**
- Modify: `internal/provision/provision.go:1320` (`MoveState`), `offline_move.go:405,455`; `internal/console/apiinstancemove_offline.go:1197` and the finish door's body; `internal/moves/offlinerun/{doors,run}.go`
- Test: `internal/provision/offline_move_test.go`, `internal/console/apiinstancemove_offline_test.go`, `internal/moves/offlinerun/run_test.go`

**Interfaces:**
- Produces: `MoveState.ServedAt *time.Time` (`json:"served_at,omitempty"`); `OfflineFinishingTransition(id string, served *time.Time) func(*Record) error`; `HTTPDoors.ServedAgo func() (time.Duration, bool)`.

**Rule.** The run notes on its own clock when its probe first got a 2xx after open, and sends `served_ago_ms` with `finish`. The console works out `ServedAt` as its own now minus that, held between `OpenedAt` and now. A missing, negative or unreadable value sets nothing. `OfflineFinish` ends `offline_s` at `ServedAt`, or at `OpenedAt` when it is nil (a finish by hand, or an older CLI).

- [ ] **Step 1: Write the failing tests**

```go
func TestOfflineFinishCountsToTheFirstAnswer(t *testing.T)
// requested 10:00:00, opened 10:01:40, served 10:02:27: OfflineS == 147. With served nil: 100
func TestFinishDoorHoldsServedAtInRange(t *testing.T)
// opened 47 s ago: served_ago_ms 5000 gives now-5s, 900000 gives OpenedAt, -1 gives nil, absent gives nil
func TestRunSendsWhenTheAppFirstAnswered(t *testing.T)
// probe 503, 503, 200, then 3 waits of 2 s before finish is ready: the finish body has served_ago_ms == 6000
```

- [ ] **Step 2: Run** `go test ./internal/provision ./internal/console ./internal/moves/offlinerun -run 'FirstAnswer|ServedAt|FirstAnswered'`. Expected: FAIL.
- [ ] **Step 3: Implement** the rule. Update the other callers of `OfflineFinishingTransition` in tests to pass `nil`.
- [ ] **Step 4: Run** the same command, then the three packages with `-run Offline`. Expected: PASS.
- [ ] **Step 5: Commit** `moves: report the pause up to the app's first answer`.

---

### Task 7: Prove it, and hand over

**Files:**
- Modify: `internal/host/movesoffline_e2e_test.go`, `offline_move_e2e_test.go`, `docs/superpowers/plans/2026-10-21-offline-move-runbook.md`
- Create: the census files that `make census-propose` writes

- [ ] **Step 1: Extend the two-box simulation.** Add the agent's death at each new crash point (Task 3), and at finish, and a target lost at open, before and after its location is filled (after it, the outcome is an ordinary lost box's). After every run, assert: at most one box holds the lease, every row acknowledged before the stop is in both the live file and a fresh restore, and no object is left under `moves/`. The one exception is the sealed archive of a run that was aborted.
- [ ] **Step 2: Run** `go test ./internal/host -run OfflineMoveE2E` and `go test . -run OfflineMoveE2E`. Expected: PASS.
- [ ] **Step 3: Update the runbook.** What finish now deletes, the old-leftover list to make before a deployment's first return, how to act on QM-2 to QM-6, and "roll both regions and finish any move first". Remove its advice to use `--account` instead of `--account-id`.
- [ ] **Step 4: Census.** `make census-card`, write the CLAIMS file, then `make census-propose NAME=quick-moves-1 CLAIMS=<file>`. Run `go test ./internal/provision -run Census`. Expected: PASS after the overlay. An Astra reviewer decides the units.
- [ ] **Step 5: Full checks, once.** `go vet ./...`, the darwin and windows cross-builds, and the host, console, provision, moves, lease and activator packages. Expected: PASS.
- [ ] **Step 6: Whole-branch review** by Astra, from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`. Name the invariants: one writer, no stale copy wins, nothing is deleted without proof.
- [ ] **Step 7: Describe the branch and stop.** Paul decides the merge. The dev move that shows the shorter pause needs an ordinary second region on dev, which needs his approval.

## Known limits after this slice

- A target box **lost after its location is filled**, before finish, comes back with its replicated database and without the app's own files, as today. The archive is kept until finish. An operator puts the files back from the source box before finishing (runbook).
- The first start in the new region still uploads a full image before it serves. Slice 3 removes that.
- Copies left by **past** moves under `moves/<host>/` are refused at the next move, not removed.
