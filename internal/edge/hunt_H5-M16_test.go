package edge

// Hunt H5-M16 (verifier: opus). The response cache key is
// {host-without-port, method, URL.Path (decoded), RawQuery} (edge.go:1772,
// cache.go:35). The proxy forwards the ORIGINAL Host (with its port) and the
// original escaped path (httputil keeps URL.RawPath), so two requests the
// backend can tell apart share one cache slot: /a%2Fb vs /a/b, and
// Host: app.test:444 vs Host: app.test. Whoever asks first chooses what the
// other URL serves for the response's lifetime.
//
// Production wiring: real registry, New, EnableCache, real tcpProxy.

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

func huntM16Edge(t *testing.T) (*Edge, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Cache-Control", "public, max-age=60")
		// An origin that builds absolute links from Host, and routes on the
		// escaped path — both ordinary framework behaviour.
		w.Write([]byte("uri=" + r.RequestURI + " link=https://" + r.Host + "/next"))
	}))
	t.Cleanup(backend.Close)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "app.test", Kind: "instance", Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	return e, &hits
}

func huntM16Get(e *Edge, host, target string) string {
	r := httptest.NewRequest("GET", "http://app.test"+target, nil)
	r.Host = host
	r.RemoteAddr = "198.51.100.7:4444"
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	return w.Body.String()
}

func TestHunt_H5_M16_EscapedPathSharesSlot(t *testing.T) {
	e, hits := huntM16Edge(t)
	poison := huntM16Get(e, "app.test", "/a%2Fb")
	if poison != "uri=/a%2Fb link=https://app.test/next" {
		t.Fatalf("test bug: backend saw %q, want the escaped path preserved", poison)
	}
	victim := huntM16Get(e, "app.test", "/a/b")
	if victim != "uri=/a/b link=https://app.test/next" || hits.Load() != 2 {
		t.Fatalf("H5-M16: GET /a/b was answered %q from the slot primed by GET /a%%2Fb (backend hits=%d)", victim, hits.Load())
	}
}

func TestHunt_H5_M16_HostPortSharesSlot(t *testing.T) {
	e, hits := huntM16Edge(t)
	poison := huntM16Get(e, "app.test:444", "/")
	if poison != "uri=/ link=https://app.test:444/next" {
		t.Fatalf("test bug: backend saw %q, want the Host port preserved", poison)
	}
	victim := huntM16Get(e, "app.test", "/")
	if victim != "uri=/ link=https://app.test/next" || hits.Load() != 2 {
		t.Fatalf("H5-M16: GET / with Host app.test was answered %q from the slot primed with Host app.test:444 (backend hits=%d)", victim, hits.Load())
	}
}

// The key now splits a URL's spellings (an escaped path, a Host with a
// port) into slots of their own; a purge names the decoded path and the
// port-less host, so it must still drop every one of them, and leave another
// query's entry alone.
func TestPurgeURLDropsEverySpellingOfTheURL(t *testing.T) {
	e, hits := huntM16Edge(t)
	huntM16Get(e, "app.test", "/a/b")
	huntM16Get(e, "app.test", "/a%2Fb")
	huntM16Get(e, "app.test:444", "/a/b")
	huntM16Get(e, "app.test", "/a/b?q=1")
	if hits.Load() != 4 {
		t.Fatalf("priming: backend hits = %d, want 4 distinct slots", hits.Load())
	}
	if n := e.cache.PurgeURL("app.test", "/a/b", ""); n != 3 {
		t.Fatalf("PurgeURL removed %d entries, want 3 (plain, escaped, with port)", n)
	}
	huntM16Get(e, "app.test", "/a/b?q=1")
	if hits.Load() != 4 {
		t.Fatalf("the ?q=1 entry was purged too (backend hits = %d)", hits.Load())
	}
	huntM16Get(e, "app.test", "/a%2Fb")
	if hits.Load() != 5 {
		t.Fatalf("the escaped spelling survived the purge (backend hits = %d)", hits.Load())
	}
}

// The page cache's half of hunt H5-M16 (O4 round 1): a page is keyed by
// the port-stripped host, but the app is sent the Host header as the
// client wrote it, and may build its links from it. A page rendered for
// one authority (any port, the default one included) must never answer
// another: a page is read and stored only when the Host the app is sent is
// the host it is keyed by. Through the production wiring: an armed box (newPCScene)
// serving a marked page from a real backend through ServeHTTP.
func TestPageCacheKeepsTheAuthorityTheAppSaw(t *testing.T) {
	s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
		pageOK("rendered for "+r.Host)(w, r)
	})
	for _, authority := range []string{pcHost + ":444", pcHost + ":443"} {
		t.Run(authority, func(t *testing.T) {
			before := s.b.n.Load()
			odd := s.do(http.MethodGet, "http://"+authority+"/p-"+authority)
			wantBody(t, odd, 200, "rendered for "+authority)
			plain := s.get("/p-" + authority)
			wantBody(t, plain, 200, "rendered for "+pcHost)
			if n := s.b.n.Load() - before; n != 2 {
				t.Fatalf("the app saw %d requests, want 2: the plain request was answered from the other authority's page", n)
			}
			// And the other way round: a page stored for the plain host
			// does not answer the odd authority.
			wantBody(t, s.do(http.MethodGet, "http://"+authority+"/p-"+authority), 200, "rendered for "+authority)
		})
	}
	t.Run("the plain host still hits", func(t *testing.T) {
		wantCache(t, s.get("/q"), "miss")
		wantCache(t, s.get("/q"), "hit")
	})
}
