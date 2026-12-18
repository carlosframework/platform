package edge

// One-platform P15 R1: door traffic keeps out of every shared response cache
// along its dispatch, past a tunnel (P1) and past a hop whose signatures fail
// (P2). The invariant: door-originated traffic never reads or populates a
// shared response cache, anywhere along its dispatch.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/doorkey"
	"github.com/carlosframework/platform/internal/registry"
)

// P1: a door call on the hub for its own tunnel route reaches the box's
// edge, whose LRU is on, and that edge neither answers it from its cache nor
// stores its answer. The hub has no cache, so every ordinary hit below is the
// box's.
func TestTunnelledDoorRequestNeverUsesTheBoxCache(t *testing.T) {
	e2eQuietLogs(t)
	reg := tunnelRoute(t, registry.Route{Host: doorCacheHost, Kind: "instance", Status: "ready",
		Tunnel: "pi-box", Account: "bae", App: "titogo"})
	hubEdge, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hubEdge.probers.Stop)
	srv := httptest.NewServer(hubEdge)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewTunnelHub(u.Hostname(), map[string]string{"pi-box": "sekrit"})
	hubEdge.EnableTunnels(hub)
	if err := hubEdge.Reload(); err != nil {
		t.Fatal(err)
	}
	fx := newDoorKeyFixture(t)
	store := meshTestStore(t)
	key, entry := fx.mint(t, "bae", "titogo")
	putJSON(t, store, doorkey.RecordKey("bae", "titogo"), string(fx.record(t, "bae", "titogo", 1, entry)))
	hubEdge.doorKeys = fx.mirror(store)
	refreshDoorKeys(t, hubEdge.doorKeys)
	hubEdge.doorAddr = doorTestAddr

	app, n := cacheableCounter(t)
	boxEdge, err := New(openReg(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(boxEdge.probers.Stop)
	addCacheRoute(t, boxEdge, app.Listener.Addr().String())
	stop := startFakeRemoteHost(t, srv.URL, "pi-box", "sekrit", boxEdge)
	t.Cleanup(stop)
	waitForTunnelState(t, hub, "pi-box", "connected", e2eReconnectBound)

	at := func(path string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = doorCacheHost
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("ordinary GET %s through the tunnel = %d %q", path, resp.StatusCode, b)
		}
		return string(b)
	}
	door := func(path string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+path, nil)
		req.Host = doorCacheHost
		req.RemoteAddr = "@"
		req.Header.Set(doorkey.Header, key)
		rec := httptest.NewRecorder()
		hubEdge.serveDoor(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("door GET %s through the tunnel = %d %q", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	wantCacheIsolated(t, n, func() string { return at("/p") }, door, at, "tunnelled door")
}

// P2: a request that arrives with the hop-door header and fails one of the
// signatures goes on as an ordinary request, but never reads or fills the
// LRU; nor does one with the bypass header, from anyone.
func TestUnverifiedDoorMarksStillBypassTheCache(t *testing.T) {
	e2eQuietLogs(t)
	stale := time.Now().Add(-2 * hopSkew)
	cases := []struct {
		name string
		hdr  func(key []byte) map[string]string
	}{
		{"verified hop, stale door mark", func(key []byte) map[string]string {
			return map[string]string{hopHeader: "1", hopAuthHeader: signHop(key, doorCacheHost, time.Now()),
				hopDoorHeader: signHopDoor(key, doorCacheHost, stale)}
		}},
		{"stale hop, good door mark", func(key []byte) map[string]string {
			return map[string]string{hopHeader: "1", hopAuthHeader: signHop(key, doorCacheHost, stale),
				hopDoorHeader: signHopDoor(key, doorCacheHost, time.Now())}
		}},
		{"hop under an unmirrored key", func([]byte) map[string]string {
			other := make([]byte, 32)
			return map[string]string{hopHeader: "1", hopAuthHeader: signHop(other, doorCacheHost, time.Now()),
				hopDoorHeader: signHopDoor(other, doorCacheHost, time.Now())}
		}},
		{"a client's empty door header", func([]byte) map[string]string {
			return map[string]string{hopDoorHeader: ""}
		}},
		{"the bypass header", func([]byte) map[string]string {
			return map[string]string{cacheBypassHeader: "1"}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, _, key := hopEdge(t, "annie")
			srv, n := cacheableCounter(t)
			addCacheRoute(t, e, srv.Listener.Addr().String())
			serve := func(path string, hdr map[string]string) string {
				req := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+path, nil)
				req.Host = doorCacheHost
				for k, v := range hdr {
					req.Header[k] = []string{v}
				}
				rec := httptest.NewRecorder()
				e.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("GET %s = %d %q", path, rec.Code, rec.Body.String())
				}
				return rec.Body.String()
			}
			wantCacheIsolated(t, n, func() string { return serve("/p", nil) },
				func(path string) string { return serve(path, c.hdr(key)) },
				func(path string) string { return serve(path, nil) }, c.name)
		})
	}
}

