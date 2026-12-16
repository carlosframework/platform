package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The password-gate precondition (#852, spec §4.2; plan Task 10): the touch,
// which proves from when the app's record has been gated, and the item-9
// judge set calls. Every time here reads the lifetimes clock (lifetimesNow),
// the one a test moves (pre-flight ruling F1).

// The bounds of §4.2, package variables so a test can see them.
var (
	// signinWaitFor is the wait: set needs now - gate_since over it.
	signinWaitFor = 65 * time.Minute
	// signinRecentWithin is the removal margin: every removal and the
	// console's activation must be before gate_since minus it.
	signinRecentWithin = 31 * time.Second
	// signinTouchWithin bounds a touch from its first read to its stamp
	// time (step 4).
	signinTouchWithin = 30 * time.Second
	// signinTouchBumpWithin is the confirmed bump's deadline (step 3).
	signinTouchBumpWithin = 10 * time.Second
	// signinTouchReadWithin bounds each read the finisher and the renewal's
	// check make; set's and the touch's calls are signinCallWithin's.
	signinTouchReadWithin = 5 * time.Second
	// signinTouchAttempts is how often a touch starts again at step 1
	// after a lost CAS.
	signinTouchAttempts = 3
)

// signinTouchHook, when set (tests only), is called before each step of the
// touch (1 to 5) on the touch's goroutine.
var signinTouchHook func(step int)

// Why a touch stopped without a stamp. Every stop leaves no stamp; after
// step 2 the record holds (0, 0).
var (
	errSigninTouchStore     = errors.New("console: sign-in touch: the store promises no atomic conditional write")
	errSigninTouchNotOn     = errors.New("console: sign-in touch: the lifetimes mode is not on")
	errSigninTouchUngated   = errors.New("console: sign-in touch: the record has no password gate")
	errSigninTouchOther     = errors.New("console: sign-in touch: the app has another record")
	errSigninTouchTooRecent = errors.New("console: sign-in touch: a removal or the console's start is too recent")
	errSigninTouchSlow      = errors.New("console: sign-in touch: over 30 seconds from the first read to the stamp")
	errSigninTouchLost      = errors.New("console: sign-in touch: lost every CAS")
)

// signinTouchResult is what a touch did. Stamped with Since (unix seconds)
// and Gen, or stopped with Err. TooRecent is the "too recent" stop, with
// RetryAfter the seconds until a touch would pass it (0 when the lifetimes
// mode is not on, which no wait passes).
type signinTouchResult struct {
	Stamped    bool
	Since      int64
	Gen        uint64
	TooRecent  bool
	RetryAfter int
	Err        error
}

// signinRefusal is a sign-in refusal (pre-flight ruling F26): the status, the
// sentence and, when set, the Retry-After seconds. Set (Task 13) and the
// floor reads (Task 11) answer with it.
type signinRefusal struct {
	Status     int
	Msg        string
	RetryAfter int
}

// The item-9 refusals.
const (
	signinWaitFirstMsg      = "the app needs its password gate on for 65 minutes first. the wait starts now: try again after {time}"          // copy: set.wait.first
	signinWaitPendingMsg    = "the app needs its password gate on for 65 minutes, with nothing else changing. try again after {time}"         // copy: set.wait.pending
	signinWaitConsoleMsg    = "the console restarted since the wait began, so the wait has started again. try again after {time}"             // copy: set.wait.restarted.console
	signinWaitIndexMsg      = "the boxes' change index was reset since the wait began, so the wait has started again. try again after {time}" // copy: set.wait.restarted.index
	signinWaitRemovalMsg    = "a record of this app was removed since the wait began, so the wait has started again. try again after {time}"  // copy: set.wait.restarted.removal
	signinTooRecentMsg      = "a record of this app was removed, or the console started, moments ago; try again in {n} seconds"               // copy: set.too_recent
	signinStoreMsg          = "this deployment's store cannot hold a sign-in gate"                                                            // copy: cause.store
	signinOneRecordMsg      = "a sign-in gate needs an app with exactly one instance and no sidecars"                                         // copy: set.one_record
	signinChangedMsg        = "the app changed while the gate was being set; try again"                                                       // copy: set.changed
	signinNoPasswordGateMsg = "the app has no password gate. set one first, then try again in 65 minutes"                                     // copy: NEW
)

// signinWait is the item-9 verdict (signinItem9).
type signinWait int

const (
	signinWaitNone    signinWait = iota // passes
	signinWaitMode                      // the lifetimes mode is not on: refused, no touch
	signinWaitFirst                     // never stamped: touch
	signinWaitConsole                   // the console started after the touch: touch
	signinWaitRemoval                   // a record was removed after the touch: touch
	signinWaitIndex                     // the index is not continuous since the touch: touch
	signinWaitPending                   // stamped, not yet 65 minutes: refused, no touch
)

func (w signinWait) String() string {
	return [...]string{"none", "mode", "first", "console", "removal", "index", "pending"}[w]
}

// signinTooRecent is the one removal rule (pre-flight ruling F14), for the
// touch and for set: a removal or activation time at or after at - 31 s is
// too recent. settled is a retirement's settled_at (unix seconds, 0 for
// none), note the app's latest deletion note (zero for none) and onAt the
// console's lifetimes activation (zero when not on, which is always too
// recent). latest is the latest of the three.
func signinTooRecent(at time.Time, settled int64, note, onAt time.Time) (latest time.Time, recent bool) {
	if onAt.IsZero() {
		return time.Time{}, true
	}
	latest = onAt
	if settled != 0 && time.Unix(settled, 0).After(latest) {
		latest = time.Unix(settled, 0)
	}
	if note.After(latest) {
		latest = note
	}
	return latest, !latest.Before(at.Add(-signinRecentWithin))
}

// signinItem9 is item 9's rule over the record's gate_since (since), the
// latest settled_at of the app's retirements for another host, the app's
// deletion note and onAt, at now (pre-flight ruling F14): set's step 1 and
// its hold both call it. The index's continuity is read apart
// (signinContinuous).
func signinItem9(now time.Time, since, settled int64, note, onAt time.Time) signinWait {
	switch {
	case onAt.IsZero():
		return signinWaitMode
	case since <= 0:
		return signinWaitFirst
	}
	at := time.Unix(since, 0)
	if _, recent := signinTooRecent(at, settled, note, onAt); recent {
		if !onAt.Before(at.Add(-signinRecentWithin)) {
			return signinWaitConsole
		}
		return signinWaitRemoval
	}
	// Whole seconds on both sides, now rounded down: gate_since is a whole
	// second at or after T_b (signinCeilSecond), so no rounding lets set
	// pass before T_b + 65 minutes.
	if time.Unix(now.Unix(), 0).Sub(at) <= signinWaitFor {
		return signinWaitPending
	}
	return signinWaitNone
}

// signinCeilSecond is t rounded up to the whole second: the stamp time,
// which must be at or after T_b, the moment the confirmed bump returned
// (spec §4.2 step 4), so it is never rounded down.
func signinCeilSecond(t time.Time) time.Time {
	s := time.Unix(t.Unix(), 0)
	if s.Before(t) {
		return s.Add(time.Second)
	}
	return s
}

// signinContinuous is §4.2's continuity: the index read, and the record's
// scope in it at least the touch's generation, which is non-zero.
func signinContinuous(idx release.ChangeIndex, readErr error, scope string, gen uint64) bool {
	return readErr == nil && gen != 0 && idx.Entries[scope] >= gen
}

// signinWaitUntil is when a wait that began at since (unix seconds) is
// over, rounded up to the minute: the {time} of the wait messages.
func signinWaitUntil(since int64) time.Time {
	at := time.Unix(since, 0).Add(signinWaitFor + time.Second).UTC()
	if t := at.Truncate(time.Minute); !t.Equal(at) {
		return t.Add(time.Minute)
	}
	return at
}

func signinWaitMsg(tmpl string, since int64) string {
	return strings.ReplaceAll(tmpl, "{time}", signinWaitUntil(since).Format("15:04")+" UTC")
}

// signinRetryAfter is the too-recent Retry-After: latest + 32 s - now, in
// whole seconds, at least 1 and at most 32.
func signinRetryAfter(latest, now time.Time) int {
	n := int(math.Ceil(latest.Add(signinRecentWithin + time.Second).Sub(now).Seconds()))
	return min(max(n, 1), int((signinRecentWithin + time.Second).Seconds()))
}

// signinRowQuerier is a *sql.Tx or the store's handle: set's hold reads the
// same value inside its transaction.
type signinRowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// signinLatestSettledSQL is the latest settled_at of sqid/app's retirements
// for any host but the record's own (0 for none; a pending row is 0).
const signinLatestSettledSQL = `SELECT COALESCE(MAX(settled_at), 0) FROM record_retirements WHERE account = ? AND app = ? AND host != ?`

func signinLatestSettled(ctx context.Context, q signinRowQuerier, sqid, app, host string) (int64, error) {
	var at int64
	err := q.QueryRowContext(ctx, signinLatestSettledSQL, sqid, app, host).Scan(&at)
	return at, err
}

// noteRemoval records, on the lifetimes clock, that a record of sqid/app is
// being removed (noteRecordDeletion calls it). The latest note is kept.
func (st *signinState) noteRemoval(sqid, app string, at time.Time) {
	st.notesMu.Lock()
	defer st.notesMu.Unlock()
	if st.notes == nil {
		st.notes = map[string]time.Time{}
	}
	if k := sqid + "/" + app; at.After(st.notes[k]) {
		st.notes[k] = at
	}
}

// lastRemoval is sqid/app's latest deletion note, zero for none.
func (st *signinState) lastRemoval(sqid, app string) time.Time {
	st.notesMu.Lock()
	defer st.notesMu.Unlock()
	return st.notes[sqid+"/"+app]
}

// signinRemovalTimes reads the three times of the removal rule for sqid/app
// whose record is on host.
func (s *Server) signinRemovalTimes(ctx context.Context, sqid, app, host string) (settled int64, note, onAt time.Time, err error) {
	rctx, cancel := context.WithTimeout(ctx, signinTouchReadWithin)
	defer cancel()
	settled, err = signinLatestSettled(rctx, s.store.db, sqid, app, host)
	if err != nil {
		return 0, time.Time{}, time.Time{}, fmt.Errorf("console: read the retirements of %s/%s: %w", sqid, app, err)
	}
	return settled, s.signinShape().lastRemoval(sqid, app), s.lifetimesOnAt(), nil
}

// signinTouch is §4.2's touch of sqid/app's record on host: it proves from
// when the record has been gated, by a reset, a bump of the record's change
// scope past the clock, and a stamp of (t, g). The caller holds h, a shared
// hold of the shape lock it took for its own operation (the password doors'
// hold; set's own for its step-1 touch), never the exclusive side; the touch
// takes no hold of its own (pre-flight ruling F3), and takes the app lock.
// ctx is an admitted mutating unit's, and every write runs under
// s.recordCtx. On a store with no atomic conditional write it writes
// nothing.
func (s *Server) signinTouch(ctx context.Context, h signinHold, sqid, app, host string) signinTouchResult {
	switch {
	case !h.held():
		return signinTouchResult{Err: errSigninNoHold}
	case !s.signinStoreAtomic():
		return signinTouchResult{Err: errSigninTouchStore}
	}
	u := unitFrom(ctx)
	if u == nil || u.mode != cutoverOn || s.lifetimesOnAt().IsZero() {
		return signinTouchResult{TooRecent: true, Err: errSigninTouchNotOn}
	}
	wctx := s.recordCtx(ctx, u)
	var res signinTouchResult
	err := s.withRecordLockUntil(ctx, sqid, app, func() error {
		for range signinTouchAttempts {
			var lost bool
			res, lost = s.signinTouchOnce(wctx, sqid, app, host)
			if !lost {
				return nil
			}
		}
		res = signinTouchResult{Err: errSigninTouchLost}
		return nil
	})
	if err != nil {
		return signinTouchResult{Err: err}
	}
	return res
}

func signinTouchStep(n int) {
	if signinTouchHook != nil {
		signinTouchHook(n)
	}
}

// signinTouchOnce is one pass of steps 1 to 5; lost reports a lost CAS, and
// the caller starts again at step 1.
func (s *Server) signinTouchOnce(ctx context.Context, sqid, app, host string) (res signinTouchResult, lost bool) {
	key := provision.RecordKey(sqid, app, host)
	// 1. t_l, the gated record and its etag, the live listing, the times.
	signinTouchStep(1)
	tl := lifetimesNow()
	st := s.signinReads()
	obs := observeRecordIn(ctx, st, sqid, app, host)
	rec, etag, err := signinObservedGated(obs)
	if err != nil {
		return signinTouchResult{Err: err}, false
	}
	if err := s.signinOnlyRecord(ctx, sqid, app, key); err != nil {
		return signinTouchResult{Err: err}, false
	}
	if res, stop := s.signinTouchRecent(ctx, sqid, app, host, tl); stop {
		return res, false
	}
	// 2. The reset, unless the record already holds (0, 0).
	signinTouchStep(2)
	if rec.GateSince != 0 || rec.GateIndexGen != 0 {
		etag, _, err = provision.WriteRecord(provision.WithGateReset(ctx), st, key, obs.Raw, obs.Raw, etag)
		if errors.Is(err, release.ErrCASConflict) {
			return signinTouchResult{Err: err}, true
		}
		if err != nil {
			return signinTouchResult{Err: fmt.Errorf("console: sign-in touch: reset %s: %w", key, err)}, false
		}
	}
	// 3. The confirmed bump, floored at the clock.
	signinTouchStep(3)
	t0 := lifetimesNow()
	bctx, cancel := context.WithTimeout(ctx, signinTouchBumpWithin)
	g, err := release.BumpChangeIndexPast(bctx, st, key, uint64(t0.UnixNano()))
	cancel()
	if err != nil {
		return signinTouchResult{Err: fmt.Errorf("console: sign-in touch: bump %s: %w", key, err)}, false
	}
	// 4. t, after T_b: within 30 s of t_l, and the times again.
	signinTouchStep(4)
	t := signinCeilSecond(lifetimesNow())
	if t.Sub(tl) > signinTouchWithin {
		return signinTouchResult{Err: errSigninTouchSlow}, false
	}
	if res, stop := s.signinTouchRecent(ctx, sqid, app, host, t); stop {
		return res, false
	}
	// 5. The stamp, a CAS on the etag the reset (or read 1) left.
	signinTouchStep(5)
	now := observeRecordIn(ctx, st, sqid, app, host)
	if _, cur, err := signinObservedGated(now); err != nil || cur != etag {
		return signinTouchResult{Err: release.ErrCASConflict}, true
	}
	_, _, err = provision.WriteRecord(provision.WithGateSince(ctx, t.Unix(), g), st, key, now.Raw, now.Raw, etag)
	if errors.Is(err, release.ErrCASConflict) {
		return signinTouchResult{Err: err}, true
	}
	if err != nil {
		return signinTouchResult{Err: fmt.Errorf("console: sign-in touch: stamp %s: %w", key, err)}, false
	}
	return signinTouchResult{Stamped: true, Since: t.Unix(), Gen: g}, false
}

// signinObservedGated is an observation's record and etag when it is a live,
// vouched-for record with a password gate.
func signinObservedGated(obs provision.Observation) (*provision.Record, string, error) {
	if obs.Verdict == provision.LifetimeUnreadable || obs.Verdict == provision.LifetimeCorrupt {
		return nil, "", fmt.Errorf("console: sign-in touch: read the record: %w", obs.Err)
	}
	if !obs.Present || obs.Verdict != provision.LifetimeValid || obs.Rec == nil || obs.Rec.Retired {
		return nil, "", fmt.Errorf("console: sign-in touch: the record: %w", os.ErrNotExist)
	}
	if obs.Rec.Gate == "" {
		return nil, "", errSigninTouchUngated
	}
	return obs.Rec, obs.ETag, nil
}

// signinOnlyRecord lists both record families of sqid/app live and refuses
// unless key is the only record: another key's body must be gone or a
// tombstone. A body that cannot be read or decoded counts as a record (fail
// closed).
func (s *Server) signinOnlyRecord(ctx context.Context, sqid, app, key string) error {
	st := s.signinReads()
	for _, prefix := range []string{provision.RecordsPrefix(sqid, app), provision.SidecarsPrefix(sqid, app)} {
		keys, err := st.List(ctx, prefix)
		if err != nil {
			return fmt.Errorf("console: sign-in touch: list %s: %w", prefix, err)
		}
		for _, k := range keys {
			if k == key {
				continue
			}
			body, _, err := st.Get(ctx, k)
			if errors.Is(err, os.ErrNotExist) {
				continue // deleted since the listing
			}
			var tomb struct {
				Retired bool `json:"retired"`
			}
			if err != nil || json.Unmarshal(body, &tomb) != nil || !tomb.Retired {
				return fmt.Errorf("%w: %s", errSigninTouchOther, k)
			}
		}
	}
	return nil
}

// signinTouchRecent is the touch's too-recent check against at (t_l in
// step 1, t in step 4): stop reports whether the touch stops here.
func (s *Server) signinTouchRecent(ctx context.Context, sqid, app, host string, at time.Time) (res signinTouchResult, stop bool) {
	settled, note, onAt, err := s.signinRemovalTimes(ctx, sqid, app, host)
	if err != nil {
		return signinTouchResult{Err: err}, true
	}
	latest, recent := signinTooRecent(at, settled, note, onAt)
	if !recent {
		return signinTouchResult{}, false
	}
	res = signinTouchResult{TooRecent: true, Err: errSigninTouchTooRecent}
	if !onAt.IsZero() {
		res.RetryAfter = signinRetryAfter(latest, lifetimesNow())
	}
	return res, true
}

// signinTouchAfterPassword is the password doors' touch, right after their
// write set a password on sqid/app's record on host, under the door's own
// hold h: best effort, so a stop is logged and the door's write still
// stands. The next set touches again.
func (s *Server) signinTouchAfterPassword(ctx context.Context, h signinHold, sqid, app, host string) {
	res := s.signinTouch(ctx, h, sqid, app, host)
	// A store or a mode that cannot hold a sign-in gate is no news: set
	// refuses there anyway.
	if !res.Stamped && !errors.Is(res.Err, errSigninTouchStore) && !errors.Is(res.Err, errSigninTouchNotOn) {
		log.Printf("console: sign-in touch %s/%s/%s skipped: %v", sqid, app, host, res.Err) // copy: NEW
	}
}

// signinEvidence is set's item-9 judge (§4 item 9, §4.2) for rec, the app's
// one record as set read it: nil when the wait, the index's continuity, the
// removal rule and the mode all hold. When the evidence is missing or
// broken it makes a new touch, as a separate operation with its own shared
// hold of the shape lock, and refuses saying when to try again. The caller
// holds no lock (set's step 1), and ctx is set's admitted unit's.
func (s *Server) signinEvidence(ctx context.Context, rec provision.Record) *signinRefusal {
	w, ref := s.signinEvidenceWait(ctx, rec)
	if ref != nil {
		return ref
	}
	switch w {
	case signinWaitMode:
		return &signinRefusal{Status: http.StatusConflict, Msg: claimSigninUnsupportedMsg} // copy: set.mode
	case signinWaitFirst, signinWaitConsole, signinWaitRemoval, signinWaitIndex:
		return s.signinRetouch(ctx, rec, w)
	case signinWaitPending:
		return &signinRefusal{Status: http.StatusConflict, Msg: signinWaitMsg(signinWaitPendingMsg, rec.GateSince)}
	}
	return nil
}

// signinEvidenceWait is signinEvidence's verdict alone: it writes nothing.
// A refusal is evidence that could not be read.
func (s *Server) signinEvidenceWait(ctx context.Context, rec provision.Record) (signinWait, *signinRefusal) {
	settled, note, onAt, err := s.signinRemovalTimes(ctx, rec.Account, rec.App, rec.Host)
	if err != nil {
		log.Printf("console: sign-in evidence %s/%s: %v", rec.Account, rec.App, err)
		return signinWaitNone, &signinRefusal{Status: http.StatusServiceUnavailable, Msg: signinDoorUnreadMsg}
	}
	w := signinItem9(lifetimesNow(), rec.GateSince, settled, note, onAt)
	if (w == signinWaitNone || w == signinWaitPending) && !s.signinIndexContinuous(ctx, rec) {
		return signinWaitIndex, nil
	}
	return w, nil
}

// signinIndexContinuous reads the change index and reports its continuity
// since rec's touch (§4.2); one that cannot be read is not continuous.
func (s *Server) signinIndexContinuous(ctx context.Context, rec provision.Record) bool {
	idx, _, err := release.ReadChangeIndex(ctx, s.signinReads())
	scope, _ := release.ChangeScope(provision.RecordKey(rec.Account, rec.App, rec.Host))
	return signinContinuous(idx, err, scope, rec.GateIndexGen)
}

// signinWaitTemplate is the sentence for a wait that begins now, for why.
func signinWaitTemplate(why signinWait) string {
	return map[signinWait]string{
		signinWaitFirst: signinWaitFirstMsg, signinWaitConsole: signinWaitConsoleMsg,
		signinWaitRemoval: signinWaitRemovalMsg, signinWaitIndex: signinWaitIndexMsg,
	}[why]
}

// signinTooRecentRefusal is the short 409: a touch would pass in n seconds.
func signinTooRecentRefusal(n int) *signinRefusal {
	return &signinRefusal{Status: http.StatusConflict, RetryAfter: n,
		Msg: strings.ReplaceAll(signinTooRecentMsg, "{n}", strconv.Itoa(n))}
}

// signinTouchHeld is one touch under a shared hold of its own.
func (s *Server) signinTouchHeld(ctx context.Context, rec provision.Record) signinTouchResult {
	h, unhold, ok := s.holdSigninShapeUntil(ctx)
	if !ok {
		return signinTouchResult{Err: fmt.Errorf("waiting for the shape lock: %w", ctx.Err())} // copy: NEW
	}
	defer unhold()
	return s.signinTouch(ctx, h, rec.Account, rec.App, rec.Host)
}

// signinRetouch is set's step-1 touch for why, under its own shared hold,
// and the refusal that says when to try again.
func (s *Server) signinRetouch(ctx context.Context, rec provision.Record, why signinWait) *signinRefusal {
	res := s.signinTouchHeld(ctx, rec)
	if res.Stamped {
		return &signinRefusal{Status: http.StatusConflict, Msg: signinWaitMsg(signinWaitTemplate(why), res.Since)}
	}
	log.Printf("console: sign-in evidence %s/%s (%s): the touch stopped: %v", rec.Account, rec.App, why, res.Err)
	switch {
	case res.TooRecent && res.RetryAfter > 0:
		return signinTooRecentRefusal(res.RetryAfter)
	case res.TooRecent:
		return &signinRefusal{Status: http.StatusConflict, Msg: claimSigninUnsupportedMsg} // copy: set.mode
	case errors.Is(res.Err, errSigninTouchStore):
		return &signinRefusal{Status: http.StatusConflict, Msg: signinStoreMsg}
	case errors.Is(res.Err, errSigninTouchOther):
		return &signinRefusal{Status: http.StatusConflict, Msg: signinOneRecordMsg}
	case errors.Is(res.Err, errSigninTouchUngated):
		return &signinRefusal{Status: http.StatusConflict, Msg: signinNoPasswordGateMsg}
	case errors.Is(res.Err, errSigninTouchLost):
		return &signinRefusal{Status: http.StatusServiceUnavailable, Msg: signinChangedMsg}
	}
	return &signinRefusal{Status: http.StatusServiceUnavailable, Msg: signinDoorUnreadMsg}
}
