package console

// The start-up check's timing and requests (#1789): a slow listing costs the
// time it takes, not a minute of refusals; a store that never answers keeps
// data-kind creates refused with S5; failed attempts are tried again at once
// with backoff and stop once one finishes or the console stops; the start
// never waits past its own deadline.

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// holdStore holds the calls hold picks until release is closed, or the
// call's context ends (as S3 does). entered gets a value each time a held
// call starts.
type holdStore struct {
	release.Store
	hold    func(op, key string) bool
	entered chan struct{}
	release chan struct{}
}

func newHoldStore(inner release.Store, hold func(op, key string) bool) *holdStore {
	return &holdStore{Store: inner, hold: hold, entered: make(chan struct{}, 16), release: make(chan struct{})}
}

func (h *holdStore) wait(ctx context.Context, op, key string) error {
	if !h.hold(op, key) {
		return nil
	}
	select {
	case h.entered <- struct{}{}:
	default:
	}
	select {
	case <-h.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *holdStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := h.wait(ctx, "list", prefix); err != nil {
		return nil, err
	}
	return h.Store.List(ctx, prefix)
}

func (h *holdStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := h.wait(ctx, "get", key); err != nil {
		return nil, "", err
	}
	return h.Store.Get(ctx, key)
}

func (h *holdStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if err := h.wait(ctx, "put", key); err != nil {
		return "", err
	}
	return h.Store.Put(ctx, key, body, ifMatch)
}

func holdAppsList(op, key string) bool { return op == "list" && key == "apps/" }

// waitDone waits for done to close.
func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not stop", what)
	}
}

// waitHostsCheck waits for this start's check to stop running.
func waitHostsCheck(t *testing.T, srv *Server) {
	t.Helper()
	srv.hosts.mu.Lock()
	done := srv.hosts.done
	srv.hosts.mu.Unlock()
	waitDone(t, done, "the start-up check")
}

// noRetry fails the test if the check waits to try again.
func noRetry(t *testing.T) func(context.Context, time.Duration) bool {
	return func(context.Context, time.Duration) bool {
		t.Error("the check waited to try again; the attempt it started should have finished it")
		return false
	}
}

// startExpiresWhenHeld starts the check under work, with a start whose
// wait ends as soon as h holds a call: main's 20 s running out mid-call. It
// returns once StartHostsCheck has returned.
func startExpiresWhenHeld(t *testing.T, srv *Server, work context.Context, h *holdStore) <-chan struct{} {
	t.Helper()
	start, cancel := context.WithCancel(context.Background())
	go func() {
		<-h.entered
		cancel()
	}()
	returned := make(chan struct{})
	var done <-chan struct{}
	go func() {
		defer close(returned)
		done = srv.StartHostsCheck(work, start)
	}()
	waitDone(t, returned, "the start")
	return done
}

func assertS5(t *testing.T, l lifetimesFx, host, when string) {
	t.Helper()
	if code, out := createAs(t, l, `{"host":"`+host+`"}`); code != http.StatusServiceUnavailable || ltErr(out) != msgHostsInvalidated {
		t.Fatalf("create %s = %d %s, want 503 S5", when, code, out)
	}
}

// TestStartupCheckSlowListingResumesCreatesAtOnce (#1789): the apps/ listing
// outlasts the start's budget (main's 20 s) but completes. Creates are
// refused (S5) while it runs and admitted the moment it completes, with no
// retry and no minute's wait.
func TestStartupCheckSlowListingResumesCreatesAtOnce(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	slow := newHoldStore(l.fx.srv.cfg.Releases, holdAppsList)
	l.fx.srv.cfg.Releases = slow
	l.fx.srv.hosts.reset()
	l.fx.srv.hosts.wait = noRetry(t)

	done := startExpiresWhenHeld(t, l.fx.srv, context.Background(), slow)
	assertS5(t, l, "early.shop.example.com", "while the listing runs")

	close(slow.release)
	waitDone(t, done, "the start-up check")
	if !l.fx.srv.hostsActive() {
		t.Fatal("the check did not pass when the listing completed")
	}
	if code, out := createAs(t, l, `{"host":"later.shop.example.com"}`); code != http.StatusCreated {
		t.Fatalf("create once the listing completed = %d %s", code, out)
	}
}

