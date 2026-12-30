# Stopping an account's unpaid boxes: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One operator command stops an account's unpaid managed boxes, keeps everything that was saved, and lets the apps return when the owner pays and adds a box.

**Architecture:** The box reports which instances still have an unfinished last save, and every managed removal waits until there are none. The command checks payment afresh, gates the account's fleets, drains every box, writes a reserved box name on every record so each box saves and releases its instances, and then runs the existing hold and removal. The managed worker carries it on after a restart.

**Tech stack:** Go, SQLite, the existing `activator`, `host`, `status`, `provision` and `console` packages.

**Spec:** `docs/superpowers/specs/2026-12-29-stop-unpaid-boxes-design.md`.

## Global constraints

- Only a configured system operator, a person, reaches the door: `managedOperator`, `Allow: svcrole.Set{}`.
- Without `--confirm` nothing is written, at Stripe either.
- Any read that fails or is incomplete refuses. It never counts as "nothing there".
- A machine is ended only through `beginManagedRemovalHeld` and the hold.
- The fleet, its bucket and its cloud user are kept.
- No new steady S3 request, provider request or polling. The report field comes from the box's own disk.
- Lock order: billing hold, then the fleet locks in name order.
- Sentences a person reads are marked `// COPY` until Paul's copy review, then applied as approved.
- Targeted `-run` tests only on this machine. CI runs the rest.

## Review focus

1. The bucket refuses writes while a box is stopping: the machine is kept, with the reason (Tasks 1, 2).
2. The box's agent restarts with a save unfinished: the machine is still kept, on a re-run too (Tasks 1, 2).
3. The owner pays between the operator's look and `--confirm`: refused (Task 5).
4. The console restarts halfway, with some records set aside and one box still running: the stop finishes by itself (Task 6).
5. The owner pays and adds a box to the emptied fleet, including an app that ran as several copies: the apps start there from their saved copies (Task 7).

---

## Part 1: the box says when a last save is unfinished

Merged on its own. It also protects a member's own `boxes remove`.

The first version counted instances in the agent's memory. Astra's first review
showed five ways that count forgets: an abandoned checkpoint, a crash, a
restart followed by a re-run, a wake that failed before replication, and a
routine update that looked like a loss. So the box keeps a mark on its disk
instead, and the marks name the instances.

### Task 1: The mark and the report

**Files:** `internal/lease/opensave.go` (new, with test), `internal/lease/continuity.go`, `lease.go`, `checkpoint.go`, `release.go`, `internal/host/opensaves.go` (new, with test), `internal/host/managedhold.go`, `agent.go`, `internal/status/snapshot.go`.

**Interfaces, produces:**

```go
// package lease. Off until a directory is set, which only a managed box does.
func SetOpenSaveDir(dir string) error
type OpenSave struct{ DBPath string; Since time.Time }
func OpenSaves() (open []OpenSave, on bool, err error)

// status.Box, on managed boxes only.
ManagedOpenSaves *OpenSaves `json:"managed_open_saves,omitempty"`
type OpenSaves struct {
	Instances map[string]time.Time `json:"instances"` // host: when it opened
	Running   int                  `json:"running"`            // the agent's own count of what it still runs
	Unread    bool                 `json:"unread,omitempty"`
}
```

Rules:

- `protect` writes the mark, durably, before anything can write the database. A mark that can't be written stops the start.
- Only a close whose forced final sync succeeded, with its lease held to the end, removes it. So does a start given back with the files unchanged.
- A mark that is already there keeps its time. A copy set aside under `.superseded` takes its mark along (`CopyOpenSave`): the database that replaces it is another one.
- `Running` (`activator.InstancesRunning`) counts a worker whose row is gone. It is the agent's child, so root's `held_active` never sees it. Above zero, the removal waits as for any running instance.
- The box reads the marks in `managedStatusRoutes`' stamp, after the routes. A mark whose database is gone from the box is left out. Marks it can't read are `Unread`, never none.

- [x] Tests: `TestOpenSave*` in `internal/lease` and `internal/activator`, `TestStatusTickNamesOpenSaves` in `internal/host`.

### Task 2: Every removal waits for it

**Files:** `internal/console/managedremove.go`, `opensaves.go` (new), `managedview.go`, `nosavedcopy_cli.go`, `fleets_managed.go`, with tests.

**Interfaces, produces:**

```go
// managedHoldCounts gains OpenSaves map[string]time.Time, without accepted ones.
// managedRemoval gains SavesReported bool and LostSaves map[string]time.Time.
const managedStopSavesOpen = "saves_open"
func (s *Server) openSavesGate(ctx context.Context, b managedBox, reason string, accepted acceptedUnsaved) (map[string]time.Time, error)
```

