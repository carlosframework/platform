package authority

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3meter"
)

// fakeClock is a clock that moves only when a test moves it, with
// timers. A timer is due once the clock reaches it; Stop on a due timer
// returns false, as time.Timer's does once its function has started.
// Due timers run in the goroutine that moves the clock, in time order,
// after the move, unless the clock is held: a test holds it while it
// moves time inside a region that holds the Reader's heldMu (a cut, the
// swap), where a timer's function would deadlock. Held timers run at the
// next unheld move or runDue, as a real timer's goroutine would once the
// lock is released.
type fakeClock struct {
	mu     sync.Mutex
	t      time.Time
	timers []*fakeTimer
	hold   int
}

type fakeTimer struct {
	c       *fakeClock
	at      time.Time
	f       func()
	stopped bool
	ran     bool
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{t: t} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
	c.runDue()
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
	c.runDue()
}

// AfterFunc never runs f itself, even for d <= 0: f runs at the next
// move or runDue.
func (c *fakeClock) AfterFunc(d time.Duration, f func()) stopper {
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := &fakeTimer{c: c, at: c.t.Add(d), f: f}
	c.timers = append(c.timers, tm)
	return tm
}

func (tm *fakeTimer) Stop() bool {
	tm.c.mu.Lock()
	defer tm.c.mu.Unlock()
	if tm.stopped || tm.ran || !tm.at.After(tm.c.t) {
		return false
	}
	tm.stopped = true
	return true
}

func (c *fakeClock) holdTimers() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hold++
}

func (c *fakeClock) releaseTimers() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hold--
}

func (c *fakeClock) held() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hold > 0
}

// runDue runs every due timer, earliest first, unless the clock is held.
func (c *fakeClock) runDue() {
	for {
		c.mu.Lock()
		if c.hold > 0 {
			c.mu.Unlock()
			return
		}
		var next *fakeTimer
		live := c.timers[:0]
		for _, tm := range c.timers {
			if tm.stopped || tm.ran {
				continue
			}
			live = append(live, tm)
			if !tm.at.After(c.t) && (next == nil || tm.at.Before(next.at)) {
				next = tm
			}
		}
		c.timers = live
		if next == nil {
			c.mu.Unlock()
			return
		}
		next.ran = true
		c.mu.Unlock()
		next.f()
	}
}

// ---- fakeState ----

// refusal is a credit id the fake recorded refused, with its reason.
type refusal struct {
	entry  store.CreditEntry
	reason string
}

// fakeState follows plan 1's State contract (plan 1 Task 3, accounts.go;
// pinned against the real store by Task 7's TestStateContract). Each
// method checks malformed input first, then the restore gate, then the
// rest (preflight F16). failNext injects one error per method, before
// any check; hook runs on entry to each method, outside the lock, so a
// test can move the clock or inspect the Reader mid-call.
type fakeState struct {
	mu         sync.Mutex
	currencies map[string]string
	balances   map[string]inference.Micro
	applied    map[string]store.CreditEntry
	refused    map[string]refusal
	seen       uint64
	pending    bool
	failNext   map[string]error
	calls      map[string]int
	log        []string
	hook       func(method string)
	// hang makes the next call of a method block until its ctx is done,
	// after sending on entered; deadlines records, per method, how far
	// each call's ctx deadline was (0 for none).
	hang      map[string]bool
	entered   chan string
	deadlines map[string][]time.Duration
}

func newFakeState() *fakeState {
	return &fakeState{
		currencies: map[string]string{},
		balances:   map[string]inference.Micro{},
		applied:    map[string]store.CreditEntry{},
		refused:    map[string]refusal{},
		failNext:   map[string]error{},
		calls:      map[string]int{},
		hang:       map[string]bool{},
		entered:    make(chan string, 16),
		deadlines:  map[string][]time.Duration{},
	}
}

