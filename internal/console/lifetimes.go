package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// Instance lifetimes on a claims-off console (self-serve moves plan 1,
// Task 3): the per-hostname exclusion, the admission of an operation against
// the intents already pending for its hostname, and the one classification
// every lifetime step acts on.
//
// THE LOCK TABLE. Neither mutex is reentrant, and the order is always the
// account lock (where a door already holds one), then s.lockApp, then
// withHostname:
//
//   - createRecordWithLifetime (the create, seed and import doors) takes
//     s.lockApp then withHostname; createRecordWithLifetimeLocked assumes
//     both. Their lifetimes-off twin, createRecordMarked, takes the same
//     two in the same order (#447's regional recheck).
//   - the attach door takes s.lockApp before it enters its hostname
//     exclusion; attachFirstRouteLocked and rollbackAttachLocked assume
//     both. A claims-off detach admitted on runs its claim read, record
//     removal and claim release inside the same two.
//   - the recovery pass takes s.lockApp then withHostname per row.
//   - retireSlotOrphanLocked assumes ONLY the hostname lock. It acts on the
//     slot it captured, by a CAS from that slot's ETag, and never takes the
//     slot owner's app lock: a create under key B retiring A's orphan slot
//     holds app(B) and the hostname; A's purge holds app(A) and waits for the
//     hostname; whichever CAS on the slot lands first wins and the other
//     re-observes under the hostname lock. Taking app(A) there would invert
//     the order.
//
// TestLockOrderIsRespected runs every caller under a checker fed by
// lifetimeLockHook and fails on an inversion.

const (
	msgLifetimeSettling      = "another change to this instance is still settling. try again in a minute"
	msgLifetimeCreatePending = "could not confirm the instance was created. check again in a minute"
	msgLifetimeAttachPending = "could not confirm the hostname was attached. check again in a minute"
	msgLifetimeCopyPending   = "could not confirm the copy was started. check again in a minute"
	msgLifetimeUploadPending = "could not confirm the upload was stored. check again in a minute"
	msgLifetimeExhausted     = "this hostname cannot be created again on this deployment"
	msgLifetimeAppUnreadable = "could not read the app. try again"
	msgLifetimeAppTrashed    = "the app is in the trash"
	msgLifetimeAppChanged    = "the app changed. try again"
)

// errLifetimeSettling: another operation on this hostname is pending, or one
// took the slot first. Nothing of this operation is left pending.
var errLifetimeSettling = errors.New("console: another change to this hostname is still settling")

// errLifetimePending: this operation's intent is durable and still pending;
// the recovery pass finishes it. The caller writes nothing further.
var errLifetimePending = errors.New("console: the lifetime operation is pending; recovery finishes it")

// hostHeldError is a create refused because another record key holds the
// hostname. Hold is what hostHeldSentence words it from.
type hostHeldError struct {
	Host string
	Hold *apexHold
}

func (e *hostHeldError) Error() string {
	return "console: lifetimes: " + hostHeldSentence(e.Host, e.Hold)
}

// regionalHostError is an instance create refused by the recheck under the
// hostname exclusion (#447, spec §6.3): host's claim is regional.
// lifetimeCreateRefusal answers it with claimHeldSentence(host, hold), the
// bytes the create door's first check gives, so the create, seed, import
// and first-route doors answer it alike. Nothing is persisted.
type regionalHostError struct {
	host string
	hold *apexHold
}

func (e *regionalHostError) Error() string {
	return "console: create: " + claimHeldSentence(e.host, e.hold)
}

// regionalRecheck is that recheck: one claim read, under the hostname
// exclusion the caller holds, before anything is persisted. A read error is
// returned wrapped (fail closed).
func (s *Server) regionalRecheck(ctx context.Context, rec provision.Record) error {
	hold, err := s.regionalClaimHold(ctx, rec.Account, rec.Host)
	if err != nil {
		return fmt.Errorf("console: create %s: read the hostname's claim: %w", rec.Host, err)
	}
	if hold != nil {
		return &regionalHostError{host: rec.Host, hold: hold}
	}
	return nil
}

// lifetimeAppError is step 0's refusal: the app this create was admitted for
// is unreadable, in the trash, gone, or a different lifetime under the same
// name. Nothing is persisted.
type lifetimeAppError struct {
	Status int
	Msg    string
	Err    error
}

