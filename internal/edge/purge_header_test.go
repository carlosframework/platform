package edge

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// purgeEdge builds an edge with a cache in front of one addr-backed route for
// host, whose upstream runs h. hibernate=false is the direct-proxy shape (a
// plain `routed` app behind the edge — tito production), true routes the
// request through the activator instead.
func purgeEdge(t *testing.T, host string, hibernate bool, h http.HandlerFunc) (*Edge, *registry.Registry) {
	t.Helper()
	backend := httptest.NewServer(h)
	t.Cleanup(backend.Close)
	reg := openReg(t)
	rt := registry.Route{Host: host, Kind: "instance", Addr: backend.Listener.Addr().String(), Status: "ready", Hibernate: hibernate}
	if err := reg.Upsert(rt); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	var act Activator
	if hibernate {
		act = &fakeActivator{}
	}
	e, err := New(reg, act)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// EnableCache deliberately AFTER New (which already ran Reload) — the
	// production ordering in RunWithActivator. A purge hook that captured
	// e.cache at reload time would capture nil and never purge anything.
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	return e, reg
}

// seed puts a trivially-cacheable entry for one URL so a purge has something
// to remove.
func seed(t *testing.T, c *Cache, host, path, rawQuery, body string) {
	t.Helper()
	c.Put(CacheKey{Host: host, Method: "GET", Path: path, RawQuery: rawQuery}, "", &CachedResponse{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"text/html"}},
		Body:       []byte(body),
		StoredAt:   time.Now(),
		TTL:        time.Minute,
	})
}

func cached(c *Cache, host, path, rawQuery string) bool {
	_, ok := c.Get(CacheKey{Host: host, Method: "GET", Path: path, RawQuery: rawQuery})
	return ok
}

// TestPurgeHeaderOnPOSTPurgesAndIsStripped is the headline contract: a write
// (POST — never a cacheable method, so it never touches the GET/HEAD caching
// path at all) purges the URLs it names, and the client never sees the header.
func TestPurgeHeaderOnPOSTPurgesAndIsStripped(t *testing.T) {
	e, _ := purgeEdge(t, "w.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "/events/42, /events/42?lang=fr")
		w.Header().Set("Location", "/events/42")
		w.WriteHeader(http.StatusFound)
	})
	seed(t, e.cache, "w.example.com", "/events/42", "", "old")
	seed(t, e.cache, "w.example.com", "/events/42", "lang=fr", "vieux")
	seed(t, e.cache, "w.example.com", "/events/43", "", "untouched")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://w.example.com/events/42/edit", strings.NewReader("x=1")))

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	if got := rec.Header().Get("Carlos-Purge"); got != "" {
		t.Fatalf("Carlos-Purge reached the client: %q", got)
	}
	if cached(e.cache, "w.example.com", "/events/42", "") {
		t.Fatal("/events/42 still cached after purge")
	}
	if cached(e.cache, "w.example.com", "/events/42", "lang=fr") {
		t.Fatal("/events/42?lang=fr still cached after purge")
	}
	if !cached(e.cache, "w.example.com", "/events/43", "") {
		t.Fatal("/events/43 was purged but nothing named it")
	}
}

// TestPurgeHeaderOnDirectProxyPath pins the shape this feature exists for:
// an addr-backed, NON-hibernating route (tito production) — no activator in
// the picture at all.
func TestPurgeHeaderOnDirectProxyPath(t *testing.T) {
	e, _ := purgeEdge(t, "tito.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "/tickets")
		io.WriteString(w, "ok")
	})
	seed(t, e.cache, "tito.example.com", "/tickets", "", "old")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://tito.example.com/tickets/buy", nil))

	if cached(e.cache, "tito.example.com", "/tickets", "") {
		t.Fatal("direct-proxy path did not honour Carlos-Purge")
	}
	if got := rec.Header().Get("Carlos-Purge"); got != "" {
		t.Fatalf("Carlos-Purge reached the client: %q", got)
	}
}

