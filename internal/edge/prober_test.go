package edge

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// waitFor polls cond until it holds or within elapses. Every prober assertion
// is time-based (a probe tick has to land before state can move), so the
// windows here are deliberately generous — an order of magnitude above the
// tick they wait on — rather than exact: a loaded CI box must not turn a
// correct prober into a red build.
func waitFor(t *testing.T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !cond() {
		t.Fatalf("timed out after %s waiting for %s", within, what)
	}
}

// switchableBackend is an httptest server whose answer flips between the
// configured status and 200 under an atomic flag, plus a hit counter.
//
// The flag exists because the obvious alternative — reassigning
// srv.Config.Handler once the server is live — is a data race: net/http reads
// Server.Handler on every connection it serves, so mutating it while the
// prober is mid-tick is exactly the kind of race `-race` exists to catch.
func switchableBackend(t *testing.T, downStatus int) (*httptest.Server, *atomic.Bool, *atomic.Int64) {
	t.Helper()
	ok := new(atomic.Bool)
	hits := new(atomic.Int64)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if ok.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(downStatus)
	}))
	t.Cleanup(ts.Close)
	return ts, ok, hits
}

func TestProberFailsAwayAndBack(t *testing.T) {
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(healthy.Close)
	flaky, flakyOK, _ := switchableBackend(t, http.StatusInternalServerError)

	healthyAddr := healthy.Listener.Addr().String()
	flakyAddr := flaky.Listener.Addr().String()
	spec := probeSpec{
		Host:  "m.example.com",
		Addrs: []string{healthyAddr, flakyAddr},
		Health: provision.Health{
			Path: "/", Status: 200, IntervalMS: 20, FailAfter: 3, RiseAfter: 2,
		}.WithDefaults(),
	}

	p := newProberSet()
	defer p.Stop()
	// Optimism: a fresh Sync must not 503 a healthy fleet while the first
	// probes run, so both upstreams are live before any probe has landed.
	p.Sync(map[string]probeSpec{"m.example.com": spec})
	if live := p.Live("m.example.com"); len(live) != 2 {
		t.Fatalf("live immediately after Sync = %v, want both upstreams (all start live)", live)
	}

	waitFor(t, 2*time.Second, "the 500ing upstream to fail away", func() bool {
		return len(p.Live("m.example.com")) == 1
	})
	if live := p.Live("m.example.com"); live[0] != healthyAddr {
		t.Fatalf("live = %v, want only the healthy upstream %s", live, healthyAddr)
	}
	st := p.State()["m.example.com"]
	if len(st) != 2 {
		t.Fatalf("State() = %v, want one entry per upstream", st)
	}
	down := st[1]
	if down.Addr != flakyAddr || down.Up {
		t.Fatalf("State()[1] = %+v, want %s down", down, flakyAddr)
	}
	if down.Fails < 3 {
		t.Errorf("down upstream Fails = %d, want >= FailAfter (3)", down.Fails)
	}
	if down.LastError == "" {
		t.Error("down upstream LastError is empty, want the wrong-status reason")
	}
	if down.Since.IsZero() {
		t.Error("down upstream Since is zero, want the transition time")
	}

	// The flaky upstream recovers → rejoins after RiseAfter passes.
	flakyOK.Store(true)
	waitFor(t, 2*time.Second, "the recovered upstream to rejoin", func() bool {
		return len(p.Live("m.example.com")) == 2
	})
	if got := p.State()["m.example.com"][1]; !got.Up || got.Fails != 0 || got.LastError != "" {
		t.Errorf("recovered upstream = %+v, want up with cleared fails/error", got)
	}
}