// TestStartupCheckStartNeverWaitsOnTheLock (#1789, U3): the mode's GET is
// held, with the history's lock taken around it. The start returns when its
// own wait ends, not when the GET's deadline does.
func TestStartupCheckStartNeverWaitsOnTheLock(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	held := newHoldStore(l.fx.srv.cfg.Releases, func(op, key string) bool { return op == "get" && key == provision.HostsModeKey })
	l.fx.srv.cfg.Releases = held
	l.fx.srv.hosts.reset()
	l.fx.srv.hosts.request = time.Hour // only the start's wait can end it
	l.fx.srv.hosts.wait = noRetry(t)
	work, stop := context.WithCancel(context.Background())
	done := startExpiresWhenHeld(t, l.fx.srv, work, held)
	select {
	case <-done:
		t.Fatal("the check ended while the mode's GET was held")
	default:
	}
	close(held.release)
	waitDone(t, done, "the start-up check")
	stop()
	if !l.fx.srv.hostsActive() {
		t.Fatal("the check did not pass once the GET answered")
	}
}

// TestStartupCheckHeldInvalidationIsBounded (#1789, U3): a breach whose
// mode write never answers ends at the request deadline, latched: creates
// are refused with S5 and the check stops.
func TestStartupCheckHeldInvalidationIsBounded(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	putHistoryRecord(t, l, "nomark.shop.example.com", "")
	held := newHoldStore(l.fx.srv.cfg.Releases, func(op, key string) bool { return op == "put" && key == provision.HostsModeKey })
	l.fx.srv.cfg.Releases = held
	l.fx.srv.hosts.reset()
	l.fx.srv.hosts.request = 20 * time.Millisecond
	l.fx.srv.hosts.wait = noRetry(t)
	done := l.fx.srv.StartHostsCheck(context.Background(), context.Background())
	waitDone(t, done, "the start-up check")
	st, _ := l.fx.srv.hostsCached()
	if st.Mode != provision.HostsModeInvalidated {
		t.Fatalf("held state = %+v, want invalidated (latched)", st)
	}
	assertS5(t, l, "after.shop.example.com", "with the invalidation unwritten")
}

// TestStartupCheckLateBreachUsesItsOwnStore (#1789, U2): a breach found
// after the start has replaced cfg.Releases is written through the store
// the check started with, and the check never reads the field again (run
// under -race).
func TestStartupCheckLateBreachUsesItsOwnStore(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	putHistoryRecord(t, l, "nomark.shop.example.com", "")
	slow := newHoldStore(l.fx.srv.cfg.Releases, holdAppsList)
	l.fx.srv.cfg.Releases = slow
	l.fx.srv.hosts.reset()
	l.fx.srv.hosts.wait = noRetry(t)
	done := startExpiresWhenHeld(t, l.fx.srv, context.Background(), slow)
	// As ConfigureClaimRuntime would, while the listing is held.
	l.fx.srv.cfg.Releases = failingWrites{slow.Store}
	close(slow.release)
	waitDone(t, done, "the start-up check")
	if st := modeOf(t, l); st.Mode != provision.HostsModeInvalidated || st.Reason == "" {
		t.Fatalf("stored state = %+v, want invalidated through the check's store", st)
	}
}

// failingWrites refuses every write: a store the check must not use.
type failingWrites struct{ release.Store }

func (f failingWrites) Put(context.Context, string, []byte, string) (string, error) {
	return "", errors.New("the check wrote through a store it did not start with")
}

// TestStartupCheckStoreNeverAnswersStaysClosed (#1789): when the listing
// never answers, each attempt ends at the listing's deadline and is tried
// again with the wait doubling from 1 s to the 1-minute cap, and data-kind
// creates stay refused with S5.
func TestStartupCheckStoreNeverAnswersStaysClosed(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	l.fx.srv.cfg.Releases = newHoldStore(l.fx.srv.cfg.Releases, holdAppsList)
	l.fx.srv.hosts.reset()
	l.fx.srv.hosts.listing = 5 * time.Millisecond
	var waits []time.Duration
	l.fx.srv.hosts.wait = func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return len(waits) < 8 // then the console stops
	}
	l.fx.srv.LoadHostsMode(context.Background())
	waitHostsCheck(t, l.fx.srv)
	m := time.Minute
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, m, m}; !slices.Equal(waits, want) {
		t.Fatalf("waits between attempts = %v, want %v", waits, want)
	}
	if l.fx.srv.hostsActive() {
		t.Fatal("the check passed with a store that never answered")
	}
	assertS5(t, l, "never.shop.example.com", "with the check unfinished")
	if st := modeOf(t, l); st.Mode != provision.HostsModeActive {
		t.Fatalf("state = %+v, want still active: a store that does not answer is not a breach", st)
	}
}

