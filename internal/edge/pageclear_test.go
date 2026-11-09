package edge

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// Clears reach the page index (edge page cache plan 1, Task 8): today's
// purge channels, the Carlos-Purge response header and the control socket's
// POST /purge, clear pages as well as LRU entries, and both take the
// instance-wide target "all". A spawn's PurgeHost never clears a page.

const (
	pcAlias  = "www.example.com"
	pcAlias2 = "blog.example.org"
	pcOther  = "other.example.com" // another instance of the same app
)

// clearingApp answers a GET with a marked page of its path, and a POST with
// the Carlos-Purge and Carlos-Purge-Host values the test put on the request
// (X-Test-Purge, X-Test-Purge-Host). Inbound Carlos-Purge headers are
// scrubbed by the edge, so the test names them under its own.
func clearingApp(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if v := r.Header.Get("X-Test-Purge"); v != "" {
			w.Header().Set(PurgeHeader, v)
		}
		if v := r.Header.Get("X-Test-Purge-Host"); v != "" {
			w.Header().Set(PurgeHostHeader, v)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	pageOK(pcBody)(w, r)
}

// newClearScene is newPCScene over clearingApp with pcAlias and pcAlias2
// attached to pcHost, and pcOther, another instance of the same app (so a
// Carlos-Purge-Host may name it) on the same backend, armed for pages too.
func newClearScene(t *testing.T) *pcScene {
	t.Helper()
	s := newPCScene(t, clearingApp)
	upsertAlias(t, s.reg, pcAlias, pcHost)
	upsertAlias(t, s.reg, pcAlias2, pcHost)
	other := s.rt
	other.Host = pcOther
	if err := s.reg.Upsert(other); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	s.publishFor(other)
	if err := s.e.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	return s
}

// cacheOf is the Carlos-Cache of one GET of path on host.
func (s *pcScene) cacheOf(host, path string) string {
	s.t.Helper()
	rec := s.do(http.MethodGet, "http://"+host+path)
	if rec.Code != http.StatusOK || rec.Body.String() != pcBody {
		s.t.Fatalf("GET %s%s = %d %q", host, path, rec.Code, rec.Body.String())
	}
	return rec.Header().Get("Carlos-Cache")
}

// keep caches each path on host as a page, and proves the next GET hits.
func (s *pcScene) keep(host string, paths ...string) {
	s.t.Helper()
	for _, p := range paths {
		s.cacheOf(host, p)
		if got := s.cacheOf(host, p); got != "hit" {
			s.t.Fatalf("fixture: %s%s is %q after a store, want hit", host, p, got)
		}
	}
}

// wantCleared fails unless every path on host now misses (it is stored
// again by the GET, as any miss is).
func (s *pcScene) wantCleared(why, host string, paths ...string) {
	s.t.Helper()
	for _, p := range paths {
		if got := s.cacheOf(host, p); got != "miss" {
			s.t.Fatalf("%s: %s%s is %q, want miss (the page survived the clear)", why, host, p, got)
		}
	}
}

// wantKept fails unless every path on host still hits.
func (s *pcScene) wantKept(why, host string, paths ...string) {
	s.t.Helper()
	for _, p := range paths {
		if got := s.cacheOf(host, p); got != "hit" {
			s.t.Fatalf("%s: %s%s is %q, want hit (the clear reached it)", why, host, p, got)
		}
	}
}

// purge POSTs to host, and the app answers with Carlos-Purge: value (and
// Carlos-Purge-Host: hosts, when given).
func (s *pcScene) purge(host, value string, hosts ...string) {
	s.t.Helper()
	hdr := []string{"X-Test-Purge", value}
	if len(hosts) > 0 {
		hdr = append(hdr, "X-Test-Purge-Host", strings.Join(hosts, ", "))
	}
	rec := s.do(http.MethodPost, "http://"+host+"/admin", hdr...)
	if rec.Code != http.StatusNoContent {
		s.t.Fatalf("POST %s/admin = %d", host, rec.Code)
	}
	if rec.Header().Get(PurgeHeader) != "" || rec.Header().Get(PurgeHostHeader) != "" {
		s.t.Fatal("a purge header reached the client")
	}
}

func TestPurgeHeaderClearsPage(t *testing.T) {
	paths := []string{"/p", "/p?x=1", "/q"}
	cases := []struct {
		name    string
		value   string
		cleared []string
		kept    []string
	}{
		{"path clears every query", "/p", []string{"/p", "/p?x=1"}, []string{"/q"}},
		{"url clears one variant", "/p?x=1", []string{"/p?x=1"}, []string{"/p", "/q"}},
		{"empty query is the bare url", "/p?", []string{"/p"}, []string{"/p?x=1", "/q"}},
		{"star clears the host", "*", paths, nil},
		{"star subsumes the rest", "/q, *", paths, nil},
		{"a list", "/q, /p?x=1", []string{"/q", "/p?x=1"}, []string{"/p"}},
		{"malformed clears nothing", "p, http://x/p", nil, paths},
		{"over the count clears the host", strings.Repeat("/z, ", maxPurgeTargets) + "/z", paths, nil},
		{"over the bytes clears the host", "/" + strings.Repeat("z", maxPurgeHeaderBytes), paths, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newClearScene(t)
			s.keep(pcHost, paths...)
			s.keep(pcOther, "/p")
			s.purge(pcHost, tc.value)
			s.wantKept("another instance", pcOther, "/p")
			s.wantKept(tc.name, pcHost, tc.kept...)
			s.wantCleared(tc.name, pcHost, tc.cleared...)
		})
	}

	// Carlos-Purge-Host sends the targets to the hosts it names, and pages
	// follow: here a sibling instance's page, not the serving host's.
	t.Run("purge host", func(t *testing.T) {
		s := newClearScene(t)
		s.keep(pcHost, "/p")
		s.keep(pcOther, "/p", "/q")
		s.purge(pcHost, "/p", pcOther)
		s.wantKept("the serving host, not named", pcHost, "/p")
		s.wantKept("an unnamed path", pcOther, "/q")
		s.wantCleared("the named host", pcOther, "/p")
	})
}

