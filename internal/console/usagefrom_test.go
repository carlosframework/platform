package console

// The attribution start, usage/instances/@from.json (instance usage design
// §4): written once the hostname history is held verified active with the
// switch on, never while the check is pending, and moved only forward, and
// only on a real break.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/usage"
)

// usageT0 is the tests' fake now: mid January 2027, UTC.
var usageT0 = time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)

// The activations the tests hold.
var (
	usageAt1 = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	usageAt2 = time.Date(2027, 1, 18, 9, 0, 0, 0, time.UTC)
)

// holdHosts sets the process's held hostname history, as the hostsused
// tests do (historyActive): the state and the start-up check's result.
func holdHosts(srv *Server, st provision.HostsState, verified bool) {
	srv.hosts.mu.Lock()
	defer srv.hosts.mu.Unlock()
	srv.hosts.state = st
	srv.hosts.verified = verified
}

func activeAt(at time.Time) provision.HostsState {
	return provision.HostsState{Mode: provision.HostsModeActive, At: at}
}

// storeUsageFrom is @from as the store holds it, ok false when absent.
func storeUsageFrom(t *testing.T, st release.Store) (usage.InstanceFrom, bool) {
	t.Helper()
	raw, _, err := st.Get(context.Background(), usage.InstanceFromKey)
	if errors.Is(err, os.ErrNotExist) {
		return usage.InstanceFrom{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var f usage.InstanceFrom
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f, true
}

// seedUsageFrom writes @from as an earlier console would have.
func seedUsageFrom(t *testing.T, st release.Store, from string, at time.Time) {
	t.Helper()
	raw, err := json.Marshal(usage.InstanceFrom{From: from, Activation: at})
	if err != nil {
		t.Fatal(err)
	}
	_, etag, err := st.Get(context.Background(), usage.InstanceFromKey)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := st.Put(context.Background(), usage.InstanceFromKey, raw, etag); err != nil {
		t.Fatal(err)
	}
}

// writeHostsMode writes the history's state to the store, as activation
// (offline) would.
func writeHostsMode(t *testing.T, st release.Store, hs provision.HostsState) {
	t.Helper()
	ctx := context.Background()
	_, etag, err := provision.ReadHostsState(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provision.WriteHostsState(ctx, st, hs, etag); err != nil {
		t.Fatal(err)
	}
}

func sameFrom(a, b usage.InstanceFrom) bool {
	return a.From == b.From && a.Activation.Equal(b.Activation)
}

func TestFirstOfNextMonth(t *testing.T) {
	for _, c := range []struct {
		now  time.Time
		want string
	}{
		{usageT0, "2027-02-01"},
		{time.Date(2027, 12, 31, 23, 59, 59, 0, time.UTC), "2028-01-01"},
		{time.Date(2027, 1, 31, 23, 30, 0, 0, time.FixedZone("x", -2*3600)), "2027-03-01"}, // 01:30 UTC on 1 February
	} {
		if got := firstOfNextMonth(c.now); got != c.want {
			t.Errorf("firstOfNextMonth(%s) = %s, want %s", c.now, got, c.want)
		}
	}
}

// TestUsageFromWrittenOnlyWhenActiveVerifiedOn: @from is written only when
// the history is held active and verified with the switch on, as the next
// month's first day; pending is 503 and not active is 409, touching
// nothing.
func TestUsageFromWrittenOnlyWhenActiveVerifiedOn(t *testing.T) {
	ctx := context.Background()
	fx := usageFixture(t, true)
	for _, c := range []struct {
		name     string
		st       provision.HostsState
		verified bool
		claim    bool
		status   int
		msg      string
	}{
		{"unread", provision.HostsState{}, false, false, http.StatusServiceUnavailable, msgUsagePending},
		{"incomplete", provision.HostsState{Mode: provision.HostsModeIncomplete}, true, false, http.StatusConflict, msgUsageNotActive},
		{"invalidated", provision.HostsState{Mode: provision.HostsModeInvalidated, At: usageAt1}, true, false, http.StatusConflict, msgUsageNotActive},
		{"active, unverified", activeAt(usageAt1), false, false, http.StatusServiceUnavailable, msgUsagePending},
		{"host claims", activeAt(usageAt1), true, true, http.StatusConflict, msgUsageNotActive},
	} {
		holdHosts(fx.srv, c.st, c.verified)
		fx.srv.cfg.HostClaim = c.claim
		v, err := fx.srv.usageFromCheck(ctx, usageT0)
		fx.srv.cfg.HostClaim = false
		if err != nil || v.Status != c.status || v.Msg != c.msg {
			t.Errorf("%s: check = %+v %v, want %d %q", c.name, v, err, c.status, c.msg)
		}
		if f, ok := storeUsageFrom(t, fx.rel); ok {
			t.Fatalf("%s: @from written: %+v", c.name, f)
		}
	}

	holdHosts(fx.srv, activeAt(usageAt1), true)
	v, err := fx.srv.usageFromCheck(ctx, usageT0)
	want := usage.InstanceFrom{From: "2027-02-01", Activation: usageAt1}
	if err != nil || v.Status != 0 || !sameFrom(v.From, want) {
		t.Fatalf("active and verified: check = %+v %v, want ok %+v", v, err, want)
	}
	if f, ok := storeUsageFrom(t, fx.rel); !ok || !sameFrom(f, want) {
		t.Fatalf("@from = %+v %v, want %+v", f, ok, want)
	}

	// Switched off: nothing is written, whatever the history.
	off := usageFixture(t, false)
	holdHosts(off.srv, activeAt(usageAt1), true)
	if v, err := off.srv.usageFromCheck(ctx, usageT0); err == nil {
		t.Errorf("switch off: check = %+v, want an error", v)
	}
	if f, ok := storeUsageFrom(t, off.rel); ok {
		t.Fatalf("switch off: @from written: %+v", f)
	}
	done := make(chan struct{})
	go func() {
		off.srv.runUsageFrom(ctx, nil)
		close(done)
	}()
	<-done // a nil tick never fires: it returned at once
}

// TestUsageFromPendingKeepsExisting: a check pending, then verified, holds
// the @from already there unchanged: a restart never costs a month.
func TestUsageFromPendingKeepsExisting(t *testing.T) {
	ctx := context.Background()
	fx := usageFixture(t, true)
	seedUsageFrom(t, fx.rel, "2027-01-01", usageAt1)
	want := usage.InstanceFrom{From: "2027-01-01", Activation: usageAt1}

	holdHosts(fx.srv, activeAt(usageAt1), false)
	if v, err := fx.srv.usageFromCheck(ctx, usageT0); err != nil || v.Status != http.StatusServiceUnavailable {
		t.Fatalf("pending: check = %+v %v, want 503", v, err)
	}
	holdHosts(fx.srv, activeAt(usageAt1), true)
	v, err := fx.srv.usageFromCheck(ctx, usageT0)
	if err != nil || v.Status != 0 || !sameFrom(v.From, want) {
		t.Fatalf("verified: check = %+v %v, want ok %+v", v, err, want)
	}
	if f, _ := storeUsageFrom(t, fx.rel); !sameFrom(f, want) {
		t.Fatalf("@from = %+v, want it unchanged %+v", f, want)
	}
}

// TestUsageFromBreakMovesForward: a held state with another At moves From
// to the month after now, never back.
func TestUsageFromBreakMovesForward(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		old, want string
	}{
		{"2027-01-01", "2027-02-01"},
		{"2027-06-01", "2027-06-01"},
	} {
		fx := usageFixture(t, true)
		seedUsageFrom(t, fx.rel, c.old, usageAt1)
		holdHosts(fx.srv, activeAt(usageAt2), true)
		want := usage.InstanceFrom{From: c.want, Activation: usageAt2}
		v, err := fx.srv.usageFromCheck(ctx, usageT0)
		if err != nil || v.Status != 0 || !sameFrom(v.From, want) {
			t.Fatalf("old %s: check = %+v %v, want ok %+v", c.old, v, err, want)
		}
		if f, _ := storeUsageFrom(t, fx.rel); !sameFrom(f, want) {
			t.Fatalf("old %s: @from = %+v, want %+v", c.old, f, want)
		}
	}
}

// usageFromRaceStore holds every read of @from until two have read it, so
// two consoles both find it absent and both try the create.
type usageFromRaceStore struct {
	release.Store
	mu      sync.Mutex
	reads   int
	both    chan struct{}
	puts    int
	putWins int
}

func (s *usageFromRaceStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := s.Store.Get(ctx, key)
	if key == usage.InstanceFromKey {
		// Answer only once both have read, so neither writes before the
		// other has seen the store.
		s.mu.Lock()
		s.reads++
		if s.reads == 2 {
			close(s.both)
		}
		s.mu.Unlock()
		select {
		case <-s.both:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return body, etag, err
}

func (s *usageFromRaceStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := s.Store.Put(ctx, key, body, ifMatch)
	if key == usage.InstanceFromKey {
		s.mu.Lock()
		s.puts++
		if err == nil {
			s.putWins++
		}
		s.mu.Unlock()
	}
	return etag, err
}

// TestUsageFromRacingCreate (Review Focus 5): two consoles racing the
// create; one Put wins and both hold its body, even when the loser would
// have written another From.
func TestUsageFromRacingCreate(t *testing.T) {
	race := &usageFromRaceStore{both: make(chan struct{})}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true,
		Tweak:        func(c *Config) { c.InstanceUsage = true },
		WrapReleases: func(st release.Store) release.Store { race.Store = st; return race }})
	other, err := NewServer(fx.srv.cfg, fx.st)
	if err != nil {
		t.Fatal(err)
	}
	holdHosts(fx.srv, activeAt(usageAt1), true)
	holdHosts(other, activeAt(usageAt1), true)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	got := make([]usageFromVerdict, 2)
	errs := make([]error, 2)
	for i, c := range []struct {
		srv *Server
		now time.Time
	}{{fx.srv, usageT0}, {other, usageT0.AddDate(0, 1, 0)}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = c.srv.usageFromCheck(ctx, c.now)
		}()
	}
	wg.Wait()
	for i := range got {
		if errs[i] != nil || got[i].Status != 0 {
			t.Fatalf("console %d: check = %+v %v", i, got[i], errs[i])
		}
	}
	stored, ok := storeUsageFrom(t, fx.rel)
	if !ok || !sameFrom(got[0].From, stored) || !sameFrom(got[1].From, stored) {
		t.Fatalf("held %+v and %+v, stored %+v %v: want both to hold the stored body", got[0].From, got[1].From, stored, ok)
	}
	if race.puts != 2 || race.putWins != 1 {
		t.Fatalf("puts = %d, won = %d; want two creates, one winning", race.puts, race.putWins)
	}
}

// hostsReadFailStore fails the history's mode read while fail is set.
type hostsReadFailStore struct {
	release.Store
	mu   sync.Mutex
	fail bool
}

func (s *hostsReadFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	fail := s.fail && key == provision.HostsModeKey
	s.mu.Unlock()
	if fail {
		return nil, "", errors.New("hosts mode: store unreachable")
	}
	return s.Store.Get(ctx, key)
}

// TestUsageFromUnreadIsPending: the start-up read fails (mode ""): the
// route is 503 and @from untouched. The read then succeeds and the check
// verifies: the existing @from is held unchanged.
func TestUsageFromUnreadIsPending(t *testing.T) {
	ctx := context.Background()
	fs := &hostsReadFailStore{fail: true}
	e := newUsageEnvWith(t, func(st release.Store) release.Store { fs.Store = st; return fs })
	writeHostsMode(t, e.fx.rel, activeAt(usageAt1))
	e.fx.srv.hosts.reset()
	if _, err := e.fx.srv.hostsMode(ctx); err == nil {
		t.Fatal("the start-up read did not fail")
	}
	if st, _ := e.fx.srv.hostsCached(); st.Mode != "" {
		t.Fatalf("mode = %q, want unread", st.Mode)
	}
	status, body, hdr := e.get(t, "")
	if status != http.StatusServiceUnavailable || jsonField(t, body, "error") != msgUsagePending || hdr.Get("Retry-After") != "60" {
		t.Fatalf("route while unread = %d %s (Retry-After %q), want 503 %q", status, body, hdr.Get("Retry-After"), msgUsagePending)
	}
	want := usage.InstanceFrom{From: "2027-01-01", Activation: usageAt1}
	if f, _ := storeUsageFrom(t, e.fx.rel); !sameFrom(f, want) {
		t.Fatalf("@from = %+v, want untouched %+v", f, want)
	}

	fs.mu.Lock()
	fs.fail = false
	fs.mu.Unlock()
	if mode, err := e.fx.srv.hostsMode(ctx); err != nil || mode != provision.HostsModeActive {
		t.Fatalf("mode = %q %v, want active", mode, err)
	}
	e.fx.srv.hosts.mu.Lock()
	e.fx.srv.hosts.verified = true // the start-up check passed
	e.fx.srv.hosts.mu.Unlock()
	if status, body, _ := e.get(t, ""); status != http.StatusOK {
		t.Fatalf("route once verified = %d %s, want 200", status, body)
	}
	if f, _ := storeUsageFrom(t, e.fx.rel); !sameFrom(f, want) {
		t.Fatalf("@from = %+v, want unchanged %+v", f, want)
	}
}

// TestUsageFromSelfInvalidation: with @from held, the console invalidating
// its own history makes the route 409; a restart reading active with a new
// At, once verified, moves From to the month after now.
func TestUsageFromSelfInvalidation(t *testing.T) {
	ctx := context.Background()
	e := newUsageEnv(t)
	writeHostsMode(t, e.fx.rel, activeAt(usageAt1))
	e.fx.srv.hosts.reset()
	if _, err := e.fx.srv.hostsMode(ctx); err != nil {
		t.Fatal(err)
	}
	holdHosts(e.fx.srv, activeAt(usageAt1), true)
	if status, body, _ := e.get(t, ""); status != http.StatusOK {
		t.Fatalf("route = %d %s, want 200", status, body)
	}

	if err := e.fx.srv.invalidateHosts(ctx, "a record the history does not cover"); err != nil {
		t.Fatal(err)
	}
	if status, body, _ := e.get(t, ""); status != http.StatusConflict || jsonField(t, body, "error") != msgUsageNotActive {
		t.Fatalf("route after invalidation = %d %s, want 409 %q", status, body, msgUsageNotActive)
	}

	// Reactivated offline with a new At, then a restart.
	writeHostsMode(t, e.fx.rel, activeAt(usageAt2))
	e.fx.srv.hosts.reset()
	if mode, err := e.fx.srv.hostsMode(ctx); err != nil || mode != provision.HostsModeActive {
		t.Fatalf("mode = %q %v, want active", mode, err)
	}
	e.fx.srv.hosts.mu.Lock()
	e.fx.srv.hosts.verified = true
	e.fx.srv.hosts.mu.Unlock()
	status, body, _ := e.get(t, "2027-01")
	if status != http.StatusConflict || jsonField(t, body, "first_month") != "2027-02" {
		t.Fatalf("route for January after the break = %d %s, want 409 naming 2027-02", status, body)
	}
	want := usage.InstanceFrom{From: "2027-02-01", Activation: usageAt2}
	if f, _ := storeUsageFrom(t, e.fx.rel); !sameFrom(f, want) {
		t.Fatalf("@from = %+v, want %+v", f, want)
	}
}

// TestRunUsageFromStopsOnceHeld: the start-up loop checks on each tick
// until @from is held, then returns.
func TestRunUsageFromStopsOnceHeld(t *testing.T) {
	fx := usageFixture(t, true)
	fx.srv.usageNow = func() time.Time { return usageT0 }
	holdHosts(fx.srv, activeAt(usageAt1), false)
	tick := make(chan time.Time)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		fx.srv.runUsageFrom(ctx, tick)
		close(done)
	}()
	tick <- usageT0 // the first check was pending; this is the second
	if _, ok := storeUsageFrom(t, fx.rel); ok {
		t.Fatal("@from written while pending")
	}
	holdHosts(fx.srv, activeAt(usageAt1), true)
	select {
	case tick <- usageT0:
	case <-done:
	}
	<-done
	if f, ok := storeUsageFrom(t, fx.rel); !ok || f.From != "2027-02-01" {
		t.Fatalf("@from = %+v %v, want 2027-02-01", f, ok)
	}
}

