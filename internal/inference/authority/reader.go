package authority

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/store"
)

// State is the slice of plan 1's *store.Store the Reader uses.
type State interface {
	EnsureAccountCurrency(ctx context.Context, account, currency string) error
	ApplyCredit(ctx context.Context, e store.CreditEntry) (applied bool, refused string, err error)
	SeenRevision(ctx context.Context) (uint64, error)
	RecordRevision(ctx context.Context, rev uint64) error
	HeartbeatFacts(ctx context.Context, now time.Time) (store.HeartbeatFacts, error)
	RestorePending(ctx context.Context) (bool, error) // plan 1, R2
}

// Bucket is the deployment bucket as the Reader sees it (R1); plan 3
// wires a release.Store into it. An absent object is an
// os.ErrNotExist-wrapped error.
type Bucket interface {
	// GetIfChanged is a plain read when etag is "". Otherwise an object
	// still carrying etag answers (nil, etag, false, nil): a 304.
	GetIfChanged(ctx context.Context, key, etag string) (body []byte, newETag string, changed bool, err error)
	// Put with ifMatch "" is create-only; a lost race wraps ErrConflict.
	Put(ctx context.Context, key string, body []byte, ifMatch string) (newETag string, err error)
}

// ErrConflict is a conditional Put that lost.
var ErrConflict = errors.New("authority: bucket compare-and-swap conflict")

// Cutter is *inference.Server: it cuts every registered flight whose
// parent matches and returns how many.
type Cutter interface {
	CutWhere(reason string, match func(inference.Parent) bool) int
}

// ReaderConfig is NewReader's input.
type ReaderConfig struct {
	Store    Bucket            // the deployment bucket (R1)
	Pub      ed25519.PublicKey // the deployment's root release public key (CARLOS_RELEASE_PUBKEY)
	BoxLabel string            // host.BoxLabel(), resolved by plan 3
	State    State
	Now      func() time.Time // nil = time.Now
	Logf     func(string, ...any)
}

const (
	// ReadInterval is the time between two reads of Key.
	ReadInterval = time.Minute
	// LeaseMaxAge is how old the last successful read may be while the
	// gateway serves (§5.3). It equals relay.LeaseMaxAge, pinned by a test.
	LeaseMaxAge = 15 * time.Minute
)

// Every I/O call a tick makes carries its own deadline (AGENTS.md:
// network calls carry a deadline), so no hung call holds a tick for
// long. A tick's own calls are one GET and at most three store calls:
// 20 + 3*5 = 35 s, inside the 60 s interval. The fold's pass is bounded
// as a whole (foldBudget + stateTimeout = 25 s), and the heartbeat is one
// HeartbeatFacts call (5 s) and one write bounded as a whole by
// writeTimeout (20 s). A tick at its worst therefore runs about 85 s, and
// Run's ticker drops the ticks it missed; the 15-minute lease absorbs
// that. The lapse cut never waits on any of them: the watchdog makes it
// at the lapse instant.
const (
	readTimeout  = 20 * time.Second // one bucket GET
	writeTimeout = 20 * time.Second // one heartbeat write, a conflict's GET and PUT included
	stateTimeout = 5 * time.Second  // one State call
)

var (
	// ErrNoAuthority is Serving before any object has been accepted.
	ErrNoAuthority = errors.New("authority: no verified object held")
	// ErrWrongBox is Serving while the held object names another gateway
	// box, or none.
	ErrWrongBox = errors.New("authority: gateway_box is not this box")
	// ErrLeaseLapsed is Serving when the last successful read is older
	// than LeaseMaxAge.
	ErrLeaseLapsed = errors.New("authority: no successful read within the lease")
	// ErrRollback is an object whose revision is lower than one already
	// seen, here or in the store.
	ErrRollback = errors.New("authority: revision lower than one already seen")
	// ErrExpired (sign.go) also answers Serving when the held object's
	// ExpiresAt has passed.
)

// authority_error codes, fixed for plan 4's copy; the tick records them
// and the heartbeat carries them (heartbeat.go).
const (
	CodeNoObject       = "no_object"
	CodeReadFailed     = "read_failed"
	CodeUnverifiable   = "unverifiable"
	CodeExpired        = "expired"
	CodeRollback       = "rollback"
	CodeStateFailed    = "state_failed"
	CodeWrongBox       = "wrong_box"
	CodeLeaseLapsed    = "lease_lapsed"
	CodeRestorePending = "restore_pending"
	CodeFoldFailed     = "fold_failed"
	CodeFactsFailed    = "facts_failed"
)