// TestPurgeHeaderOnStoredResponseOrder: a marked GET whose own response
// carries Carlos-Purge for its own URL is not stored, because the ticket its
// recording took predates the clear the response applies. The next GET is a
// miss, and is stored.
func TestPurgeHeaderOnStoredResponseOrder(t *testing.T) {
	var n atomic.Int64
	s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set(PurgeHeader, "/post")
		}
		pageOK(pcBody)(w, r)
	})
	rec := s.get("/post")
	wantCache(t, rec, "miss")
	wantBody(t, rec, 200, pcBody)
	if got := s.pages(); got != 0 {
		t.Fatalf("%d pages stored from a response that cleared its own URL", got)
	}
	wantCache(t, s.get("/post"), "miss")
	wantCache(t, s.get("/post"), "hit")
}

// TestPurgeAllClearsAliases is Review Focus 5. Carlos-Purge: * on an alias
// clears that host's pages and leaves the instance's other aliases alone;
// all clears the primary and every alias, from any of them, and touches no
// other instance.
func TestPurgeAllClearsAliases(t *testing.T) {
	hosts := []string{pcHost, pcAlias, pcAlias2}

	t.Run("star on an alias", func(t *testing.T) {
		s := newClearScene(t)
		for _, h := range hosts {
			s.keep(h, "/p", "/q")
		}
		s.purge(pcAlias, "*")
		s.wantKept("another alias", pcAlias2, "/p", "/q")
		s.wantCleared("the alias asked", pcAlias, "/p", "/q")
	})

	t.Run("path on an alias", func(t *testing.T) {
		s := newClearScene(t)
		for _, h := range hosts {
			s.keep(h, "/p", "/q")
		}
		s.purge(pcAlias, "/p")
		s.wantKept("another alias", pcAlias2, "/p", "/q")
		s.wantKept("an unnamed path", pcAlias, "/q")
		s.wantCleared("the alias asked", pcAlias, "/p")
	})

	for _, from := range hosts {
		for _, value := range []string{"all", "/q, all, *"} {
			t.Run("all from "+from+" as "+strconv.Quote(value), func(t *testing.T) {
				s := newClearScene(t)
				for _, h := range hosts {
					s.keep(h, "/p", "/q?x=1")
				}
				s.keep(pcOther, "/p")
				s.purge(from, value)
				s.wantKept("another instance", pcOther, "/p")
				for _, h := range hosts {
					s.wantCleared("all", h, "/p", "/q?x=1")
				}
			})
		}
	}

	// all with Carlos-Purge-Host clears every host of each named instance.
	t.Run("all on a named host", func(t *testing.T) {
		s := newClearScene(t)
		s.keep(pcHost, "/p")
		s.keep(pcOther, "/p")
		s.purge(pcHost, "all", pcOther)
		s.wantKept("the serving instance, not named", pcHost, "/p")
		s.wantCleared("the named instance", pcOther, "/p")
	})

	// The LRU half: all purges every host of the instance, and only those.
	t.Run("lru", func(t *testing.T) {
		s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.Header().Set(PurgeHeader, "all")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Cache-Control", "public, max-age=600")
			io.WriteString(w, "plain "+r.Host+r.URL.Path)
		})
		s.e.EnablePageCache(nil)
		upsertAlias(t, s.reg, pcAlias, pcHost)
		other := s.rt
		other.Host = pcOther
		if err := s.reg.Upsert(other); err != nil {
			t.Fatal(err)
		}
		if err := s.e.Reload(); err != nil {
			t.Fatal(err)
		}
		for _, h := range []string{pcHost, pcAlias, pcOther} {
			s.do(http.MethodGet, "http://"+h+"/l")
		}
		if n := s.lruLen(); n != 3 {
			t.Fatalf("fixture: the LRU holds %d entries, want 3", n)
		}
		s.do(http.MethodPost, "http://"+pcAlias+"/admin")
		for _, h := range []string{pcHost, pcAlias} {
			if _, ok := s.e.cache.get(CacheKey{Host: h, Method: "GET", Path: "/l"}); ok {
				t.Fatalf("all left %s/l in the LRU", h)
			}
		}
		if _, ok := s.e.cache.get(CacheKey{Host: pcOther, Method: "GET", Path: "/l"}); !ok {
			t.Fatal("all purged another instance's LRU entry")
		}
	})
}