// usageFromBlockStore holds the first read of @from until its context
// ends, and records how it ended.
type usageFromBlockStore struct {
	release.Store
	mu          sync.Mutex
	reads       int
	blocked     chan struct{} // closed when the first read is held
	released    chan struct{} // closed when it gave up
	err         error
	hadDeadline bool
}

func newUsageFromBlockStore() *usageFromBlockStore {
	return &usageFromBlockStore{blocked: make(chan struct{}), released: make(chan struct{})}
}

func (s *usageFromBlockStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == usage.InstanceFromKey {
		s.mu.Lock()
		s.reads++
		first := s.reads == 1
		s.mu.Unlock()
		if first {
			_, dl := ctx.Deadline()
			close(s.blocked)
			<-ctx.Done()
			s.mu.Lock()
			s.err, s.hadDeadline = ctx.Err(), dl
			s.mu.Unlock()
			close(s.released)
			return nil, "", ctx.Err()
		}
	}
	return s.Store.Get(ctx, key)
}

func usageFromBlockFixture(t *testing.T, bs *usageFromBlockStore) *consoleFixture {
	t.Helper()
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true,
		Tweak:        func(c *Config) { c.InstanceUsage = true },
		WrapReleases: func(st release.Store) release.Store { bs.Store = st; return bs }})
	fx.srv.usageNow = func() time.Time { return usageT0 }
	holdHosts(fx.srv, activeAt(usageAt1), true)
	return fx
}

