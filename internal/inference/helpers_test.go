package inference

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// fakeClock is the tests' time: Now moves only on Advance, and Advance
// runs every AfterFunc that falls due, in order, outside the lock.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
	made   []*fakeTimer  // every timer AfterFunc made, in order, fired and stopped ones too
	added  chan struct{} // closed and replaced on every AfterFunc: waitTimer's seam
}

type fakeTimer struct {
	c    *fakeClock
	at   time.Time
	f    func()
	done bool // fired or stopped; under c.mu
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC), added: make(chan struct{})}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) stopper {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{c: c, at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	c.made = append(c.made, t)
	close(c.added)
	c.added = make(chan struct{})
	return t
}

// waitTimer blocks until a pending timer is due exactly d from now: the
// seam a test waits on before it advances past a retry or a backoff.
func (c *fakeClock) waitTimer(t *testing.T, d time.Duration) {
	t.Helper()
	give := time.After(10 * time.Second)
	for {
		c.mu.Lock()
		due := c.now.Add(d)
		for _, tm := range c.timers {
			if !tm.done && tm.at.Equal(due) {
				c.mu.Unlock()
				return
			}
		}
		ch := c.added
		c.mu.Unlock()
		select {
		case <-ch:
		case <-give:
			t.Fatalf("no timer due in %v", d)
		}
	}
}

// waitTimers blocks until n timers due exactly d from now have been made,
// fired and stopped ones included, and returns them in the order made: the
// seam for two timers that share a due time, where a test must know the
// later one exists before it advances.
func (c *fakeClock) waitTimers(t *testing.T, d time.Duration, n int) []*fakeTimer {
	t.Helper()
	give := time.After(10 * time.Second)
	for {
		c.mu.Lock()
		due := c.now.Add(d)
		var out []*fakeTimer
		for _, tm := range c.made {
			if tm.at.Equal(due) {
				out = append(out, tm)
			}
		}
		ch := c.added
		c.mu.Unlock()
		if len(out) >= n {
			return out[:n]
		}
		select {
		case <-ch:
		case <-give:
			t.Fatalf("%d of %d timers due in %v", len(out), n, d)
		}
	}
}

// advanceTo waits for a timer due d from now, then advances by d.
func (c *fakeClock) advanceTo(t *testing.T, d time.Duration) {
	t.Helper()
	c.waitTimer(t, d)
	c.Advance(d)
}

// Advance moves the clock by d and fires every timer now due.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*fakeTimer
	keep := c.timers[:0]
	for _, t := range c.timers {
		switch {
		case t.done:
		case !t.at.After(c.now):
			t.done = true
			due = append(due, t)
		default:
			keep = append(keep, t)
		}
	}
	c.timers = keep
	c.mu.Unlock()
	sort.SliceStable(due, func(i, j int) bool { return due[i].at.Before(due[j].at) })
	for _, t := range due {
		t.f()
	}
}

func (t *fakeTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	if t.done {
		return false
	}
	t.done = true
	return true
}

// faultLedger wraps the server's ledger: it counts calls by method and
// fails the ones a test names, or every one after failAll (F11's kill).
// A method later tasks add passes through unfaulted until it is listed
// here.
type faultLedger struct {
	ledger
	mu    sync.Mutex
	fails map[string]error
	times map[string]int // method -> how many more calls fail with fails[method]; absent is every call
	all   error
	calls map[string]int

	// Settle's records: the committed or first-wins rows by request id,
	// and the context of every call.
	settled     map[string]store.Settlement
	settleCtxs  []context.Context
	settleErrs  []error
	blockSettle bool // Settle waits for its ctx to end and returns its error

	pauses       map[string]*pauseAt // method -> a pause before the call reaches the store
	afters       map[string]func()   // method -> runs once after the next call returns (Grant, LiveGrants)
	openHoldErrs []error             // every OpenHold's result

	outcomes []store.Outcome                  // every outcome Settle was called with, in order
	onSettle func(o store.Outcome, err error) // when set, runs after every Settle with its result
}

func newFaultLedger(l ledger) *faultLedger {
	return &faultLedger{ledger: l, fails: map[string]error{}, times: map[string]int{}, calls: map[string]int{},
		settled: map[string]store.Settlement{}, pauses: map[string]*pauseAt{}, afters: map[string]func(){}}
}

// after runs f once, after the next call to method has returned and
// before its caller sees the result: the seam between a read and what the
// server does with it.
func (f *faultLedger) after(method string, fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afters[method] = fn
}

// ran runs and drops method's after, if one is set.
func (f *faultLedger) ran(method string) {
	f.mu.Lock()
	fn := f.afters[method]
	delete(f.afters, method)
	f.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// pauseAt makes the next call to method wait at p before it runs.
func (f *faultLedger) pauseAt(method string, p *pauseAt) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pauses[method] = p
}