// postSocketPurge POSTs body to the control socket's /purge and returns the
// status.
func postSocketPurge(t *testing.T, client *http.Client, body map[string]string) int {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := client.Post("http://unix/purge", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("purge POST: %v", err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestControlSocketClearsPageAndAll(t *testing.T) {
	hosts := []string{pcHost, pcAlias, pcAlias2}
	listen := func(t *testing.T, s *pcScene) *http.Client {
		sock := filepath.Join(shortPurgeSocketDir(t), "c.sock")
		ctl, err := ListenControl(sock, s.rt, s.e.cache, nil)
		if err != nil {
			t.Fatalf("ListenControl: %v", err)
		}
		t.Cleanup(func() { ctl.Close() })
		return dialPurgeSocket(t, sock)
	}

	t.Run("url", func(t *testing.T) {
		s := newClearScene(t)
		c := listen(t, s)
		s.keep(pcHost, "/p", "/p?x=1", "/q")
		if code := postSocketPurge(t, c, map[string]string{"path": "/p", "query": "x=1"}); code != http.StatusOK {
			t.Fatalf("purge status = %d", code)
		}
		s.wantKept("other urls", pcHost, "/p", "/q")
		s.wantCleared("the url", pcHost, "/p?x=1")
		if code := postSocketPurge(t, c, map[string]string{"path": "/p"}); code != http.StatusOK {
			t.Fatalf("purge status = %d", code)
		}
		s.wantKept("other urls", pcHost, "/p?x=1", "/q")
		s.wantCleared("the bare url", pcHost, "/p")
	})

	t.Run("star", func(t *testing.T) {
		s := newClearScene(t)
		c := listen(t, s)
		for _, h := range hosts {
			s.keep(h, "/p", "/q?x=1")
		}
		if code := postSocketPurge(t, c, map[string]string{"path": "*"}); code != http.StatusOK {
			t.Fatalf("purge status = %d", code)
		}
		s.wantKept("an alias", pcAlias, "/p", "/q?x=1")
		s.wantCleared("the host", pcHost, "/p", "/q?x=1")
	})

	t.Run("all", func(t *testing.T) {
		s := newClearScene(t)
		c := listen(t, s)
		for _, h := range hosts {
			s.keep(h, "/p", "/q?x=1")
		}
		s.keep(pcOther, "/p")
		if code := postSocketPurge(t, c, map[string]string{"path": "all", "query": "x=1"}); code != http.StatusBadRequest {
			t.Fatalf("all with a query: status = %d, want 400", code)
		}
		s.wantKept("a refused body", pcAlias, "/p")
		if code := postSocketPurge(t, c, map[string]string{"path": "all"}); code != http.StatusOK {
			t.Fatalf("purge status = %d", code)
		}
		s.wantKept("another instance", pcOther, "/p")
		for _, h := range hosts {
			s.wantCleared("all", h, "/p", "/q?x=1")
		}
	})

	// The LRU half of the socket's all: every host of the instance.
	t.Run("all lru", func(t *testing.T) {
		s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Cache-Control", "public, max-age=600")
			io.WriteString(w, "plain")
		})
		s.e.EnablePageCache(nil)
		upsertAlias(t, s.reg, pcAlias, pcHost)
		if err := s.e.Reload(); err != nil {
			t.Fatal(err)
		}
		c := listen(t, s)
		for _, h := range []string{pcHost, pcAlias} {
			s.do(http.MethodGet, "http://"+h+"/l")
		}
		if n := s.lruLen(); n != 2 {
			t.Fatalf("fixture: the LRU holds %d entries, want 2", n)
		}
		if code := postSocketPurge(t, c, map[string]string{"path": "all"}); code != http.StatusOK {
			t.Fatalf("purge status = %d", code)
		}
		if n := s.lruLen(); n != 0 {
			t.Fatalf("all left %d LRU entries", n)
		}
	})
}

// TestSpawnPurgeKeepsPages: a process start purges the host's LRU entries
// (Cache.PurgeHost, as every activator start site does) and publishes its
// inputs. Neither clears a page: a wake with the same inputs still hits.
func TestSpawnPurgeKeepsPages(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody), func(r *registry.Route) { r.Hibernate = true })
	s.act.onWake = func(rt registry.Route) {
		s.e.cache.PurgeHost(rt.Host)
		s.publishFor(rt)
	}
	upsertAlias(t, s.reg, pcAlias, pcHost)
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	wantCache(t, s.get("/p"), "miss")
	wantCache(t, s.do(http.MethodGet, "http://"+pcAlias+"/p"), "miss")
	before := s.pages()
	wantCache(t, s.get("/other"), "miss") // a wake
	s.e.cache.PurgeHost(pcHost)
	s.e.cache.PurgeHost(pcAlias)
	if got := s.pages(); got != before+1 {
		t.Fatalf("%d pages after a spawn's purge, want %d", got, before+1)
	}
	wantCache(t, s.get("/p"), "hit")
	wantCache(t, s.do(http.MethodGet, "http://"+pcAlias+"/p"), "hit")
}