// partialList answers the apps/ listing with the keys and an error: a
// listing that broke part-way.
type partialList struct{ release.Store }

func (p partialList) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := p.Store.List(ctx, prefix)
	if prefix == "apps/" && err == nil {
		return keys, errors.New("the listing broke after some pages")
	}
	return keys, err
}

// TestStartupCheckPartialListingStaysClosed (#1789, U1): a listing that
// returns keys with an error is a failed attempt, whatever keys it brought.
func TestStartupCheckPartialListingStaysClosed(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	putHistoryRecord(t, l, "site.shop.example.com", "static")
	l.fx.srv.cfg.Releases = partialList{l.fx.srv.cfg.Releases}
	l.fx.srv.hosts.reset()
	var waits int
	l.fx.srv.hosts.wait = func(context.Context, time.Duration) bool {
		waits++
		return waits < 2
	}
	l.fx.srv.LoadHostsMode(context.Background())
	waitHostsCheck(t, l.fx.srv)
	if l.fx.srv.hostsActive() {
		t.Fatal("the check passed on a listing that returned an error")
	}
	assertS5(t, l, "partial.shop.example.com", "after a broken listing")
}

// TestStartupCheckStopsWithTheConsole (#1789, U4): a stop cancels the check
// during a listing and during the wait between attempts, and the check
// ends, so the stop can join it.
func TestStartupCheckStopsWithTheConsole(t *testing.T) {
	t.Run("during a listing", func(t *testing.T) {
		l := newLifetimesFx(t)
		forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
		held := newHoldStore(l.fx.srv.cfg.Releases, holdAppsList)
		l.fx.srv.cfg.Releases = held
		l.fx.srv.hosts.reset()
		l.fx.srv.hosts.wait = noRetry(t)
		work, stop := context.WithCancel(context.Background())
		done := startExpiresWhenHeld(t, l.fx.srv, work, held)
		stop()
		waitDone(t, done, "the start-up check")
		assertS5(t, l, "stopped.shop.example.com", "after the check stopped")
	})
	t.Run("during the wait", func(t *testing.T) {
		l := newLifetimesFx(t)
		forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
		c := &checkCounter{Store: l.fx.srv.cfg.Releases, n: map[string]int{}, failApps: 1 << 20}
		l.fx.srv.cfg.Releases = c
		l.fx.srv.hosts.reset()
		waiting := make(chan struct{}, 1)
		l.fx.srv.hosts.wait = func(ctx context.Context, _ time.Duration) bool {
			waiting <- struct{}{}
			return sleepCtx(ctx, time.Hour) // the real wait, long
		}
		work, stop := context.WithCancel(context.Background())
		done := l.fx.srv.StartHostsCheck(work, context.Background())
		<-waiting
		stop()
		waitDone(t, done, "the start-up check")
		if got := c.counts()["list apps/"]; got != 1 {
			t.Fatalf("apps/ listings = %d, want 1: no attempt after the stop", got)
		}
	})
}

// checkCounter counts the start-up check's store requests by kind, and
// fails the apps/ listing while failApps is above zero (one per attempt).
type checkCounter struct {
	release.Store
	mu       sync.Mutex
	n        map[string]int
	failApps int
}

func (c *checkCounter) count(k string) {
	c.mu.Lock()
	c.n[k]++
	c.mu.Unlock()
}

func (c *checkCounter) counts() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.n)
}

func (c *checkCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	switch {
	case key == provision.HostsModeKey:
		c.count("get mode")
	case provision.IsRecordKey(key):
		c.count("get record")
	default:
		c.count("get other")
	}
	return c.Store.Get(ctx, key)
}

