package edge

// Door and hop-door traffic never touches the response LRU (one-platform
// P15). Tito sends a root-domain page to the door as Host <slug>.go.tito.io,
// GET /<slug>: the same CacheKey as the account's own public /<slug> page on
// that host. Neither may be answered with the other's response.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

const doorCacheHost = "slug.cache.test"

// cacheableCounter answers every request with a fresh, shareable body:
// "n=<count>", Cache-Control: public, max-age=60.
func cacheableCounter(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range []string{cacheBypassHeader, hopDoorHeader} {
			if v, ok := r.Header[h]; ok {
				t.Errorf("%s = %q reached the app", h, v)
			}
		}
		w.Header().Set("Cache-Control", "public, max-age=60")
		fmt.Fprintf(w, "n=%d", n.Add(1))
	}))
	t.Cleanup(ts.Close)
	return ts, &n
}

func addCacheRoute(t *testing.T, e *Edge, addr string) {
	t.Helper()
	if err := e.reg.Upsert(registry.Route{Host: doorCacheHost, Kind: "service", Status: "ready",
		Addr: addr, Account: "bae", App: "titogo"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
}

func ordinaryGet(t *testing.T, e *Edge) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+"/p", nil)
	req.Host = doorCacheHost
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ordinary GET = %d %q", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// wantCacheIsolated drives: ordinary (primes), ordinary (hit), special (must
// reach the app), ordinary (must still get the first entry, not the special
// answer). Then, on a fresh path, special first and ordinary after: the
// ordinary request must reach the app.
func wantCacheIsolated(t *testing.T, n *atomic.Int64, ordinary func() string, special func(path string) string, ordinaryAt func(path string) string, what string) {
	t.Helper()
	if b := ordinary(); b != "n=1" {
		t.Fatalf("prime = %q, want n=1", b)
	}
	if b := ordinary(); b != "n=1" {
		t.Fatalf("precondition: the second ordinary GET = %q, want the cached n=1", b)
	}
	if b := special("/p"); b != "n=2" {
		t.Fatalf("%s GET /p = %q, want n=2 from the app, not the cached entry", what, b)
	}
	if b := ordinary(); b != "n=1" {
		t.Fatalf("ordinary GET after the %s = %q, want the first entry n=1", what, b)
	}
	if b := special("/q"); b != "n=3" {
		t.Fatalf("%s GET /q = %q, want n=3", what, b)
	}
	if b := special("/q"); b != "n=4" {
		t.Fatalf("a second %s GET /q = %q, want n=4: a %s answer was cached", what, b, what)
	}
	if b := ordinaryAt("/q"); b != "n=5" {
		t.Fatalf("ordinary GET /q after the %s = %q, want n=5 from the app: the %s answer was stored", what, b, what)
	}
	if got := n.Load(); got != 5 {
		t.Fatalf("the app saw %d requests, want 5", got)
	}
}

func TestDoorRequestNeverUsesTheResponseCache(t *testing.T) {
	s := newDoorScene(t)
	srv, n := cacheableCounter(t)
	addCacheRoute(t, s.e, srv.Listener.Addr().String())

	at := func(path string) string {
		req := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+path, nil)
		req.Host = doorCacheHost
		rec := httptest.NewRecorder()
		s.e.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	door := func(path string) string {
		rec := s.do(t, http.MethodGet, doorCacheHost, path, s.key, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("door GET %s = %d %q", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	wantCacheIsolated(t, n, func() string { return ordinaryGet(t, s.e) }, door, at, "door")
}

func TestHopDoorRequestNeverUsesTheResponseCache(t *testing.T) {
	e2eQuietLogs(t)
	e, _, key := hopEdge(t, "annie")
	srv, n := cacheableCounter(t)
	addCacheRoute(t, e, srv.Listener.Addr().String())

	at := func(path string) string {
		req := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+path, nil)
		req.Host = doorCacheHost
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	hopDoor := func(path string) string {
		now := time.Now()
		req := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+path, nil)
		req.Host = doorCacheHost
		req.Header.Set(hopHeader, "1")
		req.Header.Set(hopAuthHeader, signHop(key, doorCacheHost, now))
		req.Header.Set(hopDoorHeader, signHopDoor(key, doorCacheHost, now))
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("hop-door GET %s = %d %q", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	wantCacheIsolated(t, n, func() string { return ordinaryGet(t, e) }, hopDoor, at, "hop-door")
}

// The predicate itself, at the cache: a door or hop-door request is a miss
// at GetFor and GetForRoute, and maybeStore stores nothing for one, even
// when a caller hands it a recording marked cacheable.
func TestLRUBypassedAtTheCacheAndTheStore(t *testing.T) {
	e := &Edge{cache: NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes)}
	plain := httptest.NewRequest(http.MethodGet, "http://"+doorCacheHost+"/p", nil)
	plain.Host = doorCacheHost
	key := cacheKeyFor(plain, doorCacheHost)
	const served = "served"

	marks := map[string]*http.Request{
		"door":     plain.WithContext(withDoorCaller(plain)),
		"hop-door": plain.WithContext(withHopDoor(plain)),
	}
	store := func(r *http.Request, body string) {
		rec := &recordingResponseWriter{ResponseWriter: httptest.NewRecorder(), request: r, cacheable: true,
			maxBody: DefaultCacheMaxBodyBytes, served: served}
		rec.Header().Set("Cache-Control", "public, max-age=60")
		rec.WriteHeader(http.StatusOK)
		rec.Write([]byte(body))
		e.maybeStore(key, rec)
	}
	for what, r := range marks {
		store(r, what)
		if _, hit := e.cache.GetForRoute(key, plain, served); hit {
			t.Fatalf("maybeStore stored a %s response", what)
		}
	}
	store(plain, "plain")
	if resp, hit := e.cache.GetForRoute(key, plain, served); !hit || string(resp.Body) != "plain" {
		t.Fatalf("precondition: the ordinary response was not stored (hit %v)", hit)
	}
	for what, r := range marks {
		if _, hit := e.cache.GetForRoute(key, r, served); hit {
			t.Fatalf("GetForRoute answered a %s request from the cache", what)
		}
		if _, hit := e.cache.GetFor(key, r); hit {
			t.Fatalf("GetFor answered a %s request from the cache", what)
		}
	}
}

// The marks as serveDoor and acceptHop set them (door.go, homemap.go).
func withDoorCaller(r *http.Request) context.Context {
	return context.WithValue(r.Context(), doorCallerKey{}, doorCaller{Account: "bae", App: "titogo"})
}

func withHopDoor(r *http.Request) context.Context {
	ctx := context.WithValue(r.Context(), hopVerifiedKey{}, true)
	return context.WithValue(ctx, hopDoorKey{}, true)
}
