package edge

// The sign-in revocation mirror (#852, plan Task 7; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §6.3): every
// edge's copy of the signed per-account lists under
// control/signin/revocations/, for the accounts with a sign-in target in
// this box's registry. Sign-in admission reads it (signinLists); the
// door-key mirror (doorkeys.go) is the pattern, with these differences:
//
//   - Admission judges at each request, on the edge's clock: a list admits
//     only while it is present, verified for its account, and current
//     (signin.Cutoffs.Current: signed_at < now + 5 min and now + 5 min <
//     valid_until). Absent, unverifiable, expired, or never read by this
//     process: nobody. A dropped list closes the apps, never opens them.
//   - A GET that answers absent, or with an object that does not verify for
//     the account, drops the account's list at once. A store error keeps the
//     list held, which lapses on its own valid_until: the admission bound
//     holds whatever the store does.
//   - A revision below the highest this process has seen is ignored and the
//     newer list kept; an equal revision is the same object and refreshes.
//
// The worker (Run) is one goroutine of rounds: each round reads every
// account, least recently read first, at most 4 GETs in flight, 10 s each.
// Rounds are coalesced: any number of triggers during a round start one
// more after it. Triggers: the cold-start round, a serial that moved (the
// agent's fastTick hands it every serial it reads, ObserveSerial), and a
// 30 s backstop ticker of its own. A second goroutine reads the serial
// itself whenever 4 s pass with no observation, while the box has at least
// one sign-in target, so a tick busy with a full pass or a sweep does not
// hold a removal back.

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"
)

// Vars so tests can shorten them.
var (
	// signinMirrorBackstop is the worker's own ticker: a renewal bumps no
	// serial, so this is how its list reaches the box (spec §6.1).
	signinMirrorBackstop = 30 * time.Second
	// signinMirrorReadBudget bounds one GET, of a list or of the serial.
	signinMirrorReadBudget = 10 * time.Second
	// signinMirrorOwnRead is the gap with no serial observation after which
	// the worker reads the serial itself.
	signinMirrorOwnRead = 4 * time.Second
)

const (
	// signinMirrorReaders is how many list GETs a round has in flight.
	signinMirrorReaders = 4
	// signinMirrorAccountCap is the account count the seconds bound holds
	// for (spec §6.3, N <= 32); past it the box logs and raises an alert.
	signinMirrorAccountCap = 32
	// signinMirrorCapMsg is that line and alert. copy: ops.edge_32_accounts
	signinMirrorCapMsg = "edge: this box serves sign-in apps for %d accounts. removals reach it within seconds only up to 32"
	// signinMirrorPageTimeout bounds one page, off the round.
	signinMirrorPageTimeout = 30 * time.Second
)

// SigninGet is one completed list GET, for tests that measure when a list
// reached the edge: the account, the revision of the list read (0 when the
// GET returned no list that verifies), and the edge clock at completion.
type SigninGet struct {
	Account  string
	Revision uint64
	At       time.Time
}

// SigninMirror is the edge's copy of the accounts' revocation lists. Its
// zero value is not usable; a nil one admits nobody.
type SigninMirror struct {
	store    release.Store
	pub      ed25519.PublicKey
	clock    func() time.Time
	accounts func() []string
	// trigger holds at most one pending round: a send while it is full is
	// coalesced into the round already pending.
	trigger chan struct{}
	onGet   atomic.Pointer[func(SigninGet)]
	// page raises an operator alert: alerting.Page, the paging path the
	// agent arms with its webhook and SNS sinks (a test seam).
	page func(ctx context.Context, level, subject, body string) error
	// The timings, from the package vars at construction.
	backstop, readBudget, ownRead time.Duration

	mu sync.RWMutex
	// lists is each account's held list as admission reads it, indexed when
	// its revision was accepted.
	lists map[string]signin.Cutoffs
	// high is the highest revision seen per account; it survives the list
	// being dropped. lastRead orders a round. open is each account's state
	// at its last judgement (absent: never judged), for the closure and
	// reopen lines. said is the account count last alerted on.
	high     map[string]uint64
	lastRead map[string]time.Time
	open     map[string]bool
	said     int

	obsMu       sync.Mutex
	seenSerial  bool
	lastSerial  int64
	lastObs     time.Time // the last serial observation, from either source
	lastAttempt time.Time // the worker's last serial read, failed or not
}