func (e *lifetimeAppError) Error() string {
	if e.Err != nil {
		return "console: lifetimes: " + e.Msg + ": " + e.Err.Error()
	}
	return "console: lifetimes: " + e.Msg
}

func (e *lifetimeAppError) Unwrap() error { return e.Err }

// lifetimeCreateRefusal maps a lifetime create's error onto a door's answer.
// pendingMsg is the door's own sentence for errLifetimePending: the intent
// is durable and recovery finishes it, so it never says nothing happened.
// An exhausted counter is final (retrying never helps). ok is false for
// release.ErrCASConflict and ordinary errors, which each door answers as it
// always has. A 404 is the app gone: the doors answer it as their family's
// own 404.
func lifetimeCreateRefusal(host string, err error, pendingMsg string) (*doorRefusal, bool) {
	var held *hostHeldError
	var app *lifetimeAppError
	var used *hostsUsedError
	var regional *regionalHostError
	switch {
	case errors.As(err, &regional):
		return &doorRefusal{Status: http.StatusConflict, Msg: claimHeldSentence(host, regional.hold)}, true
	case errors.As(err, &used):
		// The hostname history's refusal (hostsused.go), lifetimes on or off.
		return &used.ref, true
	case errors.As(err, &held):
		return &doorRefusal{Status: http.StatusConflict, Msg: hostHeldSentence(host, held.Hold)}, true
	case errors.Is(err, errLifetimeSettling):
		return &doorRefusal{Status: http.StatusConflict, Msg: msgLifetimeSettling}, true
	case errors.Is(err, errLifetimePending):
		return &doorRefusal{Status: http.StatusBadGateway, Msg: pendingMsg}, true
	case errors.As(err, &app):
		return &doorRefusal{Status: app.Status, Msg: app.Msg}, true
	case errors.Is(err, provision.ErrLifetimeExhausted):
		return &doorRefusal{Status: http.StatusInternalServerError, Msg: msgLifetimeExhausted}, true
	}
	return nil, false
}

// lifetimesUnit reports whether ctx's work was admitted with lifetimes on:
// the one switch every claims-off create, delete and detach site dispatches
// by. A unit admitted before the cutover keeps today's legacy calls for its
// whole life, and !cfg.HostClaim alone never selects the lifetime path.
func lifetimesUnit(ctx context.Context) bool {
	u := unitFrom(ctx)
	return u != nil && u.mode == cutoverOn
}

// Lock events for lifetimeLockHook.
const (
	lockWaiting  = "waiting"
	lockHeld     = "held"
	lockReleased = "released"
)

// lifetimeLockHook, when set, sees every app and hostname lock as it is
// waited for, held and released. A TEST SEAM: the lock-order checker.
var lifetimeLockHook atomic.Pointer[func(kind, key, event string)]

func lockEvent(kind, key, event string) {
	if h := lifetimeLockHook.Load(); h != nil {
		(*h)(kind, key, event)
	}
}

// withHostname runs fn holding host's exclusion: one mutex per hostname,
// refcounted (keyedLocks), so a hostname's entry goes when its last holder
// or waiter is done and requests for hostnames that never exist leave no
// state. Not reentrant. Every create, retirement, migration and recovery of
// a hostname in this console runs inside it.
func (s *Server) withHostname(host string, fn func() error) error {
	defer s.lockHostname(host)()
	return fn()
}

// lockHostname blocks until host's exclusion is held and returns the release.
func (s *Server) lockHostname(host string) func() {
	lockEvent("host", host, lockWaiting)
	unlock := s.hostLocks.lock(host)
	lockEvent("host", host, lockHeld)
	return func() {
		lockEvent("host", host, lockReleased)
		unlock()
	}
}

// lockAppHost is s.lockApp then the hostname exclusion, the order of the
// lock table, released in reverse:
//
//	defer s.lockAppHost(acct.Sqid, app, host)()
func (s *Server) lockAppHost(sqid, app, host string) func() {
	unlockApp := s.lockApp(sqid, app)
	unlockHost := s.lockHostname(host)
	return func() {
		unlockHost()
		unlockApp()
	}
}

// withAppHost runs fn holding s.lockApp then the hostname exclusion.
func (s *Server) withAppHost(sqid, app, host string, fn func() error) error {
	defer s.lockAppHost(sqid, app, host)()
	return fn()
}