Rules:

- An open save never drains the box. At 15 minutes the stop reason is `saves_open`, and the note names the instances.
- No field in the report (an older box): the removal goes on as today. A box that spoke of saves once during this removal, readable or not, and then doesn't, or says `Unread`, has reported nothing.
- A member's re-run after `saves_open` reads the box's report again. With saves still open the door answers 409 `unsaved_changes` naming each, and goes on only when `accept_lost_changes` carries every one of those back, by host and opening time. One that has finished since may be in it too. Nothing is accepted while the box still runs anything. The CLI asks, or takes `--accept-lost-changes`.
- A fleet's removal waits again and asks nothing. The member accepts box by box.

- [x] Tests: `TestManagedRemoval{WaitsForOpenSaves,StoppedOverOpenSaves,ReRunOnceSaved,OlderBoxReportsNoSaves}`, `TestRemoveManagedBoxAsksAboutUnsavedChanges`.

Then: Astra review, copy review, CI, merge on Paul's go.

---

## Part 2: the command

### Task 3: Setting a record aside

**Files:** `internal/provision/fleetbox.go`, `fleetbox_test.go`, `internal/console/fleetrelabel.go`.

**Interfaces, produces:**

```go
// FleetBoxAside is the box name of a record no box runs: its fleet's boxes
// were stopped. Managed boxes are named box-N, so no box ever has it.
const FleetBoxAside = "set-aside"

// SetRecordAside writes FleetBoxAside on the record in one write, from no
// label, a label or a replica assignment, which it clears with its
// coordinator. FleetBoxMoved is set, so a box never starts it empty. want is
// checked in every attempt, as SetRecordFleetBox does. A record already
// aside answers nil and writes nothing. An import in flight is
// ErrFleetBoxImportInFlight and an unhalted copy swap is replicas.ErrFenced.
func SetRecordAside(ctx context.Context, s release.Store, acct, app, host string, want FleetBoxExpect, at time.Time) error
```

- [ ] Write `TestSetRecordAside` with one case each: labelled, unlabelled, three copies, already aside, created again since (`ErrFleetBoxMoved`), import in flight. Assert `FleetBox == "set-aside"`, `FleetBoxMoved`, and `ReplicaAssignment == nil`.
- [ ] Write `TestBoxDropsASetAsideRecord` in `internal/provision`: a box labelled `box-1` reconciles an aside record that used to be unlabelled, labelled or replicated, and in each case its route goes.
- [ ] Write `TestRelabelPicksUpSetAside` in `internal/console`: with every box draining the record stays aside; with one fresh box `box-3` it is labelled `box-3`. If the fleet's earlier boxes were never labelled, `goneLabelledBox` would miss it, so the stop marks each box labelled (`MarkFleetBoxLabelled`). Cover that case.
- [ ] Implement, run the three, commit `provision: set a record aside from every box (#457)`.

### Task 4: Recording a stop

**Files:** `internal/console/unpaidstopstore.go` (new, with test), `managedstore.go`, `managedworker.go`, `managedremove.go`.

**Interfaces, produces:**

```go
const managedRemovalUnpaid = "unpaid" // accepted by managedRemovalGuard and beginManagedRemovalHeld

type unpaidStop struct {
	ID                                       int64
	AccountID                                int64
	By, Reason                               string
	StartedAt, FinishedAt, ToldAt, NextTryAt time.Time
}

// BeginUnpaidStop writes the row and sets removing, removal_accepted and the
// new column unpaid_stop on every managed fleet of the account, in one
// transaction. An unfinished stop is answered instead of a second one.
func (s *Store) BeginUnpaidStop(ctx context.Context, accountID int64, sqid, by, reason string, now time.Time) (*unpaidStop, error)
func (s *Store) OpenUnpaidStops(ctx context.Context) ([]unpaidStop, error) // not finished, or finished and not told
func (s *Store) FleetUnpaidStop(ctx context.Context, fleet string) (bool, error)
```

- Table `managed_unpaid_stops`; column `managed_fleet_storage.unpaid_stop INTEGER NOT NULL DEFAULT 0`, cleared by the same write that clears `removing` when the fleet's last box is terminated.
- With `unpaid_stop` set, the two "no app is placed" checks (`stepManagedRemoval`, and the one before Find in the cleanup) are skipped. Apps stay placed on the fleet by design. Every other placement write is still refused by the gate.
- A box whose stopped member removal is resumed keeps its reason, which is immutable. The fleet's column decides, not the reason.