// TestPurgeHeaderOnHibernatingPath proves the same on the activator path,
// where the activator wraps the very same proxy.
func TestPurgeHeaderOnHibernatingPath(t *testing.T) {
	e, _ := purgeEdge(t, "hib.example.com", true, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "/tickets")
		io.WriteString(w, "ok")
	})
	seed(t, e.cache, "hib.example.com", "/tickets", "", "old")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://hib.example.com/tickets/buy", nil))

	if cached(e.cache, "hib.example.com", "/tickets", "") {
		t.Fatal("hibernating/activator path did not honour Carlos-Purge")
	}
	if got := rec.Header().Get("Carlos-Purge"); got != "" {
		t.Fatalf("Carlos-Purge reached the client: %q", got)
	}
}

// TestPurgeAppliesBeforeStore is the ordering regression: a cacheable GET
// whose own response purges its own URL must end with the NEW response
// cached, not with an empty entry. Purge runs in ModifyResponse, strictly
// before maybeStore sees the response — reverse the two and this GET purges
// exactly what it just stored, so the URL can never stay cached and a
// hibernating route wakes on every single request.
//
// The URL is deliberately NOT pre-seeded: a seeded entry would be a cache hit
// and the request would never reach the backend at all.
func TestPurgeAppliesBeforeStore(t *testing.T) {
	e, _ := purgeEdge(t, "order.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "/page, /index")
		w.Header().Set("Cache-Control", "max-age=60")
		io.WriteString(w, "fresh")
	})
	seed(t, e.cache, "order.example.com", "/index", "", "stale index")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("GET", "http://order.example.com/page", nil))
	if rec.Body.String() != "fresh" {
		t.Fatalf("body = %q, want %q", rec.Body.String(), "fresh")
	}

	got, ok := e.cache.Get(CacheKey{Host: "order.example.com", Method: "GET", Path: "/page"})
	if !ok {
		t.Fatal("nothing cached: the purge ran AFTER maybeStore and deleted what it just stored")
	}
	if string(got.Body) != "fresh" {
		t.Fatalf("cached body = %q, want %q", got.Body, "fresh")
	}
	if v := got.Header.Get("Carlos-Purge"); v != "" {
		t.Fatalf("Carlos-Purge was stored in the cached response: %q", v)
	}
	// The other target in the same declaration really was purged — proving
	// the entry above survived because of ordering, not because the purge
	// silently did nothing.
	if cached(e.cache, "order.example.com", "/index", "") {
		t.Fatal("/index survived: the purge did not run at all")
	}
}

// TestPurgeHeaderStrippedFromCachedReplay — the second half of "the client
// never sees it": a response stored and later replayed from cache must not
// carry the header either.
func TestPurgeHeaderStrippedFromCachedReplay(t *testing.T) {
	e, _ := purgeEdge(t, "replay.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "/other")
		w.Header().Set("Cache-Control", "max-age=60")
		io.WriteString(w, "page")
	})

	rec1 := httptest.NewRecorder()
	e.ServeHTTP(rec1, httptest.NewRequest("GET", "http://replay.example.com/page", nil))
	if got := rec1.Header().Get("Carlos-Purge"); got != "" {
		t.Fatalf("pass-through response carried Carlos-Purge: %q", got)
	}
	rec2 := httptest.NewRecorder()
	e.ServeHTTP(rec2, httptest.NewRequest("GET", "http://replay.example.com/page", nil))
	if rec2.Body.String() != "page" {
		t.Fatalf("second request body = %q, want a cache hit of %q", rec2.Body.String(), "page")
	}
	if got := rec2.Header().Get("Carlos-Purge"); got != "" {
		t.Fatalf("cached replay carried Carlos-Purge: %q", got)
	}
}

