# `carlos run`, Plan 2: Record and Console Door Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Put a run on the instance record, where runs, moves and imports serialize on one ETag, and give members the console door that admits a run, follows it, cancels it, expires it and acknowledges it, with a sweep that never lets one block the instance.

**Architecture:** `provision.Record` gains `ActiveRun *RunState` and a minimal `Seed *SeedSource`; ordinary writers carry both, and the run's transitions are muts for `SetRecordRun` (the existing `updateRecord` CAS). The move transitions refuse while a run is open. A new pure package `internal/runs` holds what the console, the box and the CLI share: run ids, bucket keys under `release.AppPrefix`, the wire shapes (`request.json`, `result.json`, a follow page), validation and the interrupted reasons. The console gets five routes under `/api/cli/apps/{account}/{app}/instances/{host}/runs`, person-only, in the spec's refusal order, plus a `StartRunSweep` claim worker.

**Tech Stack:** Go 1.25, `mime/multipart`, the repo's `release.Store` (`Put` with `ifMatch`, `PutObjectFrom`, `PageLister`), `provision`, `hostclaim.Incarnation`, `registry.FleetPlacement`, the console's `cliRoute`, `apiAccountApp`, `rateLimiter`, `auditActivity`, `bumpSerial`.

**Spec:** `docs/superpowers/specs/2026-10-08-carlos-run-design.md` rev 4: §5.1, §5.2 "No pickup", §5.6 (the console half), §5.7, §5.8 (the console sweep), §6, §8, §9 "Console door" and the race cases of "Pickup"; dispositions codex 1, 3, 5, R1-1, R1-3, R2-2, R2-6, R3-3. Index: `2026-10-08-carlos-run-0-index.md` (items 1, 3, 4, 8, 9, 10, 11, 12, 14 decide this plan's departures from the spec's wording). Copy: `2026-10-08-carlos-run-copy.md`.

**Build target:** `main` with Plan 1 merged (at least its Task 1: the gate and the approved deck).

## Global Constraints

- Every user-facing string (CLI output, errors, console messages, docs prose) is copy-reviewed by Paul before it is written into code. The deck is `docs/superpowers/plans/2026-10-08-carlos-run-copy.md` and its gate is `approved_run_copy_test.go`. Implementation tasks use only strings from the deck; a task that writes one adds its id to `runCopyBuilt` in the same commit. Copy voice: no em dashes; full stops and new sentences instead.
- A deck string appears in Go as one string literal, or one `fmt.Sprintf`/`fmt.Errorf`/`errors.New` format, equal to the row with `%s`/`%d` where the row has a `<placeholder>`, and with no trailing newline inside the literal.
- CI cross-compiles darwin and windows: linux-only syscalls/units code needs `//go:build linux` plus a `!linux` stub.
- Local test commands: run targeted tests (`go test ./internal/<pkg>/ -run TestX`), not the full suite in a loop. Inside the sandbox the default Go build cache may be read-only; if so use `GOCACHE=$TMPDIR/gocache` re-exported per command. Socket tests need a short TMPDIR (`TMPDIR=/tmp/g`). The local gate may need `GOFLAGS=-buildvcs=false`.
- Heavy loops run under `nice`; no -race full suite until the end of a plan.
- Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Wire shapes are additive: `ActiveRun` is `json:"run,omitempty"` and `Seed` is `json:"seed,omitempty"`; every record already in a bucket parses unchanged.
- The spec's numbers, exactly: argv at most 256 arguments and 64 KB in total, no NUL byte; timeout 1 second to 6 hours, default 30 minutes; files 64 MB in total; output 64 MB (Plan 3); a queued run expires 60 seconds after the request; a picked or cancelling run is lost an hour past its deadline; results and their objects are deleted 24 hours after they end.
- The console refuses in the spec's order (§5.1): a service credential (cliRoute's zero `svcrole.Set`), not a member (the byte-identical 404 of `apiAccountApp`), over budget (429), no record (404), not platform-run exec, pooled or on a customer's fleet (409), moving (409), a run already open (409, naming its id and caller), bad input (400), an uncommitted import (409). A host-claim console answers RUN-C42 (409) right after the membership check (index item 12).
- Bytes from the CLI reach the bucket only through the console (F8); never a presigned URL.
- Gate before the plan's last commit: `go build ./...`, `go vet ./...`, `gofmt -l .` clean, `make test`, and `GOOS=darwin go build ./...`, `GOOS=windows go build ./...`, `GOOS=linux GOARCH=arm64 go build ./...`.

## Review Focus

1. A follower that reads a page while the box is still writing must never be told the run is complete while chunks remain: the console reads `result.json` before it lists chunks, and a page with `more` set is followed at once. Test in Task 5 (`TestAPIRunGetReadsTheResultBeforeTheChunks`, `TestAPIRunGetPagesSeveralPagesAfterTheResult`).
2. Two members admitting runs on one instance at the same moment: exactly one gets 202, the other gets RUN-C24 naming the winner, and the loser's uploaded objects are deleted. Test in Task 3 (`TestAPIRunCreateRaceAdmitsOne`).
3. A record written by this console and then rewritten by an ordinary writer (`SetRecordRegion`, `UpdateRecord`, a move transition) keeps its `run` key byte for byte. Test in Task 1 (`TestOrdinaryWritersCarryActiveRun`).
4. A file part whose bytes differ in length from the size `meta` declared, or a part whose filename is not the next name in `meta`, is the malformed refusal (RUN-C34) and leaves no objects behind. Test in Task 3 (`TestAPIRunCreateRefusesAPartThatDisagreesWithMeta`).
5. A sweep that finds a queued run past its pickup deadline while a box picks it at the same moment: whichever CAS lands first wins, and the loser changes nothing. Test in Task 5 (`TestRunSweepExpiryLosesToALatePickup`).

---

## File structure

| path | responsibility |
|---|---|
| `internal/provision/run.go` | `RunState`, its states, `SeedSource`, `ImportUncommitted`, the run transitions, `SetRecordRun`, `RunOpenError`, `MoveRunOpenError` |
| `internal/provision/provision.go` | `Record.ActiveRun`, `Record.Seed`; the move transitions refuse while a run is open |
| `internal/runs/runs.go` | ids, keys, reasons, constants, wire shapes |
| `internal/runs/check.go` | argv, timeout and file validation |
| `internal/runs/store.go` | request/result read and write, chunk listing, run deletion |
| `internal/console/apiruns.go` | the create door, the class refusals, the meta reader, the file spooling, `runStartDetail` |
| `internal/console/apirunsfollow.go` | get, cancel, expire, ack, `auditRunEnd` |
| `internal/console/runsweep.go` | `StartRunSweep`, `runSweep` |
| `internal/console/authcli.go` | the five routes; the `runs` limiter |
| `internal/console/claim_workers.go`, `cmd/console/main.go` | the worker's registration and start |
| `internal/console/svcroutes_test.go`, `claim_invariant_fixtures_test.go`, `claim_invariant_probes_worker_test.go`, `claim_invariant_test.go` | the default-deny list, the claim census, `claimUnsupported` |

---

### Task 1: The run on the record

**Files:**
- Create: `internal/provision/run.go`, `internal/provision/run_test.go`
- Modify: `internal/provision/provision.go:58-66` (two fields after `LastMove`), `:1146-1162` (`MoveRequest`), `:1177-1194` (`MoveStartTransition`)

**Interfaces:**
- Consumes: `updateRecord(ctx, s, acct, app, host, mut) (*Record, error)` (`provision.go:890`), `ErrMoveConflict` (`:1120`), `CreateRecord`, `SetRecordRegion`, `UpdateRecord`, `SetRecordMove`.
- Produces:
  - `type RunState struct { ID string "id"; State string "state"; By string "by,omitempty"; Box string "box,omitempty"; BootID string "boot,omitempty"; Deadline time.Time "deadline" }` (json tags as written); `RunQueued`, `RunPicked`, `RunCancel`, `RunDone`, `RunCancelled`, `RunExpired`; `func (r *RunState) Open() bool` (queued, picked or cancel; false for nil).
  - `Record.ActiveRun *RunState \`json:"run,omitempty"\``, `Record.Seed *SeedSource \`json:"seed,omitempty"\``.
  - `type SeedSource struct { Kind string "kind"; State string "state" }`, `SeedKindImport = "import"`, `SeedCommitted = "committed"`, `func (r Record) ImportUncommitted() bool`.
  - `ErrRunOpen`, `ErrRunConflict`, `ErrRunMoving`, `ErrRunImport`; `type RunOpenError struct{ Run RunState }` (`errors.Is(err, ErrRunOpen)`); `type MoveRunOpenError struct{ Run RunState }` (unwraps to `ErrMoveConflict`; `Sentence()` is RUN-C43).
  - `type RunAdmission struct { ID, By string; Deadline time.Time }`; transitions `RunAdmit(RunAdmission)`, `RunPick(id, box, boot string, deadline time.Time)`, `RunCancelTransition(id string)`, `RunExpire(id string)`, `RunFinish(id string)`, `RunClear(id string)`, each `func(*Record) error`.
  - `func SetRecordRun(ctx context.Context, s release.Store, acct, app, host string, mut func(*Record) error) (*Record, error)`.

- [ ] **Step 1: Write the failing tests**

`internal/provision/run_test.go`:

```go
package provision

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func runTestRecord(t *testing.T, s release.Store) Record {
	t.Helper()
	rec := Record{Schema: 1, Host: "a.go.example.com", Slug: "s", App: "app", Account: "bab", Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := CreateRecord(context.Background(), s, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func setRun(t *testing.T, s release.Store, rec Record, mut func(*Record) error) (*Record, error) {
	t.Helper()
	return SetRecordRun(context.Background(), s, rec.Account, rec.App, rec.Host, mut)
}

func TestRunAdmitPickFinishClear(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := runTestRecord(t, s)
	at := time.Now().Add(time.Minute)
	got, err := setRun(t, s, rec, RunAdmit(RunAdmission{ID: "run_a", By: "alice@keymail.dev", Deadline: at}))
	if err != nil || got.ActiveRun.State != RunQueued || got.ActiveRun.By != "alice@keymail.dev" || !got.ActiveRun.Open() {
		t.Fatalf("admit: %+v, %v", got, err)
	}
	if _, err := setRun(t, s, rec, RunAdmit(RunAdmission{ID: "run_b", Deadline: at})); !errors.Is(err, ErrRunOpen) {
		t.Fatalf("second admit: %v, want ErrRunOpen", err)
	}
	var open *RunOpenError
	if _, err := setRun(t, s, rec, RunAdmit(RunAdmission{ID: "run_b", Deadline: at})); !errors.As(err, &open) || open.Run.ID != "run_a" || open.Run.By != "alice@keymail.dev" {
		t.Fatalf("the refusal must name the open run and its caller: %v", err)
	}
	if got, err = setRun(t, s, rec, RunPick("run_a", "box-1", "boot-1", at.Add(time.Hour))); err != nil || got.ActiveRun.State != RunPicked || got.ActiveRun.Box != "box-1" {
		t.Fatalf("pick: %+v, %v", got, err)
	}
	if _, err := setRun(t, s, rec, RunPick("run_a", "box-2", "boot-2", at)); !errors.Is(err, ErrRunConflict) {
		t.Fatalf("a second pick: %v, want ErrRunConflict", err)
	}
	if _, err := setRun(t, s, rec, RunClear("run_a")); !errors.Is(err, ErrRunConflict) {
		t.Fatalf("clearing an open run: %v, want ErrRunConflict", err)
	}
	if got, err = setRun(t, s, rec, RunFinish("run_a")); err != nil || got.ActiveRun.State != RunDone || got.ActiveRun.Open() {
		t.Fatalf("finish: %+v, %v", got, err)
	}
	if got, err = setRun(t, s, rec, RunClear("run_a")); err != nil || got.ActiveRun != nil {
		t.Fatalf("clear: %+v, %v", got, err)
	}
}

func TestRunCancelBeforeAndAfterPickup(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := runTestRecord(t, s)
	at := time.Now().Add(time.Minute)
	if _, err := setRun(t, s, rec, RunAdmit(RunAdmission{ID: "run_a", Deadline: at})); err != nil {
		t.Fatal(err)
	}
	got, err := setRun(t, s, rec, RunCancelTransition("run_a"))
	if err != nil || got.ActiveRun.State != RunCancelled || got.ActiveRun.Open() {
		t.Fatalf("queued cancel: %+v, %v", got, err)
	}
	if _, err := setRun(t, s, rec, RunPick("run_a", "box-1", "boot-1", at)); !errors.Is(err, ErrRunConflict) {
		t.Fatal("a cancelled run was picked (codex R2-6)")
	}
	if _, err := setRun(t, s, rec, RunAdmit(RunAdmission{ID: "run_b", Deadline: at})); err != nil {
		t.Fatalf("a terminal run must not block the next: %v", err)
	}
	if _, err := setRun(t, s, rec, RunPick("run_b", "box-1", "boot-1", at)); err != nil {
		t.Fatal(err)
	}
	if got, err = setRun(t, s, rec, RunCancelTransition("run_b")); err != nil || got.ActiveRun.State != RunCancel || !got.ActiveRun.Open() {
		t.Fatalf("picked cancel: %+v, %v", got, err)
	}
	if got, err = setRun(t, s, rec, RunCancelTransition("run_b")); err != nil || got.ActiveRun.State != RunCancel {
		t.Fatalf("a second cancel is idempotent: %+v, %v", got, err)
	}
	if got, err = setRun(t, s, rec, RunFinish("run_b")); err != nil || got.ActiveRun.State != RunDone {
		t.Fatalf("finish after cancel: %+v, %v", got, err)
	}
}

func TestRunExpireOnlyFromQueued(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := runTestRecord(t, s)
	at := time.Now()
	if _, err := setRun(t, s, rec, RunAdmit(RunAdmission{ID: "run_a", Deadline: at})); err != nil {
		t.Fatal(err)
	}
	if got, err := setRun(t, s, rec, RunExpire("run_a")); err != nil || got.ActiveRun.State != RunExpired {
		t.Fatalf("expire: %+v, %v", got, err)
	}
	if _, err := setRun(t, s, rec, RunPick("run_a", "late-box", "boot", at)); !errors.Is(err, ErrRunConflict) {
		t.Fatal("an expired run was picked by a late box (codex R2-6)")
	}
	if _, err := setRun(t, s, rec, RunAdmit(RunAdmission{ID: "run_b", Deadline: at})); err != nil {
		t.Fatal(err)
	}
	if _, err := setRun(t, s, rec, RunPick("run_b", "box-1", "boot-1", at)); err != nil {
		t.Fatal(err)
	}
	if _, err := setRun(t, s, rec, RunExpire("run_b")); !errors.Is(err, ErrRunConflict) {
		t.Fatal("a picked run was expired: the late pickup must win")
	}
}

func TestRunAdmitRefusesAMoveAndAnUncommittedImport(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := runTestRecord(t, s)
	at := time.Now()
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveRequest("uk", at)); err != nil {
		t.Fatal(err)
	}
	if _, err := setRun(t, s, rec, RunAdmit(RunAdmission{ID: "run_a", Deadline: at})); !errors.Is(err, ErrRunMoving) {
		t.Fatalf("admit while moving: %v, want ErrRunMoving", err)
	}
	s2 := release.NewDirStore(t.TempDir())
	imp := runTestRecord(t, s2)
	for state, refused := range map[string]bool{"swapped": true, "placed": true, "committed": false} {
		if _, err := updateRecord(context.Background(), s2, imp.Account, imp.App, imp.Host, func(r *Record) error {
			r.Seed, r.ActiveRun = &SeedSource{Kind: SeedKindImport, State: state}, nil
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		_, err := setRun(t, s2, imp, RunAdmit(RunAdmission{ID: "run_" + state, Deadline: at}))
		if refused != errors.Is(err, ErrRunImport) {
			t.Errorf("import %s: err %v, refused want %v (codex R2-2)", state, err, refused)
		}
	}
}

// A move request is refused while a run is open, in both move transitions,
// and the refusal is a move conflict whose text is RUN-C43 (codex 1, R1-1).
func TestMoveTransitionsRefuseWhileARunIsOpen(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := runTestRecord(t, s)
	if _, err := setRun(t, s, rec, RunAdmit(RunAdmission{ID: "run_a", Deadline: time.Now()})); err != nil {
		t.Fatal(err)
	}
	inc := strings.Repeat("a", 64)
	for name, mut := range map[string]func(*Record) error{
		"legacy":  MoveRequest("uk", time.Now()),
		"phase 1": MoveStartTransition(MoveStart{ID: "mv_" + strings.Repeat("a", 26), Incarnation: inc, From: "ie", To: "uk", Cut: "auto", Now: time.Now()}),
	} {
		_, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, mut)
		var mro *MoveRunOpenError
		if !errors.Is(err, ErrMoveConflict) || !errors.As(err, &mro) || !strings.Contains(err.Error(), "a run is open on this instance: run_a") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := setRun(t, s, rec, RunExpire("run_a")); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveRequest("uk", time.Now())); err != nil {
		t.Fatalf("a terminal run must not block a move: %v", err)
	}
}

// Ordinary record writers carry the run through unchanged, as they carry
// Maintenance (run spec §5.1).
func TestOrdinaryWritersCarryActiveRun(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := runTestRecord(t, s)
	at := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	if _, err := setRun(t, s, rec, RunAdmit(RunAdmission{ID: "run_a", By: "alice@keymail.dev", Deadline: at})); err != nil {
		t.Fatal(err)
	}
	runJSON := func() string {
		raw, _, err := s.Get(context.Background(), RecordKey(rec.Account, rec.App, rec.Host))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return string(m["run"])
	}
	want := runJSON()
	if !strings.Contains(want, `"state":"queued"`) {
		t.Fatalf("run = %s", want)
	}
	if err := SetRecordRegion(context.Background(), s, rec.Account, rec.App, rec.Host, "uk"); err != nil {
		t.Fatal(err)
	}
	if got := runJSON(); got != want {
		t.Fatalf("SetRecordRegion: run %s, want %s", got, want)
	}
	cur, etag, err := GetRecordETag(context.Background(), s, rec.Account, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	cur.Channel = "beta"
	if err := UpdateRecord(context.Background(), s, *cur, etag); err != nil {
		t.Fatal(err)
	}
	if got := runJSON(); got != want {
		t.Fatalf("UpdateRecord: run %s, want %s", got, want)
	}
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `nice -n 10 go test ./internal/provision/ -run 'TestRun|TestMoveTransitionsRefuseWhileARunIsOpen|TestOrdinaryWritersCarryActiveRun' -count=1`
Expected: FAIL, `undefined: SetRecordRun`.

- [ ] **Step 3: Implement**

**First check whether the seeded-instances series got here first:** `grep -n "type SeedSource" internal/provision/*.go`. Its record plan (`2026-10-08-seeded-instances-2-record.md`) defines the full `SeedSource` and `Record.Seed`, with a `(*SeedSource).BlocksRun() bool`. If that is on `main`, do not add `Seed` or `SeedSource` below: keep `ImportUncommitted` as written (it reads only `Kind` and `State`, which that type has under the same json tags) or make it `return r.Seed.BlocksRun()` if that method's meaning is "an import not committed", and drop `SeedKindImport`/`SeedCommitted` here if that plan already names them. If it is not on `main`, add exactly what follows, and that plan extends it.

`provision.go`, after `LastMove` (`:66`):

```go
	// ActiveRun is the instance's `carlos run`, if any (run spec §5.1):
	// queued, picked or cancelling while open, then done, cancelled or
	// expired until the console clears it. Runs, moves and imports all
	// change this one object, so they serialize on its ETag. Ordinary
	// writers carry it through unchanged; only the Run* transitions
	// (run.go) write it. Additive and omitempty.
	ActiveRun *RunState `json:"run,omitempty"`

	// Seed is the record's seed provenance (seeded-instances spec §3.2).
	// This series reads Kind and State only, to refuse runs on an import
	// that is not committed (run spec §5.1 step 9); the seeded-instances
	// plan adds the rest of SeedSource. Additive and omitempty.
	Seed *SeedSource `json:"seed,omitempty"`
```

In `MoveRequest` and `MoveStartTransition`, the first check (before `rec.Move != nil`):

```go
		if rec.ActiveRun.Open() {
			return &MoveRunOpenError{Run: *rec.ActiveRun}
		}
```

`internal/provision/run.go`:

```go
package provision

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// RunState is a `carlos run` on the instance record (run spec §5.1). Box
// and BootID name the box and agent boot that picked it; Deadline is the
// pickup deadline while queued and the run's own deadline once picked.
// By is the caller, so a refusal can name who holds the instance (an
// addition to the spec's struct, index item 3).
type RunState struct {
	ID       string    `json:"id"`
	State    string    `json:"state"`
	By       string    `json:"by,omitempty"`
	Box      string    `json:"box,omitempty"`
	BootID   string    `json:"boot,omitempty"`
	Deadline time.Time `json:"deadline"`
}

// The run's states. queued, picked and cancel are open; the rest are
// terminal, and a terminal run never blocks a run, a move or an import.
const (
	RunQueued    = "queued"
	RunPicked    = "picked"
	RunCancel    = "cancel"
	RunDone      = "done"
	RunCancelled = "cancelled"
	RunExpired   = "expired"
)

// Open reports whether r holds the instance: queued, picked or cancel.
func (r *RunState) Open() bool {
	return r != nil && (r.State == RunQueued || r.State == RunPicked || r.State == RunCancel)
}

// SeedSource is the part of the seeded-instances spec's SeedSource that
// runs read (its §3.2). The seeded-instances plan extends this type; Kind
// and State keep these json tags.
type SeedSource struct {
	Kind  string `json:"kind"`
	State string `json:"state"`
}

const (
	SeedKindImport = "import"
	SeedCommitted  = "committed"
)

// ImportUncommitted reports whether the record's seed is an import that is
// not committed yet (seeded spec §5.4): a run is refused then, at the door
// and again at launch (run spec §5.1 step 9, codex R2-2).
func (r Record) ImportUncommitted() bool {
	return r.Seed != nil && r.Seed.Kind == SeedKindImport && r.Seed.State != SeedCommitted
}

var (
	// ErrRunOpen: a run is open on the instance. A RunOpenError carries it.
	ErrRunOpen = errors.New("provision: a run is open on the instance")
	// ErrRunConflict: the record's run is not in the state the transition
	// needs (another box took it, it was cancelled or expired, or it is
	// another run).
	ErrRunConflict = errors.New("provision: run state conflict")
	// ErrRunMoving: a move is in flight.
	ErrRunMoving = errors.New("provision: the instance is moving")
	// ErrRunImport: the instance is an import that is not committed.
	ErrRunImport = errors.New("provision: the instance is an import that is not committed")
)

// RunOpenError is a refusal because Run holds the instance.
type RunOpenError struct{ Run RunState }

func (e *RunOpenError) Error() string        { return ErrRunOpen.Error() + ": " + e.Run.ID }
func (e *RunOpenError) Is(target error) bool { return target == ErrRunOpen }

// MoveRunOpenError is a move transition's refusal while a run is open: a
// move conflict, so both move doors answer 409. The legacy door answers
// Error(), which carries Sentence (RUN-C43).
type MoveRunOpenError struct{ Run RunState }

func (e *MoveRunOpenError) Error() string { return ErrMoveConflict.Error() + ": " + e.Sentence() }
func (e *MoveRunOpenError) Unwrap() error { return ErrMoveConflict }
func (e *MoveRunOpenError) Sentence() string {
	return fmt.Sprintf("a run is open on this instance: %s. wait for it to finish or cancel it, then move the instance", e.Run.ID)
}

// SetRecordRun applies one run transition under the record's ETag, with
// updateRecord's one retry: a transition re-checks its own state on the
// fresh read, so a lost race refuses rather than overwrites.
func SetRecordRun(ctx context.Context, s release.Store, acct, app, host string, mut func(*Record) error) (*Record, error) {
	return updateRecord(ctx, s, acct, app, host, mut)
}

// RunAdmission is what the console decided for a new run.
type RunAdmission struct {
	ID, By   string
	Deadline time.Time // the pickup deadline
}

// RunAdmit admits a run: refused while a move is in flight, while a run is
// open, or while the record is an uncommitted import. A terminal run is
// replaced.
func RunAdmit(p RunAdmission) func(*Record) error {
	return func(rec *Record) error {
		switch {
		case p.ID == "" || p.Deadline.IsZero():
			return fmt.Errorf("%w: malformed admission", ErrRunConflict)
		case rec.Move != nil:
			return ErrRunMoving
		case rec.ActiveRun.Open():
			return &RunOpenError{Run: *rec.ActiveRun}
		case rec.ImportUncommitted():
			return ErrRunImport
		}
		rec.ActiveRun = &RunState{ID: p.ID, State: RunQueued, By: p.By, Deadline: p.Deadline.UTC()}
		return nil
	}
}

// runIn returns a copy of the record's run when it is id in one of states.
func runIn(rec *Record, id string, states ...string) (RunState, error) {
	r := rec.ActiveRun
	if r == nil || r.ID != id {
		return RunState{}, ErrRunConflict
	}
	for _, s := range states {
		if r.State == s {
			return *r, nil
		}
	}
	return RunState{}, ErrRunConflict
}

// RunPick moves a queued run to picked by box under boot, with the run's
// own deadline (run spec §5.2). Only the box whose CAS lands launches.
func RunPick(id, box, boot string, deadline time.Time) func(*Record) error {
	return func(rec *Record) error {
		r, err := runIn(rec, id, RunQueued)
		if err != nil {
			return err
		}
		r.State, r.Box, r.BootID, r.Deadline = RunPicked, box, boot, deadline.UTC()
		rec.ActiveRun = &r
		return nil
	}
}

// RunCancelTransition cancels: queued becomes cancelled, which is terminal,
// so no box ever launches it; picked becomes cancel, and the owning box
// stops the unit (run spec §5.7). cancel stays cancel.
func RunCancelTransition(id string) func(*Record) error {
	return func(rec *Record) error {
		r, err := runIn(rec, id, RunQueued, RunPicked, RunCancel)
		if err != nil {
			return err
		}
		if r.State == RunQueued {
			r.State = RunCancelled
		} else {
			r.State = RunCancel
		}
		rec.ActiveRun = &r
		return nil
	}
}

// RunExpire expires a queued run (run spec §5.2, §5.8): terminal, so a box
// that turns up late can never pick it. A picked run is not expired: the
// pickup won.
func RunExpire(id string) func(*Record) error {
	return func(rec *Record) error {
		r, err := runIn(rec, id, RunQueued)
		if err != nil {
			return err
		}
		r.State = RunExpired
		rec.ActiveRun = &r
		return nil
	}
}

// RunFinish marks a picked or cancelling run done: the box after it wrote
// result.json, or the console's sweep for a lost run.
func RunFinish(id string) func(*Record) error {
	return func(rec *Record) error {
		r, err := runIn(rec, id, RunPicked, RunCancel)
		if err != nil {
			return err
		}
		r.State = RunDone
		rec.ActiveRun = &r
		return nil
	}
}

// RunClear removes a terminal run from the record, only while the record
// still names this run (run spec §5.8).
func RunClear(id string) func(*Record) error {
	return func(rec *Record) error {
		if _, err := runIn(rec, id, RunDone, RunCancelled, RunExpired); err != nil {
			return err
		}
		rec.ActiveRun = nil
		return nil
	}
}
```

- [ ] **Step 4: Run to verify they pass**

Run: `nice -n 10 go test ./internal/provision/ -count=1 && nice -n 10 go test . -run 'TestMoves' -count=1`
Expected: PASS. The moves gate stays green: `run.go` imports no `internal/moves` (so `TestMovesScanFilesCoverTheDiff` does not inventory it), and `provision.go` gains no string literal.

- [ ] **Step 5: Commit**

`runCopyBuilt` gains `"RUN-C43"`.

```bash
git add internal/provision/run.go internal/provision/run_test.go internal/provision/provision.go approved_run_copy_test.go
git commit -m "provision: the run on the instance record, serialized with moves and imports (run spec §5.1, codex 1, R1-1, R2-2, R2-6)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 2: `internal/runs`: ids, keys, shapes, validation, store helpers

**Files:**
- Create: `internal/runs/runs.go`, `internal/runs/check.go`, `internal/runs/store.go`, `internal/runs/runs_test.go`

**Interfaces:**
- Consumes: `release.AppPrefix`, `release.Store`, `release.PageLister`, `release.ErrCASConflict`.
- Produces (package `runs`):
  - `NewID(r io.Reader) (string, error)` ("run_" + 26 of `[a-z2-7]`), `ValidID(id string) bool`.
  - Keys: `RunsPrefix(acct, app)`, `Prefix(acct, app, id)`, `RequestKey`, `ResultKey`, `AuditedKey`, `OutPrefix` (all `(acct, app, id string) string`), `InputKey(acct, app, id, name string) string`, `ChunkKey(acct, app, id string, seq int64, stream string) string` (`out/%08d-<o|e>`), `ParseChunkKey(key, outPrefix string) (seq int64, stream string, ok bool)`.
  - Constants: `MaxArgs = 256`, `MaxArgvBytes = 64 << 10`, `MaxFileBytes = 64 << 20`, `MaxOutputBytes = 64 << 20`, `MetaAllowance = 1 << 20`, `MinTimeout = time.Second`, `MaxTimeout = 6 * time.Hour`, `DefaultTimeout = 30 * time.Minute`, `PickupWindow = 60 * time.Second`, `LostAfter = time.Hour`, `KeepFor = 24 * time.Hour`, `ChunkBytes = 256 << 10`, `ChunkEvery = time.Second`, `StreamOut = "o"`, `StreamErr = "e"`, `PageChunks = 64`, `PageBytes = 512 << 10`.
  - Refusals: `RefusedFlat = "flat"`, `RefusedClaim = "claim"`, `RefusedWake = "wake"`, `RefusedIncarnation = "incarnation"`, `RefusedImport = "import"`. Reasons (RUN-C44 to C46, C82): `InterruptedLost`, `InterruptedAgentRestart`, `InterruptedGone`, `InterruptedStartFailed`. `DirName = ".carlos-run"`.
  - Shapes: `Meta{Argv []string; TimeoutS int64; Files []MetaFile}`, `MetaFile{Name string; Size int64}`, `File{Name string; Size int64; SHA256 string}`, `Request{Schema int; ID, Account, App, Host, Incarnation string; Argv []string; TimeoutS int64; Files []File; By string; RequestedAt time.Time}`, `Result{Exit int; Signal string; TimedOut, Cancelled bool; Interrupted, Refused, Detail string; Started, Ended time.Time; Box string; LastSeq int64; Truncated bool}`, `Chunk{Seq int64; Stream string; Data []byte}`, `Page{ID, State string; Chunks []Chunk; Result *Result; More bool}`, `Ack{LastSeq int64}`, `Created{ID, Host, State string}`, `StateAnswer{State string}`. JSON names are snake case as in the code below.
  - Validation: `CheckArgv([]string) error` (`ErrNoArgs`, `ErrTooManyArgs`, `ErrArgvTooLarge`, `ErrArgNUL`), `CheckTimeout(time.Duration) error` (`ErrTimeout`), `CheckFiles([]MetaFile) error` (`ErrFilesTooLarge`, `*FileNameError` which `Is` `ErrFileName` or `ErrFileTwice`), `PlainName(name string) bool`.
  - Store helpers: `ReadRequest(ctx, s, acct, app, id) (*Request, error)`, `ReadResult(ctx, s, acct, app, id) (*Result, error)` (nil, nil when absent), `WriteResult(ctx, s, acct, app, id string, r Result) error` (create-only; an existing result wins and is not an error), `ListChunks(ctx, s, acct, app, id string, after int64, limit int) ([]string, error)`, `LastChunkSeq(ctx, s, acct, app, id string) (int64, error)`, `DeleteRun(ctx, s, acct, app, id string) error`.

- [ ] **Step 1: Write the failing tests**

`internal/runs/runs_test.go`:

```go
package runs

import (
	"context"
	"crypto/rand"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestIDsAndKeys(t *testing.T) {
	id, err := NewID(rand.Reader)
	if err != nil || !regexp.MustCompile(`^run_[a-z2-7]{26}$`).MatchString(id) || !ValidID(id) {
		t.Fatalf("id %q, %v", id, err)
	}
	for _, bad := range []string{"", "run_", "run_ABCDEFGHIJKLMNOPQRSTUVWXYZ", "run_abcdefghijklmnopqrstuvwxy/", "mv_abcdefghijklmnopqrstuvwxyz"} {
		if ValidID(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if got := Prefix("bab", "titogo", id); got != "apps/bab/titogo/runs/"+id+"/" {
		t.Errorf("Prefix = %q", got)
	}
	k := ChunkKey("bab", "titogo", id, 17, StreamErr)
	if k != OutPrefix("bab", "titogo", id)+"00000017-e" {
		t.Errorf("ChunkKey = %q", k)
	}
	seq, stream, ok := ParseChunkKey(k, OutPrefix("bab", "titogo", id))
	if !ok || seq != 17 || stream != StreamErr {
		t.Errorf("ParseChunkKey = %d %q %v", seq, stream, ok)
	}
	for _, bad := range []string{OutPrefix("bab", "titogo", id) + "00000017-x", OutPrefix("bab", "titogo", id) + "17-o", "elsewhere"} {
		if _, _, ok := ParseChunkKey(bad, OutPrefix("bab", "titogo", id)); ok {
			t.Errorf("ParseChunkKey(%q) accepted", bad)
		}
	}
}

func TestCheckArgvAndTimeout(t *testing.T) {
	cases := []struct {
		argv []string
		want error
	}{
		{nil, ErrNoArgs},
		{make([]string, 257), ErrTooManyArgs},
		{[]string{strings.Repeat("a", 64<<10)}, ErrArgvTooLarge},
		{[]string{"a\x00b"}, ErrArgNUL},
		{[]string{"import", "--dry-run"}, nil},
	}
	for i := range cases[1].argv {
		cases[1].argv[i] = "x"
	}
	for _, c := range cases {
		if err := CheckArgv(c.argv); !errors.Is(err, c.want) && !(c.want == nil && err == nil) {
			t.Errorf("CheckArgv(%d args) = %v, want %v", len(c.argv), err, c.want)
		}
	}
	for d, ok := range map[time.Duration]bool{0: false, 999 * time.Millisecond: false, time.Second: true, 6 * time.Hour: true, 6*time.Hour + time.Second: false} {
		if (CheckTimeout(d) == nil) != ok {
			t.Errorf("CheckTimeout(%s) = %v", d, CheckTimeout(d))
		}
	}
}

func TestCheckFiles(t *testing.T) {
	if err := CheckFiles([]MetaFile{{"a.csv", 1}, {"b.json", 2}}); err != nil {
		t.Fatal(err)
	}
	if err := CheckFiles([]MetaFile{{"a", MaxFileBytes}, {"b", 1}}); !errors.Is(err, ErrFilesTooLarge) {
		t.Errorf("over the cap: %v", err)
	}
	for _, name := range []string{"", ".", "..", "a/b", "../x", "a\x00b", "a\nb", strings.Repeat("n", 256)} {
		var fe *FileNameError
		if err := CheckFiles([]MetaFile{{name, 1}}); !errors.Is(err, ErrFileName) || !errors.As(err, &fe) || fe.Name != name {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if err := CheckFiles([]MetaFile{{"a", 1}, {"a", 1}}); !errors.Is(err, ErrFileTwice) {
		t.Errorf("twice: %v", err)
	}
	if err := CheckFiles([]MetaFile{{"a", -1}}); !errors.Is(err, ErrFilesTooLarge) {
		t.Errorf("a negative size must be refused: %v", err)
	}
}

func TestStoreHelpers(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	id := "run_abcdefghijklmnopqrstuvwxyz"
	if r, err := ReadResult(ctx, s, "bab", "titogo", id); r != nil || err != nil {
		t.Fatalf("absent result = %v, %v", r, err)
	}
	for seq := int64(1); seq <= 5; seq++ {
		if _, err := s.Put(ctx, ChunkKey("bab", "titogo", id, seq, StreamOut), []byte("x"), ""); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := ListChunks(ctx, s, "bab", "titogo", id, 2, 2)
	if err != nil || len(keys) != 2 || !strings.HasSuffix(keys[0], "00000003-o") {
		t.Fatalf("ListChunks = %q, %v", keys, err)
	}
	if last, err := LastChunkSeq(ctx, s, "bab", "titogo", id); err != nil || last != 5 {
		t.Fatalf("LastChunkSeq = %d, %v", last, err)
	}
	first := Result{Exit: 3, LastSeq: 5}
	if err := WriteResult(ctx, s, "bab", "titogo", id, first); err != nil {
		t.Fatal(err)
	}
	if err := WriteResult(ctx, s, "bab", "titogo", id, Result{Interrupted: InterruptedLost}); err != nil {
		t.Fatalf("a second result is not an error: %v", err)
	}
	if r, err := ReadResult(ctx, s, "bab", "titogo", id); err != nil || r.Exit != 3 || r.Interrupted != "" {
		t.Fatalf("the first result must win: %+v, %v", r, err)
	}
	if err := DeleteRun(ctx, s, "bab", "titogo", id); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.List(ctx, Prefix("bab", "titogo", id)); len(left) != 0 {
		t.Fatalf("DeleteRun left %q", left)
	}
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `nice -n 10 go test ./internal/runs/ -count=1`
Expected: FAIL, `no non-test Go files` / undefined names.

- [ ] **Step 3: Implement**

`internal/runs/runs.go`:

```go
// Package runs is what the console, the box and the CLI share about one
// `carlos run` (run spec): ids, the run's objects under its app's subtree,
// the wire shapes, the limits and the reasons a run ends without an exit.
// It holds no policy beyond validation; the record's run state is
// provision.RunState.
package runs

import (
	"encoding/base32"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

const (
	MaxArgs        = 256
	MaxArgvBytes   = 64 << 10
	MaxFileBytes   = 64 << 20
	MaxOutputBytes = 64 << 20
	// MetaAllowance bounds the meta part and the multipart framing on top
	// of the files (run spec §5.1).
	MetaAllowance  = 1 << 20
	MinTimeout     = time.Second
	MaxTimeout     = 6 * time.Hour
	DefaultTimeout = 30 * time.Minute
	PickupWindow   = 60 * time.Second
	LostAfter      = time.Hour
	KeepFor        = 24 * time.Hour
	ChunkBytes     = 256 << 10
	ChunkEvery     = time.Second
	StreamOut      = "o"
	StreamErr      = "e"
	// A follow page holds at most PageChunks chunks and PageBytes of
	// output, so its JSON stays under the CLI's 1 MiB response cap.
	PageChunks = 64
	PageBytes  = 512 << 10
)

// Why the box refused a run (result.json's refused).
const (
	RefusedFlat        = "flat"
	RefusedClaim       = "claim"
	RefusedWake        = "wake"
	RefusedIncarnation = "incarnation"
	RefusedImport      = "import"
)

// Why a run was interrupted, beside activator's Stop* reasons (RUN-C44 to
// RUN-C46, RUN-C82).
const (
	InterruptedLost         = "its box stopped reporting"
	InterruptedAgentRestart = "the box's agent restarted"
	InterruptedGone         = "the command's unit went away"
	InterruptedStartFailed  = "the box could not start the command"
)

// DirName is the directory under an instance's own data directory that
// holds each run's files: activator.CmdRunDirName, restated here because
// runs imports no activator (Plan 3 pins the two equal).
const DirName = ".carlos-run"

var idEnc = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

var idShape = regexp.MustCompile(`^run_[a-z2-7]{26}$`)

// NewID mints a run id: "run_" and 26 lowercase base32 characters.
func NewID(r io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", err
	}
	return "run_" + idEnc.EncodeToString(b[:]), nil
}

// ValidID reports whether id is a run id.
func ValidID(id string) bool { return idShape.MatchString(id) }

// RunsPrefix is where an app's runs live: under its own subtree, so the
// owner gate maps onto them and app trash and purge sweep them.
func RunsPrefix(acct, app string) string { return release.AppPrefix(acct, app) + "runs/" }

func Prefix(acct, app, id string) string     { return RunsPrefix(acct, app) + id + "/" }
func RequestKey(acct, app, id string) string { return Prefix(acct, app, id) + "request.json" }
func ResultKey(acct, app, id string) string  { return Prefix(acct, app, id) + "result.json" }
func AuditedKey(acct, app, id string) string { return Prefix(acct, app, id) + "audited" }
func OutPrefix(acct, app, id string) string  { return Prefix(acct, app, id) + "out/" }

func InputKey(acct, app, id, name string) string { return Prefix(acct, app, id) + "in/" + name }

// ChunkKey is out/<seq>-<stream>, the seq zero-padded so keys sort in the
// order the agent read the output.
func ChunkKey(acct, app, id string, seq int64, stream string) string {
	return OutPrefix(acct, app, id) + fmt.Sprintf("%08d-%s", seq, stream)
}

// ParseChunkKey reads a key ChunkKey made under outPrefix.
func ParseChunkKey(key, outPrefix string) (int64, string, bool) {
	name, ok := strings.CutPrefix(key, outPrefix)
	if !ok || len(name) != 10 || name[8] != '-' {
		return 0, "", false
	}
	stream := name[9:]
	if stream != StreamOut && stream != StreamErr {
		return 0, "", false
	}
	seq, err := strconv.ParseInt(name[:8], 10, 64)
	if err != nil || seq < 1 {
		return 0, "", false
	}
	return seq, stream, true
}

// Meta is the create request's first part.
type Meta struct {
	Argv     []string   `json:"argv"`
	TimeoutS int64      `json:"timeout_s"`
	Files    []MetaFile `json:"files"`
}

type MetaFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// File is one uploaded file as request.json records it.
type File struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Request is runs/<id>/request.json (run spec §5.1). Incarnation is the
// record's (hostclaim.Incarnation of account, app, host and CreatedAt).
type Request struct {
	Schema      int       `json:"schema"`
	ID          string    `json:"id"`
	Account     string    `json:"account"`
	App         string    `json:"app"`
	Host        string    `json:"host"`
	Incarnation string    `json:"incarnation"`
	Argv        []string  `json:"argv"`
	TimeoutS    int64     `json:"timeout_s"`
	Files       []File    `json:"files"`
	By          string    `json:"by"`
	RequestedAt time.Time `json:"requested_at"`
}

// Timeout is the run's timeout as a duration.
func (r Request) Timeout() time.Duration { return time.Duration(r.TimeoutS) * time.Second }

// Result is runs/<id>/result.json (run spec §5.5), written only after the
// last chunk. Signal is the decimal signal number when a signal ended the
// command (index item 5); Detail is the member-safe wake error for a
// refused wake (index item 4).
type Result struct {
	Exit        int       `json:"exit"`
	Signal      string    `json:"signal"`
	TimedOut    bool      `json:"timed_out"`
	Cancelled   bool      `json:"cancelled"`
	Interrupted string    `json:"interrupted"`
	Refused     string    `json:"refused"`
	Detail      string    `json:"detail,omitempty"`
	Started     time.Time `json:"started"`
	Ended       time.Time `json:"ended"`
	Box         string    `json:"box"`
	LastSeq     int64     `json:"last_seq"`
	Truncated   bool      `json:"truncated"`
}

// Chunk is one output chunk in a follow page; Data is base64 in JSON.
type Chunk struct {
	Seq    int64  `json:"seq"`
	Stream string `json:"stream"`
	Data   []byte `json:"data"`
}

// Page is GET …/runs/{id}?after=<seq>. State is the record's state for
// this run, or "" when the record no longer names it. More says the page
// was cut short: ask again at once.
type Page struct {
	ID     string  `json:"id"`
	State  string  `json:"state"`
	Chunks []Chunk `json:"chunks"`
	Result *Result `json:"result,omitempty"`
	More   bool    `json:"more"`
}

// Ack is POST …/runs/{id}/ack.
type Ack struct {
	LastSeq int64 `json:"last_seq"`
}

// Created is the 202 to a create.
type Created struct {
	ID    string `json:"id"`
	Host  string `json:"host"`
	State string `json:"state"`
}

// StateAnswer is the answer to cancel, expire and ack.
type StateAnswer struct {
	State string `json:"state"`
}
```

`internal/runs/check.go`:

```go
package runs

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrNoArgs        = errors.New("runs: no arguments")
	ErrTooManyArgs   = errors.New("runs: more than 256 arguments")
	ErrArgvTooLarge  = errors.New("runs: arguments over 64 KB")
	ErrArgNUL        = errors.New("runs: an argument holds a NUL byte")
	ErrTimeout       = errors.New("runs: timeout outside 1s to 6h")
	ErrFilesTooLarge = errors.New("runs: files over 64 MB")
	ErrFileName      = errors.New("runs: not a plain file name")
	ErrFileTwice     = errors.New("runs: two files share a name")
)

// FileNameError names the file a refusal is about.
type FileNameError struct {
	Name  string
	Twice bool
}

func (e *FileNameError) Error() string {
	if e.Twice {
		return ErrFileTwice.Error() + ": " + e.Name
	}
	return ErrFileName.Error() + ": " + e.Name
}

func (e *FileNameError) Is(target error) bool {
	return (e.Twice && target == ErrFileTwice) || (!e.Twice && target == ErrFileName)
}

// CheckArgv is spec §5.1's argv rule.
func CheckArgv(argv []string) error {
	switch {
	case len(argv) == 0:
		return ErrNoArgs
	case len(argv) > MaxArgs:
		return ErrTooManyArgs
	}
	total := 0
	for _, a := range argv {
		if strings.IndexByte(a, 0) >= 0 {
			return ErrArgNUL
		}
		total += len(a)
	}
	if total > MaxArgvBytes {
		return ErrArgvTooLarge
	}
	return nil
}

// CheckTimeout is spec §5.1's timeout rule.
func CheckTimeout(d time.Duration) error {
	if d < MinTimeout || d > MaxTimeout {
		return ErrTimeout
	}
	return nil
}

// PlainName reports whether name is a plain base name: not empty, at most
// 255 bytes, valid UTF-8, no slash, backslash or control character, and
// not "." or "..". The console checks it, and the box again (spec §7).
func PlainName(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// CheckFiles is spec §5.1's file rule: plain names, each once, sizes not
// negative, 64 MB in total.
func CheckFiles(files []MetaFile) error {
	seen := map[string]bool{}
	var total int64
	for _, f := range files {
		if !PlainName(f.Name) {
			return &FileNameError{Name: f.Name}
		}
		if seen[f.Name] {
			return &FileNameError{Name: f.Name, Twice: true}
		}
		seen[f.Name] = true
		if f.Size < 0 {
			return ErrFilesTooLarge
		}
		total += f.Size
		if total > MaxFileBytes {
			return ErrFilesTooLarge
		}
	}
	return nil
}
```

`internal/runs/store.go`:

```go
package runs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"

	"github.com/carlosframework/platform/internal/release"
)

// ReadRequest reads request.json; absent is os.ErrNotExist.
func ReadRequest(ctx context.Context, s release.Store, acct, app, id string) (*Request, error) {
	raw, _, err := s.Get(ctx, RequestKey(acct, app, id))
	if err != nil {
		return nil, err
	}
	var r Request
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// ReadResult reads result.json; absent is (nil, nil).
func ReadResult(ctx context.Context, s release.Store, acct, app, id string) (*Result, error) {
	raw, _, err := s.Get(ctx, ResultKey(acct, app, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Result
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// WriteResult writes result.json create-only: the first result wins, and a
// later writer (the sweep's lost result racing the box's) changes nothing.
func WriteResult(ctx context.Context, s release.Store, acct, app, id string, r Result) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err := s.Put(ctx, ResultKey(acct, app, id), body, ""); err != nil && !errors.Is(err, release.ErrCASConflict) {
		return err
	}
	return nil
}

// ListChunks lists chunk keys after seq, sorted, at most limit (0: all).
func ListChunks(ctx context.Context, s release.Store, acct, app, id string, after int64, limit int) ([]string, error) {
	prefix := OutPrefix(acct, app, id)
	startAfter := prefix
	if after > 0 {
		startAfter = ChunkKey(acct, app, id, after, "~") // "~" sorts after both streams of seq
	}
	if pl, ok := s.(release.PageLister); ok {
		return pl.ListPage(ctx, prefix, startAfter, limit)
	}
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		if k <= startAfter {
			continue
		}
		out = append(out, k)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, nil
}

// LastChunkSeq is the highest seq written, 0 when none.
func LastChunkSeq(ctx context.Context, s release.Store, acct, app, id string) (int64, error) {
	keys, err := ListChunks(ctx, s, acct, app, id, 0, 0)
	if err != nil {
		return 0, err
	}
	var last int64
	for _, k := range keys {
		if seq, _, ok := ParseChunkKey(k, OutPrefix(acct, app, id)); ok && seq > last {
			last = seq
		}
	}
	return last, nil
}

// DeleteRun deletes every object of the run.
func DeleteRun(ctx context.Context, s release.Store, acct, app, id string) error {
	keys, err := s.List(ctx, Prefix(acct, app, id))
	if err != nil {
		return err
	}
	var errs []error
	for _, k := range keys {
		if err := s.Delete(ctx, k); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
```

`runCopyBuilt` gains `"RUN-C44", "RUN-C45", "RUN-C46", "RUN-C82"`.

- [ ] **Step 4: Run to verify they pass**

Run: `nice -n 10 go test ./internal/runs/ -count=1 && nice -n 10 go test . -run TestRunBuilt -count=1`
Expected: PASS. (`ChunkKey(..., after, "~")` builds `out/<after>-~`; `-~` sorts after `-e` and `-o`, so `startAfter` skips both streams of seq `after`.)

- [ ] **Step 5: Commit**

```bash
git add internal/runs approved_run_copy_test.go
git commit -m "runs: ids, keys, wire shapes and validation for carlos run

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 3: The create door

**Files:**
- Create: `internal/console/apiruns.go`, `internal/console/apiruns_test.go`
- Modify: `internal/console/authcli.go:332-363` (the `runs` limiter), `:683` (the route, beside the instance doors), `internal/console/svcroutes_test.go:92` (`closedDoors`), `internal/console/claim_invariant_fixtures_test.go` (one refused fixture), `internal/console/claim_invariant_test.go:93` (`claimUnsupported`)

**Interfaces:**
- Consumes: `cliRoute`, `svcrole.Set{}`, `principalFrom`, `PrincipalUser`, `apiAccountApp(w, r) (actor string, acct *Account, app string, ok bool)`, `s.cli.instances.allow(key, now)`, `hashToken`, `bearer`, `jsonError`, `writeJSON`, `provision.GetRecord`, `registry.FleetPlacement`, `hostclaim.Incarnation`, `release.Channel`, `release.PutObjectFrom`, `s.bumpSerial`, `s.auditActivity`, `provision.SetRecordRun`, `provision.RunAdmit`, the `runs` package.
- Produces: `POST /api/cli/apps/{account}/{app}/instances/{host}/runs` (multipart: `meta`, then one part per file named `file` whose filename is the next meta name) answering 202 `runs.Created`; `claimRunUnsupportedMsg` (RUN-C42); `runClassRefusal(rec provision.Record) string`; `s.cli.runs` (600 a minute, keyed by token; Task 4 spends it).

- [ ] **Step 1: Write the failing tests**

`internal/console/apiruns_test.go`:

```go
package console

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
	"github.com/carlosframework/platform/internal/svcrole"
)

const runTestHost = "acme.go.tito.io"

type runFx struct {
	*consoleFixture
	member string
}

func runFixture(t *testing.T) *runFx {
	t.Helper()
	fx, member := instanceFixture(t, "code-run")
	putDBRecord(t, fx, provision.Record{Host: runTestHost, Channel: "stable", CreatedAt: time.Now().UTC()})
	return &runFx{consoleFixture: fx, member: member}
}

func (fx *runFx) runsURL(host string) string {
	return fx.ts.URL + "/api/cli/apps/" + release.OpsAccount + "/titogo/instances/" + host + "/runs"
}

// postRun sends the multipart create; parts lets a test send parts that
// disagree with meta.
func postRun(t *testing.T, u, bearer string, meta runs.Meta, parts []struct{ name, body string }) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mp, err := mw.CreateFormField("meta")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(mp).Encode(meta); err != nil {
		t.Fatal(err)
	}
	for _, p := range parts {
		fp, err := mw.CreateFormFile("file", p.name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(fp, p.body)
	}
	mw.Close()
	req, err := http.NewRequest(http.MethodPost, u, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

func okMeta() runs.Meta { return runs.Meta{Argv: []string{"import", "x.csv"}, TimeoutS: 60} }

func errorOf(t *testing.T, body string) string {
	t.Helper()
	var e struct{ Error string }
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	return e.Error
}

func TestAPIRunCreateAdmitsAndRecords(t *testing.T) {
	fx := runFixture(t)
	meta := okMeta()
	meta.Files = []runs.MetaFile{{Name: "x.csv", Size: 5}}
	status, body := postRun(t, fx.runsURL(runTestHost), fx.member, meta, []struct{ name, body string }{{"x.csv", "a,b,c"}})
	if status != http.StatusAccepted {
		t.Fatalf("status %d %s", status, body)
	}
	var c runs.Created
	if err := json.Unmarshal([]byte(body), &c); err != nil || !runs.ValidID(c.ID) || c.State != provision.RunQueued {
		t.Fatalf("created %+v, %v", c, err)
	}
	ctx := context.Background()
	rec, err := provision.GetRecord(ctx, fx.rel, release.OpsAccount, "titogo", runTestHost)
	if err != nil || rec.ActiveRun == nil || rec.ActiveRun.ID != c.ID || rec.ActiveRun.By != "alice@keymail.dev" {
		t.Fatalf("record run %+v, %v", rec.ActiveRun, err)
	}
	if d := time.Until(rec.ActiveRun.Deadline); d < 50*time.Second || d > 61*time.Second {
		t.Errorf("pickup deadline %s away, want about 60 s", d)
	}
	req, err := runs.ReadRequest(ctx, fx.rel, release.OpsAccount, "titogo", c.ID)
	if err != nil || req.Host != runTestHost || len(req.Incarnation) != 64 || req.TimeoutS != 60 || len(req.Files) != 1 || len(req.Files[0].SHA256) != 64 {
		t.Fatalf("request %+v, %v", req, err)
	}
	raw, _, err := fx.rel.Get(ctx, runs.InputKey(release.OpsAccount, "titogo", c.ID, "x.csv"))
	if err != nil || string(raw) != "a,b,c" {
		t.Fatalf("input %q, %v", raw, err)
	}
	events, _ := fx.st.Events(OpsAccountID, "titogo", 10)
	found := false
	for _, e := range events {
		if e.Action == "run-start" && e.Target == runTestHost && e.Address == "alice@keymail.dev" && strings.Contains(e.Detail, c.ID) && strings.Contains(e.Detail, "x.csv") {
			found = true
		}
	}
	if !found {
		t.Errorf("no run-start audit row in %+v", events)
	}
}

// Each refusal in spec §5.1's order: every case is valid in every later
// respect, so the status and message show which check refused it.
func TestAPIRunCreateRefusesInOrder(t *testing.T) {
	fx := runFixture(t)
	ctx := context.Background()
	svc := serviceToken(t, fx.st, OpsAccountID, "ci", "titogo", svcrole.Instance)
	stranger := cliToken(t, fx.consoleFixture, "mallory@keymail.dev", "code-run-stranger")

	if status, _ := postRun(t, fx.runsURL(runTestHost), svc, okMeta(), nil); status != http.StatusForbidden {
		t.Errorf("service credential: %d, want 403", status)
	}
	status, body := postRun(t, fx.runsURL(runTestHost), stranger, okMeta(), nil)
	want := canonicalNotFound(t)
	if status != want.Status || body != want.Body {
		t.Errorf("stranger: %d %q, want the byte-identical 404", status, body)
	}
	if status, body := postRun(t, fx.runsURL("nobody.go.tito.io"), fx.member, okMeta(), nil); status != http.StatusNotFound || errorOf(t, body) != "nobody.go.tito.io is not an instance of titogo" {
		t.Errorf("no record: %d %s", status, body)
	}
	for host, c := range map[string]struct {
		rec provision.Record
		msg string
	}{
		"static.go.tito.io": {provision.Record{Kind: "static"}, "static.go.tito.io is a static route. carlos run works on instances"},
		"addr.go.tito.io":   {provision.Record{Addr: "127.0.0.1:9"}, "addr.go.tito.io is served from its own address, so the platform does not run its process"},
		"pool.go.tito.io":   {provision.Record{Pool: "tito"}, "pool.go.tito.io is a pooled instance. carlos run works on instances with a process of their own"},
		"fleet.go.tito.io":  {provision.Record{Region: "fleet/pi"}, "fleet.go.tito.io runs on your fleet pi. carlos run works on platform boxes only"},
	} {
		c.rec.Host = host
		putDBRecord(t, fx.consoleFixture, c.rec)
		if status, body := postRun(t, fx.runsURL(host), fx.member, okMeta(), nil); status != http.StatusConflict || errorOf(t, body) != c.msg {
			t.Errorf("%s: %d %s", host, status, body)
		}
	}
	no := false
	putDBRecord(t, fx.consoleFixture, provision.Record{Host: "awake.go.tito.io", Hibernate: &no})
	if status, body := postRun(t, fx.runsURL("awake.go.tito.io"), fx.member, okMeta(), nil); status != http.StatusConflict || !strings.Contains(errorOf(t, body), "does not sleep") {
		t.Errorf("always-on: %d %s", status, body)
	}
	if _, err := provision.SetRecordMove(ctx, fx.rel, release.OpsAccount, "titogo", runTestHost, provision.MoveRequest("uk", time.Now())); err != nil {
		t.Fatal(err)
	}
	if status, body := postRun(t, fx.runsURL(runTestHost), fx.member, okMeta(), nil); status != http.StatusConflict || errorOf(t, body) != runTestHost+" is moving. run the command once the move has finished" {
		t.Errorf("moving: %d %s", status, body)
	}
	putDBRecord(t, fx.consoleFixture, provision.Record{Host: "busy.go.tito.io", ActiveRun: &provision.RunState{ID: "run_aaaaaaaaaaaaaaaaaaaaaaaaaa", State: provision.RunPicked, By: "bob@keymail.dev"}})
	if status, body := postRun(t, fx.runsURL("busy.go.tito.io"), fx.member, okMeta(), nil); status != http.StatusConflict || errorOf(t, body) != "busy.go.tito.io already has a run open: run_aaaaaaaaaaaaaaaaaaaaaaaaaa, started by bob@keymail.dev" {
		t.Errorf("open run: %d %s", status, body)
	}
	putDBRecord(t, fx.consoleFixture, provision.Record{Host: "fresh.go.tito.io"})
	bad := []struct {
		meta runs.Meta
		msg  string
	}{
		{runs.Meta{TimeoutS: 60}, "name the command to run after --"},
		{runs.Meta{Argv: make([]string, 257), TimeoutS: 60}, "a run takes at most 256 arguments"},
		{runs.Meta{Argv: []string{strings.Repeat("a", 64<<10 + 1)}, TimeoutS: 60}, "the arguments come to more than 64 KB"},
		{runs.Meta{Argv: []string{"a\x00"}, TimeoutS: 60}, "an argument holds a NUL byte"},
		{runs.Meta{Argv: []string{"a"}, TimeoutS: 6*3600 + 1}, "the timeout must be between 1 second and 6 hours"},
		{runs.Meta{Argv: []string{"a"}, TimeoutS: 60, Files: []runs.MetaFile{{"a", 65 << 20}}}, "the files come to more than 64 MB"},
		{runs.Meta{Argv: []string{"a"}, TimeoutS: 60, Files: []runs.MetaFile{{"../x", 1}}}, "../x is not a plain file name"},
		{runs.Meta{Argv: []string{"a"}, TimeoutS: 60, Files: []runs.MetaFile{{"a", 1}, {"a", 1}}}, "two files are both named a"},
	}
	for i := range bad[1].meta.Argv {
		bad[1].meta.Argv[i] = "x"
	}
	for _, c := range bad {
		if status, body := postRun(t, fx.runsURL("fresh.go.tito.io"), fx.member, c.meta, nil); status != http.StatusBadRequest || errorOf(t, body) != c.msg {
			t.Errorf("%q: %d %s", c.msg, status, body)
		}
	}
	putDBRecord(t, fx.consoleFixture, provision.Record{Host: "import.go.tito.io", Seed: &provision.SeedSource{Kind: provision.SeedKindImport, State: "placed"}})
	if status, body := postRun(t, fx.runsURL("import.go.tito.io"), fx.member, okMeta(), nil); status != http.StatusConflict || errorOf(t, body) != "import.go.tito.io is an import that is not committed yet. finish or abort the import first" {
		t.Errorf("import: %d %s", status, body)
	}
}

func TestAPIRunCreateSpendsTheInstanceBudget(t *testing.T) {
	fx := runFixture(t)
	// A window of one: the first hit in a window is always allowed
	// (rateLimiter.allow, authcli.go:226), the second is over. The budget
	// is refusal 3, so it comes before refusal 7 (the run the first opened).
	fx.srv.cli.instances = newRateLimiter(1, cliRateWindow)
	if status, body := postRun(t, fx.runsURL(runTestHost), fx.member, okMeta(), nil); status != http.StatusAccepted {
		t.Fatalf("first: %d %s", status, body)
	}
	if status, body := postRun(t, fx.runsURL(runTestHost), fx.member, okMeta(), nil); status != http.StatusTooManyRequests || errorOf(t, body) != "too many run requests. wait a minute and try again" {
		t.Fatalf("over budget: %d %s", status, body)
	}
}

func TestAPIRunCreateRefusesAPartThatDisagreesWithMeta(t *testing.T) {
	fx := runFixture(t)
	meta := okMeta()
	meta.Files = []runs.MetaFile{{Name: "x.csv", Size: 5}}
	for name, parts := range map[string][]struct{ name, body string }{
		"short":      {{"x.csv", "abc"}},
		"long":       {{"x.csv", "abcdefg"}},
		"wrong name": {{"y.csv", "abcde"}},
		"missing":    nil,
	} {
		status, body := postRun(t, fx.runsURL(runTestHost), fx.member, meta, parts)
		if status != http.StatusBadRequest || errorOf(t, body) != "the run request is malformed" {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
	if left, _ := fx.rel.List(context.Background(), runs.RunsPrefix(release.OpsAccount, "titogo")); len(left) != 0 {
		t.Fatalf("a refused upload left %q", left)
	}
	if rec, _ := provision.GetRecord(context.Background(), fx.rel, release.OpsAccount, "titogo", runTestHost); rec.ActiveRun != nil {
		t.Fatal("a refused upload admitted a run")
	}
}

// Two members at once: one run is admitted, the other is told who holds the
// instance, and its objects are gone (codex R1-1).
func TestAPIRunCreateRaceAdmitsOne(t *testing.T) {
	fx := runFixture(t)
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	bodies := make([]string, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i], bodies[i] = postRun(t, fx.runsURL(runTestHost), fx.member, okMeta(), nil)
		}()
	}
	wg.Wait()
	won, lost := 0, 0
	for i := range 2 {
		switch statuses[i] {
		case http.StatusAccepted:
			won++
		case http.StatusConflict:
			lost++
			if !strings.Contains(errorOf(t, bodies[i]), "already has a run open") {
				t.Errorf("loser said %s", bodies[i])
			}
		}
	}
	if won != 1 || lost != 1 {
		t.Fatalf("statuses %v %v", statuses, bodies)
	}
	// DirStore keeps emptied directories, so count the runs that still own
	// objects rather than the directories.
	prefix := runs.RunsPrefix(release.OpsAccount, "titogo")
	keys, _ := fx.rel.List(context.Background(), prefix)
	owners := map[string]bool{}
	for _, k := range keys {
		owners[strings.SplitN(strings.TrimPrefix(k, prefix), "/", 2)[0]] = true
	}
	if len(owners) != 1 {
		t.Fatalf("runs with objects %v, want only the winner's", owners)
	}
}

func TestAPIRunCreateOnAHostClaimConsole(t *testing.T) {
	fx := runFixture(t)
	fx.srv.cfg.HostClaim = true
	if status, body := postRun(t, fx.runsURL(runTestHost), fx.member, okMeta(), nil); status != http.StatusConflict || errorOf(t, body) != claimRunUnsupportedMsg {
		t.Fatalf("%d %s", status, body)
	}
}
```

`canonicalNotFound(t)` (`apiinstances_test.go:83`) answers a `notFound404{Status, Type, NoSniff, Body}`; the status and body are what a multipart client can compare. `putDBRecord` (`apidb_test.go:167`) marshals the whole record, so `ActiveRun` and `Seed` arrive as given.

Add to `closedDoors` (`svcroutes_test.go:92`), after the db doors, with this comment:

```go
	// `carlos run` (run spec §2 ruling 1): a person who is a member, the same
	// rule as the db door. A service credential cannot run commands.
	"POST /api/cli/apps/{account}/{app}/instances/{host}/runs",
```

Add to `claim_invariant_fixtures_test.go`, beside the other `route POST …/instances/{host}/…` entries:

```go
	// carlos run waits for the claim's reservation protocol (#250): every
	// run route refuses on a host-claim console (claimUnsupported).
	"route POST /api/cli/apps/{account}/{app}/instances/{host}/runs": {refused: &claimRefusalFixture{
		apps:   claimRefs("bab/titogo"),
		do:     claimRefusedAPI(http.MethodPost, "/api/cli/apps/bab/titogo/instances/acme.go.tito.io/runs", `{}`),
		status: http.StatusConflict,
		msg:    claimRunUnsupportedMsg,
	}},
```

and to `claimUnsupported` (`claim_invariant_test.go:93`):

```go
	claimRunUnsupportedMsg: "carlos run launches a cmd unit that the claim's isolated root protocol has no reservation for (#250); " +
		"every run route refuses before it reads or writes anything",
```

- [ ] **Step 2: Run to verify they fail**

Run: `nice -n 10 go test ./internal/console/ -run 'TestAPIRunCreate|TestEveryCLIDoorNamesItsRoles' -count=1`
Expected: FAIL, `undefined: claimRunUnsupportedMsg`.

- [ ] **Step 3: Implement**

`authcli.go`: in `cliLimits`, after `db`:

```go
	// runs is the follow routes' budget (run spec §5.6): the CLI polls once
	// a second, which the 60-a-minute instance window would refuse. The
	// create door spends instances, as spec refusal 3 says.
	runs *rateLimiter
```

in `newCLILimits`, beside `db`: `runs: newRateLimiter(cliRunsBurst, cliRateWindow),` and beside `cliInstanceBurst`:

```go
	// cliRunsBurst is the follow routes' per-token budget per window: a
	// once-a-second poll, its acks and cancels, with room.
	cliRunsBurst = 600
```

The route, after the instance delete door (`authcli.go:683`):

```go
	s.cliRoute("POST /api/cli/apps/{account}/{app}/instances/{host}/runs", svcrole.Set{}, s.handleAPIRunCreate)
```

`internal/console/apiruns.go`:

```go
package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

// claimRunUnsupportedMsg is every run route's answer on a host-claim
// console (index item 12, RUN-C42).
const claimRunUnsupportedMsg = "carlos run is not available on this console yet. it needs the host-claim launch protocol"

const runTooManyMsg = "too many run requests. wait a minute and try again"

const runMalformedMsg = "the run request is malformed"

const runRecordFailedMsg = "could not record the run. try again"

// runClassRefusal is spec §5.1 refusal 5 as a sentence, "" for a
// platform-run, hibernating exec instance on a platform box.
func runClassRefusal(rec provision.Record) string {
	switch {
	case rec.Kind != "" && rec.Kind != "instance":
		return fmt.Sprintf("%s is a %s route. carlos run works on instances", rec.Host, rec.Kind)
	case rec.Addr != "" || len(rec.Addrs) > 0:
		return fmt.Sprintf("%s is served from its own address, so the platform does not run its process", rec.Host)
	case !rec.HibernateOrDefault():
		return fmt.Sprintf("%s does not sleep, so the platform does not run its process", rec.Host)
	case rec.Pool != "":
		return fmt.Sprintf("%s is a pooled instance. carlos run works on instances with a process of their own", rec.Host)
	}
	if fleet, ok := registry.FleetPlacement(rec.Region); ok {
		return fmt.Sprintf("%s runs on your fleet %s. carlos run works on platform boxes only", rec.Host, fleet)
	}
	return ""
}

// runMetaRefusal is refusal 8 as a sentence, "" when meta is valid.
func runMetaRefusal(m runs.Meta) string {
	switch err := runs.CheckArgv(m.Argv); {
	case errors.Is(err, runs.ErrNoArgs):
		return "name the command to run after --"
	case errors.Is(err, runs.ErrTooManyArgs):
		return "a run takes at most 256 arguments"
	case errors.Is(err, runs.ErrArgvTooLarge):
		return "the arguments come to more than 64 KB"
	case errors.Is(err, runs.ErrArgNUL):
		return "an argument holds a NUL byte"
	}
	if runs.CheckTimeout(time.Duration(m.TimeoutS)*time.Second) != nil {
		return "the timeout must be between 1 second and 6 hours"
	}
	err := runs.CheckFiles(m.Files)
	var fe *runs.FileNameError
	switch {
	case errors.Is(err, runs.ErrFilesTooLarge):
		return "the files come to more than 64 MB"
	case errors.As(err, &fe) && fe.Twice:
		return fmt.Sprintf("two files are both named %s", fe.Name)
	case errors.As(err, &fe):
		return fmt.Sprintf("%s is not a plain file name", fe.Name)
	}
	return ""
}

// spooled is one uploaded file on the console's disk.
type spooled struct {
	runs.File
	path string
}

// spoolRunFiles reads the file parts, one per meta file in meta's order,
// into temp files, checking each name and size and hashing it. The caller
// removes the files. A short, long, misnamed or missing part is
// malformed; a body past the cap is the 64 MB refusal.
func spoolRunFiles(mr *multipart.Reader, files []runs.MetaFile) ([]spooled, error) {
	var out []spooled
	fail := func(err error) ([]spooled, error) {
		for _, f := range out {
			os.Remove(f.path)
		}
		return nil, err
	}
	for _, want := range files {
		part, err := mr.NextPart()
		if err != nil {
			return fail(err)
		}
		if part.FormName() != "file" || part.FileName() != want.Name {
			return fail(errRunMalformed)
		}
		tmp, err := os.CreateTemp("", "carlos-run-*")
		if err != nil {
			return fail(err)
		}
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(part, want.Size+1))
		cerr := tmp.Close()
		out = append(out, spooled{File: runs.File{Name: want.Name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, path: tmp.Name()})
		if err != nil {
			return fail(err)
		}
		if cerr != nil {
			return fail(cerr)
		}
		if n != want.Size {
			return fail(errRunMalformed)
		}
	}
	if _, err := mr.NextPart(); err != io.EOF {
		return fail(errRunMalformed)
	}
	return out, nil
}

var errRunMalformed = errors.New("console: run request disagrees with its meta")

// handleAPIRunCreate is POST …/instances/{host}/runs (run spec §5.1). The
// refusals come in the spec's order; nothing is written before every one
// that needs no body has passed.
func (s *Server) handleAPIRunCreate(w http.ResponseWriter, r *http.Request) {
	if p, ok := principalFrom(r.Context()); !ok || p.Kind != PrincipalUser {
		http.NotFound(w, r)
		return
	}
	actor, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimRunUnsupportedMsg)
		return
	}
	if !s.cli.instances.allow(hashToken(bearer(r)), time.Now()) {
		jsonError(w, http.StatusTooManyRequests, runTooManyMsg)
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, runRecordFailedMsg)
		return
	}
	ctx := r.Context()
	host := r.PathValue("host")
	notInstance := fmt.Sprintf("%s is not an instance of %s", host, app)
	if !provision.ValidHostShape(host) {
		jsonError(w, http.StatusNotFound, notInstance)
		return
	}
	rec, err := provision.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app, host)
	if errors.Is(err, os.ErrNotExist) {
		jsonError(w, http.StatusNotFound, notInstance)
		return
	}
	if err != nil {
		log.Printf("console: api run %s/%s/%s: read record: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		return
	}
	if msg := runClassRefusal(*rec); msg != "" {
		jsonError(w, http.StatusConflict, msg)
		return
	}
	if rec.Move != nil {
		jsonError(w, http.StatusConflict, fmt.Sprintf("%s is moving. run the command once the move has finished", host))
		return
	}
	if rec.ActiveRun.Open() {
		jsonError(w, http.StatusConflict, fmt.Sprintf("%s already has a run open: %s, started by %s", host, rec.ActiveRun.ID, rec.ActiveRun.By))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, runs.MaxFileBytes+runs.MetaAllowance)
	mr, err := r.MultipartReader()
	if err != nil {
		jsonError(w, http.StatusBadRequest, runMalformedMsg)
		return
	}
	var meta runs.Meta
	part, err := mr.NextPart()
	if err == nil && part.FormName() == "meta" {
		err = json.NewDecoder(io.LimitReader(part, runs.MetaAllowance)).Decode(&meta)
	} else if err == nil {
		err = errRunMalformed
	}
	if err != nil {
		jsonError(w, http.StatusBadRequest, runMalformedMsg)
		return
	}
	if msg := runMetaRefusal(meta); msg != "" {
		jsonError(w, http.StatusBadRequest, msg)
		return
	}
	if rec.ImportUncommitted() {
		jsonError(w, http.StatusConflict, fmt.Sprintf("%s is an import that is not committed yet. finish or abort the import first", host))
		return
	}
	files, err := spoolRunFiles(mr, meta.Files)
	defer func() {
		for _, f := range files {
			os.Remove(f.path)
		}
	}()
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		jsonError(w, http.StatusRequestEntityTooLarge, "the files come to more than 64 MB")
		return
	case err != nil:
		jsonError(w, http.StatusBadRequest, runMalformedMsg)
		return
	}
	id, err := runs.NewID(rand.Reader)
	if err != nil {
		jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		return
	}
	inc, err := hostclaim.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		return
	}
	now := time.Now().UTC()
	req := runs.Request{Schema: 1, ID: id, Account: acct.Sqid, App: app, Host: host, Incarnation: inc,
		Argv: meta.Argv, TimeoutS: meta.TimeoutS, By: actor, RequestedAt: now}
	for _, f := range files {
		req.Files = append(req.Files, f.File)
	}
	if err := s.writeRunObjects(ctx, req, files); err != nil {
		log.Printf("console: api run %s/%s/%s: write %s: %v", acct.Sqid, app, host, id, err)
		_ = runs.DeleteRun(context.WithoutCancel(ctx), s.cfg.Releases, acct.Sqid, app, id)
		jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		return
	}
	got, err := provision.SetRecordRun(ctx, s.cfg.Releases, acct.Sqid, app, host,
		provision.RunAdmit(provision.RunAdmission{ID: id, By: actor, Deadline: now.Add(runs.PickupWindow)}))
	if err != nil {
		_ = runs.DeleteRun(context.WithoutCancel(ctx), s.cfg.Releases, acct.Sqid, app, id)
		var open *provision.RunOpenError
		switch {
		case errors.As(err, &open):
			jsonError(w, http.StatusConflict, fmt.Sprintf("%s already has a run open: %s, started by %s", host, open.Run.ID, open.Run.By))
		case errors.Is(err, provision.ErrRunMoving):
			jsonError(w, http.StatusConflict, fmt.Sprintf("%s is moving. run the command once the move has finished", host))
		case errors.Is(err, provision.ErrRunImport):
			jsonError(w, http.StatusConflict, fmt.Sprintf("%s is an import that is not committed yet. finish or abort the import first", host))
		case errors.Is(err, os.ErrNotExist):
			jsonError(w, http.StatusNotFound, notInstance)
		default:
			log.Printf("console: api run %s/%s/%s: admit %s: %v", acct.Sqid, app, host, id, err)
			jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		}
		return
	}
	s.bumpSerial(ctx)
	s.auditActivity(acct, app, actor, Activity{Action: "run-start", TargetType: "instance", Target: host,
		Detail: runStartDetail(req, s.runVersion(ctx, acct.Sqid, app, rec.Channel))})
	writeJSON(w, http.StatusAccepted, runs.Created{ID: id, Host: host, State: got.ActiveRun.State})
}

// writeRunObjects writes request.json first (the orphan sweep ages a run
// directory by it, Task 5), then the files. The record CAS comes after
// both, so no box ever sees a run whose objects are partial.
func (s *Server) writeRunObjects(ctx context.Context, req runs.Request, files []spooled) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if _, err := s.cfg.Releases.Put(ctx, runs.RequestKey(req.Account, req.App, req.ID), body, ""); err != nil {
		return err
	}
	for _, f := range files {
		fh, err := os.Open(f.path)
		if err != nil {
			return err
		}
		_, err = release.PutObjectFrom(ctx, s.cfg.Releases, runs.InputKey(req.Account, req.App, req.ID, f.Name), fh, f.Size, "")
		fh.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// runVersion is the release the instance's channel serves, "" when it
// cannot be read: the audit row's version is a record, not a gate.
func (s *Server) runVersion(ctx context.Context, sqid, app, channel string) string {
	ptr, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app, channel)
	if err != nil || ptr == nil {
		return ""
	}
	return ptr.Version
}

// runStartDetail is the run-start row's detail (run spec §6): the run id,
// argv, the file names and sizes and the version, as JSON. Output never
// goes in the audit log; argv does, and the docs say so.
func runStartDetail(req runs.Request, version string) string {
	type file struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	d := struct {
		ID      string   `json:"id"`
		Argv    []string `json:"argv"`
		Files   []file   `json:"files"`
		Version string   `json:"version"`
	}{ID: req.ID, Argv: req.Argv, Version: version}
	for _, f := range req.Files {
		d.Files = append(d.Files, file{f.Name, f.Size})
	}
	raw, _ := json.Marshal(d)
	return string(raw)
}
```

`runCopyBuilt` gains `"RUN-C15", "RUN-C16", "RUN-C17", "RUN-C18", "RUN-C19", "RUN-C20", "RUN-C21", "RUN-C23", "RUN-C24", "RUN-C25", "RUN-C26", "RUN-C27", "RUN-C28", "RUN-C29", "RUN-C30", "RUN-C31", "RUN-C32", "RUN-C33", "RUN-C34", "RUN-C35", "RUN-C42"`.

- [ ] **Step 4: Run to verify they pass**

Run: `nice -n 10 go test ./internal/console/ -run 'TestAPIRunCreate|TestEveryCLIDoorNamesItsRoles|TestClaimConsoleMutationInvariant' -count=1 && nice -n 10 go test . -run TestRunBuilt -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/apiruns.go internal/console/apiruns_test.go internal/console/authcli.go internal/console/svcroutes_test.go internal/console/claim_invariant_fixtures_test.go internal/console/claim_invariant_test.go approved_run_copy_test.go
git commit -m "console: the carlos run create door, refusals in spec order (run spec §5.1, §6)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 4: Follow, cancel, expire, ack, and the run-end row

**Files:**
- Create: `internal/console/apirunsfollow.go`, `internal/console/apirunsfollow_test.go`
- Modify: `internal/console/authcli.go` (four routes after the create), `internal/console/svcroutes_test.go` (`closedDoors`), `internal/console/claim_invariant_fixtures_test.go` (four refused fixtures)

**Interfaces:**
- Consumes: Task 3's gate pieces, `s.cli.runs`, `runs.ReadRequest`, `runs.ReadResult`, `runs.ListChunks`, `runs.ParseChunkKey`, `runs.DeleteRun`, `provision.RunCancelTransition`, `provision.RunExpire`, `provision.RunClear`.
- Produces:
  - `GET …/runs/{id}?after=<seq>` → `runs.Page` (at most `PageChunks` chunks and `PageBytes` of output; `More` when cut short). The result is read before the chunks are listed.
  - `POST …/runs/{id}/cancel` → `runs.StateAnswer{"cancelled"|"cancel"}`; terminal → 409 RUN-C41.
  - `POST …/runs/{id}/expire` → `runs.StateAnswer{"expired"}`; picked or cancel → 409 RUN-C40; terminal → 409 RUN-C41.
  - `POST …/runs/{id}/ack` with `runs.Ack` → `runs.StateAnswer{"acknowledged"}`; no result → 409 RUN-C38; wrong `last_seq` → 409 RUN-C39. Deletes `runs/<id>/` and clears the record's run when the record still names it in a terminal state.
  - `func (s *Server) auditRunEnd(ctx context.Context, acct *Account, app, host, id, outcome string, res *runs.Result)`: writes `run-end` once per run, decided by a create-only `runs/<id>/audited`. `outcome` is `result`, `cancelled`, `expired` or `lost`.
  - `func (s *Server) runGate(w, r) (runCall, bool)`: the shared gate (person, member, host-claim refusal, the `runs` budget, a valid id) for the four routes.

- [ ] **Step 1: Write the failing tests**

`internal/console/apirunsfollow_test.go`:

```go
package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

// startRun admits one run through the door and returns its id.
func (fx *runFx) startRun(t *testing.T) string {
	t.Helper()
	status, body := postRun(t, fx.runsURL(runTestHost), fx.member, okMeta(), nil)
	if status != http.StatusAccepted {
		t.Fatalf("create: %d %s", status, body)
	}
	var c runs.Created
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func (fx *runFx) transition(t *testing.T, mut func(*provision.Record) error) {
	t.Helper()
	if _, err := provision.SetRecordRun(context.Background(), fx.rel, release.OpsAccount, "titogo", runTestHost, mut); err != nil {
		t.Fatal(err)
	}
}

func (fx *runFx) chunk(t *testing.T, id string, seq int64, stream, data string) {
	t.Helper()
	if _, err := fx.rel.Put(context.Background(), runs.ChunkKey(release.OpsAccount, "titogo", id, seq, stream), []byte(data), ""); err != nil {
		t.Fatal(err)
	}
}

func (fx *runFx) page(t *testing.T, id string, after int64) runs.Page {
	t.Helper()
	status, _, body := rawReq(t, http.MethodGet, fmt.Sprintf("%s/%s?after=%d", fx.runsURL(runTestHost), id, after), fx.member, "")
	if status != http.StatusOK {
		t.Fatalf("GET page: %d %s", status, body)
	}
	var p runs.Page
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func (fx *runFx) post(t *testing.T, id, verb, body string) (int, string) {
	t.Helper()
	status, _, out := rawReq(t, http.MethodPost, fx.runsURL(runTestHost)+"/"+id+"/"+verb, fx.member, body)
	return status, out
}

func TestAPIRunGetPagesChunksAndTheResult(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	fx.chunk(t, id, 1, runs.StreamOut, "hello ")
	fx.chunk(t, id, 2, runs.StreamErr, "warn")
	fx.chunk(t, id, 3, runs.StreamOut, "world")
	p := fx.page(t, id, 0)
	if p.State != provision.RunPicked || len(p.Chunks) != 3 || p.Result != nil || string(p.Chunks[1].Data) != "warn" || p.Chunks[1].Stream != runs.StreamErr {
		t.Fatalf("page %+v", p)
	}
	if p := fx.page(t, id, 2); len(p.Chunks) != 1 || p.Chunks[0].Seq != 3 {
		t.Fatalf("after 2: %+v", p)
	}
}

func TestAPIRunGetPagesSeveralPagesAfterTheResult(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	for seq := int64(1); seq <= 3*runs.PageChunks; seq++ {
		fx.chunk(t, id, seq, runs.StreamOut, "x")
	}
	if err := runs.WriteResult(context.Background(), fx.rel, release.OpsAccount, "titogo", id, runs.Result{Exit: 0, LastSeq: 3 * runs.PageChunks}); err != nil {
		t.Fatal(err)
	}
	var after int64
	pages := 0
	for {
		p := fx.page(t, id, after)
		pages++
		for _, c := range p.Chunks {
			if c.Seq != after+1 {
				t.Fatalf("seq %d after %d", c.Seq, after)
			}
			after = c.Seq
		}
		if p.Result == nil {
			t.Fatal("every page must carry the result once it exists")
		}
		if !p.More {
			break
		}
	}
	if after != 3*runs.PageChunks || pages != 3 {
		t.Fatalf("read to %d in %d pages", after, pages)
	}
}

func TestAPIRunGetReadsTheResultBeforeTheChunks(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	fx.chunk(t, id, 1, runs.StreamOut, "a")
	// The box writes the last chunk, then the result. A store that shows
	// the result to the console's read must also show every chunk to the
	// listing after it.
	order := []string{}
	fx.srv.cfg.Releases = &orderedStore{Store: fx.rel, seen: &order}
	fx.page(t, id, 0)
	result, list := -1, -1
	for i, call := range order {
		if result < 0 && strings.HasSuffix(call, "/result.json") {
			result = i
		}
		if list < 0 && strings.HasPrefix(call, "list ") && strings.HasSuffix(call, "/out/") {
			list = i
		}
	}
	if result < 0 || list < 0 || result > list {
		t.Fatalf("store calls %q: the result must be read before the chunks are listed", order)
	}
}

// orderedStore records Get and List calls in order.
type orderedStore struct {
	release.Store
	seen *[]string
}

func (o *orderedStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	*o.seen = append(*o.seen, "get "+key)
	return o.Store.Get(ctx, key)
}
func (o *orderedStore) List(ctx context.Context, prefix string) ([]string, error) {
	*o.seen = append(*o.seen, "list "+prefix)
	return o.Store.List(ctx, prefix)
}

func TestAPIRunAckChecksLastSeqThenCleansUp(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	if status, body := fx.post(t, id, "ack", `{"last_seq":0}`); status != http.StatusConflict || errorOf(t, body) != "run "+id+" has not finished yet" {
		t.Fatalf("ack before the result: %d %s", status, body)
	}
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	fx.chunk(t, id, 1, runs.StreamOut, "a")
	if err := runs.WriteResult(context.Background(), fx.rel, release.OpsAccount, "titogo", id, runs.Result{Exit: 0, LastSeq: 1}); err != nil {
		t.Fatal(err)
	}
	fx.transition(t, provision.RunFinish(id))
	if status, body := fx.post(t, id, "ack", `{"last_seq":0}`); status != http.StatusConflict || errorOf(t, body) != "run "+id+" ended at chunk 1, not 0" {
		t.Fatalf("wrong last_seq: %d %s", status, body)
	}
	if left, _ := fx.rel.List(context.Background(), runs.Prefix(release.OpsAccount, "titogo", id)); len(left) == 0 {
		t.Fatal("a refused ack deleted the run")
	}
	if status, body := fx.post(t, id, "ack", `{"last_seq":1}`); status != http.StatusOK {
		t.Fatalf("ack: %d %s", status, body)
	}
	if left, _ := fx.rel.List(context.Background(), runs.Prefix(release.OpsAccount, "titogo", id)); len(left) != 0 {
		t.Fatalf("ack left %q", left)
	}
	if rec, _ := provision.GetRecord(context.Background(), fx.rel, release.OpsAccount, "titogo", runTestHost); rec.ActiveRun != nil {
		t.Fatalf("ack left the run on the record: %+v", rec.ActiveRun)
	}
}

func TestAPIRunCancelBeforeAndAfterPickup(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	if status, body := fx.post(t, id, "cancel", ""); status != http.StatusOK || !strings.Contains(body, `"cancelled"`) {
		t.Fatalf("queued cancel: %d %s", status, body)
	}
	if status, body := fx.post(t, id, "cancel", ""); status != http.StatusConflict || errorOf(t, body) != "run "+id+" has already ended" {
		t.Fatalf("cancel a cancelled run: %d %s", status, body)
	}
	id2 := fx.startRun(t)
	fx.transition(t, provision.RunPick(id2, "box-1", "boot-1", time.Now().Add(time.Hour)))
	if status, body := fx.post(t, id2, "cancel", ""); status != http.StatusOK || !strings.Contains(body, `"cancel"`) {
		t.Fatalf("picked cancel: %d %s", status, body)
	}
	events, _ := fx.st.Events(OpsAccountID, "titogo", 20)
	ends := 0
	for _, e := range events {
		if e.Action == "run-end" && strings.Contains(e.Detail, id) && strings.Contains(e.Detail, `"cancelled"`) {
			ends++
		}
	}
	if ends != 1 {
		t.Errorf("a run cancelled before pickup must write one run-end row, got %d", ends)
	}
}

func TestAPIRunExpireRacesAPickup(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	if status, body := fx.post(t, id, "expire", ""); status != http.StatusOK || !strings.Contains(body, `"expired"`) {
		t.Fatalf("expire: %d %s", status, body)
	}
	id2 := fx.startRun(t)
	fx.transition(t, provision.RunPick(id2, "box-1", "boot-1", time.Now().Add(time.Hour)))
	if status, body := fx.post(t, id2, "expire", ""); status != http.StatusConflict || errorOf(t, body) != "run "+id2+" has already started" {
		t.Fatalf("expire after pickup: %d %s", status, body)
	}
}

func TestAPIRunRoutesNameAMissingRun(t *testing.T) {
	fx := runFixture(t)
	missing := "run_bbbbbbbbbbbbbbbbbbbbbbbbbb"
	status, _, body := rawReq(t, http.MethodGet, fx.runsURL(runTestHost)+"/"+missing, fx.member, "")
	if status != http.StatusNotFound || errorOf(t, body) != runTestHost+" has no run "+missing {
		t.Fatalf("GET: %d %s", status, body)
	}
	for _, verb := range []string{"cancel", "expire", "ack"} {
		if status, body := fx.post(t, missing, verb, `{"last_seq":0}`); status != http.StatusNotFound || errorOf(t, body) != runTestHost+" has no run "+missing {
			t.Errorf("%s: %d %s", verb, status, body)
		}
	}
}

func TestAPIRunGetWritesRunEndOnce(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	if err := runs.WriteResult(context.Background(), fx.rel, release.OpsAccount, "titogo", id, runs.Result{Exit: 7, Box: "box-1"}); err != nil {
		t.Fatal(err)
	}
	fx.page(t, id, 0)
	fx.page(t, id, 0)
	events, _ := fx.st.Events(OpsAccountID, "titogo", 20)
	n := 0
	for _, e := range events {
		if e.Action == "run-end" && strings.Contains(e.Detail, id) {
			n++
			if !strings.Contains(e.Detail, `"exit":7`) || e.Address != "alice@keymail.dev" {
				t.Errorf("run-end %+v", e)
			}
		}
	}
	if n != 1 {
		t.Fatalf("run-end rows %d, want 1", n)
	}
}
```

Add the four routes to `closedDoors` beside the create (same comment), and four refused fixtures to `claim_invariant_fixtures_test.go` shaped as Task 3's, for `GET …/runs/{id}` (path `/api/cli/apps/bab/titogo/instances/acme.go.tito.io/runs/run_aaaaaaaaaaaaaaaaaaaaaaaaaa`, method GET, body `""`), and the `cancel`, `expire` and `ack` POSTs (body `{}`).

- [ ] **Step 2: Run to verify they fail**

Run: `nice -n 10 go test ./internal/console/ -run 'TestAPIRun' -count=1`
Expected: FAIL, 404 from the mux for the GET route.

- [ ] **Step 3: Implement**

Routes, after the create:

```go
	s.cliRoute("GET /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}", svcrole.Set{}, s.handleAPIRunGet)
	s.cliRoute("POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/cancel", svcrole.Set{}, s.handleAPIRunCancel)
	s.cliRoute("POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/expire", svcrole.Set{}, s.handleAPIRunExpire)
	s.cliRoute("POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/ack", svcrole.Set{}, s.handleAPIRunAck)
```

`internal/console/apirunsfollow.go`:

```go
package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/runs"
)

const runReadFailedMsg = "could not read the run. try again"

// runCall is one follow route's resolved request.
type runCall struct {
	actor string
	acct  *Account
	app   string
	host  string
	id    string
}

func noRunMsg(host, id string) string { return fmt.Sprintf("%s has no run %s", host, id) }

// runGate is the four follow routes' shared gate, in the create door's
// order: a person, a member (the byte-identical 404), the host-claim
// refusal, the runs budget, then a run id of the right shape.
func (s *Server) runGate(w http.ResponseWriter, r *http.Request) (runCall, bool) {
	if p, ok := principalFrom(r.Context()); !ok || p.Kind != PrincipalUser {
		http.NotFound(w, r)
		return runCall{}, false
	}
	actor, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return runCall{}, false
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimRunUnsupportedMsg)
		return runCall{}, false
	}
	if !s.cli.runs.allow(hashToken(bearer(r)), time.Now()) {
		jsonError(w, http.StatusTooManyRequests, runTooManyMsg)
		return runCall{}, false
	}
	c := runCall{actor: actor, acct: acct, app: app, host: r.PathValue("host"), id: r.PathValue("id")}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, runReadFailedMsg)
		return runCall{}, false
	}
	if !provision.ValidHostShape(c.host) || !runs.ValidID(c.id) {
		jsonError(w, http.StatusNotFound, noRunMsg(c.host, c.id))
		return runCall{}, false
	}
	return c, true
}

// runOf is the record's run when it is c.id, nil otherwise (the record is
// gone, or names another run). A read failure is an error.
func (s *Server) runOf(ctx context.Context, c runCall) (*provision.RunState, error) {
	rec, err := provision.GetRecord(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.host)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if rec.ActiveRun != nil && rec.ActiveRun.ID == c.id {
		return rec.ActiveRun, nil
	}
	return nil, nil
}

// handleAPIRunGet is GET …/runs/{id}?after=<seq> (run spec §5.6). It reads
// result.json BEFORE it lists chunks: the box writes the result only after
// every chunk is durable, so a page that carries the result also carries
// (or pages on to) every chunk up to its last_seq.
func (s *Server) handleAPIRunGet(w http.ResponseWriter, r *http.Request) {
	c, ok := s.runGate(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if r.URL.Query().Get("after") == "" {
		after, err = 0, nil
	}
	if err != nil || after < 0 {
		jsonError(w, http.StatusBadRequest, runMalformedMsg)
		return
	}
	run, err := s.runOf(ctx, c)
	if err != nil {
		jsonError(w, http.StatusBadGateway, runReadFailedMsg)
		return
	}
	if run == nil {
		if _, err := runs.ReadRequest(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.id); err != nil {
			jsonError(w, http.StatusNotFound, noRunMsg(c.host, c.id))
			return
		}
	}
	res, err := runs.ReadResult(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.id)
	if err != nil {
		jsonError(w, http.StatusBadGateway, runReadFailedMsg)
		return
	}
	keys, err := runs.ListChunks(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.id, after, runs.PageChunks+1)
	if err != nil {
		jsonError(w, http.StatusBadGateway, runReadFailedMsg)
		return
	}
	p := runs.Page{ID: c.id, Result: res, Chunks: []runs.Chunk{}}
	if run != nil {
		p.State = run.State
	}
	out := runs.OutPrefix(c.acct.Sqid, c.app, c.id)
	size := 0
	for i, k := range keys {
		if i == runs.PageChunks {
			p.More = true
			break
		}
		seq, stream, ok := runs.ParseChunkKey(k, out)
		if !ok {
			continue
		}
		raw, _, err := s.cfg.Releases.Get(ctx, k)
		if err != nil {
			jsonError(w, http.StatusBadGateway, runReadFailedMsg)
			return
		}
		if size+len(raw) > runs.PageBytes && len(p.Chunks) > 0 {
			p.More = true
			break
		}
		size += len(raw)
		p.Chunks = append(p.Chunks, runs.Chunk{Seq: seq, Stream: stream, Data: raw})
	}
	if res != nil {
		s.auditRunEnd(ctx, c.acct, c.app, c.host, c.id, "result", res)
	}
	writeJSON(w, http.StatusOK, p)
}

// handleAPIRunCancel is POST …/runs/{id}/cancel (run spec §5.7): queued
// becomes cancelled (terminal; the run-end row is written now), picked
// becomes cancel and the serial is bumped so the owning box hears it.
func (s *Server) handleAPIRunCancel(w http.ResponseWriter, r *http.Request) {
	c, ok := s.runGate(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	got, err := provision.SetRecordRun(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.host, provision.RunCancelTransition(c.id))
	if err != nil {
		s.runTransitionRefused(w, ctx, c, err)
		return
	}
	switch got.ActiveRun.State {
	case provision.RunCancelled:
		s.auditRunEnd(ctx, c.acct, c.app, c.host, c.id, "cancelled", nil)
	case provision.RunCancel:
		s.bumpSerial(ctx)
	}
	writeJSON(w, http.StatusOK, runs.StateAnswer{State: got.ActiveRun.State})
}

// handleAPIRunExpire is POST …/runs/{id}/expire (run spec §5.2): the CLI's
// "not picked up". A pickup that landed first wins.
func (s *Server) handleAPIRunExpire(w http.ResponseWriter, r *http.Request) {
	c, ok := s.runGate(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	got, err := provision.SetRecordRun(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.host, provision.RunExpire(c.id))
	if err != nil {
		s.runTransitionRefused(w, ctx, c, err)
		return
	}
	s.auditRunEnd(ctx, c.acct, c.app, c.host, c.id, "expired", nil)
	writeJSON(w, http.StatusOK, runs.StateAnswer{State: got.ActiveRun.State})
}

// runTransitionRefused names why a cancel or expire did not apply, from a
// fresh read of the record.
func (s *Server) runTransitionRefused(w http.ResponseWriter, ctx context.Context, c runCall, err error) {
	if !errors.Is(err, provision.ErrRunConflict) && !errors.Is(err, os.ErrNotExist) {
		log.Printf("console: api run %s/%s/%s %s: %v", c.acct.Sqid, c.app, c.host, c.id, err)
		jsonError(w, http.StatusBadGateway, runRecordFailedMsg)
		return
	}
	run, rerr := s.runOf(ctx, c)
	switch {
	case rerr != nil:
		jsonError(w, http.StatusBadGateway, runReadFailedMsg)
	case run == nil:
		jsonError(w, http.StatusNotFound, noRunMsg(c.host, c.id))
	case run.Open():
		jsonError(w, http.StatusConflict, fmt.Sprintf("run %s has already started", c.id))
	default:
		jsonError(w, http.StatusConflict, fmt.Sprintf("run %s has already ended", c.id))
	}
}

// handleAPIRunAck is POST …/runs/{id}/ack (run spec §5.6, §5.8, codex 5):
// refused unless the result exists and last_seq is the result's. Then the
// run's objects are deleted and the record's run is cleared, but only if
// the record still names this run in a terminal state.
func (s *Server) handleAPIRunAck(w http.ResponseWriter, r *http.Request) {
	c, ok := s.runGate(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var ack runs.Ack
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&ack); err != nil {
		jsonError(w, http.StatusBadRequest, runMalformedMsg)
		return
	}
	if _, err := runs.ReadRequest(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.id); errors.Is(err, os.ErrNotExist) {
		jsonError(w, http.StatusNotFound, noRunMsg(c.host, c.id))
		return
	}
	res, err := runs.ReadResult(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.id)
	switch {
	case err != nil:
		jsonError(w, http.StatusBadGateway, runReadFailedMsg)
		return
	case res == nil:
		jsonError(w, http.StatusConflict, fmt.Sprintf("run %s has not finished yet", c.id))
		return
	case res.LastSeq != ack.LastSeq:
		jsonError(w, http.StatusConflict, fmt.Sprintf("run %s ended at chunk %d, not %d", c.id, res.LastSeq, ack.LastSeq))
		return
	}
	s.auditRunEnd(ctx, c.acct, c.app, c.host, c.id, "result", res)
	if err := runs.DeleteRun(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.id); err != nil {
		log.Printf("console: api run %s/%s/%s %s: delete after ack: %v", c.acct.Sqid, c.app, c.host, c.id, err)
	}
	if _, err := provision.SetRecordRun(ctx, s.cfg.Releases, c.acct.Sqid, c.app, c.host, provision.RunClear(c.id)); err != nil &&
		!errors.Is(err, provision.ErrRunConflict) && !errors.Is(err, os.ErrNotExist) {
		log.Printf("console: api run %s/%s/%s %s: clear after ack: %v", c.acct.Sqid, c.app, c.host, c.id, err)
	}
	writeJSON(w, http.StatusOK, runs.StateAnswer{State: "acknowledged"})
}

// auditRunEnd writes the run-end row exactly once per run (run spec §6):
// whoever creates runs/<id>/audited first writes it, from the CLI's poll,
// a cancel, an expiry or the sweep. The actor is the run's caller.
func (s *Server) auditRunEnd(ctx context.Context, acct *Account, app, host, id, outcome string, res *runs.Result) {
	if _, err := s.cfg.Releases.Put(ctx, runs.AuditedKey(acct.Sqid, app, id), []byte(outcome), ""); err != nil {
		return // written already, or the bucket refused: either way not twice
	}
	by := ""
	if req, err := runs.ReadRequest(ctx, s.cfg.Releases, acct.Sqid, app, id); err == nil {
		by = req.By
	}
	d := struct {
		ID      string       `json:"id"`
		Outcome string       `json:"outcome"`
		Result  *runs.Result `json:"result,omitempty"`
	}{id, outcome, res}
	raw, _ := json.Marshal(d)
	s.auditActivity(acct, app, by, Activity{Action: "run-end", TargetType: "instance", Target: host, Detail: string(raw)})
}
```

`runCopyBuilt` gains `"RUN-C36", "RUN-C37", "RUN-C38", "RUN-C39", "RUN-C40", "RUN-C41"`.

- [ ] **Step 4: Run to verify they pass**

Run: `nice -n 10 go test ./internal/console/ -run 'TestAPIRun|TestEveryCLIDoorNamesItsRoles|TestClaimConsoleMutationInvariant' -count=1 && nice -n 10 go test . -run TestRunBuilt -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/apirunsfollow.go internal/console/apirunsfollow_test.go internal/console/authcli.go internal/console/svcroutes_test.go internal/console/claim_invariant_fixtures_test.go approved_run_copy_test.go
git commit -m "console: follow, cancel, expire and ack a run; run-end once (run spec §5.6, §5.7, §6, codex 5)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 5: The run sweep

**Files:**
- Create: `internal/console/runsweep.go`, `internal/console/runsweep_test.go`
- Modify: `internal/console/claim_workers.go:7-22` (`"StartRunSweep": s.StartRunSweep`), `cmd/console/main.go` (one `go srv.RunClaimWorker(context.Background(), "StartRunSweep")` beside `StartExpiryPass` at about `:448`), `internal/console/claim_invariant_fixtures_test.go` (`"worker StartRunSweep": claimRead(...)`), `internal/console/claim_invariant_probes_worker_test.go` (`claimWorkerProbes`)

**Interfaces:**
- Consumes: `provision.ListAllRecords(ctx, s) ([]Record, error)` (`reconcile.go:1732`), `s.store.AccountBySqid(sqid) (*Account, error)`, `provision.RunExpire`, `provision.RunFinish`, `provision.RunClear`, `runs.WriteResult`, `runs.DeleteRun`, `runs.ReadRequest`, `runs.ReadResult`, `s.auditRunEnd`, `Store.ListDirs`.
- Produces: `func (s *Server) StartRunSweep(ctx context.Context)` (every 30 s); `func (s *Server) runSweep(ctx context.Context, now time.Time)`, which for every record's run:
  - queued and past its pickup deadline: CAS to `expired`, `run-end` `expired` (losing to a pickup changes nothing);
  - picked or cancel and an hour past its deadline: `result.json` with `InterruptedLost` (create-only, so a box's own result wins), CAS to `done`, `run-end` `lost`;
  - terminal: when its result ended (or, without a result, its deadline passed) more than 24 hours ago, delete its objects and clear it;
  - and, for every app with records, every `runs/<id>/` no record names whose `request.json` is more than 24 hours old: delete it.
  - On a host-claim console it logs one line and returns.

- [ ] **Step 1: Write the failing tests**

`internal/console/runsweep_test.go`:

```go
package console

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

func (fx *runFx) record(t *testing.T) *provision.Record {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.rel, release.OpsAccount, "titogo", runTestHost)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestRunSweepExpiresAQueuedRunWhoseCallerLeft(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.srv.runSweep(context.Background(), time.Now().Add(30*time.Second))
	if r := fx.record(t).ActiveRun; r.State != provision.RunQueued {
		t.Fatalf("expired before its deadline: %+v", r)
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(2*time.Minute))
	if r := fx.record(t).ActiveRun; r.State != provision.RunExpired {
		t.Fatalf("not expired 60 s past the request (codex R3-3): %+v", r)
	}
	events, _ := fx.st.Events(OpsAccountID, "titogo", 20)
	found := false
	for _, e := range events {
		found = found || (e.Action == "run-end" && strings.Contains(e.Detail, id) && strings.Contains(e.Detail, `"expired"`))
	}
	if !found {
		t.Error("no run-end expired row")
	}
	if fx.startRun(t) == "" {
		t.Fatal("an expired run blocked the next")
	}
}

func TestRunSweepExpiryLosesToALatePickup(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	fx.srv.runSweep(context.Background(), time.Now().Add(2*time.Minute))
	if r := fx.record(t).ActiveRun; r.State != provision.RunPicked {
		t.Fatalf("the sweep overrode a pickup: %+v", r)
	}
}

func TestRunSweepMarksALostRunDone(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Minute)))
	fx.srv.runSweep(context.Background(), time.Now().Add(30*time.Minute))
	if r := fx.record(t).ActiveRun; r.State != provision.RunPicked {
		t.Fatalf("lost before an hour past its deadline: %+v", r)
	}
	fx.srv.runSweep(context.Background(), time.Now().Add(2*time.Hour))
	if r := fx.record(t).ActiveRun; r.State != provision.RunDone {
		t.Fatalf("lost run not done: %+v", r)
	}
	res, err := runs.ReadResult(context.Background(), fx.rel, release.OpsAccount, "titogo", id)
	if err != nil || res == nil || res.Interrupted != runs.InterruptedLost {
		t.Fatalf("lost result %+v, %v", res, err)
	}
}

func TestRunSweepClearsTerminalRunsAfterADay(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	fx.transition(t, provision.RunPick(id, "box-1", "boot-1", time.Now().Add(time.Hour)))
	ended := time.Now()
	if err := runs.WriteResult(context.Background(), fx.rel, release.OpsAccount, "titogo", id, runs.Result{Ended: ended}); err != nil {
		t.Fatal(err)
	}
	fx.transition(t, provision.RunFinish(id))
	fx.srv.runSweep(context.Background(), ended.Add(23*time.Hour))
	if fx.record(t).ActiveRun == nil {
		t.Fatal("cleared before 24 hours")
	}
	fx.srv.runSweep(context.Background(), ended.Add(25*time.Hour))
	if r := fx.record(t).ActiveRun; r != nil {
		t.Fatalf("not cleared after 24 hours: %+v", r)
	}
	if left, _ := fx.rel.List(context.Background(), runs.Prefix(release.OpsAccount, "titogo", id)); len(left) != 0 {
		t.Fatalf("objects left %q", left)
	}
}

func TestRunSweepDeletesOrphanRunDirectories(t *testing.T) {
	fx := runFixture(t)
	ctx := context.Background()
	old := runs.Request{Schema: 1, ID: "run_cccccccccccccccccccccccccc", Account: release.OpsAccount, App: "titogo", Host: runTestHost, RequestedAt: time.Now().Add(-25 * time.Hour)}
	putJSON := func(key string, v any) {
		raw, _ := json.Marshal(v)
		if _, err := fx.rel.Put(ctx, key, raw, ""); err != nil {
			t.Fatal(err)
		}
	}
	putJSON(runs.RequestKey(old.Account, old.App, old.ID), old)
	young := old
	young.ID, young.RequestedAt = "run_dddddddddddddddddddddddddd", time.Now()
	putJSON(runs.RequestKey(young.Account, young.App, young.ID), young)
	fx.srv.runSweep(ctx, time.Now())
	if left, _ := fx.rel.List(ctx, runs.Prefix(old.Account, old.App, old.ID)); len(left) != 0 {
		t.Errorf("a day-old orphan survived: %q", left)
	}
	if left, _ := fx.rel.List(ctx, runs.Prefix(young.Account, young.App, young.ID)); len(left) == 0 {
		t.Error("a fresh orphan (a create in flight) was deleted")
	}
}
```

Fixture and probe: in `claim_invariant_fixtures_test.go`, beside the other worker reads:

```go
	"worker StartRunSweep": claimRead("off on a host-claim console, where every run route refuses: it logs that and writes nothing"),
```

in `claimWorkerProbes`:

```go
	"worker StartRunSweep": claimLogWorkerProbe("StartRunSweep", nil, "run sweep", "host-claim console"),
```

- [ ] **Step 2: Run to verify they fail**

Run: `nice -n 10 go test ./internal/console/ -run 'TestRunSweep' -count=1`
Expected: FAIL, `fx.srv.runSweep undefined`.

- [ ] **Step 3: Implement**

`internal/console/runsweep.go`:

```go
package console

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/runs"
)

const runSweepInterval = 30 * time.Second

// StartRunSweep runs the run sweep every 30 seconds (run spec §5.8). The
// console has no deadline-sweep loop to join (index item 1), so this is a
// claim worker of its own, started from cmd/console like the others.
func (s *Server) StartRunSweep(ctx context.Context) {
	if s.cfg.HostClaim {
		log.Printf("console: run sweep: off on a host-claim console, where carlos run is refused")
		return
	}
	t := time.NewTicker(runSweepInterval)
	defer t.Stop()
	for {
		s.runSweep(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// runSweep is one pass. Every transition is a CAS on the record, so a box
// or a CLI that acts first wins and the sweep changes nothing.
func (s *Server) runSweep(ctx context.Context, now time.Time) {
	if s.cfg.Releases == nil {
		return
	}
	recs, err := provision.ListAllRecords(ctx, s.cfg.Releases)
	if err != nil {
		log.Printf("console: run sweep: list records: %v", err)
		return
	}
	named := map[string]bool{}
	apps := map[[2]string]bool{}
	for _, rec := range recs {
		apps[[2]string{rec.Account, rec.App}] = true
		r := rec.ActiveRun
		if r == nil {
			continue
		}
		named[runs.Prefix(rec.Account, rec.App, r.ID)] = true
		acct, err := s.store.AccountBySqid(rec.Account)
		if err != nil || acct == nil {
			continue
		}
		switch {
		case r.State == provision.RunQueued && now.After(r.Deadline):
			if _, err := provision.SetRecordRun(ctx, s.cfg.Releases, rec.Account, rec.App, rec.Host, provision.RunExpire(r.ID)); err == nil {
				s.auditRunEnd(ctx, acct, rec.App, rec.Host, r.ID, "expired", nil)
			}
		case (r.State == provision.RunPicked || r.State == provision.RunCancel) && now.After(r.Deadline.Add(runs.LostAfter)):
			lost := runs.Result{Interrupted: runs.InterruptedLost, Box: r.Box, Ended: now.UTC()}
			if last, err := runs.LastChunkSeq(ctx, s.cfg.Releases, rec.Account, rec.App, r.ID); err == nil {
				lost.LastSeq = last
			}
			if err := runs.WriteResult(ctx, s.cfg.Releases, rec.Account, rec.App, r.ID, lost); err != nil {
				log.Printf("console: run sweep: %s %s: lost result: %v", rec.Host, r.ID, err)
				continue
			}
			if _, err := provision.SetRecordRun(ctx, s.cfg.Releases, rec.Account, rec.App, rec.Host, provision.RunFinish(r.ID)); err == nil {
				res, _ := runs.ReadResult(ctx, s.cfg.Releases, rec.Account, rec.App, r.ID)
				s.auditRunEnd(ctx, acct, rec.App, rec.Host, r.ID, "lost", res)
			}
		case !r.Open():
			s.sweepTerminalRun(ctx, rec, *r, now)
		}
	}
	for app := range apps {
		s.sweepOrphanRuns(ctx, app[0], app[1], named, now)
	}
}

// sweepTerminalRun deletes a terminal run's objects and clears it once its
// result is a day old, or, with no result (cancelled or expired before
// pickup), once its deadline is.
func (s *Server) sweepTerminalRun(ctx context.Context, rec provision.Record, r provision.RunState, now time.Time) {
	ended := r.Deadline
	if res, err := runs.ReadResult(ctx, s.cfg.Releases, rec.Account, rec.App, r.ID); err != nil {
		return
	} else if res != nil && !res.Ended.IsZero() {
		ended = res.Ended
	}
	if now.Sub(ended) <= runs.KeepFor {
		return
	}
	if err := runs.DeleteRun(ctx, s.cfg.Releases, rec.Account, rec.App, r.ID); err != nil {
		log.Printf("console: run sweep: %s %s: delete: %v", rec.Host, r.ID, err)
		return
	}
	if _, err := provision.SetRecordRun(ctx, s.cfg.Releases, rec.Account, rec.App, rec.Host, provision.RunClear(r.ID)); err != nil &&
		!errors.Is(err, provision.ErrRunConflict) && !errors.Is(err, os.ErrNotExist) {
		log.Printf("console: run sweep: %s %s: clear: %v", rec.Host, r.ID, err)
	}
}

// sweepOrphanRuns deletes run directories no record names whose
// request.json is more than a day old: acknowledged runs whose delete was
// cut short, runs replaced by a later admission, admissions that lost
// their CAS, runs of deleted hosts. A directory without request.json is
// left alone: request.json is written first, so that is a create in
// flight or a delete in progress.
func (s *Server) sweepOrphanRuns(ctx context.Context, acct, app string, named map[string]bool, now time.Time) {
	dirs, err := s.cfg.Releases.ListDirs(ctx, runs.RunsPrefix(acct, app))
	if err != nil {
		return
	}
	for _, dir := range dirs {
		if named[dir] {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(dir, runs.RunsPrefix(acct, app)), "/")
		if !runs.ValidID(id) {
			continue
		}
		req, err := runs.ReadRequest(ctx, s.cfg.Releases, acct, app, id)
		if err != nil || now.Sub(req.RequestedAt) <= runs.KeepFor {
			continue
		}
		if err := runs.DeleteRun(ctx, s.cfg.Releases, acct, app, id); err != nil {
			log.Printf("console: run sweep: %s/%s %s: delete orphan: %v", acct, app, id, err)
		}
	}
}
```

`claim_workers.go`: `"StartRunSweep": s.StartRunSweep,` in the map. `cmd/console/main.go`, beside the `StartExpiryPass` line:

```go
	go srv.RunClaimWorker(context.Background(), "StartRunSweep")
```

- [ ] **Step 4: Run to verify they pass**

Run: `nice -n 10 go test ./internal/console/ -run 'TestRunSweep|TestClaimConsoleMutationInvariant|TestClaim' -count=1 && go vet ./cmd/console/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/runsweep.go internal/console/runsweep_test.go internal/console/claim_workers.go cmd/console/main.go internal/console/claim_invariant_fixtures_test.go internal/console/claim_invariant_probes_worker_test.go
git commit -m "console: the run sweep: expiry, lost runs, a day's retention, orphans (run spec §5.8, codex R3-3)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 6: The legacy move door names the open run

**Files:**
- Test: `internal/console/apirunsmove_test.go` (new)

**Interfaces:**
- Consumes: Task 1's `MoveRunOpenError` through `legacyHandleAPIInstanceMoveRequest` (`apiinstancemove.go:260`) → `moveTransition` (`:216`), which answers 409 with `err.Error()` for any `ErrMoveConflict`.
- Produces: no code. The test pins that the live move door refuses a move while a run is open, and that the Phase 1 door (switch on) refuses it too, with its recorded generic sentence (index item 11).

- [ ] **Step 1: Write the test**

`internal/console/apirunsmove_test.go`:

```go
package console

import (
	"net/http"
	"strings"
	"testing"
)

// A move request is refused while a run is open (run spec §5.1, codex 1).
// The legacy door, live while CARLOS_MOVES_PHASE1 is off, says RUN-C43.
// The target is armed with a staging bucket the way TestAPIInstanceMoveVerbs
// (apiinstancemove_test.go:27) arms it, so the only refusal left is the run.
func TestMoveDoorRefusesWhileARunIsOpen(t *testing.T) {
	fx := runFixture(t)
	id := fx.startRun(t)
	if _, err := fx.rel.Put(context.Background(), "control/edges/uk-box.json",
		[]byte(`{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","data_bucket":"data-uk","data_bucket_region":"eu-west-2","hosts":{}}`), ""); err != nil {
		t.Fatal(err)
	}
	u := fx.ts.URL + "/api/cli/apps/bab/titogo/instances/" + runTestHost + "/move"
	status, _, body := rawReq(t, http.MethodPost, u, fx.member, `{"region":"uk"}`)
	if status != http.StatusConflict || !strings.Contains(body, "a run is open on this instance: "+id+". wait for it to finish or cancel it, then move the instance") {
		t.Fatalf("legacy move: %d %s", status, body)
	}
	if _, err := provision.SetRecordRun(context.Background(), fx.rel, release.OpsAccount, "titogo", runTestHost, provision.RunExpire(id)); err != nil {
		t.Fatal(err)
	}
	if status, _, body := rawReq(t, http.MethodPost, u, fx.member, `{"region":"uk"}`); status != http.StatusAccepted {
		t.Fatalf("a move after the run ended: %d %s", status, body)
	}
}
```

Imports: `context`, `net/http`, `strings`, `testing`, `provision`, `release`.

- [ ] **Step 2: Run it**

Run: `nice -n 10 go test ./internal/console/ -run TestMoveDoorRefusesWhileARunIsOpen -count=1`
Expected: PASS (Task 1 made the transition refuse; the door already turns a move conflict into 409 with the error's text).

- [ ] **Step 3: Commit**

```bash
git add internal/console/apirunsmove_test.go
git commit -m "console: pin the move door's refusal while a run is open (run spec §5.1)

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 7: The plan's gate

- [ ] **Step 1: Run the gate**

```bash
export GOFLAGS=-buildvcs=false
go build ./... && go vet ./... && test -z "$(gofmt -l .)"
TMPDIR=/tmp/g nice -n 10 make test
GOOS=darwin go build ./... && GOOS=windows go build ./... && GOOS=linux GOARCH=arm64 go build ./...
nice -n 10 go test -race ./internal/provision/ ./internal/runs/ ./internal/console/ -run 'Run|Move' -count=1
```

Expected: every command exits 0 (prefix `GOCACHE=$TMPDIR/gocache` if the cache is read-only).

- [ ] **Step 2: Commit anything the gate changed**

`git status --short` is clean, or one `run: gofmt` commit with the trailer.

---

## Self-review notes

- Spec §5.1: refusals 1 to 9 in order (Task 3, `TestAPIRunCreateRefusesInOrder`); the request objects under `release.AppPrefix` (Task 2 keys, Task 3 writes); the record CAS (Task 1); the serial bump and `run-start` (Task 3); "one record, one CAS" for runs and moves (Task 1 both directions, Task 6 at the door). The import abort's refusal is the seeded plan's (index item 14), with `ErrRunOpen` ready for it.
- §5.2 "No pickup": the expire route (Task 4) and its race (`TestAPIRunExpireRacesAPickup`; the box side is Plan 3).
- §5.6: pages, the result before the chunks, the ack's `last_seq` (Task 4). §5.7: cancel both ways and the serial bump (Task 4). §5.8: the ack's cleanup (Task 4), the sweep's four rules (Task 5). §6: both rows, run-end exactly once (Task 4, Task 5). §8's console messages: all in the deck.
- Not here: §5.2's pickup and §5.5's output (Plan 3), the CLI (Plan 4).
