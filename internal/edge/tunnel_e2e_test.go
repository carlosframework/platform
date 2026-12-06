package edge

// The acceptance test issue #53 names: edge + fake remote host over a REAL
// reverse channel on loopback. Round-trip, header survival, kill-mid-flight,
// re-dial, and the reconnect bound (asserted, not narrated).
//
// The fake remote host is not a hand-rolled dialer: it runs
// internal/tunnelclient.Loop, the exact loop `carlos agent` runs on a Pi
// (internal/host/tunnel_client.go is a thin env-reading wrapper around it).
// That is the whole point of the extraction — a reconnect bound measured
// against a test double would prove nothing about the fleet.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// e2eReconnectBound is the promise: a channel that dies is back and serving
// within this. The client sleeps one jittered backoff step (250-375ms on a
// first loss, 500-750ms once it has doubled) before re-dialing, so the real
// figure is well under a second — the bound is deliberately loose enough that
// a loaded CI box cannot flake it, and tight enough that a regression to the
// 2s cap compounding, or to no reconnect at all, fails here.
const e2eReconnectBound = 5 * time.Second

func TestTunnelEndToEnd(t *testing.T) {
	reg := tunnelRoute(t, registry.Route{
		Host: "demo.example", Kind: "instance", Status: "ready", Tunnel: "pi-box",
	})
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The edge listens on loopback; both app traffic and the tunnel
	// registration ride this ONE listener — the no-new-port property.
	srv := httptest.NewServer(e)
	defer srv.Close()

	// The hub's reserved hostname has to be the name the host actually dials,
	// because the dialer sends the URL's host as its Host header and the edge
	// routes registration on that. On a loopback edge that name is the
	// listener's own address; in production it is the operator's
	// CARLOS_TUNNEL_HOST, resolved by DNS to the same 443.
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewTunnelHub(u.Hostname(), map[string]string{"pi-box": "sekrit"})
	e.EnableTunnels(hub)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}

	// Fake remote host: its "local edge" answers with a header + body, and
	// echoes Host and X-Forwarded-For so the test can prove header discipline
	// held all the way across the channel. /slow parks until released — that
	// is what makes the kill below genuinely mid-flight rather than a sleep
	// and a hope.
	inflight := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	appHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case inflight <- struct{}{}:
			default:
			}
			// Either the test lets it finish, or the stream dies under it —
			// which is what a real handler sees when the channel drops, and
			// what keeps this goroutine from outliving the connection.
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		w.Header().Set("X-App-Header", "survived")
		w.Header().Set("Carlos-Purge", "/should-be-stripped") // edge must strip
		fmt.Fprintf(w, "host=%s xff=%s", r.Host, r.Header.Get("X-Forwarded-For"))
	})
	stop := startFakeRemoteHost(t, srv.URL, "pi-box", "sekrit", appHandler)
	defer stop()

	waitForTunnelState(t, hub, "pi-box", "connected", e2eReconnectBound)

	do := func(path string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest("GET", srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "demo.example"
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request through tunnel: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(body)
	}

	resp, body := do("/")
	if resp.StatusCode != 200 || resp.Header.Get("X-App-Header") != "survived" {
		t.Fatalf("round-trip: %d %v", resp.StatusCode, resp.Header)
	}
	if resp.Header.Get("Carlos-Purge") != "" {
		t.Fatal("Carlos-Purge leaked to the client — purge discipline broken over tunnel")
	}
	if !strings.Contains(body, "host=demo.example") || !strings.Contains(body, "xff=127.") {
		t.Fatalf("host/XFF discipline broken: %q", body)
	}

	// Kill the channel out from under the host with a request PARKED inside
	// the remote handler, then assert three things: the in-flight request
	// fails fast rather than hanging, the host re-dials, and the next request
	// succeeds — all inside the bound.
	slowDone := make(chan int, 1)
	go func() {
		req, err := http.NewRequest("GET", srv.URL+"/slow", nil)
		if err != nil {
			slowDone <- -1
			return
		}
		req.Host = "demo.example"
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			slowDone <- 0 // the client saw the failure directly
			return
		}
		resp.Body.Close()
		slowDone <- resp.StatusCode
	}()
	select {
	case <-inflight:
	case <-time.After(e2eReconnectBound):
		t.Fatal("/slow never reached the remote host's handler")
	}

	// Unregister BEFORE closing, so the ordering is deterministic rather than
	// a race with the host's re-registration: once the entry is gone, State is
	// "" until the NEW channel lands, and a re-register can never be clobbered
	// by this teardown.
	hub.mu.Lock()
	dead := hub.conns["pi-box"]
	delete(hub.conns, "pi-box")
	hub.mu.Unlock()
	if dead == nil {
		t.Fatal("no live channel to kill — the hub lost it before the test did")
	}
	start := time.Now()
	dead.raw.Close()

	select {
	case code := <-slowDone:
		if code < 0 {
			t.Fatal("could not build the in-flight request")
		}
		if code == http.StatusOK {
			t.Fatal("the in-flight request succeeded after its channel died — the edge served bytes over a dead channel")
		}
	case <-time.After(e2eReconnectBound):
		t.Fatal("in-flight request neither completed nor failed after its channel died — it hung")
	}

	waitForTunnelState(t, hub, "pi-box", "connected", e2eReconnectBound)
	if resp, _ := do("/"); resp.StatusCode != 200 {
		t.Fatalf("post-reconnect request: %d", resp.StatusCode)
	}
	if d := time.Since(start); d > e2eReconnectBound {
		t.Fatalf("reconnect took %s, bound is %s", d, e2eReconnectBound)
	} else {
		t.Logf("reconnected and served in %s (bound %s)", d, e2eReconnectBound)
	}
}