// NewSigninMirror makes a mirror reading store, verifying under pub, judging
// on clock, for the accounts accounts names (read at each round). Run starts
// its worker.
func NewSigninMirror(store release.Store, pub ed25519.PublicKey, clock func() time.Time, accounts func() []string) *SigninMirror {
	if clock == nil {
		clock = time.Now
	}
	return &SigninMirror{store: store, pub: pub, clock: clock, accounts: accounts,
		trigger:  make(chan struct{}, 1),
		page:     alerting.Page,
		backstop: signinMirrorBackstop, readBudget: signinMirrorReadBudget, ownRead: signinMirrorOwnRead,
		lists: map[string]signin.Cutoffs{}, high: map[string]uint64{},
		lastRead: map[string]time.Time{}, open: map[string]bool{}}
}

// OnGet installs f, called after each list GET completes (a test seam).
func (m *SigninMirror) OnGet(f func(SigninGet)) {
	if f == nil {
		m.onGet.Store(nil)
		return
	}
	m.onGet.Store(&f)
}

// Admits reports whether a pass for sub, issued at iat, may be admitted for
// the account sqid now: the account's list is held, current on the edge's
// clock, and voids neither sub nor every member at or after iat. The time
// is judged here, on every request; the revocations are two lookups,
// however long the list (spec §3.7).
func (m *SigninMirror) Admits(sqid, sub string, iat time.Time) bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	l, ok := m.lists[sqid]
	m.mu.RUnlock()
	return ok && l.Current(m.clock()) && !l.Voids(sub, iat.Unix())
}

// ObserveSerial is one serial observation: the agent's tick hands it every
// serial it read successfully. A serial other than the last seen (or the
// first) starts a round.
func (m *SigninMirror) ObserveSerial(serial int64) {
	if m == nil {
		return
	}
	m.obsMu.Lock()
	m.lastObs = m.clock()
	moved := !m.seenSerial || serial != m.lastSerial
	m.seenSerial, m.lastSerial = true, serial
	m.obsMu.Unlock()
	if moved {
		m.kick()
	}
}

func (m *SigninMirror) kick() {
	select {
	case m.trigger <- struct{}{}:
	default:
	}
}

// Run is the worker until ctx ends: the cold-start round at once, then one
// round per trigger or backstop tick, coalesced; and the serial watch
// beside it. It returns once both have stopped.
func (m *SigninMirror) Run(ctx context.Context) {
	if ctx.Err() != nil {
		return // stopped before it began: no round, no read
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); m.watchSerial(ctx) }()
	defer wg.Wait()
	backstop := time.NewTicker(m.backstop)
	defer backstop.Stop()
	for {
		// Whatever is pending now is covered by the round about to start.
		select {
		case <-m.trigger:
		default:
		}
		select {
		case <-backstop.C:
		default:
		}
		m.round(ctx)
		select {
		case <-ctx.Done():
			return
		case <-m.trigger:
		case <-backstop.C:
		}
	}
}

// watchSerial reads the serial itself whenever ownRead passes with no
// observation and no read of its own, while the box has a sign-in target.
func (m *SigninMirror) watchSerial(ctx context.Context) {
	for {
		if wait := m.ownReadWait(); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			continue
		}
		m.obsMu.Lock()
		m.lastAttempt = m.clock()
		m.obsMu.Unlock()
		if len(m.accounts()) == 0 {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, m.readBudget)
		doc, _, err := release.ReadSerial(rctx, m.store)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			m.ObserveSerial(doc.Serial)
		}
	}
}

// ownReadWait is how long until the serial watch is due, at most ownRead.
func (m *SigninMirror) ownReadWait() time.Duration {
	m.obsMu.Lock()
	defer m.obsMu.Unlock()
	last := m.lastObs
	if m.lastAttempt.After(last) {
		last = m.lastAttempt
	}
	if last.IsZero() {
		return 0
	}
	return min(last.Add(m.ownRead).Sub(m.clock()), m.ownRead)
}