// enter records the call's deadline, hangs if asked to, runs the hook,
// then takes the lock, counts and logs the call, and returns an injected
// error if one is queued (or the ctx's error after a hang). The caller
// unlocks.
func (f *fakeState) enter(ctx context.Context, method, entry string) error {
	f.mu.Lock()
	h := f.hook
	left := time.Duration(0)
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	f.deadlines[method] = append(f.deadlines[method], left)
	hang := f.hang[method]
	delete(f.hang, method)
	f.mu.Unlock()
	if hang {
		f.entered <- method
		<-ctx.Done()
		f.mu.Lock()
		f.calls[method]++
		f.log = append(f.log, entry)
		return ctx.Err()
	}
	if h != nil {
		h(method)
	}
	f.mu.Lock()
	f.calls[method]++
	f.log = append(f.log, entry)
	if err, ok := f.failNext[method]; ok {
		delete(f.failNext, method)
		return err
	}
	return nil
}

func (f *fakeState) EnsureAccountCurrency(ctx context.Context, account, currency string) error {
	err := f.enter(ctx, "EnsureAccountCurrency", fmt.Sprintf("EnsureAccountCurrency(%s,%s)", account, currency))
	defer f.mu.Unlock()
	if err != nil {
		return err
	}
	if err := fakeCheckAccount(account, currency); err != nil {
		return err
	}
	if f.pending {
		return fmt.Errorf("fake: ensure account currency: %w", store.ErrRestorePending)
	}
	cur, ok := f.currencies[account]
	switch {
	case !ok:
		f.currencies[account] = currency
	case cur != currency:
		return fmt.Errorf("fake: %w", store.ErrCurrencyMismatch)
	}
	return nil
}

func (f *fakeState) ApplyCredit(ctx context.Context, e store.CreditEntry) (bool, string, error) {
	err := f.enter(ctx, "ApplyCredit", fmt.Sprintf("ApplyCredit(%s)", e.ID))
	defer f.mu.Unlock()
	if err != nil {
		return false, "", err
	}
	if !hex32Re.MatchString(e.ID) {
		return false, "", errors.New("fake: credit id is not 32 lower-case hex")
	}
	if err := fakeCheckAccount(e.Account, e.Currency); err != nil {
		return false, "", err
	}
	if e.Amount > store.MaxAmount || e.Amount < -store.MaxAmount {
		return false, "", fmt.Errorf("fake: %w: credit over the maximum", store.ErrAmount)
	}
	if !time.Unix(0, e.At.UnixNano()).Equal(e.At) {
		return false, "", errors.New("fake: credit time out of range")
	}
	if f.pending {
		return false, "", fmt.Errorf("fake: apply credit: %w", store.ErrRestorePending)
	}
	if _, ok := f.applied[e.ID]; ok {
		return false, "", nil
	}
	if r, ok := f.refused[e.ID]; ok {
		return false, r.reason, nil
	}
	cur, ok := f.currencies[e.Account]
	if !ok {
		cur = e.Currency
		f.currencies[e.Account] = cur
	}
	if cur != e.Currency {
		f.refused[e.ID] = refusal{entry: e, reason: store.RefusedCurrency}
		return false, store.RefusedCurrency, nil
	}
	f.applied[e.ID] = e
	f.balances[e.Account] += e.Amount
	return true, "", nil
}

func fakeCheckAccount(account, currency string) error {
	if account == "" {
		return errors.New("fake: empty account")
	}
	if !slices.Contains(store.Currencies, currency) {
		return errors.New("fake: currency is not usd, eur or gbp")
	}
	return nil
}

func (f *fakeState) SeenRevision(ctx context.Context) (uint64, error) {
	err := f.enter(ctx, "SeenRevision", "SeenRevision")
	defer f.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return f.seen, nil
}

func (f *fakeState) RecordRevision(ctx context.Context, rev uint64) error {
	err := f.enter(ctx, "RecordRevision", fmt.Sprintf("RecordRevision(%d)", rev))
	defer f.mu.Unlock()
	if err != nil {
		return err
	}
	if rev > math.MaxInt64 {
		return errors.New("fake: record revision: revision out of range")
	}
	if f.pending {
		return fmt.Errorf("fake: record revision: %w", store.ErrRestorePending)
	}
	if rev < f.seen {
		return fmt.Errorf("fake: %w: revision %d, seen %d", store.ErrRevisionRollback, rev, f.seen)
	}
	f.seen = rev
	return nil
}