// ---- review fixes: the authorized instance, and wildcard-served hosts ------

// TestPurgeCannotReachAReplacementInstance: A's response is in flight while
// A's hostname, and so its alias, is reassigned to B (another app). The
// purge A's response declares, on its own host or on the alias, clears only
// A's pages and never B's pages or B's alias LRU entries.
func TestPurgeCannotReachAReplacementInstance(t *testing.T) {
	for _, tc := range []struct{ name, from, value string }{
		{"all from the primary", pcHost, "all"},
		{"all from the alias", pcAlias, "all"},
		{"star from the primary", pcHost, "*"},
		{"star from the alias", pcAlias, "*"},
		{"path from the alias", pcAlias, "/p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost:
					entered <- struct{}{}
					<-release
					w.Header().Set(PurgeHeader, tc.value)
					w.WriteHeader(http.StatusNoContent)
				case r.URL.Path == "/l":
					w.Header().Set("Content-Type", "text/html")
					w.Header().Set("Cache-Control", "public, max-age=600")
					io.WriteString(w, "plain")
				default:
					pageOK(pcBody)(w, r)
				}
			})
			upsertAlias(t, s.reg, pcAlias, pcHost)
			if err := s.e.Reload(); err != nil {
				t.Fatal(err)
			}
			s.keep(pcHost, "/p")
			s.keep(pcAlias, "/p")

			done := make(chan struct{})
			go func() {
				defer close(done)
				s.e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "http://"+tc.from+"/admin", nil))
			}()
			<-entered
			// The hostname now belongs to B, app shop, and so does the alias.
			s.decl.loadFor("abc", "shop", pcBuild, "/assets/")
			s.setRoute(func(r *registry.Route) { r.App = "shop" })
			s.publish()
			s.keep(pcHost, "/p")
			s.keep(pcAlias, "/p")
			s.do(http.MethodGet, "http://"+pcAlias+"/l") // B is opted in: no LRU
			close(release)
			<-done

			s.wantKept("B's page", pcHost, "/p")
			s.wantKept("B's alias page", pcAlias, "/p")
		})
	}

	// The LRU half: B is not opted in. Whatever A's response declares, it
	// purges no LRU entry of B's: not B's alias (A's all must not expand to
	// it), and not B's primary host either, which A no longer owns in the
	// routing snapshot the purge is judged against (ledger R10).
	for _, value := range []string{"all", "*", "/l"} {
		t.Run("lru "+value, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					entered <- struct{}{}
					<-release
					w.Header().Set(PurgeHeader, value)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Cache-Control", "public, max-age=600")
				io.WriteString(w, "plain")
			})
			s.e.EnablePageCache(nil)
			upsertAlias(t, s.reg, pcAlias, pcHost)
			if err := s.e.Reload(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				s.e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "http://"+pcHost+"/admin", nil))
			}()
			<-entered
			s.setRoute(func(r *registry.Route) { r.App = "shop" })
			s.do(http.MethodGet, "http://"+pcHost+"/l")
			s.do(http.MethodGet, "http://"+pcAlias+"/l")
			close(release)
			<-done
			if _, ok := s.e.cache.get(CacheKey{Host: pcAlias, Method: "GET", Path: "/l"}); !ok {
				t.Fatal("A's purge purged B's alias from the LRU")
			}
			if _, ok := s.e.cache.get(CacheKey{Host: pcHost, Method: "GET", Path: "/l"}); !ok {
				t.Fatal("A's purge purged B's primary host from the LRU")
			}
		})
	}
}