// TestPurgeHeaderStarPurgesHost — `*` maps to Cache.PurgeHost, and only for
// the host being served.
func TestPurgeHeaderStarPurgesHost(t *testing.T) {
	e, _ := purgeEdge(t, "star.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "*")
		w.WriteHeader(http.StatusNoContent)
	})
	seed(t, e.cache, "star.example.com", "/a", "", "a")
	seed(t, e.cache, "star.example.com", "/b", "x=1", "b")
	seed(t, e.cache, "other.example.com", "/a", "", "other")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://star.example.com/deploy", nil))

	if cached(e.cache, "star.example.com", "/a", "") || cached(e.cache, "star.example.com", "/b", "x=1") {
		t.Fatal("* did not purge the whole host")
	}
	if !cached(e.cache, "other.example.com", "/a", "") {
		t.Fatal("* purged another host's entries")
	}
}

// TestPurgeHeaderCannotTouchAnotherHost — the isolation half. Every shape
// that smuggles an authority must be IGNORED, never reinterpreted: neither
// the named foreign host's entry nor the serving host's same-path entry may
// be touched by them.
func TestPurgeHeaderCannotTouchAnotherHost(t *testing.T) {
	smugglers := []string{
		"https://a.example.com/x",
		"http://a.example.com/x",
		"//a.example.com/x",
		`/\a.example.com/x`,
		"a.example.com/x",
		"x",
		"",
		"a.example.com",
		"*.a.example.com",
	}
	for _, target := range smugglers {
		t.Run(fmt.Sprintf("%q", target), func(t *testing.T) {
			e, _ := purgeEdge(t, "b.example.com", false, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Carlos-Purge", target)
				w.WriteHeader(http.StatusOK)
			})
			seed(t, e.cache, "a.example.com", "/x", "", "host A")
			seed(t, e.cache, "b.example.com", "/x", "", "host B")

			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest("POST", "http://b.example.com/write", nil))

			if !cached(e.cache, "a.example.com", "/x", "") {
				t.Fatalf("target %q purged another host's entry", target)
			}
			if !cached(e.cache, "b.example.com", "/x", "") {
				t.Fatalf("target %q was reinterpreted as the path /x on the serving host", target)
			}
		})
	}
}

// TestPurgeHeaderMixedValidAndSmuggled — a rejected target does not stop the
// valid ones beside it from being honoured.
func TestPurgeHeaderMixedValidAndSmuggled(t *testing.T) {
	e, _ := purgeEdge(t, "mix.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "https://a.example.com/x, /good, //a.example.com/y")
		w.WriteHeader(http.StatusOK)
	})
	seed(t, e.cache, "a.example.com", "/x", "", "A x")
	seed(t, e.cache, "a.example.com", "/y", "", "A y")
	seed(t, e.cache, "mix.example.com", "/good", "", "good")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://mix.example.com/write", nil))

	if cached(e.cache, "mix.example.com", "/good", "") {
		t.Fatal("/good was not purged: one bad target discarded the whole header")
	}
	if !cached(e.cache, "a.example.com", "/x", "") || !cached(e.cache, "a.example.com", "/y", "") {
		t.Fatal("a smuggled target reached another host")
	}
}

// TestListValuedPurgeHeader — the fourth instance of this package's
// list-valued-header bug class, caught before merge this time. The header
// split across two Add() calls must be fully honoured.
func TestListValuedPurgeHeader(t *testing.T) {
	e, _ := purgeEdge(t, "list.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Carlos-Purge", "/a")
		w.Header().Add("Carlos-Purge", "/b, /c")
		w.WriteHeader(http.StatusOK)
	})
	seed(t, e.cache, "list.example.com", "/a", "", "a")
	seed(t, e.cache, "list.example.com", "/b", "", "b")
	seed(t, e.cache, "list.example.com", "/c", "", "c")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://list.example.com/write", nil))

	for _, p := range []string{"/a", "/b", "/c"} {
		if cached(e.cache, "list.example.com", p, "") {
			t.Fatalf("%s survived: only the first Carlos-Purge line was read", p)
		}
	}
	if got := rec.Header().Values("Carlos-Purge"); len(got) != 0 {
		t.Fatalf("Carlos-Purge lines reached the client: %v", got)
	}
}