// failTimes makes the next n calls to method return err, then pass.
func (f *faultLedger) failTimes(method string, n int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fails[method] = err
	f.times[method] = n
}

// fail makes method return err; nil clears it.
func (f *faultLedger) fail(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.fails, method)
		return
	}
	f.fails[method] = err
}

// failAll makes every call return err from now on.
func (f *faultLedger) failAll(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.all = err
}

func (f *faultLedger) enter(method string) error {
	f.mu.Lock()
	p := f.pauses[method]
	delete(f.pauses, method)
	f.mu.Unlock()
	if p != nil {
		p.hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[method]++
	if f.all != nil {
		return f.all
	}
	err := f.fails[method]
	if n, ok := f.times[method]; ok && err != nil {
		if n--; n <= 0 {
			delete(f.times, method)
			delete(f.fails, method)
		} else {
			f.times[method] = n
		}
	}
	return err
}

// total is the number of calls since the last reset.
func (f *faultLedger) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

func (f *faultLedger) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = map[string]int{}
}

func (f *faultLedger) Currency(ctx context.Context, account string) (string, bool, error) {
	if err := f.enter("Currency"); err != nil {
		return "", false, err
	}
	return f.ledger.Currency(ctx, account)
}

func (f *faultLedger) RestorePending(ctx context.Context) (bool, error) {
	if err := f.enter("RestorePending"); err != nil {
		return false, err
	}
	return f.ledger.RestorePending(ctx)
}

func (f *faultLedger) LiveGrants(ctx context.Context, now time.Time) ([]store.GrantState, error) {
	if err := f.enter("LiveGrants"); err != nil {
		return nil, err
	}
	gs, err := f.ledger.LiveGrants(ctx, now)
	f.ran("LiveGrants")
	return gs, err
}

func (f *faultLedger) CreateGrant(ctx context.Context, g store.Grant, first store.Token, maxOpen int) error {
	if err := f.enter("CreateGrant"); err != nil {
		return err
	}
	return f.ledger.CreateGrant(ctx, g, first, maxOpen)
}

func (f *faultLedger) AddToken(ctx context.Context, t store.Token, retireHash string) error {
	if err := f.enter("AddToken"); err != nil {
		return err
	}
	return f.ledger.AddToken(ctx, t, retireHash)
}

func (f *faultLedger) RevokeGrant(ctx context.Context, id string, at time.Time) (time.Time, error) {
	if err := f.enter("RevokeGrant"); err != nil {
		return time.Time{}, err
	}
	return f.ledger.RevokeGrant(ctx, id, at)
}

func (f *faultLedger) Grant(ctx context.Context, id string) (store.GrantState, store.OpenHolds, bool, error) {
	if err := f.enter("Grant"); err != nil {
		return store.GrantState{}, store.OpenHolds{}, false, err
	}
	g, held, ok, err := f.ledger.Grant(ctx, id)
	f.ran("Grant")
	return g, held, ok, err
}

func (f *faultLedger) OpenHold(ctx context.Context, h store.Hold) error {
	err := f.enter("OpenHold")
	if err == nil {
		err = f.ledger.OpenHold(ctx, h)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openHoldErrs = append(f.openHoldErrs, err)
	return err
}

func (f *faultLedger) MarkFirstByte(ctx context.Context, id string, at time.Time) error {
	if err := f.enter("MarkFirstByte"); err != nil {
		return err
	}
	return f.ledger.MarkFirstByte(ctx, id, at)
}

func (f *faultLedger) Settle(ctx context.Context, o store.Outcome) (store.Settlement, bool, error) {
	err := f.enter("Settle")
	f.mu.Lock()
	f.settleCtxs = append(f.settleCtxs, ctx)
	block := f.blockSettle
	f.mu.Unlock()
	if err == nil && block {
		<-ctx.Done()
		err = ctx.Err()
	}
	var st store.Settlement
	var created bool
	if err == nil {
		st, created, err = f.ledger.Settle(ctx, o)
	}
	f.mu.Lock()
	f.settleErrs = append(f.settleErrs, err)
	f.outcomes = append(f.outcomes, o)
	if err == nil {
		f.settled[o.RequestID] = st
	}
	after := f.onSettle
	f.mu.Unlock()
	if after != nil {
		after(o, err)
	}
	return st, created, err
}

// settleCalls is every outcome Settle was called with, in order.
func (f *faultLedger) settleCalls() []store.Outcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.Outcome(nil), f.outcomes...)
}