func (f *fakeState) RestorePending(ctx context.Context) (bool, error) {
	err := f.enter(ctx, "RestorePending", "RestorePending")
	defer f.mu.Unlock()
	if err != nil {
		return false, err
	}
	return f.pending, nil
}

// HeartbeatFacts reports what the fake holds; the credit lists keep ids
// whose entry time is within 90 days of now, as the store does.
func (f *fakeState) HeartbeatFacts(ctx context.Context, now time.Time) (store.HeartbeatFacts, error) {
	err := f.enter(ctx, "HeartbeatFacts", "HeartbeatFacts")
	defer f.mu.Unlock()
	if err != nil {
		return store.HeartbeatFacts{}, err
	}
	hf := store.HeartbeatFacts{
		Balances:       map[string]store.Balance{},
		CreditsApplied: map[string][]string{},
		CreditsRefused: map[string][]string{},
		OpenGrants:     map[string]int{},
	}
	for acct, cur := range f.currencies {
		hf.Balances[acct] = store.Balance{Currency: cur, Available: f.balances[acct]}
	}
	cutoff := now.Add(-90 * 24 * time.Hour)
	for id, e := range f.applied {
		if !e.At.Before(cutoff) {
			hf.CreditsApplied[e.Account] = append(hf.CreditsApplied[e.Account], id)
		}
	}
	for id, r := range f.refused {
		if !r.entry.At.Before(cutoff) {
			hf.CreditsRefused[r.entry.Account] = append(hf.CreditsRefused[r.entry.Account], id)
		}
	}
	for _, m := range []map[string][]string{hf.CreditsApplied, hf.CreditsRefused} {
		for _, ids := range m {
			sort.Strings(ids)
		}
	}
	return hf, nil
}

// hangNext makes method's next call block until its ctx is done.
func (f *fakeState) hangNext(method string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hang[method] = true
}

// deadlinesOf is how far each call's ctx deadline was, by call.
func (f *fakeState) deadlinesOf(method string) []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.deadlines[method])
}

// fail queues err as method's next answer.
func (f *fakeState) fail(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext[method] = err
}

func (f *fakeState) setHook(h func(method string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hook = h
}

// resetApplied forgets every applied and refused id and every balance:
// an inference.db restored from before them.
func (f *fakeState) resetApplied() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = map[string]store.CreditEntry{}
	f.refused = map[string]refusal{}
	f.balances = map[string]inference.Micro{}
}

// setSeen lowers or raises the persisted revision floor.
func (f *fakeState) setSeen(n uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = n
}

func (f *fakeState) setPending() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending = true
}

func (f *fakeState) confirm() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending = false
}

func (f *fakeState) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[method]
}

// callLog is a copy of the ordered call log.
func (f *fakeState) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.log)
}

func (f *fakeState) seenRev() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen
}

func (f *fakeState) balance(account string) inference.Micro {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.balances[account]
}

// ---- fakeCutter ----

// cutRecord is one CutWhere call: its reason and the parents of the
// flights it cut, sorted.
type cutRecord struct {
	reason  string
	parents []inference.Parent
}

// fakeCutter is plan 1's flight registry reduced to what the Reader
// touches: a set of live flights by parent. hook runs on entry to
// CutWhere, outside the lock, before the walk.
type fakeCutter struct {
	mu      sync.Mutex
	nextID  int
	flights map[int]inference.Parent
	cuts    []cutRecord
	hook    func(reason string)
}

func newFakeCutter(ps ...inference.Parent) *fakeCutter {
	c := &fakeCutter{flights: map[int]inference.Parent{}}
	for _, p := range ps {
		c.admit(p)
	}
	return c
}

// admit registers a flight on p and returns its id.
func (c *fakeCutter) admit(p inference.Parent) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	c.flights[c.nextID] = p
	return c.nextID
}