func TestProberSendsConfiguredHostHeader(t *testing.T) {
	var mu sync.Mutex
	var seenHost, seenPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenHost, seenPath = r.Host, r.URL.Path
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)
	saw := func() (string, string) {
		mu.Lock()
		defer mu.Unlock()
		return seenHost, seenPath
	}

	// HostHeader set: it wins over the route host, so a shared upstream that
	// vhosts on Host can be probed on the name it actually answers to.
	p := newProberSet()
	p.Sync(map[string]probeSpec{"m.example.com": {
		Host:  "m.example.com",
		Addrs: []string{ts.Listener.Addr().String()},
		Health: provision.Health{
			Path: "/up", Status: 200, HostHeader: "probe.internal", IntervalMS: 20,
		}.WithDefaults(),
	}})
	waitFor(t, 2*time.Second, "the first probe with an explicit host header", func() bool {
		h, _ := saw()
		return h != ""
	})
	if h, path := saw(); h != "probe.internal" || path != "/up" {
		t.Fatalf("probe hit Host=%q path=%q, want probe.internal /up", h, path)
	}
	p.Stop()

	mu.Lock()
	seenHost, seenPath = "", ""
	mu.Unlock()

	// HostHeader unset: the route host is substituted — WithDefaults
	// deliberately leaves HostHeader empty so the prober can see "unset".
	p2 := newProberSet()
	defer p2.Stop()
	p2.Sync(map[string]probeSpec{"m.example.com": {
		Host:   "m.example.com",
		Addrs:  []string{ts.Listener.Addr().String()},
		Health: provision.Health{IntervalMS: 20}.WithDefaults(),
	}})
	waitFor(t, 2*time.Second, "the first probe with a defaulted host header", func() bool {
		h, _ := saw()
		return h != ""
	})
	if h, path := saw(); h != "m.example.com" || path != "/" {
		t.Fatalf("probe hit Host=%q path=%q, want the route host m.example.com and /", h, path)
	}
}

func TestSyncStopsVanishedHosts(t *testing.T) {
	backend, ok, hits := switchableBackend(t, http.StatusInternalServerError)
	ok.Store(true)

	p := newProberSet()
	defer p.Stop()
	spec := probeSpec{
		Host:   "m.example.com",
		Addrs:  []string{backend.Listener.Addr().String()},
		Health: provision.Health{IntervalMS: 20}.WithDefaults(),
	}
	p.Sync(map[string]probeSpec{"m.example.com": spec})
	waitFor(t, 2*time.Second, "the host to be probed at least twice", func() bool {
		return hits.Load() >= 2
	})

	// An unchanged Sync must NOT restart the prober (Reload runs on every
	// fingerprint move; restarting would reset every counter and re-probe
	// the fleet from scratch each time an unrelated route changed).
	before := p.State()["m.example.com"][0].Since
	p.Sync(map[string]probeSpec{"m.example.com": spec})
	if after := p.State()["m.example.com"][0].Since; !after.Equal(before) {
		t.Errorf("unchanged Sync restarted the prober (Since %v -> %v)", before, after)
	}

	// The host vanishes: its goroutine is stopped before Sync returns, so
	// the hit count is frozen from here on — no settle window needed.
	p.Sync(map[string]probeSpec{})
	if st := p.State(); len(st) != 0 {
		t.Fatalf("State() = %v, want empty after the host vanished", st)
	}
	if live := p.Live("m.example.com"); len(live) != 0 {
		t.Fatalf("Live() = %v, want empty after the host vanished", live)
	}
	frozen := hits.Load()
	time.Sleep(150 * time.Millisecond) // >> the 20ms interval it was probing at
	if now := hits.Load(); now != frozen {
		t.Fatalf("backend hit %d more time(s) after Sync dropped the host — goroutine leaked", now-frozen)
	}
}

func TestEjectIsImmediateAndProbeRejoins(t *testing.T) {
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(a.Close)
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(b.Close)
	aAddr, bAddr := a.Listener.Addr().String(), b.Listener.Addr().String()

	p := newProberSet()
	defer p.Stop()
	p.Sync(map[string]probeSpec{"m.example.com": {
		Host:  "m.example.com",
		Addrs: []string{aAddr, bAddr},
		Health: provision.Health{
			Path: "/", Status: 200, IntervalMS: 20, FailAfter: 3, RiseAfter: 2,
		}.WithDefaults(),
	}})
	waitFor(t, 2*time.Second, "both upstreams live", func() bool {
		return len(p.Live("m.example.com")) == 2
	})

	// Eject is the in-request dial-failure fast path: the drop is visible on
	// the very next Live(), with no probe tick in between.
	p.Eject("m.example.com", aAddr)
	live := p.Live("m.example.com")
	if len(live) != 1 || live[0] != bAddr {
		t.Fatalf("live right after Eject = %v, want only %s", live, bAddr)
	}
	got := p.State()["m.example.com"][0]
	if got.Addr != aAddr || got.Up {
		t.Fatalf("ejected upstream state = %+v, want %s down", got, aAddr)
	}
	if got.Fails != 3 {
		t.Errorf("ejected upstream Fails = %d, want FailAfter (3)", got.Fails)
	}
	if got.LastError == "" {
		t.Error("ejected upstream LastError is empty, want the ejection reason")
	}

	// The upstream was never actually unhealthy, so probe passes rejoin it.
	waitFor(t, 2*time.Second, "the ejected upstream to rejoin on probe passes", func() bool {
		return len(p.Live("m.example.com")) == 2
	})

	// Ejecting an addr this host does not have (or an unknown host) is a
	// no-op, not a panic: the proxy can race a Reload that dropped either.
	p.Eject("m.example.com", "203.0.113.9:1")
	p.Eject("nobody.example.com", aAddr)
	if len(p.Live("m.example.com")) != 2 {
		t.Fatalf("stray Eject disturbed the live set: %v", p.Live("m.example.com"))
	}
}