func (f *faultLedger) OpenHolds(ctx context.Context) ([]store.OpenHoldRow, error) {
	if err := f.enter("OpenHolds"); err != nil {
		return nil, err
	}
	return f.ledger.OpenHolds(ctx)
}

func (f *faultLedger) ExpiredHolds(ctx context.Context, now time.Time) ([]store.OpenHoldRow, error) {
	if err := f.enter("ExpiredHolds"); err != nil {
		return nil, err
	}
	return f.ledger.ExpiredHolds(ctx, now)
}

func (f *faultLedger) SweepGrants(ctx context.Context, now time.Time) (store.SweepCounts, error) {
	if err := f.enter("SweepGrants"); err != nil {
		return store.SweepCounts{}, err
	}
	return f.ledger.SweepGrants(ctx, now)
}

func (f *faultLedger) ConfirmRestore(ctx context.Context) error {
	if err := f.enter("ConfirmRestore"); err != nil {
		return err
	}
	return f.ledger.ConfirmRestore(ctx)
}

func (f *faultLedger) Usage(ctx context.Context, q store.UsageQuery) ([]store.UsageRow, error) {
	if err := f.enter("Usage"); err != nil {
		return nil, err
	}
	return f.ledger.Usage(ctx, q)
}

func (f *faultLedger) RequestState(ctx context.Context, id string) (bool, bool, error) {
	if err := f.enter("RequestState"); err != nil {
		return false, false, err
	}
	return f.ledger.RequestState(ctx, id)
}

// settlement is id's settlement as Settle returned it.
func (f *faultLedger) settlement(id string) (store.Settlement, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.settled[id]
	return st, ok
}

// settledCount is how many distinct requests have a settlement.
func (f *faultLedger) settledCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.settled)
}

// count is how many calls method has had since the last reset.
func (f *faultLedger) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[method]
}

// logCapture collects the server's log lines under a lock.
type logCapture struct {
	mu    sync.Mutex
	lines []string
}

func (l *logCapture) Logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logCapture) Lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// has reports whether one line contains every one of subs.
func (l *logCapture) has(subs ...string) bool {
	for _, line := range l.Lines() {
		all := true
		for _, s := range subs {
			all = all && strings.Contains(line, s)
		}
		if all {
			return true
		}
	}
	return false
}

// countingAuthority counts the credential lookups that reach the
// authority.
type countingAuthority struct {
	Authority
	mu     sync.Mutex
	lookup int
}

func (a *countingAuthority) AppCredential(account, app, generation string) (AppCredential, bool) {
	a.mu.Lock()
	a.lookup++
	a.mu.Unlock()
	return a.Authority.AppCredential(account, app, generation)
}

func (a *countingAuthority) ParentLive(p Parent) bool {
	a.mu.Lock()
	a.lookup++
	a.mu.Unlock()
	return a.Authority.ParentLive(p)
}

func (a *countingAuthority) lookups() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lookup
}

// testServer is a server over a real store in t.TempDir(), a
// StaticAuthority, a faultLedger, a fake clock and a log capture.
type testServer struct {
	t      *testing.T
	s      *Server
	auth   *StaticAuthority
	st     *store.Store
	path   string // the store's file
	ledger *faultLedger
	clock  *fakeClock
	logs   *logCapture
}

type buildOpts struct {
	noRecover bool
	hooks     *hooks
	config    func(*Config)
	from      *testServer // restartOf: the dropped server whose path, authority and clock to reuse
}

type buildOpt func(*buildOpts)

// withoutRecover leaves the server starting; the test calls Recover.
func withoutRecover() buildOpt { return func(o *buildOpts) { o.noRecover = true } }

func withHooks(h *hooks) buildOpt { return func(o *buildOpts) { o.hooks = h } }

func withConfig(f func(*Config)) buildOpt { return func(o *buildOpts) { o.config = f } }

// restartOf builds the new server of a restart: on old's store path, with
// old's authority and clock. Drop old with killServer first.
func restartOf(old *testServer) buildOpt { return func(o *buildOpts) { o.from = old } }

// errKilled is every ledger call's answer once killServer has dropped the
// server.
var errKilled = errors.New("the server was killed")

// killServer drops ts as a crash would (F11): from now on every call its
// server makes to the ledger fails, its life is cancelled, and its store
// is closed, so a new server (restartOf) may open the path. No Drain runs,
// and the dropped server's pumps and handlers settle nothing more.
func killServer(t *testing.T, ts *testServer) {
	t.Helper()
	ts.ledger.failAll(errKilled)
	ts.s.stopLife()
	if err := ts.st.Close(); err != nil {
		t.Fatalf("killServer: close the store: %v", err)
	}
}