func (c *fakeCutter) CutWhere(reason string, match func(inference.Parent) bool) int {
	c.mu.Lock()
	h := c.hook
	c.mu.Unlock()
	if h != nil {
		h(reason)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var cut []inference.Parent
	for _, id := range slices.Sorted(maps.Keys(c.flights)) {
		if p := c.flights[id]; match(p) {
			cut = append(cut, p)
			delete(c.flights, id)
		}
	}
	sortParents(cut)
	c.cuts = append(c.cuts, cutRecord{reason: reason, parents: cut})
	return len(cut)
}

func (c *fakeCutter) setHook(h func(reason string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hook = h
}

// live is the parents of the live flights, sorted, one per flight.
func (c *fakeCutter) live() []inference.Parent {
	c.mu.Lock()
	defer c.mu.Unlock()
	ps := slices.Collect(maps.Values(c.flights))
	sortParents(ps)
	return ps
}

func (c *fakeCutter) isLive(id int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.flights[id]
	return ok
}

// liveIDs is the live flight ids, sorted.
func (c *fakeCutter) liveIDs() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Sorted(maps.Keys(c.flights))
}

// calls is every CutWhere call with this reason.
func (c *fakeCutter) calls(reason string) []cutRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []cutRecord
	for _, r := range c.cuts {
		if r.reason == reason {
			out = append(out, r)
		}
	}
	return out
}

// parentsCut counts the flights every call cut.
func (c *fakeCutter) parentsCut() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, r := range c.cuts {
		n += len(r.parents)
	}
	return n
}

func sortParents(ps []inference.Parent) {
	slices.SortFunc(ps, func(a, b inference.Parent) int {
		return cmpStrings(a.Account+"\x00"+a.App+"\x00"+a.Incarnation, b.Account+"\x00"+b.App+"\x00"+b.Incarnation)
	})
}

func cmpStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// ---- countingStore ----

// countKey is one (op, key) pair; op is "get" or "put".
type countKey struct{ op, key string }

// countingStore is a Bucket over a *release.DirStore. It counts forwarded
// calls by (op, key) and injected failures apart from them, can fail the
// next N calls of an op, and runs onGet inside GetIfChanged, before it
// returns.
type countingStore struct {
	mu        sync.Mutex
	ds        *release.DirStore
	counts    map[countKey]int
	injected  map[countKey]int
	failN     map[string]int
	failErr   error
	etagsSent []string // every GetIfChanged etag argument
	answers   []string // every GetIfChanged answer: 200, 304, absent, fail, error
	onGet     func()
	// deadlines is how far each call's ctx deadline was, by op (0 for
	// none). hangGet makes the next GetIfChanged send on entered and
	// block until its ctx is done.
	deadlines map[string][]time.Duration
	hangGet   bool
	entered   chan struct{}
}

func newCountingStore(ds *release.DirStore) *countingStore {
	return &countingStore{ds: ds, counts: map[countKey]int{}, injected: map[countKey]int{}, failN: map[string]int{},
		deadlines: map[string][]time.Duration{}, entered: make(chan struct{}, 4)}
}

// failNextN makes the next n calls of op fail with a plain error.
func (s *countingStore) failNextN(op string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failN[op] = n
	if s.failErr == nil {
		s.failErr = errors.New("counting store: injected failure")
	}
}

// takeFailure reports whether this call of op is an injected failure,
// counting it if so.
func (s *countingStore) takeFailure(op, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failN[op] <= 0 {
		return false
	}
	s.failN[op]--
	s.injected[countKey{op, key}]++
	return true
}

// noteDeadline records how far ctx's deadline is for op.
func (s *countingStore) noteDeadline(ctx context.Context, op string) {
	left := time.Duration(0)
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	s.mu.Lock()
	s.deadlines[op] = append(s.deadlines[op], left)
	s.mu.Unlock()
}