// TestUsageFromWaitGivesUp (review R1 P2): while the start-up check is
// stalled on the store, a request waiting for it answers 503 at its own
// deadline rather than waiting with it.
func TestUsageFromWaitGivesUp(t *testing.T) {
	bs := newUsageFromBlockStore()
	fx := usageFromBlockFixture(t, bs)
	tok := serviceToken(t, fx.st, OpsAccountID, "meter", "kass", svcrole.Usage)
	runCtx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		fx.srv.runUsageFrom(runCtx, nil)
		close(done)
	}()
	defer func() {
		stop()
		<-done
	}()
	<-bs.blocked

	reqCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/usage?month=2027-01", nil).WithContext(reqCtx)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		fx.srv.ServeHTTP(rec, req)
		close(served)
	}()
	select {
	case <-served:
	case <-bs.released:
		t.Fatal("the stalled check ended before the request answered")
	}
	if rec.Code != http.StatusServiceUnavailable || jsonField(t, rec.Body.String(), "error") != msgUsageUnreadable || rec.Header().Get("Retry-After") != "60" {
		t.Fatalf("request waiting on a stalled check = %d %s (Retry-After %q), want 503 %q", rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"), msgUsageUnreadable)
	}

	// The check itself gives up at its own context too.
	ctx, cancelCheck := context.WithCancel(context.Background())
	cancelCheck()
	if _, err := fx.srv.usageFromCheck(ctx, usageT0); !errors.Is(err, context.Canceled) {
		t.Fatalf("check with an ended context = %v, want context.Canceled", err)
	}
}

// TestUsageFromAttemptBounded (review R1 P2): each start-up attempt has
// its own deadline; the stalled one times out, and the next succeeds.
func TestUsageFromAttemptBounded(t *testing.T) {
	old := usageFromAttemptTimeout
	usageFromAttemptTimeout = 50 * time.Millisecond
	t.Cleanup(func() { usageFromAttemptTimeout = old })
	bs := newUsageFromBlockStore()
	fx := usageFromBlockFixture(t, bs)
	tick := make(chan time.Time)
	done := make(chan struct{})
	go func() {
		fx.srv.runUsageFrom(context.Background(), tick)
		close(done)
	}()
	<-bs.released
	bs.mu.Lock()
	err, dl := bs.err, bs.hadDeadline
	bs.mu.Unlock()
	if !dl || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the stalled attempt ended with %v (deadline %v), want its own deadline", err, dl)
	}
	select {
	case tick <- usageT0:
	case <-done:
	}
	<-done
	if f, ok := storeUsageFrom(t, fx.rel); !ok || f.From != "2027-02-01" {
		t.Fatalf("@from = %+v %v, want the next attempt to write 2027-02-01", f, ok)
	}
}