// TestControlSocketCannotReachAReplacementInstance: the listener built for
// A's host keeps A as its instance. After the hostname moves to B, its
// purges clear only A's pages and never expand to B's hosts.
func TestControlSocketCannotReachAReplacementInstance(t *testing.T) {
	for _, path := range []string{"all", "*", "/p"} {
		t.Run(path, func(t *testing.T) {
			s := newPCScene(t, pageOK(pcBody))
			upsertAlias(t, s.reg, pcAlias, pcHost)
			if err := s.e.Reload(); err != nil {
				t.Fatal(err)
			}
			sock := filepath.Join(shortPurgeSocketDir(t), "c.sock")
			ctl, err := ListenControl(sock, s.rt, s.e.cache, nil)
			if err != nil {
				t.Fatalf("ListenControl: %v", err)
			}
			t.Cleanup(func() { ctl.Close() })
			c := dialPurgeSocket(t, sock)
			s.keep(pcHost, "/p")

			s.decl.loadFor("abc", "shop", pcBuild, "/assets/")
			s.setRoute(func(r *registry.Route) { r.App = "shop" })
			s.publish()
			s.keep(pcHost, "/p")
			s.keep(pcAlias, "/p")
			if code := postSocketPurge(t, c, map[string]string{"path": path}); code != http.StatusOK {
				t.Fatalf("purge status = %d", code)
			}
			s.wantKept("B's page", pcHost, "/p")
			s.wantKept("B's alias page", pcAlias, "/p")
		})
	}

	// The LRU half: B is not opted in, and A's listener purges no LRU entry
	// of B's, its primary host included: A no longer owns that hostname in
	// the routing snapshot the purge is judged against (ledger R10).
	for _, path := range []string{"all", "*", "/l"} {
		t.Run("lru "+path, func(t *testing.T) {
			s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Cache-Control", "public, max-age=600")
				io.WriteString(w, "plain")
			})
			s.e.EnablePageCache(nil)
			upsertAlias(t, s.reg, pcAlias, pcHost)
			if err := s.e.Reload(); err != nil {
				t.Fatal(err)
			}
			sock := filepath.Join(shortPurgeSocketDir(t), "c.sock")
			ctl, err := ListenControl(sock, s.rt, s.e.cache, nil)
			if err != nil {
				t.Fatalf("ListenControl: %v", err)
			}
			t.Cleanup(func() { ctl.Close() })
			c := dialPurgeSocket(t, sock)

			s.setRoute(func(r *registry.Route) { r.App = "shop" })
			s.do(http.MethodGet, "http://"+pcHost+"/l")
			s.do(http.MethodGet, "http://"+pcAlias+"/l")
			if code := postSocketPurge(t, c, map[string]string{"path": path}); code != http.StatusOK {
				t.Fatalf("purge status = %d", code)
			}
			if _, ok := s.e.cache.get(CacheKey{Host: pcAlias, Method: "GET", Path: "/l"}); !ok {
				t.Fatal("A's listener purged B's alias from the LRU")
			}
			if _, ok := s.e.cache.get(CacheKey{Host: pcHost, Method: "GET", Path: "/l"}); !ok {
				t.Fatal("A's listener purged B's primary host from the LRU")
			}
		})
	}
}