func (c *checkCounter) List(ctx context.Context, prefix string) ([]string, error) {
	c.count("list " + prefix)
	if prefix == "apps/" {
		c.mu.Lock()
		fail := c.failApps > 0
		if fail {
			c.failApps--
		}
		c.mu.Unlock()
		if fail {
			return nil, errors.New("the bucket did not answer")
		}
	}
	return c.Store.List(ctx, prefix)
}

// TestStartupCheckRequests (#1789): the check's requests per attempt are
// the mode's GET (once, until it has been read), one whole-prefix listing
// of control/hosts-used/ and one of apps/, and a GET per record with no
// mark. A failed attempt is tried again after 1 s; once one passes, the
// check requests nothing more, even past a backoff interval.
func TestStartupCheckRequests(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	putHistoryRecord(t, l, "site.shop.example.com", "static")
	putHistoryRecord(t, l, "svc.shop.example.com", "service")
	putHistoryRecord(t, l, "marked.shop.example.com", "")
	if _, err := provision.MarkHostUsed(context.Background(), l.fx.rel, provision.HostUse{Host: "marked.shop.example.com", Source: "test"}); err != nil {
		t.Fatal(err)
	}
	c := &checkCounter{Store: l.fx.srv.cfg.Releases, n: map[string]int{}, failApps: 1}
	l.fx.srv.cfg.Releases = c
	l.fx.srv.hosts.reset()
	var waits []time.Duration
	l.fx.srv.hosts.wait = func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return true
	}
	l.fx.srv.LoadHostsMode(context.Background())
	waitHostsCheck(t, l.fx.srv)
	if !l.fx.srv.hostsActive() {
		t.Fatal("the check did not pass")
	}
	if want := []time.Duration{time.Second}; !slices.Equal(waits, want) {
		t.Fatalf("waits between attempts = %v, want %v", waits, want)
	}
	// Two attempts: the first failed at the apps/ listing, the second
	// passed. The mode was read once and held.
	want := map[string]int{
		"get mode":                          1,
		"list " + provision.HostsUsedPrefix: 2,
		"list apps/":                        2,
		"get record":                        2,
	}
	got := c.counts()
	if !maps.Equal(got, want) {
		t.Fatalf("requests = %v, want %v", got, want)
	}
	// Passed: the check has stopped running, and the store has had no
	// request since.
	l.fx.srv.hosts.mu.Lock()
	done := l.fx.srv.hosts.done
	l.fx.srv.hosts.mu.Unlock()
	select {
	case <-done:
	default:
		t.Fatal("the check is still running after it passed")
	}
	if after := c.counts(); !maps.Equal(after, got) {
		t.Fatalf("requests after the check passed = %v, want none beyond %v", after, got)
	}
}

// deafMarksList holds the marks listing until release is closed and, like
// DirStore, ignores its context; it counts the apps/ listings.
type deafMarksList struct {
	release.Store
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	apps    int
}

func (d *deafMarksList) List(ctx context.Context, prefix string) ([]string, error) {
	switch prefix {
	case provision.HostsUsedPrefix:
		d.entered <- struct{}{}
		<-d.release
	case "apps/":
		d.mu.Lock()
		d.apps++
		d.mu.Unlock()
	}
	return d.Store.List(ctx, prefix)
}

// TestStartupCheckStopDuringMarksListsNoApps (#1789, U7): a stop while the
// marks listing runs, on a store that finishes it anyway, starts no apps/
// listing.
func TestStartupCheckStopDuringMarksListsNoApps(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	deaf := &deafMarksList{Store: l.fx.srv.cfg.Releases, entered: make(chan struct{}, 1), release: make(chan struct{})}
	l.fx.srv.cfg.Releases = deaf
	l.fx.srv.hosts.reset()
	l.fx.srv.hosts.wait = noRetry(t)
	work, stop := context.WithCancel(context.Background())
	start, startDone := context.WithCancel(context.Background())
	go func() {
		<-deaf.entered
		stop()
		startDone()
		close(deaf.release)
	}()
	done := l.fx.srv.StartHostsCheck(work, start)
	waitDone(t, done, "the start-up check")
	deaf.mu.Lock()
	apps := deaf.apps
	deaf.mu.Unlock()
	if apps != 0 {
		t.Fatalf("apps/ listings after the stop = %d, want 0", apps)
	}
	assertS5(t, l, "stopped.shop.example.com", "after the check stopped")
}