- [ ] Write `TestBeginUnpaidStopGatesEveryFleet`: two fleets gated, another account's not, and a second call answers the first row.
- [ ] Write `TestUnpaidStopRemovesWithAppsPlaced`: a box of a gated fleet with an app placed reaches `terminated`. The same without `unpaid_stop` holds with `managed_apps_placed`, as today.
- [ ] Write `TestUnpaidStopGateClearsWithTheLastBox`: with one of two boxes terminated the gate stays, and with both it and the column are 0.
- [ ] Implement, run, commit `console: record a stop of unpaid boxes (#457)`.

### Task 5: What the operator is shown, and every refusal

**Files:** `internal/console/unpaidstop.go` (new, with test).

**Interfaces, produces:**

```go
type unpaidStopPlan struct {
	Account    string            `json:"account"`
	Boxes      []unpaidStopBox   `json:"boxes"` // fleet, label, size, state
	Instances  []unpaidStopHost  `json:"instances"` // host, app, fleet, saved copy last seen
	GraceEnded time.Time         `json:"grace_ended"`
	ToldAt     time.Time         `json:"told_at"`
	Unsaved    []unsavedInstance `json:"unsaved"`  // no known saved copy
	Stranded   []unsavedInstance `json:"stranded"` // the platform can't start it on another box
	Resuming   bool              `json:"resuming"`
}

// unpaidStopPlanLocked judges the account now, under its billing hold and its
// fleets' locks. It writes nothing and sends nothing to the provider but reads.
func (s *Server) unpaidStopPlanLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (*unpaidStopPlan, error)
```

Refusals, in this order, each its own error and `// COPY` sentence: billing or box prices not ready; the provider can't be read; an outstanding box operation or a checkout that isn't history, or `refuseOpenBoxSessionLocked`; `box.ended()` false (paid, retrying or unfinished); no `unpaid_boxes` row that `box.lapsed` accepts; `now` before `GraceEnds`; `NoticeAt` zero; an open fleet operation or a publishing box; a fleet in maintenance; an incomplete inventory or heartbeat listing; a ready box whose report has no `managed_open_saves`; no boxes.

- An account another platform runs, and the deployment's own, are refused by `holdBilling`.
- `Unsaved` is `withoutSavedCopy` over every record of the fleet. `Stranded` is each record `movableVerified` refuses, or whose manifest can't be verified. When a removal of the account's boxes stopped with `saves_open`, the instances its box still names (`openSavesGate`) are in `Unsaved` too, with their opening time as `CreatedAt`.
- A resumed stop skips the payment, grace and notice refusals: it was judged when it began, and its boxes are already held.

- [ ] Write `TestUnpaidStopRefusals`, one row per refusal above, on the fixture of `boxlapse_test.go`. Each asserts its own error, that no row in any managed or billing table changed, and that the fake provider saw no write.
- [ ] Write `TestUnpaidStopReadsTheProviderNow`: the stored row says ended and the provider says paid, so it refuses.
- [ ] Write `TestUnpaidStopPlanNamesWhatIsLost`: one saved app, one never saved, one stateful always-on app. `Unsaved` and `Stranded` hold exactly the last two.
- [ ] Implement, run, commit `console: judge a stop of unpaid boxes (#457)`.

### Task 6: Doing it, and carrying on after a restart

**Files:** `internal/console/unpaidstop.go`, `managedworker.go`, `unpaidstop_test.go`.

**Interfaces, produces:**

```go
// beginUnpaidStopLocked goes ahead with plan. An instance in Unsaved or
// Stranded that accepted lacks is a noSavedCopyError, with nothing written.
func (s *Server) beginUnpaidStopLocked(ctx context.Context, acct *Account, plan *unpaidStopPlan, by, reason string, accepted acceptedUnsaved, now time.Time) error

// stepUnpaidStop is one fleet's step, under its lock: drain every active
// box, set every record aside that isn't, begin or resume each removal. Each
// part is safe to repeat.
func (s *Server) stepUnpaidStop(ctx context.Context, fleet string, stop *unpaidStop, now time.Time) error
```

- Order: `BeginUnpaidStop`; every box of the fleet drained with `SetFleetBoxDraining` before the first record is set aside, so the relabel pass has no destination; records set aside, then one `bumpSerial`; `beginManagedRemovalHeld` with `managedRemovalUnpaid`. A box before ready is failed with its removal, as `removeManagedBoxHeld` does.
- The worker calls `stepUnpaidStop` for each gated fleet of an open stop, at most once a minute, until no record names a box. A record created after `--confirm` is set aside too: its box proves the last save before it lets go.
- The worker never resumes a removal that stopped at 15 minutes. Only the operator does, by running the command again.