// TestPurgeAllClearsWildcardServedHosts: all purges the LRU entries cached
// under names served through the instance's wildcard alias, on both
// channels, and not a name an exact route of another instance takes.
func TestPurgeAllClearsWildcardServedHosts(t *testing.T) {
	const (
		wild  = "*.example.org"
		shop  = "shop.example.org"  // served through wild
		exact = "exact.example.org" // its own route: another instance
	)
	for _, channel := range []string{"header", "socket"} {
		t.Run(channel, func(t *testing.T) {
			s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					w.Header().Set(PurgeHeader, "all")
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Cache-Control", "public, max-age=600")
				io.WriteString(w, "plain")
			})
			s.e.EnablePageCache(nil)
			upsertAlias(t, s.reg, wild, pcHost)
			other := s.rt
			other.Host, other.App = exact, "other"
			if err := s.reg.Upsert(other); err != nil {
				t.Fatal(err)
			}
			if err := s.e.Reload(); err != nil {
				t.Fatal(err)
			}
			for _, h := range []string{pcHost, shop, exact} {
				s.do(http.MethodGet, "http://"+h+"/l")
			}
			if n := s.lruLen(); n != 3 {
				t.Fatalf("fixture: the LRU holds %d entries, want 3", n)
			}
			if channel == "header" {
				s.do(http.MethodPost, "http://"+pcHost+"/admin")
			} else {
				sock := filepath.Join(shortPurgeSocketDir(t), "c.sock")
				ctl, err := ListenControl(sock, s.rt, s.e.cache, nil)
				if err != nil {
					t.Fatalf("ListenControl: %v", err)
				}
				defer ctl.Close()
				if code := postSocketPurge(t, dialPurgeSocket(t, sock), map[string]string{"path": "all"}); code != http.StatusOK {
					t.Fatalf("purge status = %d", code)
				}
			}
			for _, h := range []string{pcHost, shop} {
				if _, ok := s.e.cache.get(CacheKey{Host: h, Method: "GET", Path: "/l"}); ok {
					t.Fatalf("all left %s/l in the LRU", h)
				}
			}
			if _, ok := s.e.cache.get(CacheKey{Host: exact, Method: "GET", Path: "/l"}); !ok {
				t.Fatal("all purged an exact route of another instance")
			}
		})
	}
}

