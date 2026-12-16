package console

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The sign-in gate's one exclusion (#852, spec §4.3): signinShapeMu, a
// console-wide sync.RWMutex held in s.signin (pre-flight ruling F6).
//
//   - Shared: taken once, at operation entry, with RLock, by a goroutine
//     holding no other lock, and released when the operation ends. Every
//     door that could change a protected app's shape (spec §4, "While the
//     app is protected") takes it, judges protection under it
//     (refuseIfSigninProtected) and holds it through its write. Background
//     passes take it per item: recovery per retirement, allocation and
//     migration, the expiry worker per app, the converge. A door that reads
//     a client-paced body takes it after the body is read.
//   - Exclusive: set, clear and the finisher's third step only, with
//     TryLock, never Lock (trySigninShapeExclusive). No exclusive request
//     ever waits, so Go's rule that a waiting writer blocks new readers
//     never applies.
//
// The acquire functions return a signinHold, and the inner functions that
// rely on the hold (deleteRecordIfMatch, the recovery replay's judgement,
// the lifetimes create, retire and migrate steps) take one as an argument,
// so the compiler checks the caller acquired it.
//
// Lock order (first to last): signinShapeMu shared; fleetFloorMu;
// signinFloorMu; account, app, hostname; regionalMu; SQL.

// lockKindSigninShape is signinShapeMu's kind in the lock-event witness
// (lockEvent, lifetimes.go).
const lockKindSigninShape = "signinshape"

// signinDoorProtectedMsg is every §4 door's refusal while the app is
// protected (409). Copy id door.protected.
const signinDoorProtectedMsg = "turn the sign-in gate off first"

// signinDoorUnreadMsg is a door's refusal when protection could not be
// read (503): fail closed.
const signinDoorUnreadMsg = "could not check the app's sign-in gate. try again" // copy: NEW

// signinBusyMsg is set's and clear's answer when the exclusive side stays
// taken past its bound (503). Copy id set.busy.
const signinBusyMsg = "the console is busy; try again"

// ErrSigninProtected is a refusal of a change to an app whose sign-in gate
// is protected: on or still switching off (spec §5.2). Its text is the
// door's.
var ErrSigninProtected = errors.New(signinDoorProtectedMsg)

// errSigninNoHold is a hold-taking function called without a hold: a
// programming error, refused (fail closed).
var errSigninNoHold = errors.New("console: sign-in shape lock not held")

// Set and clear retry the exclusive side every signinExclusiveEvery for at
// most signinExclusiveWithin, then answer busy (spec §4.3).
var (
	signinExclusiveEvery  = 50 * time.Millisecond
	signinExclusiveWithin = 2 * time.Second
)

// signinHold is proof that the holder took signinShapeMu, shared or
// exclusive. Only the acquire functions make one with st set; the zero
// value holds nothing and every function that needs a hold refuses it.
type signinHold struct {
	st        *signinState
	exclusive bool
}

// held reports whether h came from an acquire function.
func (h signinHold) held() bool { return h.st != nil }

// signinUnbuilt is the sign-in state of a Server not built by NewServer, in
// a test binary only (a test's struct literal has no s.signin): every such
// Server shares it, so their doors still exclude one another and no lock is
// ever nil.
var signinUnbuilt = newSigninState()

// signinShape is the state whose shapeMu is this console's signinShapeMu.
// Outside a test binary a Server without one is a programming error: it
// panics rather than share a process-wide lock.
func (s *Server) signinShape() *signinState {
	if s.signin != nil {
		return s.signin
	}
	if !testing.Testing() {
		panic("console: Server has no sign-in state; build it with NewServer")
	}
	return signinUnbuilt
}

// holdSigninShape takes signinShapeMu shared and returns the hold and its
// release (idempotent). The caller holds no other lock and has not taken
// it already in this operation.
//
//	hold, unhold := s.holdSigninShape()
//	defer unhold()
func (s *Server) holdSigninShape() (signinHold, func()) {
	st := s.signinShape()
	lockEvent(lockKindSigninShape, "", lockWaiting)
	st.shapeMu.RLock()
	lockEvent(lockKindSigninShape, "", lockHeld)
	var once sync.Once
	return signinHold{st: st}, func() {
		once.Do(func() {
			lockEvent(lockKindSigninShape, "", lockReleased)
			st.shapeMu.RUnlock()
		})
	}
}