func (s *countingStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	s.noteDeadline(ctx, "get")
	s.mu.Lock()
	s.etagsSent = append(s.etagsSent, etag)
	onGet := s.onGet
	hang := s.hangGet
	s.hangGet = false
	s.mu.Unlock()
	if hang {
		s.entered <- struct{}{}
		<-ctx.Done()
		s.mu.Lock()
		s.answers = append(s.answers, "fail")
		s.mu.Unlock()
		return nil, "", false, ctx.Err()
	}
	if onGet != nil {
		defer onGet()
	}
	answer := "fail"
	defer func() {
		s.mu.Lock()
		s.answers = append(s.answers, answer)
		s.mu.Unlock()
	}()
	if s.takeFailure("get", key) {
		return nil, "", false, s.failErr
	}
	s.mu.Lock()
	s.counts[countKey{"get", key}]++
	s.mu.Unlock()
	body, e, changed, err := s.ds.GetIfChanged(ctx, key, etag)
	switch {
	case errors.Is(err, os.ErrNotExist):
		answer = "absent"
	case err != nil:
		answer = "error"
	case changed:
		answer = "200"
	default:
		answer = "304"
	}
	return body, e, changed, err
}

func (s *countingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.noteDeadline(ctx, "put")
	if s.takeFailure("put", key) {
		return "", s.failErr
	}
	s.mu.Lock()
	s.counts[countKey{"put", key}]++
	s.mu.Unlock()
	e, err := s.ds.Put(ctx, key, body, ifMatch)
	if errors.Is(err, release.ErrCASConflict) {
		return "", fmt.Errorf("%w: %v", ErrConflict, err)
	}
	return e, err
}

func (s *countingStore) count(op, key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[countKey{op, key}]
}

func (s *countingStore) lastAnswer() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.answers) == 0 {
		return ""
	}
	return s.answers[len(s.answers)-1]
}

func (s *countingStore) lastETagSent() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.etagsSent) == 0 {
		return ""
	}
	return s.etagsSent[len(s.etagsSent)-1]
}

func (s *countingStore) hangNextGet() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hangGet = true
}

func (s *countingStore) deadlinesOf(op string) []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.deadlines[op])
}

func (s *countingStore) setOnGet(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onGet = f
}

// failedCount is how many injected failures op on key took.
func (s *countingStore) failedCount(op, key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.injected[countKey{op, key}]
}

// attempts is op's calls on key: forwarded plus injected failures.
func (s *countingStore) attempts(op, key string) int {
	return s.count(op, key) + s.failedCount(op, key)
}

// forwarded is a copy of the forwarded counts.
func (s *countingStore) forwarded() map[countKey]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.counts)
}

// ---- budgetBucket ----

// The five operations and six classes release.RequestCounter counts
// under (requestcount.go; s3meter).
var (
	budgetOps     = []string{"GetObject", "PutObject", "ListObjectsV2", "DeleteObject", "DeleteObjects"}
	budgetClasses = []s3meter.Class{s3meter.ClassSlots, s3meter.ClassApps, s3meter.ClassAccounts,
		s3meter.ClassMetrics, s3meter.ClassControl, s3meter.ClassOther}
	// wrapOps maps countingStore's ops onto the S3 operations they are.
	wrapOps = map[string]string{"get": "GetObject", "put": "PutObject"}
)

// budgetBucket is §10's gateway budget fixture: one bucket root, two
// stores on it, and every request either makes counted. gw is the
// Reader's store, with the change index enabled, so a Put inside a change
// scope makes its own index GET and CAS PUT; gw.Requests counts those too.
// wrap is the Reader's Bucket over gw: it sees only the Reader's calls,
// and counts an injected failure apart, since one never reaches gw. pub
// is the publisher's store, with its own counter; the publisher writes
// only between acknowledged ticks, so its requests are never the
// Reader's. diff reconciles gw.Requests with wrap.
type budgetBucket struct {
	root string
	gw   *release.DirStore // the Reader's: EnableChangeIndex(), Requests set
	pub  *release.DirStore // the publisher's: same root, its own Requests
	wrap *countingStore    // wraps gw; the Reader's Bucket
}