// TestListValuedPurgeHeaderStarOnSecondLine — `*` hiding on a later line
// still purges the whole host.
func TestListValuedPurgeHeaderStarOnSecondLine(t *testing.T) {
	e, _ := purgeEdge(t, "list2.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Carlos-Purge", "/a")
		w.Header().Add("Carlos-Purge", "*")
		w.WriteHeader(http.StatusOK)
	})
	seed(t, e.cache, "list2.example.com", "/a", "", "a")
	seed(t, e.cache, "list2.example.com", "/z", "", "z")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://list2.example.com/write", nil))
	_ = rec

	if cached(e.cache, "list2.example.com", "/z", "") {
		t.Fatal("* on the second header line was not honoured")
	}
}

// TestPurgeHeaderNonCanonicalCase — Go canonicalizes header names off the
// wire, so an app writing the lowercase form still lands on Carlos-Purge.
func TestPurgeHeaderNonCanonicalCase(t *testing.T) {
	e, _ := purgeEdge(t, "case.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header()["carlos-purge"] = []string{"/a"}
		w.WriteHeader(http.StatusOK)
	})
	seed(t, e.cache, "case.example.com", "/a", "", "a")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://case.example.com/write", nil))

	if cached(e.cache, "case.example.com", "/a", "") {
		t.Fatal("lowercase carlos-purge was not honoured")
	}
	if got := rec.Header().Get("Carlos-Purge"); got != "" {
		t.Fatalf("Carlos-Purge reached the client: %q", got)
	}
}

// TestPurgeHeaderEmptyAndWhitespaceValues — an empty header, and a header of
// nothing but separators and spaces, purge nothing and break nothing.
func TestPurgeHeaderEmptyAndWhitespaceValues(t *testing.T) {
	for _, value := range []string{"", "   ", ",,,", " , , "} {
		t.Run(fmt.Sprintf("%q", value), func(t *testing.T) {
			e, _ := purgeEdge(t, "empty.example.com", false, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Carlos-Purge", value)
				w.WriteHeader(http.StatusOK)
			})
			seed(t, e.cache, "empty.example.com", "/a", "", "a")

			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest("POST", "http://empty.example.com/write", nil))

			if !cached(e.cache, "empty.example.com", "/a", "") {
				t.Fatalf("value %q purged something", value)
			}
			if got := rec.Header().Get("Carlos-Purge"); got != "" {
				t.Fatalf("Carlos-Purge reached the client: %q", got)
			}
		})
	}
}

// TestPurgeHeaderSurroundingWhitespace — targets are trimmed, so the
// human-readable ", " form and a tab-padded one both work.
func TestPurgeHeaderSurroundingWhitespace(t *testing.T) {
	e, _ := purgeEdge(t, "ws.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "  /a  ,\t/b\t")
		w.WriteHeader(http.StatusOK)
	})
	seed(t, e.cache, "ws.example.com", "/a", "", "a")
	seed(t, e.cache, "ws.example.com", "/b", "", "b")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://ws.example.com/write", nil))
	_ = rec

	if cached(e.cache, "ws.example.com", "/a", "") || cached(e.cache, "ws.example.com", "/b", "") {
		t.Fatal("whitespace-padded targets were not honoured")
	}
}

// TestPurgeHeaderOnNon2xx — the purge is decoupled from cacheability: a 302
// and a 404 both purge, and neither is stored.
func TestPurgeHeaderOnNon2xx(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			e, _ := purgeEdge(t, "nx.example.com", false, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Carlos-Purge", "/a")
				w.Header().Set("Cache-Control", "max-age=60")
				w.WriteHeader(status)
				io.WriteString(w, "body")
			})
			seed(t, e.cache, "nx.example.com", "/a", "", "a")

			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest("GET", "http://nx.example.com/thing", nil))
			if rec.Code != status {
				t.Fatalf("status = %d, want %d", rec.Code, status)
			}
			if cached(e.cache, "nx.example.com", "/a", "") {
				t.Fatalf("a %d response did not purge", status)
			}
			if cached(e.cache, "nx.example.com", "/thing", "") {
				t.Fatalf("a %d response was cached", status)
			}
		})
	}
}