// newTestServer builds a server and, unless withoutRecover, makes it ready
// through Recover: no test sets ready by hand (F2).
func newTestServer(t *testing.T, opts ...buildOpt) *testServer {
	t.Helper()
	var o buildOpts
	for _, opt := range opts {
		opt(&o)
	}
	ctx := t.Context()
	path, auth, clk := filepath.Join(t.TempDir(), "inference.db"), NewStaticAuthority(), newFakeClock()
	if o.from != nil {
		path, auth, clk = o.from.path, o.from.auth, o.from.clock
	}
	st, err := store.Open(ctx, path, store.OpenOptions{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ts := &testServer{t: t, auth: auth, st: st, path: path, clock: clk, logs: &logCapture{}}
	cfg := Config{Authority: ts.auth, Store: st, Now: ts.clock.Now, BoxLabel: "box-1", Logf: ts.logs.Logf}
	if o.config != nil {
		o.config(&cfg)
	}
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts.s = s
	ts.ledger = newFaultLedger(s.ledger)
	s.ledger = ts.ledger
	s.clock = ts.clock
	s.hooks = o.hooks
	// Before the store closes (cleanups run last first): end the server's
	// life and wait for every pump and retry.
	t.Cleanup(func() {
		s.stopLife()
		s.bg.Wait()
	})
	if !o.noRecover {
		if err := s.Recover(ctx); err != nil {
			t.Fatalf("Recover: %v", err)
		}
		if got := s.state(); got != ready {
			t.Fatalf("after Recover: state %v, want ready", got)
		}
	}
	return ts
}

// addApp gives account/app one fresh app key and returns its token.
func (ts *testServer) addApp(account, app string) string {
	ts.t.Helper()
	tok, k, hash, err := creds.NewAppKey(account, app)
	if err != nil {
		ts.t.Fatalf("NewAppKey: %v", err)
	}
	ts.auth.AddApp(AppCredential{Parent: Parent{account, app, "inc-1"}, Generation: k.Generation, HashHex: hash})
	return tok
}

// setCurrency fixes account's inference currency in the store.
func (ts *testServer) setCurrency(account, currency string) {
	ts.t.Helper()
	if err := ts.st.EnsureAccountCurrency(ts.t.Context(), account, currency); err != nil {
		ts.t.Fatalf("EnsureAccountCurrency: %v", err)
	}
}

// do sends one request through the handler; bearer "" sends no
// Authorization header.
func (ts *testServer) do(method, target, bearer string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	ts.s.Handler().ServeHTTP(w, r)
	return w
}

// rawDo sends one request line over a raw connection to a real server, so
// nothing on the client side cleans the path, and returns the status.
func rawDo(t *testing.T, addr, method, target, bearer string) int {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	req := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: inference.example.com\r\nConnection: close\r\nContent-Length: 0\r\n", method, target)
	if bearer != "" {
		req += "Authorization: Bearer " + bearer + "\r\n"
	}
	if _, err := conn.Write([]byte(req + "\r\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: method})
	if err != nil {
		t.Fatalf("%s %s: read response: %v", method, target, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// refusal is m's error with a Retry-After.
func refusal(m wire.Msg, retryAfter time.Duration) wire.Error {
	e := m.Err("")
	e.RetryAfter = retryAfter
	return e
}

// wantError checks w is exactly what wire.WriteError writes for want:
// status, Retry-After and body bytes.
func wantError(t *testing.T, w *httptest.ResponseRecorder, want wire.Error) {
	t.Helper()
	exp := httptest.NewRecorder()
	wire.WriteError(exp, want)
	if w.Code != exp.Code || w.Body.String() != exp.Body.String() ||
		w.Header().Get("Retry-After") != exp.Header().Get("Retry-After") {
		t.Fatalf("got %d Retry-After %q %s\nwant %d Retry-After %q %s", w.Code, w.Header().Get("Retry-After"),
			w.Body.String(), exp.Code, exp.Header().Get("Retry-After"), exp.Body.String())
	}
}

// doBody sends one request with body through the handler.
func (ts *testServer) doBody(method, target, bearer, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	ts.s.Handler().ServeHTTP(w, r)
	return w
}

// newGrantServer is a ready server where acme/shop has a key and the eur
// currency, and the aliases fast and slow are sold in eur and dollar only
// in usd. It returns acme/shop's key.
func newGrantServer(t *testing.T, opts ...buildOpt) (*testServer, string) {
	t.Helper()
	ts := newTestServer(t, opts...)
	p := Price{Version: "p1", Input: 1, Output: 2}
	ts.auth.SetAlias(Alias{Name: "fast", Vendor: "v", Model: "m1"}, VendorPrice{}, map[string]Price{"eur": p}, "p1")
	ts.auth.SetAlias(Alias{Name: "slow", Vendor: "v", Model: "m2"}, VendorPrice{}, map[string]Price{"eur": p}, "p1")
	ts.auth.SetAlias(Alias{Name: "dollar", Vendor: "v", Model: "m3"}, VendorPrice{}, map[string]Price{"usd": p}, "p1")
	ts.setCurrency("acme", "eur")
	return ts, ts.addApp("acme", "shop")
}

// minted is a mint's 201 body.
type minted struct {
	Grant          string `json:"grant"`
	Token          string `json:"token"`
	TokenExpiresAt string `json:"token_expires_at"`
	GrantExpiresAt string `json:"grant_expires_at"`
	Currency       string `json:"currency"`
}

// mint creates a grant with body, failing the test unless it is 201.
func (ts *testServer) mint(key, body string) minted {
	ts.t.Helper()
	w := ts.doBody(http.MethodPost, "/carlos/v1/grants", key, body)
	if w.Code != http.StatusCreated {
		ts.t.Fatalf("mint %s: %d %s", body, w.Code, w.Body)
	}
	var m minted
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		ts.t.Fatalf("mint body: %v", err)
	}
	return m
}

// renewed is a renewal's 201 body.
type renewed struct {
	Token          string `json:"token"`
	TokenExpiresAt string `json:"token_expires_at"`
}

func (ts *testServer) renewW(key, grant, body string) *httptest.ResponseRecorder {
	return ts.doBody(http.MethodPost, "/carlos/v1/grants/"+grant+"/tokens", key, body)
}

// renew mints a token on grant, failing the test unless it is 201.
func (ts *testServer) renew(key, grant string) renewed {
	ts.t.Helper()
	w := ts.renewW(key, grant, "")
	if w.Code != http.StatusCreated {
		ts.t.Fatalf("renew %s: %d %s", grant, w.Code, w.Body)
	}
	var r renewed
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		ts.t.Fatalf("renew body: %v", err)
	}
	return r
}

// authStatus is GET /v1/models with tok: steps 1-3 of a token's checks.
func (ts *testServer) authStatus(tok string) *httptest.ResponseRecorder {
	return ts.do(http.MethodGet, "/v1/models", tok)
}

// grantView reads GET /carlos/v1/grants/{grant}, failing unless 200.
func (ts *testServer) grantView(key, grant string) map[string]any {
	ts.t.Helper()
	w := ts.do(http.MethodGet, "/carlos/v1/grants/"+grant, key)
	if w.Code != http.StatusOK {
		ts.t.Fatalf("GET grant %s: %d %s", grant, w.Code, w.Body)
	}
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		ts.t.Fatalf("GET grant body: %v", err)
	}
	return v
}

var flightSeq atomic.Int64

// tokenCaller authenticates tok as the model plane would.
func (ts *testServer) tokenCaller(tok string) (caller, *wire.Error) {
	ts.t.Helper()
	c, e := ts.s.authenticate(tok)
	return c, e
}

// tokenFlight authenticates tok and registers a flight for alias directly
// (F6), writing to a recorder.
func (ts *testServer) tokenFlight(tok, alias string) (*flight, *wire.Error) {
	ts.t.Helper()
	c, e := ts.tokenCaller(tok)
	if e != nil {
		return nil, e
	}
	f := ts.s.newFlight(fmt.Sprintf("req-%d", flightSeq.Add(1)), c, httptest.NewRecorder())
	if e := ts.s.register(f, alias); e != nil {
		return f, e
	}
	return f, nil
}

// mustFlight is tokenFlight that must register.
func (ts *testServer) mustFlight(tok, alias string) *flight {
	ts.t.Helper()
	f, e := ts.tokenFlight(tok, alias)
	if e != nil {
		ts.t.Fatalf("register: %d %s", e.Status, e.Message)
	}
	return f
}

// evict drops grant's gate, as if it had been swept, so the handlers read
// the store.
func (ts *testServer) evict(grant string) {
	ts.s.gatesMu.Lock()
	defer ts.s.gatesMu.Unlock()
	delete(ts.s.gates, grant)
}

// cutNow reports whether f has been cut.
func cutNow(f *flight) bool {
	select {
	case <-f.cutCh:
		return true
	default:
		return false
	}
}

// registered is the number of flights in the registry.
func (ts *testServer) registered() int {
	ts.s.reg.mu.Lock()
	defer ts.s.reg.mu.Unlock()
	return len(ts.s.reg.flights)
}

// ---- the relay fixture (Task 11) ----

// The fixture alias fast: sold in eur, bought in usd, per 1M tokens.
var (
	fastSell   = Price{Version: "s1", Input: 2_000_000, CachedInput: 1_000_000, Output: 4_000_000}
	fastVendor = VendorPrice{Input: 1_000_000, CachedInput: 500_000, Output: 3_000_000}
)

func fastAlias() Alias {
	return Alias{Name: "fast", Vendor: "v", Model: "vendor-model-1", InputCap: 100_000, MaxTokensDefault: 1000, MaxTokensCap: 4000}
}

// fastSnapshot is the hold snapshot fast's prices make.
func fastSnapshot() store.PriceSnapshot {
	return store.PriceSnapshot{
		Version: fastSell.Version, Input: fastSell.Input, CachedInput: fastSell.CachedInput, Output: fastSell.Output,
		VendorVersion: "vp1", VendorInput: fastVendor.Input, VendorCachedInput: fastVendor.CachedInput, VendorOutput: fastVendor.Output,
	}
}

// startBalance is acme's credit in the fixture: 100 eur.
const startBalance Micro = 100_000_000

// relayServer is a ready server behind a real listener on 127.0.0.1, with
// the vendor fake as vendor v, the alias fast, acme in eur with
// startBalance, and acme/shop's app key.
type relayServer struct {
	*testServer
	fake     *vendortest.Fake
	url      string
	key      string
	handlers sync.WaitGroup // handlers in progress, for quiesce
	conns    *stallListener // the server's side of every client connection, in accept order
}

type relayOpts struct {
	hooks  *hooks
	config func(*Config)
	build  []buildOpt
}

type relayOpt func(*relayOpts)

func relayHooks(h *hooks) relayOpt { return func(o *relayOpts) { o.hooks = h } }

func relayConfig(f func(*Config)) relayOpt { return func(o *relayOpts) { o.config = f } }

// relayBuild passes builder options through (withoutRecover, say).
func relayBuild(opts ...buildOpt) relayOpt {
	return func(o *relayOpts) { o.build = append(o.build, opts...) }
}

func newRelayServer(t *testing.T, opts ...relayOpt) *relayServer {
	t.Helper()
	rs := serveRelay(t, vendortest.New(t), opts...)
	ts := rs.testServer
	ts.auth.SetAlias(fastAlias(), fastVendor, map[string]Price{"eur": fastSell}, "vp1")
	ts.setCurrency("acme", "eur")
	ts.credit("acme", "eur", startBalance)
	rs.key = ts.addApp("acme", "shop")
	return rs
}

// restart drops rs (killServer) and returns a new relay server on its
// store path, authority, clock and fake: the same data and key, a new
// process. It recovers unless opts say withoutRecover.
func (rs *relayServer) restart(opts ...relayOpt) *relayServer {
	rs.t.Helper()
	killServer(rs.t, rs.testServer)
	nrs := serveRelay(rs.t, rs.fake, append(opts, relayBuild(restartOf(rs.testServer)))...)
	nrs.key = rs.key
	return nrs
}

// serveRelay builds a test server with fake as vendor v and serves it on
// a real listener; newRelayServer and restart add the data.
func serveRelay(t *testing.T, fake *vendortest.Fake, opts ...relayOpt) *relayServer {
	t.Helper()
	var o relayOpts
	for _, opt := range opts {
		opt(&o)
	}
	ts := newTestServer(t, append(o.build, withHooks(o.hooks), withConfig(func(c *Config) {
		c.Vendors = map[string]vendor.Vendor{"v": fake.Vendor(wire.Caps{})}
		if o.config != nil {
			o.config(c)
		}
	}))...)
	rs := &relayServer{testServer: ts, fake: fake}
	h := ts.s.Handler()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rs.handlers.Add(1)
		defer rs.handlers.Done()
		h.ServeHTTP(w, r)
	}))
	rs.conns = &stallListener{Listener: srv.Listener, added: make(chan struct{})}
	srv.Listener = rs.conns
	srv.Start()
	// Runs first: stop the pumps' vendor calls and the fake's gates, and
	// let every stalled connection go, so no handler is left waiting when
	// the listener closes.
	t.Cleanup(func() {
		ts.s.stopLife()
		fake.Close()
		rs.conns.resumeAll()
		srv.Close()
	})
	rs.url = srv.URL
	return rs
}

var creditSeq atomic.Int64

// credit applies amount to account in currency.
func (ts *testServer) credit(account, currency string, amount Micro) {
	ts.t.Helper()
	e := store.CreditEntry{ID: fmt.Sprintf("%032x", creditSeq.Add(1)), Account: account, Currency: currency,
		Amount: amount, At: ts.clock.Now()}
	if _, refused, err := ts.st.ApplyCredit(ts.t.Context(), e); err != nil || refused != "" {
		ts.t.Fatalf("ApplyCredit: %v %q", err, refused)
	}
}

// available is account's balance less its open holds.
func (ts *testServer) available(account string) Micro {
	ts.t.Helper()
	b, ok, err := ts.st.Available(ts.t.Context(), account)
	if err != nil || !ok {
		ts.t.Fatalf("Available(%s): %v %v", account, ok, err)
	}
	return b.Available
}

// openHolds lists the store's open holds.
func (ts *testServer) openHolds() []store.OpenHoldRow {
	ts.t.Helper()
	hs, err := ts.st.OpenHolds(ts.t.Context())
	if err != nil {
		ts.t.Fatalf("OpenHolds: %v", err)
	}
	return hs
}

// chatBody is a completion request for model with extra top-level members
// (each "key":value, comma-separated) appended.
func chatBody(model, extra string) string {
	b := `{"model":"` + model + `","messages":[{"role":"user","content":"hello"}]`
	if extra != "" {
		b += "," + extra
	}
	return b + "}"
}

// client is an HTTP client whose connections count every byte they read
// from the server, the raw-connection counter of the lifecycle rows.
type client struct {
	hc   *http.Client
	read atomic.Int64
}

type countingConn struct {
	net.Conn
	n *atomic.Int64
}

func (c countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func newClient() *client {
	c := &client{}
	var d net.Dialer
	c.hc = &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return countingConn{Conn: conn, n: &c.read}, nil
		},
	}}
	return c
}