func newBudgetBucket(t *testing.T) *budgetBucket {
	t.Helper()
	root := t.TempDir()
	gw := release.NewDirStore(root)
	gw.EnableChangeIndex()
	gw.Requests = &release.RequestCounter{}
	pub := release.NewDirStore(root)
	pub.EnableChangeIndex() // the console's store bumps too; Key is in no scope
	pub.Requests = &release.RequestCounter{}
	return &budgetBucket{root: root, gw: gw, pub: pub, wrap: newCountingStore(gw)}
}

// diff lists each (op, s3meter class), over all five ops and six classes,
// where gw.Requests differs from wrap's forwarded calls mapped through
// s3meter.ClassOf (GetIfChanged is GetObject, Put is PutObject). Empty
// means they reconcile: the store made no request the Reader did not.
func (b *budgetBucket) diff() []string {
	want := map[string]int{}
	for k, n := range b.wrap.forwarded() {
		op, ok := wrapOps[k.op]
		if !ok {
			return []string{fmt.Sprintf("wrapper op %q has no S3 operation", k.op)}
		}
		want[op+" "+string(s3meter.ClassOf(k.key))] += n
	}
	var out []string
	for _, op := range budgetOps {
		for _, c := range budgetClasses {
			k := op + " " + string(c)
			if got := b.gw.Requests.Get(op, c); got != want[k] {
				out = append(out, fmt.Sprintf("%s: store %d, wrapper %d", k, got, want[k]))
			}
		}
	}
	return out
}

// peek reads key through a third, uncounted store on the same root, so a
// test can look without spending the budget it is measuring.
func (b *budgetBucket) peek(t *testing.T, key string) []byte {
	t.Helper()
	body, _, err := release.NewDirStore(b.root).Get(context.Background(), key)
	if err != nil {
		t.Fatalf("peek %s: %v", key, err)
	}
	return body
}

// ---- testPublisher ----

// objectWriter is where a testPublisher puts and removes the object.
type objectWriter interface {
	write(t testing.TB, key string, body []byte)
	remove(t testing.TB, key string)
}

// dirWriter writes to a DirStore, replacing whatever is there. It
// remembers its own last ETag per key, so a publish is one PUT; a CAS
// conflict (someone else wrote) costs one GET and one more PUT.
type dirWriter struct {
	ds    *release.DirStore
	etags map[string]string
}

func newDirWriter(ds *release.DirStore) *dirWriter {
	return &dirWriter{ds: ds, etags: map[string]string{}}
}

func (w *dirWriter) write(t testing.TB, key string, body []byte) {
	t.Helper()
	ctx := context.Background()
	e, err := w.ds.Put(ctx, key, body, w.etags[key])
	if errors.Is(err, release.ErrCASConflict) {
		_, cur, gerr := w.ds.Get(ctx, key)
		if gerr != nil && !errors.Is(gerr, os.ErrNotExist) {
			t.Fatalf("publisher: get %s: %v", key, gerr)
		}
		e, err = w.ds.Put(ctx, key, body, cur)
	}
	if err != nil {
		t.Fatalf("publisher: put %s: %v", key, err)
	}
	w.etags[key] = e
}

func (w *dirWriter) remove(t testing.TB, key string) {
	t.Helper()
	if err := w.ds.Delete(context.Background(), key); err != nil {
		t.Fatalf("publisher: delete %s: %v", key, err)
	}
	delete(w.etags, key)
}

// testPublisher is the console's side: it signs each object at rev+1 and
// puts it at Key. It keeps every wire it signed, by revision, and every
// signed revision's ExpiresAt.
type testPublisher struct {
	t       testing.TB
	priv    ed25519.PrivateKey
	store   objectWriter
	rev     uint64
	wires   map[uint64][]byte
	expires map[uint64]time.Time
}

func newTestPublisher(t testing.TB, priv ed25519.PrivateKey, w objectWriter) *testPublisher {
	return &testPublisher{t: t, priv: priv, store: w, wires: map[uint64][]byte{}, expires: map[uint64]time.Time{}}
}

// publish signs o at rev+1, signed at at, for Lifetime, and puts it.
func (p *testPublisher) publish(o Object, at time.Time) []byte {
	p.t.Helper()
	return p.publishFor(o, at, Lifetime)
}