// startFakeRemoteHost runs the production host-side loop against edgeURL and
// returns a stop func that cancels it and WAITS for it to exit — a loop still
// dialing after its test returned would log into the next test's output and
// hold a goroutine for the rest of the run.
func startFakeRemoteHost(t *testing.T, edgeURL, name, token string, handler http.Handler) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tunnelclient.Loop(ctx, tunnelclient.Config{
			URL: edgeURL, Name: name, Token: token, Handler: handler,
			Logf: func(format string, args ...any) { t.Logf("fake host: "+format, args...) },
		})
	}()
	return func() {
		cancel()
		wg.Wait() // no t.Logf after the test returns
	}
}

func waitForTunnelState(t *testing.T, hub *TunnelHub, name, want string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if hub.State(name) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("tunnel %s never reached state %q within %s", name, want, within)
}

// TestTunnelForwardsHoldMarkerAndSkipsCache: a hub forwarding a marked
// event-stream request down a tunnel does not classify or strip it (spec
// 2026-10-28 edge-held streams §3.1, §3.4); the receiving box's edge does,
// and holds the stream there without calling its activator. The hub's
// shared cache neither answers the marked request from a stored entry nor
// stores anything for it (§3.8, r2 P2-7). The box side is a real Edge
// behind the production tunnel client loop.
func TestTunnelForwardsHoldMarkerAndSkipsCache(t *testing.T) {
	const host = "shop.example.com"
	reg := tunnelRoute(t, registry.Route{
		Host: host, Kind: "instance", Status: "ready", Tunnel: "pi-box", Hibernate: true,
	})
	hubEdge, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	cache := NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes)
	hubEdge.EnableCache(cache)
	srv := httptest.NewServer(hubEdge)
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewTunnelHub(u.Hostname(), map[string]string{"pi-box": "sekrit"})
	hubEdge.EnableTunnels(hub)
	if err := hubEdge.Reload(); err != nil {
		t.Fatal(err)
	}
	// A stored answer for the marked URL: the hub must not replay it.
	putServed(t, hubEdge, CacheKey{Host: host, Method: http.MethodGet, Path: "/live", RawQuery: "carlos_hold=1"},
		&CachedResponse{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: []byte("data: stale\n\n"), StoredAt: time.Now(), TTL: time.Minute})

	// The box: its own edge, with a sleeping instance for host.
	boxReg := openReg(t)
	if err := boxReg.Upsert(registry.Route{Host: host, Kind: "instance", Addr: "127.0.0.1:1", Status: "ready", App: "web", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	act := &scriptActivator{}
	act.asleep.Store(true)
	boxEdge, err := New(boxReg, act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(boxEdge.probers.Stop)
	cfg := heldTestConfig()
	cfg.MaxHold = 30 * time.Second
	boxEdge.SetHeldConfig(cfg)
	var mu sync.Mutex
	var boxQueries []string
	boxHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		boxQueries = append(boxQueries, r.URL.RawQuery)
		mu.Unlock()
		boxEdge.ServeHTTP(w, r)
	})
	stop := startFakeRemoteHost(t, srv.URL, "pi-box", "sekrit", boxHandler)
	defer stop()
	waitForTunnelState(t, hub, "pi-box", "connected", e2eReconnectBound)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/live?carlos_hold=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("held request through tunnel: %v", err)
	}
	got, _ := readFor(resp.Body, 500*time.Millisecond)
	cancel()
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || strings.Contains(got, "stale") || !strings.Contains(got, ": ping\n") {
		t.Fatalf("status %d body %q: want the box's held stream (heartbeats), not the hub's stored entry", resp.StatusCode, got)
	}
	mu.Lock()
	seen := append([]string(nil), boxQueries...)
	mu.Unlock()
	if len(seen) != 1 || seen[0] != "carlos_hold=1" {
		t.Fatalf("box saw queries %q, want exactly [carlos_hold=1]: the hub must forward the marker untouched", seen)
	}
	if n := act.served.Load(); n != 0 {
		t.Fatalf("box activator ServeHTTP called %d times, want 0: the box holds the stream", n)
	}
	// The stream has ended at the hub; nothing new may have been stored.
	deadline := time.Now().Add(time.Second)
	for {
		cache.mu.Lock()
		n := len(cache.entries)
		cache.mu.Unlock()
		if n != 1 {
			t.Fatalf("hub cache holds %d entries, want only the seeded one", n)
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestTunnelHeldStreamsCappedPerChannel: a held stream the tunnel delivered
// keeps one of the channel's HTTP/2 streams for its life, so the box holds
// at most PerChannel of them (edge-held streams spec §3.6) and answers the
// next with the over-cap retry, through the real hub and tunnel client loop.
func TestTunnelHeldStreamsCappedPerChannel(t *testing.T) {
	const host = "shop.example.com"
	reg := tunnelRoute(t, registry.Route{
		Host: host, Kind: "instance", Status: "ready", Tunnel: "pi-box", Hibernate: true,
	})
	hubEdge, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(hubEdge)
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewTunnelHub(u.Hostname(), map[string]string{"pi-box": "sekrit"})
	hubEdge.EnableTunnels(hub)
	if err := hubEdge.Reload(); err != nil {
		t.Fatal(err)
	}

	boxReg := openReg(t)
	if err := boxReg.Upsert(registry.Route{Host: host, Kind: "instance", Addr: "127.0.0.1:1", Status: "ready", App: "web", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	act := &scriptActivator{}
	act.asleep.Store(true)
	boxEdge, err := New(boxReg, act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(boxEdge.probers.Stop)
	cfg := heldTestConfig()
	cfg.MaxHold = 30 * time.Second
	cfg.PerChannel = 1
	boxEdge.SetHeldConfig(cfg)
	stop := startFakeRemoteHost(t, srv.URL, "pi-box", "sekrit", boxEdge)
	defer stop()
	waitForTunnelState(t, hub, "pi-box", "connected", e2eReconnectBound)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := func() *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/live?carlos_hold=1", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("held request through tunnel: %v", err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	first := open()
	if got, _ := readFor(first.Body, 300*time.Millisecond); first.StatusCode != http.StatusOK || !strings.Contains(got, ": ping\n") {
		t.Fatalf("first: status %d body %q, want the box's held stream", first.StatusCode, got)
	}
	// The retry answer ends its response, so the read ends with io.EOF; a
	// held stream would still be open when the bound passes.
	second := open()
	body, err := readFor(second.Body, 5*time.Second)
	if err != io.EOF || second.StatusCode != http.StatusOK || body != "retry: 30000\n\n" {
		t.Fatalf("second: status %d body %q err %v, want the over-cap retry, then the end", second.StatusCode, body, err)
	}
	if st := boxEdge.HeldStreamStats(); st.Held != 1 || st.OverCap != 1 {
		t.Fatalf("box held-stream stats %+v, want 1 held and 1 over a cap", st)
	}
	if n := act.admits.Load(); n != 0 {
		t.Fatalf("box activator admitted %d legs for an asleep host", n)
	}
}

// TestTunnelMarkedResponseNeverStored: the storage half of §7's hub cache
// bypass (whole-branch fix P2-4). The box answers a marked request with a
// finite, explicitly cacheable response, which the hub would store for an
// unmarked one. With an empty hub cache, the marked URL's key stays absent
// after the answer has gone through the hub, and a second marked request
// reaches the box again. TestTunnelForwardsHoldMarkerAndSkipsCache covers
// the lookup half.
func TestTunnelMarkedResponseNeverStored(t *testing.T) {
	const host = "shop.example.com"
	reg := tunnelRoute(t, registry.Route{
		Host: host, Kind: "instance", Status: "ready", Tunnel: "pi-box", Hibernate: true,
	})
	hubEdge, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	cache := NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes)
	hubEdge.EnableCache(cache)
	// served is signalled once the hub has finished serving a /page
	// request, its cache store (or not) included, whatever the client has
	// read by then.
	served := make(chan struct{}, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hubEdge.ServeHTTP(w, r)
		if r.URL.Path == "/page" {
			served <- struct{}{}
		}
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewTunnelHub(u.Hostname(), map[string]string{"pi-box": "sekrit"})
	hubEdge.EnableTunnels(hub)
	if err := hubEdge.Reload(); err != nil {
		t.Fatal(err)
	}

	// The box: an awake app's finite answer, cacheable by its headers.
	var mu sync.Mutex
	var boxQueries []string
	boxHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		boxQueries = append(boxQueries, r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Cache-Control", "public, max-age=60")
		_, _ = io.WriteString(w, "hello from the box")
	})
	stop := startFakeRemoteHost(t, srv.URL, "pi-box", "sekrit", boxHandler)
	defer stop()
	waitForTunnelState(t, hub, "pi-box", "connected", e2eReconnectBound)

	key := CacheKey{Host: host, Method: http.MethodGet, Path: "/page", RawQuery: "carlos_hold=1"}
	get := func() *http.Request {
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/page?carlos_hold=1", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		return req
	}
	for i := 1; i <= 2; i++ {
		resp, err := http.DefaultClient.Do(get())
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || string(body) != "hello from the box" {
			t.Fatalf("request %d: status %d body %q err %v", i, resp.StatusCode, body, err)
		}
		select {
		case <-served:
		case <-time.After(10 * time.Second):
			t.Fatalf("request %d: the hub never finished serving", i)
		}
		if _, hit := cache.GetFor(key, get()); hit {
			t.Fatalf("request %d: the hub stored the marked answer under %+v", i, key)
		}
		cache.mu.Lock()
		n := len(cache.entries)
		cache.mu.Unlock()
		if n != 0 {
			t.Fatalf("request %d: hub cache holds %d entries, want none", i, n)
		}
	}
	mu.Lock()
	seen := append([]string(nil), boxQueries...)
	mu.Unlock()
	if len(seen) != 2 || seen[0] != "carlos_hold=1" || seen[1] != "carlos_hold=1" {
		t.Fatalf("box saw queries %q, want two marked requests: the second must reach the box, not the hub's cache", seen)
	}
}