// TestProberClampsZeroIntervalToTheDefault is the defensive half of the
// controller amendment: mint-time defaulting (WithDefaults) is NOT the only
// writer of a route's health JSON — SetUpstreams (and the PATCH endpoint that
// follows it) can write the object directly — so a spec that reaches the
// prober with interval_ms 0 must be clamped here, not tight-loop against a
// customer's upstream at whatever rate the network allows.
func TestProberClampsZeroIntervalToTheDefault(t *testing.T) {
	backend, ok, hits := switchableBackend(t, http.StatusInternalServerError)
	ok.Store(true)

	p := newProberSet()
	defer p.Stop()
	// Deliberately NOT WithDefaults()ed — this is the un-defaulted shape a
	// direct health-JSON writer can produce.
	p.Sync(map[string]probeSpec{"m.example.com": {
		Host:   "m.example.com",
		Addrs:  []string{backend.Listener.Addr().String()},
		Health: provision.Health{Path: "/", Status: 200},
	}})
	waitFor(t, 2*time.Second, "the first probe", func() bool { return hits.Load() >= 1 })

	time.Sleep(400 * time.Millisecond)
	// At the clamped 2000ms cadence this window holds one probe (the
	// immediate first one) and possibly a second on a slow box. An unclamped
	// zero interval would be in the hundreds or thousands.
	if n := hits.Load(); n > 5 {
		t.Fatalf("backend probed %d times in ~400ms — zero interval was not clamped to 2000ms", n)
	}
}

// TestProberClampsZeroFailAndRiseCounts is the other half of the same
// amendment: a zero fail_after must not fail an upstream away on a single
// blip, and a zero rise_after must not rejoin it on a single pass.
func TestProberClampsZeroFailAndRiseCounts(t *testing.T) {
	backend, ok, hits := switchableBackend(t, http.StatusInternalServerError)

	p := newProberSet()
	defer p.Stop()
	p.Sync(map[string]probeSpec{"m.example.com": {
		Host:  "m.example.com",
		Addrs: []string{backend.Listener.Addr().String()},
		// Interval is set (the clamp for it has its own test); the counts
		// are the zeroes under test.
		Health: provision.Health{Path: "/", Status: 200, IntervalMS: 20},
	}})

	waitFor(t, 2*time.Second, "the failing upstream to go down", func() bool {
		return len(p.Live("m.example.com")) == 0
	})
	atDown := hits.Load()
	if atDown < 3 {
		t.Fatalf("upstream went down after %d probe(s), want >= FailAfter's clamped 3", atDown)
	}

	ok.Store(true)
	waitFor(t, 2*time.Second, "the recovered upstream to rejoin", func() bool {
		return len(p.Live("m.example.com")) == 1
	})
	if n := hits.Load(); n < atDown+2 {
		t.Fatalf("upstream rejoined after %d pass(es), want >= RiseAfter's clamped 2", n-atDown)
	}
}

// TestProberStateReturnsCopies pins the Task 6 contract: the status snapshot
// serializes what State() returns while probes keep running, so the snapshot
// must never share a slice with the live table.
func TestProberStateReturnsCopies(t *testing.T) {
	backend, ok, _ := switchableBackend(t, http.StatusInternalServerError)
	ok.Store(true)

	p := newProberSet()
	defer p.Stop()
	addr := backend.Listener.Addr().String()
	p.Sync(map[string]probeSpec{"m.example.com": {
		Host:   "m.example.com",
		Addrs:  []string{addr},
		Health: provision.Health{IntervalMS: 20}.WithDefaults(),
	}})

	st := p.State()
	st["m.example.com"][0].Addr = "clobbered"
	delete(st, "m.example.com")
	if again := p.State()["m.example.com"]; len(again) != 1 || again[0].Addr != addr {
		t.Fatalf("State() = %v after a caller mutated its copy, want the live table intact", again)
	}
	live := p.Live("m.example.com")
	if len(live) != 1 {
		t.Fatalf("Live() = %v, want the single upstream", live)
	}
	live[0] = "clobbered"
	if again := p.Live("m.example.com"); again[0] != addr {
		t.Fatalf("Live() = %v after a caller mutated its copy, want %s", again, addr)
	}
}