// publishFor is publish with ExpiresAt = at + life.
func (p *testPublisher) publishFor(o Object, at time.Time, life time.Duration) []byte {
	p.t.Helper()
	wire := p.sign(o, at, life)
	p.store.write(p.t, Key, wire)
	return wire
}

// sign signs o at rev+1 without putting it.
func (p *testPublisher) sign(o Object, at time.Time, life time.Duration) []byte {
	p.t.Helper()
	p.rev++
	o.Revision = p.rev
	o.SignedAt = at
	o.ExpiresAt = at.Add(life)
	wire, err := Sign(p.priv, o)
	if err != nil {
		p.t.Fatalf("publisher: sign revision %d: %v", p.rev, err)
	}
	p.wires[p.rev] = wire
	p.expires[p.rev] = o.ExpiresAt
	return wire
}

// replay puts wire at Key as it is: an old object, or anything else.
func (p *testPublisher) replay(wire []byte) {
	p.t.Helper()
	p.store.write(p.t, Key, wire)
}

// remove deletes the object.
func (p *testPublisher) remove() {
	p.t.Helper()
	p.store.remove(p.t, Key)
}

// ---- simBucket ----

// getAnswer is one scripted GetIfChanged answer. A failed answer spends
// its latency, then fails: a long one is a hung read that ignored its
// deadline.
type getAnswer struct {
	fail    bool
	latency time.Duration
}

// getLog is one GetIfChanged as simBucket saw it: when it started, what
// it answered (200, 304, absent, fail), and the ETag it served.
type getLog struct {
	start  time.Time
	answer string
	etag   string
}

// simBucket is an in-memory Bucket for the simulation; an ETag is its
// body's hash. Each GetIfChanged takes its answer and latency from the
// script (success with no latency when the script is empty), spends the
// latency through spend inside the call, and logs (start, answer).
type simBucket struct {
	clock   *fakeClock
	spend   func(time.Duration)
	objects map[string][]byte
	script  []getAnswer
	log     []getLog
}

func newSimBucket(clock *fakeClock, spend func(time.Duration)) *simBucket {
	return &simBucket{clock: clock, spend: spend, objects: map[string][]byte{}}
}

func simETag(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (b *simBucket) GetIfChanged(_ context.Context, key, etag string) ([]byte, string, bool, error) {
	start := b.clock.Now()
	var a getAnswer
	if len(b.script) > 0 {
		a, b.script = b.script[0], b.script[1:]
	}
	if a.latency > 0 {
		b.spend(a.latency)
	}
	if a.fail {
		b.log = append(b.log, getLog{start, "fail", ""})
		return nil, "", false, errors.New("sim bucket: read failed")
	}
	body, ok := b.objects[key]
	if !ok {
		b.log = append(b.log, getLog{start, "absent", ""})
		return nil, "", false, fmt.Errorf("sim bucket: %s: %w", key, os.ErrNotExist)
	}
	e := simETag(body)
	if etag != "" && etag == e {
		b.log = append(b.log, getLog{start, "304", e})
		return nil, e, false, nil
	}
	b.log = append(b.log, getLog{start, "200", e})
	return slices.Clone(body), e, true, nil
}

func (b *simBucket) Put(_ context.Context, key string, body []byte, ifMatch string) (string, error) {
	cur, ok := b.objects[key]
	if (ifMatch == "" && ok) || (ifMatch != "" && (!ok || simETag(cur) != ifMatch)) {
		return "", fmt.Errorf("sim bucket: %s: %w", key, ErrConflict)
	}
	b.objects[key] = slices.Clone(body)
	return simETag(body), nil
}

func (b *simBucket) write(_ testing.TB, key string, body []byte) { b.objects[key] = slices.Clone(body) }
func (b *simBucket) remove(_ testing.TB, key string)             { delete(b.objects, key) }

// lastAnswer is the last GetIfChanged's answer.
func (b *simBucket) lastAnswer() string {
	if len(b.log) == 0 {
		return ""
	}
	return b.log[len(b.log)-1].answer
}