// holdSigninShapeUntil is holdSigninShape with the wait bounded by ctx: it
// tries the shared lock every signinWaitEvery until it holds it or ctx ends
// (ok false, nothing held). Set's touch takes it, so an exclusive holder
// cannot keep set waiting past its one deadline (rulings R16, R17).
func (s *Server) holdSigninShapeUntil(ctx context.Context) (signinHold, func(), bool) {
	st := s.signinShape()
	lockEvent(lockKindSigninShape, "", lockWaiting)
	if !st.shapeMu.TryRLock() {
		t := time.NewTicker(signinWaitEvery)
		defer t.Stop()
	wait:
		for {
			select {
			case <-ctx.Done():
				return signinHold{}, func() {}, false
			case <-t.C:
				if st.shapeMu.TryRLock() {
					break wait
				}
			}
		}
	}
	lockEvent(lockKindSigninShape, "", lockHeld)
	var once sync.Once
	return signinHold{st: st}, func() {
		once.Do(func() {
			lockEvent(lockKindSigninShape, "", lockReleased)
			st.shapeMu.RUnlock()
		})
	}, true
}

// withSigninShape runs one item of a background pass under the shape lock,
// shared, and releases it however the item ends: the job runner recovers a
// panic, and the pass's next item, set and clear must find the lock free.
func (s *Server) withSigninShape(item func(h signinHold) error) error {
	h, unhold := s.holdSigninShape()
	defer unhold()
	return item(h)
}

// trySigninShapeExclusive tries signinShapeMu exclusive once, never
// waiting: the finisher's third step. ok is false while any shared holder
// exists.
func (s *Server) trySigninShapeExclusive() (hold signinHold, release func(), ok bool) {
	st := s.signinShape()
	if !st.shapeMu.TryLock() {
		return signinHold{}, func() {}, false
	}
	lockEvent(lockKindSigninShape, "exclusive", lockHeld)
	var once sync.Once
	return signinHold{st: st, exclusive: true}, func() {
		once.Do(func() {
			lockEvent(lockKindSigninShape, "exclusive", lockReleased)
			st.shapeMu.Unlock()
		})
	}, true
}

// retrySigninShapeExclusive is set's and clear's exclusive acquisition:
// trySigninShapeExclusive every signinExclusiveEvery for at most
// signinExclusiveWithin (or until ctx ends). ok false is busy: answer
// signinBusyMsg with 503.
func (s *Server) retrySigninShapeExclusive(ctx context.Context) (signinHold, func(), bool) {
	deadline := time.Now().Add(signinExclusiveWithin)
	for {
		if h, release, ok := s.trySigninShapeExclusive(); ok {
			return h, release, true
		}
		if !time.Now().Before(deadline) {
			return signinHold{}, func() {}, false
		}
		t := time.NewTimer(signinExclusiveEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return signinHold{}, func() {}, false
		case <-t.C:
		}
	}
}

// signinWaitEvery is how often a wait bounded by a context (lockWithin,
// keyedLocks.lockUntil) tries its mutex again.
var signinWaitEvery = 10 * time.Millisecond

// lockWithin takes mu, trying again every signinWaitEvery until ctx ends: a
// wait inside set's one deadline (rulings R16, R17), which a concurrent
// holder cannot stretch. ok false is ctx's end, with mu not held.
func lockWithin(ctx context.Context, mu *sync.Mutex) bool {
	if mu.TryLock() {
		return true
	}
	t := time.NewTicker(signinWaitEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			if mu.TryLock() {
				return true
			}
		}
	}
}

// signinProtectedExists is the one EXISTS over the predicate, for an
// account id and an app.
const signinProtectedExists = `SELECT EXISTS (SELECT 1 FROM signin_gates WHERE account_id = ? AND app = ? AND ` + signinProtectedSQL + `)`

// signinProtectedByID reports whether acct/app's sign-in gate is protected
// (the one predicate, signinProtectedSQL, pre-flight ruling F14).
func (s *Store) signinProtectedByID(ctx context.Context, accountID int64, app string) (bool, error) {
	var p bool
	err := s.db.QueryRowContext(ctx, signinProtectedExists, accountID, app).Scan(&p)
	return p, err
}