var _ inference.Authority = (*Reader)(nil)

// snapshot is the Reader's held state: the accepted object's view and
// lastOK, the clock sampled before the GET of the last successful read
// (a verified and accepted 200, or a 304 on the accepted ETag). Nothing
// in it changes once published, except open, which commit sets once.
type snapshot struct {
	v      *view
	lastOK time.Time
	// open is false while commit installs s: Serving refuses on s until
	// commit has judged the state s replaced at an instant after the swap
	// and cut it if it lapsed. A renewal is therefore never exposed before
	// the cut of a lapse it would otherwise erase.
	open atomic.Bool
}

// view is s's view; nil for a nil s.
func (s *snapshot) view() *view {
	if s == nil {
		return nil
	}
	return s.v
}

// revision is the held revision; 0 for a nil s.
func (s *snapshot) revision() uint64 {
	if s == nil {
		return 0
	}
	return s.v.obj.Revision
}

// renewedAt is s with its lease renewed at t: the same view, no rebuild.
func (s *snapshot) renewedAt(t time.Time) *snapshot { return &snapshot{v: s.v, lastOK: t} }

// tickCode is one code a tick recorded, with its cause. The heartbeat
// turns them into authority_error.
type tickCode struct {
	Code string
	Err  error
}

// stopper is a timer afterFunc started.
type stopper interface{ Stop() bool }

// Reader reads the signed authority object once a minute, holds the
// serving lease and answers inference.Authority from the accepted view.
//
// The held state is one atomic pointer: the request path loads it
// lock-free and takes no lock in this package (plan 1's revalidation
// under its registry lock relies on that). commit is its only writer.
//
// Two locks. mu serialises ticks and is held across a tick's I/O.
// heldMu is held by commit and by the lapse watchdog, and never across
// I/O, so the watchdog's cut never waits on a hung read or store call.
type Reader struct {
	bucket Bucket
	pub    ed25519.PublicKey
	box    string
	state  State
	now    func() time.Time
	logf   func(string, ...any)

	// snap is the held state. Only commit stores it
	// (TestSnapWrittenOnlyByCommit); everything else loads it once.
	snap atomic.Pointer[snapshot]

	// mu is held by tick for its whole run, so one tick runs at a time.
	mu    sync.Mutex
	etag  string     // the accepted object's ETag; only an installed 200 moves it
	codes []tickCode // this tick's codes, in the order recorded
	// foldedRev is the last revision a fold pass completed with no
	// failure; 0 at start, so a restarted Reader folds its first object
	// again (idempotent by id, §8.8). refusalLogged and mismatchLogged
	// keep the fold's log to one line per refused credit id and per
	// mismatched account in a Reader's life (fold.go).
	foldedRev uint64
	// foldCursor is the item the last fold pass stopped at, nil after a
	// pass that visited every item; the next pass starts there.
	foldCursor     *foldKey
	refusalLogged  map[string]bool
	mismatchLogged map[string]bool
	// The heartbeat (heartbeat.go): the ETag, time and content key of
	// this Reader's last write that landed, and the last good facts.
	hbETag      string
	hbWrote     bool
	hbLastWrite time.Time
	hbContent   []byte
	hbFacts     store.HeartbeatFacts

	// heldMu guards the held state's transitions and the watchdog.
	heldMu sync.Mutex
	// cutFor is the last held state cut for not serving. A state that is
	// not serving stays so (monotone, or a fixed box), so no flight can
	// register on it after its cut, and it is not cut twice.
	cutFor *snapshot
	// watchCut is Run's cutter, the watchdog's; nil outside Run.
	watchCut Cutter
	// dog fires at the held state's lapse instant (lapseAt).
	dog stopper
	// watchCuts counts the watchdog's cuts.
	watchCuts int

	// afterFunc starts the watchdog's timer: time.AfterFunc, or a test's
	// fake clock.
	afterFunc func(d time.Duration, f func()) stopper

	// Test seams. ticks replaces Run's ticker; afterTick runs at the end
	// of each Run tick (preflight F7); beforeSwap runs in commit between
	// the swap instant's sample and the swap.
	ticks      <-chan time.Time
	afterTick  func()
	beforeSwap func()
}