// TestPurgeHeaderBoundsDegradeToHost — over either bound the edge over-purges
// (whole host) rather than partially applying. Freshness above cleverness.
func TestPurgeHeaderBoundsDegradeToHost(t *testing.T) {
	tooMany := make([]string, maxPurgeTargets+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("/p%d", i)
	}
	cases := map[string]string{
		"too many targets": strings.Join(tooMany, ","),
		"oversized header": "/" + strings.Repeat("a", maxPurgeHeaderBytes),
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			e, _ := purgeEdge(t, "cap.example.com", false, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Carlos-Purge", value)
				w.WriteHeader(http.StatusOK)
			})
			seed(t, e.cache, "cap.example.com", "/untouched", "", "u")
			seed(t, e.cache, "other.example.com", "/untouched", "", "o")

			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest("POST", "http://cap.example.com/write", nil))

			if cached(e.cache, "cap.example.com", "/untouched", "") {
				t.Fatal("over-bound header did not degrade to a whole-host purge")
			}
			if !cached(e.cache, "other.example.com", "/untouched", "") {
				t.Fatal("degrading to a host purge crossed the host boundary")
			}
			if got := rec.Header().Get("Carlos-Purge"); got != "" {
				t.Fatalf("Carlos-Purge reached the client: %q", got)
			}
		})
	}
}

// TestPurgeHeaderAtBound — exactly maxPurgeTargets is honoured target by
// target, not degraded. Pins the boundary from the other side.
func TestPurgeHeaderAtBound(t *testing.T) {
	targets := make([]string, maxPurgeTargets)
	for i := range targets {
		targets[i] = fmt.Sprintf("/p%d", i)
	}
	e, _ := purgeEdge(t, "atcap.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", strings.Join(targets, ","))
		w.WriteHeader(http.StatusOK)
	})
	seed(t, e.cache, "atcap.example.com", "/p0", "", "p0")
	seed(t, e.cache, "atcap.example.com", "/untouched", "", "u")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://atcap.example.com/write", nil))
	_ = rec

	if cached(e.cache, "atcap.example.com", "/p0", "") {
		t.Fatal("/p0 was not purged at exactly the target bound")
	}
	if !cached(e.cache, "atcap.example.com", "/untouched", "") {
		t.Fatal("exactly maxPurgeTargets degraded to a whole-host purge")
	}
}

// TestPurgeHeaderNeverReadFromRequest — a client-supplied Carlos-Purge is
// exactly the externally-reachable purge endpoint the parent spec rejects as
// a wake-storm vector. It must do nothing.
func TestPurgeHeaderNeverReadFromRequest(t *testing.T) {
	e, _ := purgeEdge(t, "req.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	})
	seed(t, e.cache, "req.example.com", "/a", "", "a")

	req := httptest.NewRequest("POST", "http://req.example.com/write", nil)
	req.Header.Set("Carlos-Purge", "*")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	if !cached(e.cache, "req.example.com", "/a", "") {
		t.Fatal("a request-borne Carlos-Purge purged the cache")
	}
}

// TestPurgeHeaderWithoutCacheIsStillStripped — with caching disabled there is
// nothing to purge, but the header is an edge-internal signal and must still
// never reach a client.
func TestPurgeHeaderWithoutCacheIsStillStripped(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "/a")
		io.WriteString(w, "ok")
	}))
	t.Cleanup(backend.Close)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "nocache.example.com", Kind: "instance", Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://nocache.example.com/write", nil))
	if got := rec.Header().Get("Carlos-Purge"); got != "" {
		t.Fatalf("Carlos-Purge reached the client with caching disabled: %q", got)
	}
}