// admit refuses an operation on host while another operation's intent for it
// is pending. ownOpID is the caller's own pending row, left out of the
// count; "" for a new operation. A failed read is an ordinary error.
func (s *Server) admit(host, ownOpID string) error {
	n, err := s.store.PendingForHost(host, ownOpID)
	if err != nil {
		return fmt.Errorf("console: lifetimes: pending operations of %s: %w", host, err)
	}
	if n > 0 {
		return errLifetimeSettling
	}
	return nil
}

// classifyLocked observes acct/app/host's record and then the hostname's
// slot (the judge's bounded rounds). The error is non-nil only for an
// unreadable observation, which no step acts on.
func (s *Server) classifyLocked(ctx context.Context, acct, app, host string) (provision.Observation, error) {
	if s.judge == nil {
		return provision.Observation{Verdict: provision.LifetimeUnreadable},
			errors.New("console: lifetimes: no lifetime judge on this console")
	}
	obs := s.judge.Observe(ctx, s.cfg.Releases, acct, app, host)
	if obs.Verdict == provision.LifetimeUnreadable {
		err := obs.Err
		if err == nil {
			err = provision.ErrLifetimeUnreadable
		}
		return obs, fmt.Errorf("console: lifetimes: observe %s/%s/%s: %w", acct, app, host, err)
	}
	return obs, nil
}

// validRecord reports whether obs is a record its slot vouches for.
func validRecord(obs provision.Observation) bool {
	return obs.Present && obs.Verdict == provision.LifetimeValid && obs.Rec != nil && !obs.Rec.Retired
}

// slotOwnedBy reports whether slot belongs to the record key acct/app.
func slotOwnedBy(slot *provision.HostIncarnation, acct, app string) bool {
	return slot != nil && slot.Account == acct && slot.App == app
}

// newLifetimeOpID is a fresh operation id: 16 random bytes in hex.
func newLifetimeOpID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// lifetimeLogKeep is how long lifetimeLogHourly remembers a key: past it a
// key throttles nothing, so it is pruned when the next line is logged.
const lifetimeLogKeep = 2 * time.Hour

// lifetimeLogHourly logs once per hour per key: a row recovery leaves
// pending on every pass would otherwise log every minute. Logging a line
// prunes the keys older than lifetimeLogKeep, so a completed operation's
// key does not stay for the life of the process.
func (s *Server) lifetimeLogHourly(key, format string, args ...any) {
	now := time.Now()
	if v, ok := s.lifetimeLogged.Load(key); ok && now.Sub(v.(time.Time)) < time.Hour {
		return
	}
	s.lifetimeLogged.Range(func(k, v any) bool {
		if now.Sub(v.(time.Time)) > lifetimeLogKeep {
			s.lifetimeLogged.Delete(k)
		}
		return true
	})
	s.lifetimeLogged.Store(key, now)
	log.Printf(format, args...)
}

// doorLifetime is the apps.lifetime a creation door admitted on reads before
// it takes any lock, for step 0 to compare under the app lock. Off the
// lifetime path it reads nothing. A row that is not there is "": step 0
// answers that.
func (s *Server) doorLifetime(w http.ResponseWriter, r *http.Request, acct *Account, app string) (string, bool) {
	if !lifetimesUnit(r.Context()) {
		return "", true
	}
	life, err := s.store.AppLife(acct.ID, app)
	if err != nil {
		log.Printf("console: lifetimes: read the app %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, msgLifetimeAppUnreadable)
		return "", false
	}
	if life == nil {
		return "", true
	}
	return life.Lifetime, true
}

// writeDoorRefusalJSON answers a refusal on a CLI door. A 404 is the
// family's byte-identical http.NotFound.
func writeDoorRefusalJSON(w http.ResponseWriter, r *http.Request, ref *doorRefusal) {
	if ref.Status == http.StatusNotFound {
		http.NotFound(w, r)
		return
	}
	if isPlanCap(ref.cause) {
		jsonErrorCode(w, ref.Status, "cap", ref.Msg)
		return
	}
	jsonError(w, ref.Status, ref.Msg)
}

// hostSettling is the delete door's admission while lifetimes are on: a
// hostname whose create, retirement or migration is still pending is not
// deleted under it. Task 4 makes the delete itself a retirement.
func (s *Server) hostSettling(sqid, app, host string) error {
	return s.withAppHost(sqid, app, host, func() error { return s.admit(host, "") })
}