- [ ] Write `TestUnpaidStopTakesTheFleetDown`: two boxes and three apps go to all `terminated`, records aside, bucket and fleet rows kept.
- [ ] Write `TestUnpaidStopNeedsEachNamed`: one unsaved instance missing from the list refuses with nothing written, and a list naming a host created again since refuses too.
- [ ] Write `TestUnpaidStopSurvivesARestart`: a new `Server` on the same stores after each write of the sequence finishes the stop.
- [ ] Write `TestUnpaidStopKeepsABoxThatCannotSave`: one box with open saves is kept with `saves_open`, the other is terminated, and running it again resumes with the same hold id.
- [ ] Write `TestRelabelNeverUndoesAStop`: the relabel and copy-placement passes run between every step, and no record goes back to a draining box.
- [ ] Implement, run `go test ./internal/console -run 'TestUnpaidStop|TestRelabelNever'`, commit `console: stop unpaid boxes (#457)`.

### Task 7: Finishing, telling the owner, coming back

**Files:** `internal/console/unpaidstop.go`, `plancaps_copy.go`, `managedview.go`, tests.

**Interfaces, produces:** `func (s *Server) finishUnpaidStops(ctx context.Context, now time.Time) error`, called by the managed worker.

- When every box of the account is terminated: `FinishedAt`, one audit row in the account (`boxes-stopped-unpaid`, without the operator's address or reason), and the email to `planNoticeRecipients`. `ToldAt` is set once one delivery is accepted. A failed delivery is tried again hourly.
- `fleets show` on the empty fleet says that its boxes were stopped because they weren't paid for, and how to get the apps back (`// COPY`).

- [ ] Write `TestUnpaidStopTellsOwnersOnce`: no email while a box is live, one when the last is gone, a retry an hour after a failure, none after success or a restart.
- [ ] Write `TestAppsReturnWhenABoxIsAdded`: after a finished stop, paid places and a new `box-3`, one relabel pass labels every movable record `box-3`, with `FleetBoxMoved` set. An app of three copies on a one-box fleet runs one copy.
- [ ] Write `TestUnpaidAlertClosesAfterTheStop`.
- [ ] Implement, run, commit `console: tell owners their unpaid boxes were stopped (#457)`.

### Task 8: The door, the command and the runbook

**Files:** `internal/console/system_managedfleets.go`, `routedecls.go`, `system_managedfleets.go`, `docs/managed-fleets-runbook.md`, tests.

**Interfaces, produces:** `POST /api/cli/system/managed-fleets/stop-unpaid`, `Off: offAllow`, `Allow: svcrole.Set{}`, body `{account, confirm, reason, accept_no_saved_copy}`, answering the `unpaidStopPlan`, or `{message}` once begun. With `confirm`, a missing reason is 400.

- [ ] Write `TestStopUnpaidDoor`: a person who isn't a configured operator and every service credential get 404 or the closed door, without `confirm` nothing is written, and a suspended account can still be stopped.
- [ ] Write `TestStopUnpaidCLI`: the plan as text and `--json`; `--confirm` without `--reason` exits 2; `--accept-no-saved-copy` goes through `postAsking`.
- [ ] Implement. Update the closed-door census and the CLI registry tests they name.
- [ ] Rewrite the runbook section "When nobody pays for an account's boxes": look, write to the owner, stop, what each stop reason means, and what to do when the owner comes back.
- [ ] Commit `cli: carlos system managed-fleets stop-unpaid (#457)`.

Then: Astra review (at most three rounds), copy review of every `// COPY` string and the runbook section, `make staticcheck`, CI, merge on Paul's go.

### Task 9: Proof on dev

After a release with both parts, on Paul's go, with a throwaway account in Stripe's sandbox and one small box:

- [ ] A saved app and an app with no saved copy. Let the 7 days pass by moving the dev row's dates.
- [ ] Without `--confirm`: both apps shown, nothing changed.
- [ ] `--confirm`: refused, naming the unsaved app. Then with it named.
- [ ] Block the fleet's cloud user from writing before a second run: the box is kept with `saves_open`. Unblock, run again, and the machine is terminated.
- [ ] Write a row to the saved app just before the stop. Pay again, add a box, and read that row back.
- [ ] Clean up, and record the results on #457.