// The mark grants nothing else: after acceptHop, a failed door mark is
// bypassed for the cache and still no door hop, and an ordinary request
// carries no mark.
func TestArrivingBypassGrantsNothingElse(t *testing.T) {
	e2eQuietLogs(t)
	e, _, key := hopEdge(t, "annie", doorCacheHost)
	stale := time.Now().Add(-2 * hopSkew)
	r := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+"/", nil)
	r.Header.Set(hopHeader, "1")
	r.Header.Set(hopAuthHeader, signHop(key, doorCacheHost, time.Now()))
	r.Header.Set(hopDoorHeader, signHopDoor(key, doorCacheHost, stale))
	r = noteArrivingBypass(r)
	r, verified := e.acceptHop(r, doorCacheHost)
	if !verified || hopDoorFrom(r.Context()) || !arrivedBypassed(r) || !lruBypassed(r) {
		t.Fatalf("verified %v, hopDoorFrom %v, arrivedBypassed %v, lruBypassed %v: want a verified plain hop, bypassed for the cache only",
			verified, hopDoorFrom(r.Context()), arrivedBypassed(r), lruBypassed(r))
	}
	plain := noteArrivingBypass(httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+"/", nil))
	if arrivedBypassed(plain) || lruBypassed(plain) || doorOriginated(plain) {
		t.Fatal("an ordinary request carries the bypass mark")
	}
	b := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+"/", nil)
	b.Header.Set(cacheBypassHeader, "1")
	if b = noteArrivingBypass(b); !arrivedBypassed(b) || b.Header.Get(cacheBypassHeader) != "" {
		t.Fatalf("the bypass header: marked %v, left on the request as %q", arrivedBypassed(b), b.Header.Get(cacheBypassHeader))
	}
}

// Every rewrite that hands a request to another edge carries the mark when
// lruBypassed holds, and deletes a stray one when it does not: the tunnel
// rewrite (fleet, tunnel, link and replica dispatch) and the backhaul.
func TestCacheBypassCarriedToTheNextEdge(t *testing.T) {
	rewrites := map[string]func(*httputil.ProxyRequest){
		"tunnel":   tunnelRewrite,
		"backhaul": backhaulProxy(doorCacheHost, "192.0.2.1", "betty", "auth", "", false, nil, func(string, string) {}).Rewrite,
	}
	in := func(ctx func(*http.Request) *http.Request) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+"/p", nil)
		if ctx != nil {
			r = ctx(r)
		}
		return r
	}
	for name, rw := range rewrites {
		for what, c := range map[string]struct {
			req  *http.Request
			want bool
		}{
			"door":     {in(func(r *http.Request) *http.Request { return r.WithContext(withDoorCaller(r)) }), true},
			"hop door": {in(func(r *http.Request) *http.Request { return r.WithContext(withHopDoor(r)) }), true},
			"arrived": {in(func(r *http.Request) *http.Request {
				r.Header.Set(hopDoorHeader, "junk")
				return noteArrivingBypass(r)
			}), true},
			"ordinary with a stray header": {in(func(r *http.Request) *http.Request {
				r.Header.Set(cacheBypassHeader, "1")
				return r
			}), false},
		} {
			pr := &httputil.ProxyRequest{In: c.req, Out: c.req.Clone(c.req.Context())}
			rw(pr)
			if got := pr.Out.Header.Get(cacheBypassHeader) == "1"; got != c.want {
				t.Errorf("%s rewrite, %s: carried %v, want %v", name, what, got, c.want)
			}
		}
	}
}

// The page cache asks the same question: an arrived-bypass request is never
// page-readable, so a box past a tunnel neither answers nor records a door
// call from its page index.
func TestArrivingBypassIsNeverPageReadable(t *testing.T) {
	plain := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+"/p", nil)
	if _, ok := pageReadable(plain); !ok {
		t.Fatal("precondition: an ordinary GET /p is page-readable")
	}
	marked := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+"/p", nil)
	marked.Header.Set(cacheBypassHeader, "1")
	if _, ok := pageReadable(noteArrivingBypass(marked)); ok {
		t.Fatal("an arrived-bypass request is page-readable")
	}
}