// TestPurgeAllOnAPathRoutedHostStaysInTheServingApp: a Carlos-Purge-Host
// admitted only because it path-routes to the serving route acts for the
// serving route. all purges that host as "*" would, and never expands to
// the other app's instance (its alias here).
func TestPurgeAllOnAPathRoutedHostStaysInTheServingApp(t *testing.T) {
	const (
		front      = "front.example.com"
		frontAlias = "www.front.example.com"
	)
	s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set(PurgeHostHeader, front)
			w.Header().Set(PurgeHeader, "all")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "public, max-age=600")
		io.WriteString(w, "plain")
	})
	s.e.EnablePageCache(nil)
	if err := s.reg.Upsert(registry.Route{Host: front, Kind: "instance", Addr: s.b.srv.Listener.Addr().String(),
		Status: "ready", Account: "abc", App: "front", Version: pcBuild}); err != nil {
		t.Fatal(err)
	}
	if err := s.reg.UpsertPath(registry.RoutePath{Host: front, Prefix: "blog", Target: pcHost}); err != nil {
		t.Fatal(err)
	}
	upsertAlias(t, s.reg, frontAlias, front)
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{pcHost, front, frontAlias} {
		s.do(http.MethodGet, "http://"+h+"/l")
	}
	if n := s.lruLen(); n != 3 {
		t.Fatalf("fixture: the LRU holds %d entries, want 3", n)
	}
	s.do(http.MethodPost, "http://"+pcHost+"/admin")
	if _, ok := s.e.cache.get(CacheKey{Host: front, Method: "GET", Path: "/l"}); ok {
		t.Fatal("all did not purge the named host")
	}
	if _, ok := s.e.cache.get(CacheKey{Host: frontAlias, Method: "GET", Path: "/l"}); !ok {
		t.Fatal("all expanded into another app's instance")
	}
}

// TestControlSocketActsForTheSpawningRoute: B's listener is built while the
// edge's table still holds A at the hostname (a start can outrun the
// reload). Its purges act for B, the route it was built for: before the
// reload they clear nothing of A's, and after it they clear B's pages on
// the host and its alias.
func TestControlSocketActsForTheSpawningRoute(t *testing.T) {
	for _, path := range []string{"all", "*", "/p"} {
		t.Run(path, func(t *testing.T) {
			s := newPCScene(t, pageOK(pcBody))
			upsertAlias(t, s.reg, pcAlias, pcHost)
			if err := s.e.Reload(); err != nil {
				t.Fatal(err)
			}
			s.keep(pcHost, "/p")
			s.keep(pcAlias, "/p")

			b := s.rt
			b.App = "shop"
			sock := filepath.Join(shortPurgeSocketDir(t), "c.sock")
			ctl, err := ListenControl(sock, b, s.e.cache, nil)
			if err != nil {
				t.Fatalf("ListenControl: %v", err)
			}
			t.Cleanup(func() { ctl.Close() })
			c := dialPurgeSocket(t, sock)

			// The table still holds A: B's purge is not A's.
			if code := postSocketPurge(t, c, map[string]string{"path": path}); code != http.StatusOK {
				t.Fatalf("purge status = %d", code)
			}
			s.wantKept("A's page, before the reload", pcHost, "/p")
			s.wantKept("A's alias page, before the reload", pcAlias, "/p")

			// The reload lands: the hostname and its alias are B's.
			s.decl.loadFor("abc", "shop", pcBuild, "/assets/")
			s.setRoute(func(r *registry.Route) { r.App = "shop" })
			s.publish()
			s.keep(pcHost, "/p")
			s.keep(pcAlias, "/p")
			if code := postSocketPurge(t, c, map[string]string{"path": path}); code != http.StatusOK {
				t.Fatalf("purge status = %d", code)
			}
			s.wantCleared("B's page", pcHost, "/p")
			if path == "all" {
				s.wantCleared("B's alias page", pcAlias, "/p")
			} else {
				s.wantKept("B's alias page, not named", pcAlias, "/p")
			}
		})
	}
}