// round reads every account with a sign-in target once, least recently
// read first, signinMirrorReaders at a time, and forgets the lists of
// accounts no longer named.
func (m *SigninMirror) round(ctx context.Context) {
	var accts []string
	for _, a := range m.accounts() {
		if signin.ListKey(a) != "" && !slices.Contains(accts, a) {
			accts = append(accts, a)
		}
	}
	m.mu.Lock()
	n := len(accts)
	if n > signinMirrorAccountCap && n != m.said {
		msg := fmt.Sprintf(signinMirrorCapMsg, n)
		log.Print(msg)
		// The alert, as the console's finisher raises its own: warning, the
		// line as subject and body. Off the lock and the round: a sink may
		// take its whole timeout.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), signinMirrorPageTimeout)
			defer cancel()
			if err := m.page(ctx, alerting.LevelWarning, msg, msg); err != nil {
				log.Printf("%s: page: %v", msg, err)
			}
		}()
	}
	m.said = n
	slices.SortStableFunc(accts, func(a, b string) int { return m.lastRead[a].Compare(m.lastRead[b]) })
	m.mu.Unlock()

	slots := make(chan struct{}, signinMirrorReaders)
	var wg sync.WaitGroup
	for _, a := range accts {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			m.read(ctx, a)
		}()
	}
	wg.Wait()

	gone := func(a string) bool { return !slices.Contains(accts, a) }
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.lists, func(a string, _ signin.Cutoffs) bool { return gone(a) })
	maps.DeleteFunc(m.lastRead, func(a string, _ time.Time) bool { return gone(a) })
	maps.DeleteFunc(m.open, func(a string, _ bool) bool { return gone(a) })
}

// read GETs sqid's list and applies it under the rules in the file header.
func (m *SigninMirror) read(ctx context.Context, sqid string) {
	rctx, cancel := context.WithTimeout(ctx, m.readBudget)
	// Bounded before it is buffered: past MaxListBytes+1 nothing is read,
	// and an oversized object is answered as an invalid list.
	wire, err := release.GetLimited(rctx, m.store, signin.ListKey(sqid), signin.MaxListBytes)
	cancel()
	now := m.clock()
	var l signin.List
	var cutoffs signin.Cutoffs
	answered := err == nil || errors.Is(err, os.ErrNotExist) || errors.Is(err, release.ErrTooLarge)
	if err == nil {
		if l, err = signin.OpenList(m.pub, wire, sqid); err == nil {
			cutoffs = l.Cutoffs() // before m.mu: admission waits on it
		}
	}

	m.mu.Lock()
	m.lastRead[sqid] = now
	// The list held since the last read may have reached its limit since
	// then: requests were refused from that moment, so the closure is
	// logged even when this read brings a current list.
	if old, ok := m.lists[sqid]; ok && m.open[sqid] && !old.Current(now) {
		log.Printf("edge: sign-in apps of %s closed: no current member list", sqid) // copy: ops.edge_closure
		m.open[sqid] = false
	}
	switch {
	case !answered:
		// A store error: the held list stands until its own limit.
	case err != nil:
		delete(m.lists, sqid)
	case l.Revision < m.high[sqid]:
		// Older than what this process has seen: keep the newer.
	default:
		if l.Revision > m.high[sqid] && !cutoffs.Current(now) {
			log.Printf("edge: the sign-in list for %s is outside its time window. check this box's clock", sqid) // copy: ops.edge_list_window
		}
		m.high[sqid] = l.Revision
		m.lists[sqid] = cutoffs
	}
	held, ok := m.lists[sqid]
	current := ok && held.Current(now)
	was, judged := m.open[sqid]
	switch {
	case current && judged && !was:
		log.Printf("edge: sign-in apps of %s open again", sqid) // copy: ops.edge_reopen
	case !current && (!judged || was):
		log.Printf("edge: sign-in apps of %s closed: no current member list", sqid) // copy: ops.edge_closure
	}
	m.open[sqid] = current
	m.mu.Unlock()

	if f := m.onGet.Load(); f != nil {
		g := SigninGet{Account: sqid, At: now}
		if err == nil {
			g.Revision = l.Revision
		}
		(*f)(g)
	}
}

