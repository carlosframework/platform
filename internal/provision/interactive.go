package provision

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// InteractiveState is the record's interactive-session marker (rootfs apps
// spec §5.10, C9): the one session open on the instance, the caller who
// opened it, the console process that admitted it and the time by which a
// box must pick it up. Only the Interactive* transitions below write it;
// ordinary writers carry it through unchanged.
type InteractiveState struct {
	ID       string    `json:"id"`
	By       string    `json:"by,omitempty"`
	Console  string    `json:"console"` // the admitting console process's boot id
	PickupBy time.Time `json:"pickup_by"`
}

// InteractiveAdmission is what the console decided for a new session.
type InteractiveAdmission struct {
	ID, By, Console string
	PickupBy        time.Time
	// Live reports whether an existing marker is a session this console
	// still holds. nil means every existing marker is live.
	Live func(InteractiveState) bool
}

var (
	// ErrInteractiveOpen: a session is open on the instance. An
	// InteractiveOpenError carries it.
	ErrInteractiveOpen = errors.New("provision: an interactive session is open on the instance")
	// ErrInteractiveConflict: the admission is malformed, or the record's
	// marker is not the session the transition names.
	ErrInteractiveConflict = errors.New("provision: interactive session state conflict")
)

// InteractiveOpenError is a refusal because State holds the instance.
type InteractiveOpenError struct{ State InteractiveState }

func (e *InteractiveOpenError) Error() string        { return ErrInteractiveOpen.Error() + ": " + e.State.ID }
func (e *InteractiveOpenError) Is(target error) bool { return target == ErrInteractiveOpen }

// SetRecordInteractive applies one session transition under the record's
// ETag, with updateRecord's one retry, as SetRecordRun does: the transition
// re-checks the marker on the fresh read, so a lost race refuses rather than
// overwrites. Under provision.WithLifetimes the read and the write go
// through the lifetime judge.
func SetRecordInteractive(ctx context.Context, s release.Store, acct, app, host string, mut func(*Record) error) (*Record, error) {
	return updateRecord(ctx, s, acct, app, host, mut)
}

// InteractiveAdmit sets the marker for a new session. In order: a malformed
// admission is ErrInteractiveConflict; a move in flight is ErrRunMoving; a
// live marker is *InteractiveOpenError; an uncommitted import is
// ErrRunImport. Otherwise the marker is set, replacing a dead one. An open
// run does not refuse a session.
func InteractiveAdmit(p InteractiveAdmission) func(*Record) error {
	return func(rec *Record) error {
		switch {
		case p.ID == "" || p.Console == "" || p.PickupBy.IsZero():
			return fmt.Errorf("%w: malformed admission", ErrInteractiveConflict)
		case rec.Move != nil:
			return ErrRunMoving
		case rec.Interactive != nil && (p.Live == nil || p.Live(*rec.Interactive)):
			return &InteractiveOpenError{State: *rec.Interactive}
		case rec.ImportUncommitted():
			return ErrRunImport
		}
		rec.Interactive = &InteractiveState{ID: p.ID, By: p.By, Console: p.Console, PickupBy: p.PickupBy.UTC()}
		return nil
	}
}

// InteractiveClear removes the marker when it names id, and is
// ErrInteractiveConflict otherwise (absent, or another session's).
func InteractiveClear(id string) func(*Record) error {
	return func(rec *Record) error {
		if id == "" || rec.Interactive == nil || rec.Interactive.ID != id {
			return ErrInteractiveConflict
		}
		rec.Interactive = nil
		return nil
	}
}