// signinProtectedBySqid is signinProtectedByID for an account named by its
// sqid, in one read. An unknown sqid has no gate.
func (s *Store) signinProtectedBySqid(ctx context.Context, sqid, app string) (bool, error) {
	var p bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM signin_gates WHERE account_id IN
(SELECT id FROM accounts WHERE sqid = ?) AND app = ? AND `+signinProtectedSQL+`)`, sqid, app).Scan(&p)
	return p, err
}

// signinProtectedTx is the same read inside a transaction: moveApp's.
func signinProtectedTx(ctx context.Context, tx *sql.Tx, accountID int64, app string) (bool, error) {
	var p bool
	err := tx.QueryRowContext(ctx, signinProtectedExists, accountID, app).Scan(&p)
	return p, err
}

// signinGuard is the check under a hold, for the inner functions that take
// one: ErrSigninProtected when sqid/app is protected, errSigninNoHold
// without a hold, and a failed read as an error (fail closed).
func (s *Server) signinGuard(ctx context.Context, h signinHold, sqid, app string) error {
	if !h.held() {
		return errSigninNoHold
	}
	p, err := s.store.signinProtectedBySqid(ctx, sqid, app)
	if err != nil {
		return fmt.Errorf("console: read the sign-in gate of %s/%s: %w", sqid, app, err)
	}
	if p {
		return ErrSigninProtected
	}
	return nil
}

// claimAppSignin reports whether a claims console must leave sqid/app as it
// is for its sign-in gate: st's own row says protected, or one of the app's
// records carries signin. Consoles sharing a bucket have a database each, and
// only the one that set the gate has its row; the record is what they share.
// A row or a record that cannot be read is an error.
func claimAppSignin(ctx context.Context, bucket release.Store, st *Store, sqid, app string) (bool, error) {
	p, err := st.signinProtectedBySqid(ctx, sqid, app)
	if err != nil {
		return false, fmt.Errorf("console: read the sign-in gate of %s/%s: %w", sqid, app, err)
	}
	if p {
		return true, nil
	}
	return provision.AppCarriesSignin(ctx, bucket, sqid, app)
}

// signinClaimGuard is signinGuard for the host-claim chain's own purge and
// retirement, whose recovery passes carry no hold. They run only on a
// claims console, where no door sets or clears a gate (spec §22 item 5), so
// what claimAppSignin reads here does not change under the work that
// follows. A gate set before the switch to claims still stands, and its app
// is not touched; nor is one whose gate cannot be read. Either refusal is
// hostops.ErrPending too, so a sweep leaves the work for later and goes on
// to the other apps. The record's own delete asks once more
// (hostops refuseSigninRecord).
func (s *Server) signinClaimGuard(ctx context.Context, what, sqid, app string) error {
	protected, err := claimAppSignin(ctx, s.cfg.Releases, s.store, sqid, app)
	switch {
	case err != nil:
		jobFailed(ctx, fmt.Errorf("host claims: %s of %s/%s: %w", what, sqid, app, err))
	case protected:
		err = ErrSigninProtected
	default:
		return nil
	}
	s.lifetimeLogHourly("signin claims "+what+" "+sqid+"/"+app, "console: host claims: %s of %s/%s waits: %v", what, sqid, app, err) // copy: NEW
	return errors.Join(hostops.ErrPending, err)
}

// refuseIfSigninProtected is every §4 door's one check (spec §4, "While
// the app is protected"), made under the door's shared hold, which the
// door keeps until its write is done: nil when none of apps (acct's) is
// protected, else 409 signinDoorProtectedMsg. A read that fails, or a
// missing hold, refuses with 503 (fail closed).
func (s *Server) refuseIfSigninProtected(ctx context.Context, h signinHold, acct *Account, apps ...string) *doorRefusal {
	if !h.held() || acct == nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: signinDoorUnreadMsg}
	}
	for _, app := range apps {
		p, err := s.store.signinProtectedByID(ctx, acct.ID, app)
		if err != nil {
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: signinDoorUnreadMsg}
		}
		if p {
			return &doorRefusal{Status: http.StatusConflict, Msg: signinDoorProtectedMsg}
		}
	}
	return nil
}

// signinReplayRefused is the recovery replay's judgement, under the item's
// own hold (spec §4.3): true when the row's app is protected, or its gate
// cannot be read, and the row then stays pending for the next pass, logged
// once an hour. A protected app never has pending work set would allow
// (spec §4 item 3), so this is a backstop.
func (s *Server) signinReplayRefused(ctx context.Context, h signinHold, what, sqid, app string) bool {
	err := s.signinGuard(ctx, h, sqid, app)
	if err == nil {
		return false
	}
	s.lifetimeLogHourly("signin "+what, "console: lifetime recovery: %s of %s/%s stays pending: %v", what, sqid, app, err) // copy: NEW
	return true
}

// signinDoorJSON is a JSON door's entry to the sign-in shape lock: it takes
// the shared hold and makes refuseIfSigninProtected's check for acct's
// apps. On a refusal it answers it, releases the hold and returns ok false.
// Otherwise the caller holds the hold until its write is done:
//
//	h, unhold, ok := s.signinDoorJSON(w, r, acct, app)
//	if !ok {
//		return
//	}
//	defer unhold()
func (s *Server) signinDoorJSON(w http.ResponseWriter, r *http.Request, acct *Account, apps ...string) (signinHold, func(), bool) {
	h, unhold := s.holdSigninShape()
	kept := false
	defer func() { // refused, or a panic in the check
		if !kept {
			unhold()
		}
	}()
	if ref := s.refuseIfSigninProtected(r.Context(), h, acct, apps...); ref != nil {
		unhold() // before a client that reads slowly
		writeDoorRefusalJSON(w, r, ref)
		return signinHold{}, func() {}, false
	}
	kept = true
	return h, unhold, true
}

// readJSONUnderSignin is a JSON door's body read followed by
// signinDoorJSON: the body is read first, so a client that sends it slowly
// holds nothing (spec §4.3).
func (s *Server) readJSONUnderSignin(w http.ResponseWriter, r *http.Request, v any, acct *Account, apps ...string) (signinHold, func(), bool) {
	if !readJSON(w, r, v) {
		return signinHold{}, func() {}, false
	}
	return s.signinDoorJSON(w, r, acct, apps...)
}

// signinAppsIf is apps when cond holds and none otherwise: a door whose
// refusal depends on what the request changes takes the hold either way
// and checks only then.
func signinAppsIf(cond bool, apps ...string) []string {
	if !cond {
		return nil
	}
	return apps
}

// signinProtectedByHost reports whether any of hosts is the record host of
// a gate that is protected, as its row holds it: one statement whatever their
// number, through the index on host.
func (s *Store) signinProtectedByHost(ctx context.Context, hosts []string) (bool, error) {
	if signinHostLookupHook != nil {
		signinHostLookupHook()
	}
	list, err := json.Marshal(hosts)
	if err != nil {
		return false, err
	}
	var p bool
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM signin_gates WHERE host IN (SELECT value FROM json_each(?)) AND `+
		signinProtectedSQL+`)`, string(list)).Scan(&p)
	return p, err
}