// SigninMirror is the mirror this edge's sign-in admission reads, built and
// started by EnableStatic; nil without static serving, where a sign-in
// target admits nobody.
func (e *Edge) SigninMirror() *SigninMirror { return e.signinMirror }

// SetSigninClock sets the clock sign-in admission, the legs and the mirror
// judge on (pre-flight F1: tests point it at a console fixture's clock);
// nil restores time.Now.
func (e *Edge) SetSigninClock(now func() time.Time) {
	if now == nil {
		e.signinClock.Store(nil)
		return
	}
	e.signinClock.Store(&now)
}

// signinNow is the edge's sign-in clock.
func (e *Edge) signinNow() time.Time {
	if f := e.signinClock.Load(); f != nil {
		return (*f)()
	}
	return time.Now()
}

// signinAccounts is every account with a sign-in target in the route table.
func (e *Edge) signinAccounts() []string {
	var out []string
	for _, up := range e.current() {
		if up.route.SignIn != "" && !slices.Contains(out, up.route.Account) {
			out = append(out, up.route.Account)
		}
	}
	return out
}

// startSigninMirror builds the mirror over store and pub, installs it as
// the lists admission reads, and starts its worker when the edge serves, for the process's life
// (as staticTrees.run lives), detached from any request.
func (e *Edge) startSigninMirror(store release.Store, pub ed25519.PublicKey) {
	if e.signinMirror != nil || store == nil || len(pub) != ed25519.PublicKeySize {
		return
	}
	m := NewSigninMirror(store, pub, e.signinNow, e.signinAccounts)
	ctx, cancel := context.WithCancel(context.Background()) // the process's life; stopSigninMirror is the tests' end
	life := &signinMirrorLife{cancel: cancel, done: make(chan struct{})}
	e.signinMirror = m
	e.signinMirrorStop = life.stop
	e.useSigninLists(m)
	// Its reads start once the edge serves, as every store-reading loop's
	// do (prebind.go, #1734). Its cold-start round is then at once, and
	// until that lands a sign-in target admits nobody.
	e.OnServing(func() { life.start(func() { m.Run(ctx) }) })
}

// signinMirrorLife orders the mirror worker's start (the edge's serving
// callback, on its own goroutine) against its stop: a stop decides under mu
// whether the worker ever runs, so a stopped mirror never begins work, and
// a stop of one that started waits for it to return. Both are safe to call
// more than once.
type signinMirrorLife struct {
	mu      sync.Mutex
	stopped bool
	ran     bool
	cancel  context.CancelFunc
	done    chan struct{} // closed when a started worker returns
}

// start runs run unless the mirror was stopped first.
func (l *signinMirrorLife) start(run func()) {
	l.mu.Lock()
	if l.stopped || l.ran {
		l.mu.Unlock()
		return
	}
	l.ran = true
	l.mu.Unlock()
	defer close(l.done)
	run()
}

// stop cancels the worker, refuses every later start, and waits for a
// worker that started to return.
func (l *signinMirrorLife) stop() {
	l.mu.Lock()
	l.stopped = true
	ran := l.ran
	l.mu.Unlock()
	l.cancel()
	if ran {
		<-l.done
	}
}

// StopSigninMirror stops the sign-in mirror's worker and waits for it to
// return. Safe to call more than once, and on an edge that never served.
// Production never calls it (the mirror lives for the process); a test
// that serves an edge calls it before its fixture's store goes away.
func (e *Edge) StopSigninMirror() { e.stopSigninMirror() }

// stopSigninMirror stops the mirror's worker and waits for it (a test seam,
// for t.Cleanup).
func (e *Edge) stopSigninMirror() {
	if e.signinMirrorStop != nil {
		e.signinMirrorStop()
	}
}