// TestPurgeHeaderOnUpgradeBypassPath — the upgrade path skips caching AND the
// recordingResponseWriter entirely (edge.go's isUpgradeRequest branch), so it
// is the one proxied path where a purge hook placed anywhere but
// ModifyResponse would silently not fire. This drives a REAL 101 handshake
// over a real socket, which is the only way that branch is exercised end to
// end.
func TestPurgeHeaderOnUpgradeBypassPath(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("backend hijack: %v", err)
			return
		}
		defer conn.Close()
		fmt.Fprint(buf, "HTTP/1.1 101 Switching Protocols\r\n"+
			"Upgrade: carlos-test\r\n"+
			"Connection: Upgrade\r\n"+
			"Carlos-Purge: /live\r\n\r\n")
		buf.Flush()
		// Hold the tunnel open long enough for the client to read the
		// handshake response.
		io.Copy(io.Discard, buf)
	}))
	t.Cleanup(backend.Close)

	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "ws.example.com", Kind: "instance", Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	seed(t, e.cache, "ws.example.com", "/live", "", "live")

	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial edge: %v", err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "GET /socket HTTP/1.1\r\n"+
		"Host: ws.example.com\r\n"+
		"Upgrade: carlos-test\r\n"+
		"Connection: Upgrade\r\n\r\n")
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read upgrade response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", resp.StatusCode)
	}
	if got := resp.Header.Get("Carlos-Purge"); got != "" {
		t.Fatalf("Carlos-Purge survived onto the upgrade response: %q", got)
	}
	if cached(e.cache, "ws.example.com", "/live", "") {
		t.Fatal("upgrade-bypass path did not honour Carlos-Purge")
	}
}

// TestPurgeHeaderPurgesEveryVaryVariant — a target names a URL, and purging
// it drops ALL stored variants of that URL (existing PurgeURL semantics).
func TestPurgeHeaderPurgesEveryVaryVariant(t *testing.T) {
	e, _ := purgeEdge(t, "vary.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "/page")
		w.WriteHeader(http.StatusOK)
	})
	base := CacheKey{Host: "vary.example.com", Method: "GET", Path: "/page"}
	for _, lang := range []string{"en", "fr"} {
		k := base
		k.VaryValue = "Accept-Language=" + lang + ";"
		e.cache.Put(k, "Accept-Language", &CachedResponse{
			StatusCode: 200, Header: http.Header{}, Body: []byte(lang),
			StoredAt: time.Now(), TTL: time.Minute,
		})
	}

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://vary.example.com/write", nil))
	_ = rec

	for _, lang := range []string{"en", "fr"} {
		k := base
		k.VaryValue = "Accept-Language=" + lang + ";"
		if _, ok := e.cache.Get(k); ok {
			t.Fatalf("Vary variant %q survived a URL purge", lang)
		}
	}
}

// TestPurgeHeaderHEADEntriesToo — PurgeURL drops GET and HEAD together; a
// write invalidates both.
func TestPurgeHeaderHEADEntriesToo(t *testing.T) {
	e, _ := purgeEdge(t, "head.example.com", false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Carlos-Purge", "/page")
		w.WriteHeader(http.StatusOK)
	})
	k := CacheKey{Host: "head.example.com", Method: "HEAD", Path: "/page"}
	e.cache.Put(k, "", &CachedResponse{StatusCode: 200, Header: http.Header{}, StoredAt: time.Now(), TTL: time.Minute})

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("POST", "http://head.example.com/write", nil))
	_ = rec

	if _, ok := e.cache.Get(k); ok {
		t.Fatal("the HEAD entry for a purged URL survived")
	}
}

// TestValidPurgeTarget is the unit-level table for the shape gate, including
// the paths that must stay VALID — a query string, a path containing a colon
// (which is not an authority once the value starts with a single slash), and
// a trailing slash.
func TestValidPurgeTarget(t *testing.T) {
	valid := []string{"/", "/a", "/a/b/", "/events/42", "/events/42?lang=fr", "/a:b", "/x://y", "/a%20b", "/a?b=c&d=e"}
	invalid := []string{"", "*", "a", "a/b", "//host", `/\host`, "http://h/x", "https://h/x", "//", `//\`, "/a b", "/a\tb", "/a\nb", "/a\x00b", "/a\x7f"}
	for _, v := range valid {
		if !validPurgeTarget(v) {
			t.Errorf("validPurgeTarget(%q) = false, want true", v)
		}
	}
	for _, v := range invalid {
		if validPurgeTarget(v) {
			t.Errorf("validPurgeTarget(%q) = true, want false", v)
		}
	}
}