// response is what a client saw: a whole response, or err for a
// connection aborted or a request cancelled.
type response struct {
	status int
	header http.Header
	body   []byte
	err    error
}

// send posts body to the completions path with bearer and hdr.
func (c *client) send(ctx context.Context, url, bearer string, body io.Reader, hdr http.Header) response {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/v1/chat/completions", body)
	if err != nil {
		return response{err: err}
	}
	for k, vs := range hdr {
		req.Header[k] = vs
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return response{err: err}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return response{status: resp.StatusCode, header: resp.Header, body: b, err: err}
}

// post sends body with bearer on a fresh client.
func (rs *relayServer) post(bearer, body string) response {
	return newClient().send(rs.t.Context(), rs.url, bearer, strings.NewReader(body), nil)
}

// postAsync is post in a goroutine.
func (rs *relayServer) postAsync(bearer, body string) <-chan response {
	ch := make(chan response, 1)
	go func() { ch <- rs.post(bearer, body) }()
	return ch
}

// wantRefusal fails the test unless r is exactly e as wire.WriteError
// writes it: status, Retry-After and body bytes.
func wantRefusal(t *testing.T, r response, e wire.Error) {
	t.Helper()
	want := errorResult(e)
	if r.err != nil {
		t.Fatalf("got transport error %v, want %d %s", r.err, want.status, want.body)
	}
	if r.status != want.status || string(r.body) != string(want.body) ||
		r.header.Get("Retry-After") != want.header.Get("Retry-After") {
		t.Fatalf("got %d Retry-After %q %s\nwant %d Retry-After %q %s", r.status, r.header.Get("Retry-After"), r.body,
			want.status, want.header.Get("Retry-After"), want.body)
	}
}

// wantAborted fails the test unless the connection was aborted with no
// response.
func wantAborted(t *testing.T, r response) {
	t.Helper()
	if r.err == nil {
		t.Fatalf("got %d %s, want the connection aborted", r.status, r.body)
	}
}

// recv waits for one value from ch.
func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// quiesce waits for every handler, pump and retry to end, then checks the
// lifecycle's quiescence: no flight registered, no account slot, no gate
// flight, no open hold, no upstream and nothing queued.
func (rs *relayServer) quiesce() {
	t := rs.t
	t.Helper()
	rs.handlers.Wait()
	rs.s.bg.Wait()
	if n := rs.registered(); n != 0 {
		t.Errorf("quiesce: %d flights registered", n)
	}
	rs.s.slots.mu.Lock()
	taken, owners := len(rs.s.slots.taken), len(rs.s.slots.owner)
	rs.s.slots.mu.Unlock()
	if taken != 0 || owners != 0 {
		t.Errorf("quiesce: account slots taken %d, owners %d", taken, owners)
	}
	rs.s.gatesMu.Lock()
	for id, g := range rs.s.gates {
		g.mu.Lock()
		if n := len(g.flights); n != 0 {
			t.Errorf("quiesce: grant %s has %d flights", id, n)
		}
		g.mu.Unlock()
	}
	rs.s.gatesMu.Unlock()
	if hs := rs.openHolds(); len(hs) != 0 {
		t.Errorf("quiesce: open holds %+v", hs)
	}
	rs.s.pumpsMu.Lock()
	pumps := len(rs.s.pumps)
	rs.s.pumpsMu.Unlock()
	rs.s.queue.mu.Lock()
	queued := len(rs.s.queue.pending)
	rs.s.queue.mu.Unlock()
	if pumps != 0 || queued != 0 {
		t.Errorf("quiesce: %d upstreams, %d queued", pumps, queued)
	}
}

// onlyFlight is the one registered flight.
func (ts *testServer) onlyFlight() *flight {
	ts.t.Helper()
	ts.s.reg.mu.Lock()
	defer ts.s.reg.mu.Unlock()
	if len(ts.s.reg.flights) != 1 {
		ts.t.Fatalf("%d flights registered, want 1", len(ts.s.reg.flights))
	}
	for f := range ts.s.reg.flights {
		return f
	}
	return nil
}

// pauseAt is a hook that signals at, then waits for release, once. It
// also lets go when its test ends, so a test failing mid-row never leaves
// a handler or a pump stuck for the cleanups to wait on.
type pauseAt struct {
	once    sync.Once
	at      chan struct{}
	release chan struct{}
	ended   <-chan struct{}
}

func newPause(t *testing.T) *pauseAt {
	return &pauseAt{at: make(chan struct{}), release: make(chan struct{}), ended: t.Context().Done()}
}

func (p *pauseAt) hook() {
	p.once.Do(func() {
		close(p.at)
		select {
		case <-p.release:
		case <-p.ended:
		}
	})
}

func (p *pauseAt) reached(t *testing.T) { t.Helper(); recv(t, p.at, "the pause point") }
func (p *pauseAt) let()                 { close(p.release) }

// stallListener hands the gateway's HTTP server stallConns and keeps them
// in accept order, so a test can stall the connection of one client.
type stallListener struct {
	net.Listener
	mu    sync.Mutex
	conns []*stallConn
	added chan struct{} // closed and replaced on every accept
}

func (l *stallListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	sc := &stallConn{Conn: c, resume: make(chan struct{}), blocked: make(chan struct{}, 1), closed: make(chan struct{})}
	l.mu.Lock()
	l.conns = append(l.conns, sc)
	close(l.added)
	l.added = make(chan struct{})
	l.mu.Unlock()
	return sc, nil
}

// conn waits for the i-th accepted connection (from 0).
func (l *stallListener) conn(t *testing.T, i int) *stallConn {
	t.Helper()
	give := time.After(10 * time.Second)
	for {
		l.mu.Lock()
		if i < len(l.conns) {
			c := l.conns[i]
			l.mu.Unlock()
			return c
		}
		ch := l.added
		l.mu.Unlock()
		select {
		case <-ch:
		case <-give:
			t.Fatalf("connection %d never accepted", i)
		}
	}
}

func (l *stallListener) resumeAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		c.unstall()
	}
}