// signinHostLookupHook, when set (tests only), is called on each
// signinProtectedByHost.
var signinHostLookupHook func()

// refuseIfSigninTargetsProtected is a path-map write's second check: none
// of the hosts its map routes to may be a protected app's record host
// (spec §4, "path-map writes naming the app or targeting its host"), under
// the door's hold. A failed read refuses with 503.
func (s *Server) refuseIfSigninTargetsProtected(ctx context.Context, h signinHold, hosts []string) *doorRefusal {
	if !h.held() {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: signinDoorUnreadMsg}
	}
	seen := map[string]bool{}
	var distinct []string
	for _, host := range hosts {
		if h := strings.TrimSuffix(normalizeHost(host), "."); !seen[h] {
			seen[h] = true
			distinct = append(distinct, h)
		}
	}
	if len(distinct) == 0 {
		return nil
	}
	p, err := s.store.signinProtectedByHost(ctx, distinct)
	if err != nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: signinDoorUnreadMsg}
	}
	if p {
		return &doorRefusal{Status: http.StatusConflict, Msg: signinDoorProtectedMsg}
	}
	return nil
}

// signinBodyReadHook, when set (tests only), is called on the door's
// goroutine as bufferBodyBeforeSignin starts reading the request body.
var signinBodyReadHook func()

// bufferBodyBeforeSignin reads a door's whole request body, at most limit
// bytes and one more, into memory before the door takes the sign-in shape
// lock, so a client that sends its body slowly holds nothing (spec §4.3).
// The door's own decoder then reads the buffered copy and keeps its own
// refusals (a body over its cap is still answered by it). A read that
// fails answers 400 and returns false.
func bufferBodyBeforeSignin(w http.ResponseWriter, r *http.Request, limit int64) bool {
	if signinBodyReadHook != nil {
		signinBodyReadHook()
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	r.Body.Close()
	if err != nil {
		jsonError(w, http.StatusBadRequest, "could not read the request body")
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return true
}