// NewReader checks cfg. It refuses a nil Store or State, a public key
// that is not an Ed25519 key, and a box label ValidBoxLabel refuses.
func NewReader(cfg ReaderConfig) (*Reader, error) {
	switch {
	case cfg.Store == nil:
		return nil, errors.New("authority: reader: no bucket")
	case cfg.State == nil:
		return nil, errors.New("authority: reader: no state")
	case len(cfg.Pub) != ed25519.PublicKeySize:
		return nil, fmt.Errorf("authority: reader: public key is %d bytes, want %d", len(cfg.Pub), ed25519.PublicKeySize)
	case !ValidBoxLabel(cfg.BoxLabel):
		return nil, errors.New("authority: reader: box label is empty or unsafe")
	}
	r := &Reader{
		bucket: cfg.Store,
		pub:    slices.Clone(cfg.Pub),
		box:    cfg.BoxLabel,
		state:  cfg.State,
		now:    cfg.Now,
		logf:   cfg.Logf,

		refusalLogged:  map[string]bool{},
		mismatchLogged: map[string]bool{},
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.logf == nil {
		r.logf = log.Printf
	}
	r.afterFunc = func(d time.Duration, f func()) stopper { return time.AfterFunc(d, f) }
	return r, nil
}

// Run ticks now, then every ReadInterval, until ctx ends. Without a
// cutter it logs and returns at once: nothing is read, and Serving stays
// ErrNoAuthority, because a Reader that cannot end streams must not let
// any start.
//
// While Run runs, the lapse watchdog cuts every flight at the instant the
// held state stops serving, whether or not a tick is in progress.
func (r *Reader) Run(ctx context.Context, cut Cutter) {
	if isNil(cut) {
		r.logf("authority: reader started with no cutter; not reading, not serving")
		return
	}
	r.startWatch(cut)
	defer r.stopWatch()
	ticks := r.ticks
	if ticks == nil {
		tk := time.NewTicker(ReadInterval)
		defer tk.Stop()
		ticks = tk.C
	}
	for {
		if ctx.Err() != nil {
			return
		}
		if err := r.tick(ctx, cut); err != nil {
			r.logf("%v", err)
		}
		if r.afterTick != nil {
			r.afterTick()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

// ReadOnce is one tick with no cutter (R3, plan 4's test seam). It never
// cuts, so a caller must not rely on it to end streams (preflight F13).
// It returns nil when the tick installed a state (a 200 or a 304
// renewal); otherwise the first code from the read, the candidate or
// commit, as "authority: <code>: <cause>" (preflight F12).
func (r *Reader) ReadOnce(ctx context.Context) error { return r.tick(ctx, nil) }

// Serving is nil while the Reader holds an object for this box whose
// lease is live (§5.3). It is time-based, so admission stops at the
// instant of a lapse or expiry; under Run the watchdog cuts what is in
// flight at that instant, and a tick's commit cuts it at the latest.
func (r *Reader) Serving() error { return r.servingOf(r.snap.Load(), r.now()) }

// leaseLive is §5.3's lease condition for a held or candidate snapshot;
// the Reader computes it nowhere else (Verify and the fold's expiry gates
// only refuse earlier). ErrNoAuthority (nil s), ErrExpired
// (!t.Before(ExpiresAt)), ErrLeaseLapsed (t.Sub(s.lastOK) > LeaseMaxAge),
// or nil. For a fixed s, once it fails at t it fails at every later t.
func leaseLive(s *snapshot, t time.Time) error {
	switch {
	case s == nil:
		return ErrNoAuthority
	case !t.Before(s.v.obj.ExpiresAt):
		return ErrExpired
	case t.Sub(s.lastOK) > LeaseMaxAge:
		return ErrLeaseLapsed
	}
	return nil
}

// servingOf is ErrNoAuthority, then ErrWrongBox, then ErrLeaseLapsed
// while commit is still installing s (its gate is shut), then
// leaseLive(s, t).
func (r *Reader) servingOf(s *snapshot, t time.Time) error {
	switch {
	case s == nil:
		return ErrNoAuthority
	case s.v.obj.GatewayBox != r.box:
		return ErrWrongBox
	case !s.open.Load():
		return ErrLeaseLapsed
	}
	return leaseLive(s, t)
}

// lapseAt is the first instant at which leaseLive(s, ·) fails: ExpiresAt,
// or one nanosecond past lastOK + LeaseMaxAge, whichever is sooner.
// TestLapseAtMatchesLeaseLive pins the two together.
func lapseAt(s *snapshot) time.Time {
	l := s.lastOK.Add(LeaseMaxAge + time.Nanosecond)
	if e := s.v.obj.ExpiresAt; e.Before(l) {
		return e
	}
	return l
}

// reasonOf names the cut for a Serving error.
func reasonOf(err error) string {
	switch {
	case errors.Is(err, ErrWrongBox):
		return "box"
	case errors.Is(err, ErrExpired):
		return "expired"
	}
	return "lease"
}

// codeOf is the tick code of a refused candidate's leaseLive error.
func codeOf(err error) string {
	if errors.Is(err, ErrExpired) {
		return CodeExpired
	}
	return CodeLeaseLapsed
}

// all matches every parent.
func all(inference.Parent) bool { return true }

// tick is one read: it gathers the candidate state and hands it to
// commit, which alone renews or replaces the held state. It runs with
// r.mu held throughout and returns what ReadOnce returns.
func (r *Reader) tick(ctx context.Context, cut Cutter) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.codes = nil

	t0 := r.now() // the lease clock: a slow GET never lengthens the lease
	gctx, cancel := context.WithTimeout(ctx, readTimeout)
	body, etag, changed, gerr := r.bucket.GetIfChanged(gctx, Key, r.etag)
	cancel()
	t1 := r.now()         // the check clock: expiry is judged after the GET
	prev := r.snap.Load() // stable: only commit writes it, and only inside a tick
	// Sampled once, before any persistence (R7). An error counts as
	// pending: the Reader then records nothing it cannot prove may be.
	sctx, cancel := context.WithTimeout(ctx, stateTimeout)
	pending, perr := r.state.RestorePending(sctx)
	cancel()
	switch {
	case perr != nil:
		pending = true
		r.record(CodeRestorePending, perr)
	case pending:
		r.record(CodeRestorePending, store.ErrRestorePending)
	}

	var next *snapshot
	var readErr error
	switch {
	case errors.Is(gerr, os.ErrNotExist):
		readErr = r.record(CodeNoObject, gerr)
	case gerr != nil:
		readErr = r.record(CodeReadFailed, gerr) // keep previous (relay serve.go readAuth)
	case !changed && prev != nil:
		next = prev.renewedAt(t0) // a 304 on the accepted ETag
	case !changed: // a 304 with nothing held: the bucket answered a read it was not asked
		readErr = r.record(CodeReadFailed, errors.New("not-modified answer with no object held"))
	default:
		next, readErr = r.candidate(ctx, body, t0, t1, pending, prev)
	}

	code, installed := r.commit(cut, next)
	if code != "" {
		cause := ErrLeaseLapsed
		if code == CodeExpired {
			cause = ErrExpired
		}
		if e := r.record(code, cause); readErr == nil {
			readErr = e
		}
	}
	if installed && changed && gerr == nil {
		r.etag = etag // only an installed 200 moves the ETag
		v := r.snap.Load().v
		r.logf("authority: accepted revision %d", v.obj.Revision)
		if v.envSkipped > 0 {
			r.logf("authority: revision %d: %d owned-environment entries confer nothing in v1", v.obj.Revision, v.envSkipped)
		}
	}
	if err := r.fold(ctx, pending); err != nil { // fold.go, on its own fresh clock
		r.logf("authority: fold: %v", err)
	}
	r.heartbeat(ctx, r.now()) // heartbeat.go

	switch {
	case installed:
		return nil
	case readErr != nil:
		return readErr
	}
	return ErrNoAuthority
}

// record notes code for this tick and returns ReadOnce's form of it.
func (r *Reader) record(code string, cause error) error {
	r.codes = append(r.codes, tickCode{Code: code, Err: cause})
	return fmt.Errorf("authority: %s: %w", code, cause)
}

// candidate is the 200 path up to persistence. It returns the state to
// install, or nil with the recorded code's error: a refused 200, which
// swaps nothing, renews nothing and leaves r.etag alone.
func (r *Reader) candidate(ctx context.Context, body []byte, t0, t1 time.Time, pending bool, prev *snapshot) (*snapshot, error) {
	// t1, not t0: an object that expired during the GET is refused.
	o, err := Verify(r.pub, body, t1)
	if err != nil {
		if errors.Is(err, ErrExpired) {
			return nil, r.record(CodeExpired, err)
		}
		return nil, r.record(CodeUnverifiable, err)
	}
	sctx, cancel := context.WithTimeout(ctx, stateTimeout)
	seen, err := r.state.SeenRevision(sctx)
	cancel()
	if err != nil {
		return nil, r.record(CodeStateFailed, err)
	}
	// Both floors: the store's survives a restart, the held one survives
	// a store whose floor was lowered under a running Reader.
	if floor := max(seen, prev.revision()); o.Revision < floor {
		return nil, r.record(CodeRollback, fmt.Errorf("%w: revision %d, floor %d", ErrRollback, o.Revision, floor))
	}
	if o.Revision > seen {
		if pending { // not yet; never RecordRevision while pending (R7)
			return nil, r.record(CodeRestorePending, fmt.Errorf("revision %d not recorded: %w", o.Revision, store.ErrRestorePending))
		}
		sctx, cancel := context.WithTimeout(ctx, stateTimeout)
		err := r.state.RecordRevision(sctx, o.Revision)
		cancel()
		switch {
		case errors.Is(err, store.ErrRestorePending): // the flag was set after the sample
			return nil, r.record(CodeRestorePending, err)
		case errors.Is(err, store.ErrRevisionRollback): // another writer raised the floor
			return nil, r.record(CodeRollback, fmt.Errorf("%w: %w", ErrRollback, err))
		case err != nil:
			return nil, r.record(CodeStateFailed, err)
		}
	}
	// Persisted before accepted. commit judges its expiry again.
	return &snapshot{v: buildView(o), lastOK: t0}, nil
}

// commit is the only writer of r.snap, and the place a tick enforces the
// lease invariant: if at any instant t the lease condition is false,
// every flight registered before t is cut before any renewed lease is
// exposed. Every tick calls it once, after all of the tick's I/O. It
// holds heldMu, which no I/O ever holds, so it shares the rule with the
// watchdog (watch), which makes the same cut at the lapse instant when a
// tick is slow or hung. next is nil when the tick has no new state (a
// failed read, or a refused 200); commit still judges the held state.
//
// It returns a code when next is refused here (CodeExpired or
// CodeLeaseLapsed), and whether next was installed. A nil cut (ReadOnce)
// skips every CutWhere.
func (r *Reader) commit(cut Cutter, next *snapshot) (code string, installed bool) {
	r.heldMu.Lock()
	defer r.heldMu.Unlock()
	prev := r.snap.Load()
	// 1. Judge the candidate: an object that expired during the store
	//    calls, or a renewal whose own lastOK has aged out, is not
	//    installed.
	if next != nil {
		if err := leaseLive(next, r.now()); err != nil {
			code, next = codeOf(err), nil
		}
	}
	// 2. Judge the HELD state at the swap instant, sampled here with
	//    nothing but this judgment before the swap. leaseLive is monotone
	//    for a fixed snapshot and only commit replaces one, so a lapse at
	//    any instant since the last commit, inside a GET or a store call
	//    included, is still a lapse now. Serving refuses on prev while the
	//    walk runs, so no registration slips in behind the cut.
	if r.cutIfLapsed(cut, prev, r.now()) && next != nil {
		// The walk can block (plan 1's write timeout), so the candidate
		// is judged again after it (preflight F19).
		if err := leaseLive(next, r.now()); err != nil {
			code, next = codeOf(err), nil
		}
	}
	if next == nil {
		return code, false
	}
	if r.beforeSwap != nil {
		r.beforeSwap()
	}
	// 3. The swap. next is published shut: Serving refuses on it. prev's
	//    watchdog is stopped, then prev is judged at an instant after the
	//    swap, so a lapse that fell between the sample in step 2 and the
	//    swap is cut too, before next opens.
	r.snap.Store(next)
	r.disarm()
	r.cutIfLapsed(cut, prev, r.now())
	next.open.Store(true)
	r.arm(next)
	// 4. Cuts on the new state, after it is published (plan 1 relies on
	//    this order: a registration revalidating now sees the new view).
	if errors.Is(r.servingOf(next, r.now()), ErrWrongBox) {
		r.cutHeld(cut, next, "box")
	} else if cut != nil {
		if n := cut.CutWhere("authority", revoked(prev.view(), next.v)); n > 0 {
			r.logf("authority: revision %d: cut %d flights whose app or key left the object", next.revision(), n)
		}
	}
	return "", true
}

// cutIfLapsed cuts every flight when s, a held state, is not serving at
// t and has not been cut for it already. It reports whether it called
// CutWhere. heldMu is held.
func (r *Reader) cutIfLapsed(cut Cutter, s *snapshot, t time.Time) bool {
	if s == nil || s == r.cutFor || cut == nil {
		return false
	}
	err := r.servingOf(s, t)
	if err == nil {
		return false
	}
	r.cutHeld(cut, s, reasonOf(err))
	return true
}

// cutHeld cuts every flight for reason and marks s cut; nothing with a
// nil cut. heldMu is held.
func (r *Reader) cutHeld(cut Cutter, s *snapshot, reason string) {
	if cut == nil {
		return
	}
	if n := cut.CutWhere(reason, all); n > 0 {
		r.logf("authority: cut %d flights (%s)", n, reason)
	}
	r.cutFor = s
}

// startWatch makes cut the watchdog's cutter and arms it on the held
// state. Run calls it before its first tick.
func (r *Reader) startWatch(cut Cutter) {
	r.heldMu.Lock()
	defer r.heldMu.Unlock()
	r.watchCut = cut
	r.arm(r.snap.Load())
}

// stopWatch stops the watchdog when Run returns.
func (r *Reader) stopWatch() {
	r.heldMu.Lock()
	defer r.heldMu.Unlock()
	r.disarm()
	r.watchCut = nil
}

// arm sets the watchdog to fire at s's lapse instant. There is none
// outside Run, for a nil s, or for an s already cut. heldMu is held.
func (r *Reader) arm(s *snapshot) {
	r.disarm()
	if s == nil || r.watchCut == nil || s == r.cutFor {
		return
	}
	r.dog = r.afterFunc(lapseAt(s).Sub(r.now()), func() { r.watch(s) })
}

// disarm stops the watchdog. heldMu is held.
func (r *Reader) disarm() {
	if r.dog != nil {
		r.dog.Stop()
		r.dog = nil
	}
}

// watch is the lapse watchdog: it fires at s's lapse instant and applies
// commit's rule to s at that instant, so the cut never waits for a tick
// to finish. It never installs a state. A timer for a state commit has
// since replaced does nothing: commit stopped it, then judged that state
// at an instant after the swap.
func (r *Reader) watch(s *snapshot) {
	r.heldMu.Lock()
	defer r.heldMu.Unlock()
	if r.snap.Load() != s || r.watchCut == nil {
		return
	}
	if r.cutIfLapsed(r.watchCut, s, r.now()) {
		r.watchCuts++
		return
	}
	if s != r.cutFor {
		r.arm(s) // early: the timer's clock ran ahead of r.now
	}
}

// isNil reports whether c is nil, or a nil pointer in an interface (a nil
// *inference.Server).
func isNil(c Cutter) bool {
	if c == nil {
		return true
	}
	v := reflect.ValueOf(c)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

// The inference.Authority lookups. Each loads the held state once, so a
// lookup never mixes two views, and takes no lock.

// AppCredential finds one app key by account, app and generation.
func (r *Reader) AppCredential(account, app, generation string) (inference.AppCredential, bool) {
	return r.snap.Load().view().appCredential(account, app, generation)
}

// ParentLive reports whether p is an enabled app in the held view.
func (r *Reader) ParentLive(p inference.Parent) bool { return r.snap.Load().view().parentLive(p) }

// Alias finds an alias by name.
func (r *Reader) Alias(name string) (inference.Alias, bool) { return r.snap.Load().view().alias(name) }

// AliasNames lists every alias, sorted (R3).
func (r *Reader) AliasNames() []string { return r.snap.Load().view().aliasNames() }

// SellPrice is alias's price in currency, if it is sold there.
func (r *Reader) SellPrice(alias, currency string) (inference.Price, bool) {
	return r.snap.Load().view().sellPrice(alias, currency)
}

// VendorPrice is alias's vendor price and the price table's version.
func (r *Reader) VendorPrice(alias string) (inference.VendorPrice, string, bool) {
	return r.snap.Load().view().vendorPrice(alias)
}

// Offer is alias with its sell and vendor prices, all from one view
// (R22): the held state is loaded once and the view answers.
func (r *Reader) Offer(alias, currency string) (inference.Offer, bool) {
	return r.snap.Load().view().offer(alias, currency)
}