// stallConn is the gateway's side of one client connection. It counts
// every byte handed to the client's socket and every write attempted.
// Stalled, it stands for a client that stopped reading with its socket
// buffers full: a write blocks until the connection's write deadline
// (wall time, as the kernel's), then fails with nothing written; one
// with no deadline blocks until unstalled or closed.
type stallConn struct {
	net.Conn
	written  atomic.Int64 // bytes the client's socket accepted
	attempts atomic.Int64 // Write calls, failed ones included

	mu       sync.Mutex
	deadline time.Time
	stalled  bool
	resume   chan struct{} // closed by unstall
	blocked  chan struct{} // receives once per write that blocks
	closed   chan struct{}
	once     sync.Once
}

func (c *stallConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(t)
}

func (c *stallConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *stallConn) stall() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stalled = true
}

func (c *stallConn) unstall() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stalled {
		c.stalled = false
		close(c.resume)
		c.resume = make(chan struct{})
	}
}

func (c *stallConn) Write(p []byte) (int, error) {
	c.attempts.Add(1)
	c.mu.Lock()
	stalled, dl, resume := c.stalled, c.deadline, c.resume
	c.mu.Unlock()
	if stalled {
		select {
		case c.blocked <- struct{}{}:
		default:
		}
		var expired <-chan time.Time
		if !dl.IsZero() {
			tm := time.NewTimer(time.Until(dl))
			defer tm.Stop()
			expired = tm.C
		}
		select {
		case <-resume:
		case <-expired:
			return 0, os.ErrDeadlineExceeded
		case <-c.closed:
			return 0, net.ErrClosed
		}
	}
	n, err := c.Conn.Write(p)
	c.written.Add(int64(n))
	return n, err
}

func (c *stallConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}
