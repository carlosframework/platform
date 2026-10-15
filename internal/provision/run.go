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
		case rec.ActiveRun != nil && rec.ActiveRun.ID == p.ID:
			// A terminal run's id is never reused: a box still retrying
			// RunPick for it would launch a run its caller cancelled or that
			// expired (codex R2-6).
			return fmt.Errorf("%w: run id already used", ErrRunConflict)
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
		if box == "" || boot == "" || deadline.IsZero() {
			// A zero deadline would make the run lost the moment it is picked.
			return fmt.Errorf("%w: malformed pick", ErrRunConflict)
		}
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
