package edge

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/pageindex"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registry"
)

// The home box's page cache at the LRU point (edge page cache plan 1, Task
// 7). One Edge over a real registry, a real asset store and a real page
// index on temporary directories, a fake asset policy that also answers the
// page cache's DeclaresPrefix, and a fake config file the scene's current
// inputs are read from, as the activator reads the web env layers.

const (
	pcHost  = "blog.example.com"
	pcBuild = "v1"
	pcBody  = "<!doctype html><p>hello</p>"
)

// pcDecl is the asset policy as the page cache sees it: LocalAssets (For
// answers nothing unless set: the instance catches no assets) and
// DeclaresPrefix, which answers from the builds loaded into it and queues
// the rest. load is the background read, the one place this fake reads
// "storage"; reads counts it.
type pcDecl struct {
	fakeLocalAssets
	dmu   sync.Mutex
	decls map[string][]string // account/app/build -> declared prefixes; absent: not read
	wants []string
	reads atomic.Int64
}

func newPCDecl() *pcDecl {
	return &pcDecl{fakeLocalAssets: fakeLocalAssets{hosts: map[string]HostAssets{}, builds: map[string]bool{}}, decls: map[string][]string{}}
}

func pcDeclKey(account, app, build string) string { return account + "/" + app + "/" + build }

func (d *pcDecl) DeclaresPrefix(account, app, build, path string) (declared, known bool) {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	k := pcDeclKey(account, app, build)
	p, ok := d.decls[k]
	if !ok {
		d.wants = append(d.wants, k)
		return false, false
	}
	return assetPrefixMatch(p, path), true
}

// load and forget name a build of the scene's own app (abc/blog).
func (d *pcDecl) load(build string, prefixes ...string) { d.loadFor("abc", "blog", build, prefixes...) }

func (d *pcDecl) loadFor(account, app, build string, prefixes ...string) {
	d.reads.Add(1)
	d.dmu.Lock()
	defer d.dmu.Unlock()
	d.decls[pcDeclKey(account, app, build)] = prefixes
}

func (d *pcDecl) forget(build string) {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	delete(d.decls, pcDeclKey("abc", "blog", build))
}

func (d *pcDecl) wanted() []string {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	return slices.Clone(d.wants)
}

// pcActivator is the activator as a page test needs it: every request to a
// hibernating route counts as a wake ask, and a wake publishes the inputs the
// new process was started from (onWake), as a spawn does.
type pcActivator struct {
	served atomic.Int64
	onWake func(rt registry.Route)
	admit  atomic.Bool // admit held legs (else they are refused: asleep)
}

func (a *pcActivator) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	a.served.Add(1)
	if a.onWake != nil {
		a.onWake(rt)
	}
	proxy.ServeHTTP(w, r)
	return true
}

func (a *pcActivator) RetireExcept(map[string]bool) {}
func (a *pcActivator) AdmitHeldLeg(ctx context.Context, _ registry.Route) (HeldLeg, error) {
	if !a.admit.Load() {
		return nil, errors.New("asleep")
	}
	c, cancel := context.WithCancel(ctx)
	return &scriptLeg{ctx: c, cancel: cancel}, nil
}
func (a *pcActivator) HeldAdmissible(string) bool   { return a.admit.Load() }
func (a *pcActivator) SetHeldWakeHook(func(string)) {}

type pcScene struct {
	t     *testing.T
	e     *Edge
	reg   *registry.Registry
	b     *laBackend
	store *assetcache.Store
	idx   *pageindex.Index
	decl  *pcDecl
	act   *pcActivator
	cfg   string // the fake web env file the current inputs are read from

	mu sync.Mutex
	rt registry.Route

	inputsUnknown atomic.Bool
}

// newPCScene is one armed box serving pcHost (account abc, app blog, build
// v1) from one backend, with the process's inputs published as a spawn would
// publish them.
func newPCScene(t *testing.T, h http.HandlerFunc, mods ...func(*registry.Route)) *pcScene {
	t.Helper()
	s := &pcScene{t: t, b: newLABackend(t, h), reg: openReg(t), act: &pcActivator{}, decl: newPCDecl()}
	s.rt = registry.Route{Host: pcHost, Kind: "instance", Addr: s.b.srv.Listener.Addr().String(),
		Status: "ready", Account: "abc", App: "blog", Version: pcBuild}
	for _, m := range mods {
		m(&s.rt)
	}
	if err := s.reg.Upsert(s.rt); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	s.cfg = filepath.Join(t.TempDir(), "web.env")
	if err := os.WriteFile(s.cfg, []byte("GREETING=hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := New(s.reg, s.act)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(e.probers.Stop)
	s.e = e
	c := NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes)
	e.EnableCache(c)
	c.SetCurrentInputs(s.currentInputs)
	s.act.onWake = func(rt registry.Route) { s.publishFor(rt) }
	s.publish()
	s.decl.decls[pcDeclKey("abc", "blog", pcBuild)] = []string{"/assets/"}
	s.decl.decls[pcDeclKey("abc", "blog", "v2")] = []string{"/assets/"}
	s.store = openLAStore(t)
	e.assets.Store(&assetState{store: s.store, local: s.decl, now: time.Now})
	idx, err := pageindex.Open(pageindex.Config{Store: s.store, MarkDir: filepath.Join(t.TempDir(), "marks")})
	if err != nil {
		t.Fatalf("open page index: %v", err)
	}
	s.idx = idx
	e.EnablePageCache(idx)
	return s
}

// currentInputs is the scene's CurrentInputs: the route's build and the
// config file's bytes (or their absence), unknown when the test says so.
func (s *pcScene) currentInputs(rt registry.Route) (string, bool) {
	if s.inputsUnknown.Load() || rt.Version == "" {
		return "", false
	}
	cfg := "<no config>"
	if b, err := os.ReadFile(s.cfg); err == nil {
		cfg = string(b)
	}
	return rt.Version + "\x00" + cfg, true
}

// publish publishes the current route's inputs as its process's, as a spawn
// that became current does.
func (s *pcScene) publish() {
	s.mu.Lock()
	rt := s.rt
	s.mu.Unlock()
	s.publishFor(rt)
}

func (s *pcScene) publishFor(rt registry.Route) {
	in, _ := s.currentInputs(rt)
	s.e.cache.NoteProcessInputs(rt.Host, in)
}

// setRoute changes the route row and reloads, with no spawn.
func (s *pcScene) setRoute(mod func(*registry.Route)) {
	s.t.Helper()
	s.mu.Lock()
	mod(&s.rt)
	rt := s.rt
	s.mu.Unlock()
	if err := s.reg.Upsert(rt); err != nil {
		s.t.Fatalf("upsert: %v", err)
	}
	if err := s.e.Reload(); err != nil {
		s.t.Fatalf("reload: %v", err)
	}
}

func (s *pcScene) writeConfig(body string) {
	s.t.Helper()
	if err := os.WriteFile(s.cfg, []byte(body), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *pcScene) do(method, target string, hdr ...string) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Add(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	s.e.ServeHTTP(rec, req)
	wantNoPageMark(s.t, method+" "+target, rec.Header())
	return rec
}

func (s *pcScene) get(path string, hdr ...string) *httptest.ResponseRecorder {
	s.t.Helper()
	return s.do(http.MethodGet, "http://"+pcHost+path, hdr...)
}

func (s *pcScene) scope() pageindex.Scope {
	return pageindex.Scope{Account: "abc", App: "blog", Instance: pcHost}
}

// pages counts the page objects in the store.
func (s *pcScene) pages() int {
	n := 0
	s.store.Retain(func(k assetcache.Key) bool {
		if assetcache.IsPageKey(k) {
			n++
		}
		return true
	})
	return n
}

func (s *pcScene) lruLen() int {
	s.e.cache.mu.Lock()
	defer s.e.cache.mu.Unlock()
	return len(s.e.cache.entries)
}

// wantNothingStored fails when any page is stored or reserved, or the LRU
// holds anything.
func (s *pcScene) wantNothingStored(why string) {
	s.t.Helper()
	if n := s.pages(); n != 0 {
		s.t.Fatalf("%s: %d pages stored, want none", why, n)
	}
	if st := s.store.Stats(); st.Reserved != 0 {
		s.t.Fatalf("%s: %d bytes still reserved", why, st.Reserved)
	}
	if n := s.lruLen(); n != 0 {
		s.t.Fatalf("%s: the LRU holds %d entries, want none", why, n)
	}
}

func wantBody(t *testing.T, rec *httptest.ResponseRecorder, code int, body string) {
	t.Helper()
	if rec.Code != code || rec.Body.String() != body {
		t.Fatalf("answer = %d %q, want %d %q", rec.Code, rec.Body.String(), code, body)
	}
}

// pageOK answers body as a marked page (s-maxage 600), with extra headers
// (an empty value deletes the header).
func pageOK(body string, extra ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "public, s-maxage=600")
		h.Set(pageCacheHeader, "on")
		for i := 0; i+1 < len(extra); i += 2 {
			if extra[i+1] == "" {
				h.Del(extra[i])
			} else {
				h.Set(extra[i], extra[i+1])
			}
		}
		h.Set("Content-Length", strconv.Itoa(len(body)))
		io.WriteString(w, body)
	}
}

// ---- the core path ---------------------------------------------------------

func TestPageMissThenHitWithoutApp(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody))
	first := s.get("/p")
	wantCache(t, first, "miss")
	wantBody(t, first, 200, pcBody)
	second := s.get("/p")
	wantCache(t, second, "hit")
	wantBody(t, second, 200, pcBody)
	if second.Header().Get("X-Carlos-Version") != "" {
		t.Fatal("a hit carries X-Carlos-Version")
	}
	if n := s.b.n.Load(); n != 1 {
		t.Fatalf("the app saw %d requests, want 1", n)
	}
	// The raw query is part of the key.
	wantCache(t, s.get("/p?x=1"), "miss")
	wantCache(t, s.get("/p?x=1"), "hit")
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("the app saw %d requests, want 2", n)
	}
	if !s.idx.OptedIn(s.scope()) {
		t.Fatal("publishing a page did not opt the instance in")
	}
	if n := s.lruLen(); n != 0 {
		t.Fatalf("the LRU holds %d entries for marked pages", n)
	}
}

func TestPageHitOnHibernatingRouteDoesNotWake(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody), func(r *registry.Route) { r.Hibernate = true })
	wantCache(t, s.get("/p"), "miss")
	if n := s.act.served.Load(); n != 1 {
		t.Fatalf("the miss reached the activator %d times, want 1", n)
	}
	hit := s.get("/p")
	wantCache(t, hit, "hit")
	wantBody(t, hit, 200, pcBody)
	if n := s.act.served.Load(); n != 1 {
		t.Fatalf("a hit reached the activator (%d asks)", n)
	}
}

// ---- responses that must not be stored -------------------------------------

// wantPageRefused asks for path twice: both reach the app, the visitor gets the
// app's answer, and nothing is stored in either cache.
func wantPageRefused(t *testing.T, s *pcScene, path string, code int, body string, header string) {
	t.Helper()
	before := s.b.n.Load()
	for i := 0; i < 2; i++ {
		rec := s.get(path)
		wantBody(t, rec, code, body)
		if header != "" {
			wantCache(t, rec, header)
		}
	}
	if n := s.b.n.Load() - before; n != 2 {
		t.Fatalf("the app saw %d of 2 requests", n)
	}
	s.wantNothingStored("a refused response")
	if s.idx.OptedIn(s.scope()) {
		t.Fatal("a refused response opted the instance in")
	}
}

func TestPageRefusesSetCookie(t *testing.T) {
	t.Run("header", func(t *testing.T) {
		s := newPCScene(t, pageOK(pcBody, "Set-Cookie", "session=1"))
		wantPageRefused(t, s, "/p", 200, pcBody, "bypass")
	})
	t.Run("announced trailer", func(t *testing.T) {
		s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Type", "text/html")
			h.Set("Cache-Control", "public, s-maxage=600")
			h.Set(pageCacheHeader, "on")
			h.Set("Trailer", "Set-Cookie")
			io.WriteString(w, pcBody)
			h.Set("Set-Cookie", "session=1")
		})
		wantPageRefused(t, s, "/p", 200, pcBody, "")
	})
	t.Run("unannounced trailer", func(t *testing.T) {
		s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Type", "text/html")
			h.Set("Cache-Control", "public, s-maxage=600")
			h.Set(pageCacheHeader, "on")
			io.WriteString(w, pcBody)
			w.(http.Flusher).Flush()
			h.Set(http.TrailerPrefix+"Set-Cookie", "session=1")
		})
		wantPageRefused(t, s, "/p", 200, pcBody, "")
	})
}

func TestPageRefusesVaryCookie(t *testing.T) {
	for _, vary := range []string{"Cookie", "Accept-Encoding, Cookie", "*", "Accept-Language"} {
		t.Run(vary, func(t *testing.T) {
			s := newPCScene(t, pageOK(pcBody, "Vary", vary))
			wantPageRefused(t, s, "/p", 200, pcBody, "bypass")
		})
	}
	t.Run("Accept-Encoding is kept", func(t *testing.T) {
		s := newPCScene(t, pageOK(pcBody, "Vary", "Accept-Encoding"))
		wantCache(t, s.get("/p"), "miss")
		wantCache(t, s.get("/p"), "hit")
	})
}

func TestPageRefusesNon200(t *testing.T) {
	for _, code := range []int{201, 203, 301, 404, 500} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
				h := w.Header()
				h.Set("Content-Type", "text/html")
				h.Set("Cache-Control", "public, s-maxage=600")
				h.Set(pageCacheHeader, "on")
				if code == 301 {
					h.Set("Location", "/elsewhere")
				}
				w.WriteHeader(code)
				io.WriteString(w, "status")
			})
			wantPageRefused(t, s, "/p", code, "status", "bypass")
		})
	}
}

func TestPageRefusesPrivate(t *testing.T) {
	for _, cc := range []string{"private, s-maxage=600", "public, no-store, max-age=600", "no-cache, s-maxage=600",
		"public", "max-age=0", "s-maxage=0, max-age=600", "s-maxage=x", "public, no-transform, s-maxage=600"} {
		t.Run(cc, func(t *testing.T) {
			s := newPCScene(t, pageOK(pcBody, "Cache-Control", cc))
			wantPageRefused(t, s, "/p", 200, pcBody, "bypass")
		})
	}
	t.Run("content-range", func(t *testing.T) {
		s := newPCScene(t, pageOK(pcBody, "Content-Range", "bytes 0-26/27"))
		wantPageRefused(t, s, "/p", 200, pcBody, "bypass")
	})
	t.Run("lifetime capped at a year", func(t *testing.T) {
		s := newPCScene(t, pageOK(pcBody, "Cache-Control", "public, max-age=999999999"))
		wantCache(t, s.get("/p"), "miss")
		ent, miss := s.idx.Lookup(s.scope(), pageindex.Key{Host: pcHost, Path: "/p"}, s.inputs(), nil)
		if miss != pageindex.MissNone {
			t.Fatalf("lookup = %v", miss)
		}
		if ent.Meta.Lifetime != maxAssetLifetime {
			t.Fatalf("lifetime = %v, want %v", ent.Meta.Lifetime, maxAssetLifetime)
		}
	})
}

func (s *pcScene) inputs() string {
	s.mu.Lock()
	rt := s.rt
	s.mu.Unlock()
	in, _ := s.currentInputs(rt)
	return in
}

// Review Focus 2: an app that compresses its own page is passed through
// byte for byte, never compressed twice, and not stored.
func TestPageRefusesAppGzip(t *testing.T) {
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	io.WriteString(zw, strings.Repeat(pcBody, 100))
	zw.Close()
	raw := zipped.String()
	s := newPCScene(t, pageOK(raw, "Content-Encoding", "gzip", "Vary", "Accept-Encoding"))
	for i := 0; i < 2; i++ {
		rec := s.get("/p", "Accept-Encoding", "gzip")
		wantCache(t, rec, "bypass")
		if got := rec.Header().Values("Content-Encoding"); len(got) != 1 || got[0] != "gzip" {
			t.Fatalf("Content-Encoding = %q, want one gzip", got)
		}
		if rec.Body.String() != raw {
			t.Fatalf("the app's gzip body was changed on the way (%d bytes, want %d)", rec.Body.Len(), len(raw))
		}
	}
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("the app saw %d requests, want 2", n)
	}
	s.wantNothingStored("an app-compressed page")
}

// Review Focus 3: a marked response with no Content-Length that grows past
// MaxBody reaches the visitor whole, and nothing is stored or left
// reserved.
func TestPageOverflowStreamsAndStoresNothing(t *testing.T) {
	chunk := strings.Repeat("x", 64<<10)
	total := pageindex.MaxBody + len(chunk)
	s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/plain")
		h.Set("Cache-Control", "public, s-maxage=600")
		h.Set(pageCacheHeader, "on")
		for n := 0; n < total; n += len(chunk) {
			io.WriteString(w, chunk)
			if n == 0 {
				w.(http.Flusher).Flush()
			}
		}
	})
	for i := 0; i < 2; i++ {
		rec := s.get("/big")
		if rec.Code != 200 || rec.Body.Len() != total {
			t.Fatalf("request %d = %d with %d bytes, want 200 with %d", i, rec.Code, rec.Body.Len(), total)
		}
	}
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("the app saw %d requests, want 2", n)
	}
	s.wantNothingStored("an overflowing page")
	if st := s.store.Stats(); st.Entries != 0 {
		t.Fatalf("the store holds %d entries", st.Entries)
	}
}

// A body shorter than its Content-Length (the app went away mid-body) is
// never published as the whole page.
func TestPageShortBodyIsNotStored(t *testing.T) {
	s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/html")
		h.Set("Cache-Control", "public, s-maxage=600")
		h.Set(pageCacheHeader, "on")
		h.Set("Content-Length", "100")
		io.WriteString(w, strings.Repeat("s", 50))
	})
	for i := 0; i < 2; i++ {
		s.get("/p")
	}
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("the app saw %d requests, want 2", n)
	}
	s.wantNothingStored("a short body")
}

// ---- requests that bypass --------------------------------------------------

// Review Focus 4: a marked response to a request carrying a cookie is
// stored in neither cache, and a later anonymous request still misses.
func TestPageCookieRequestNotStoredAnywhere(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody))
	rec := s.get("/p", "Cookie", "session=secret")
	wantCache(t, rec, "bypass")
	wantBody(t, rec, 200, pcBody)
	s.wantNothingStored("a cookie request")
	if s.idx.OptedIn(s.scope()) {
		t.Fatal("a cookie request opted the instance in")
	}
	wantCache(t, s.get("/p"), "miss")
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("the app saw %d requests, want 2: the anonymous one was answered from a cache", n)
	}
	wantCache(t, s.get("/p"), "hit")
}

func TestPageIgnoredCookieHits(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody, pageCacheHeader, `on; ignore-cookies="consent, theme"`))
	wantCache(t, s.get("/p"), "miss")
	for _, c := range []string{"consent=yes", "consent=yes; theme=dark", "theme=dark"} {
		rec := s.get("/p", "Cookie", c)
		wantCache(t, rec, "hit")
		wantBody(t, rec, 200, pcBody)
	}
	if n := s.b.n.Load(); n != 1 {
		t.Fatalf("the app saw %d requests, want 1", n)
	}
	for _, c := range []string{"session=1", "consent=yes; session=1", "consent", "=x"} {
		rec := s.get("/p", "Cookie", c)
		wantCache(t, rec, "bypass")
	}
	if n := s.b.n.Load(); n != 5 {
		t.Fatalf("the app saw %d requests, want 5", n)
	}
	// An ignorable cookie can hit an entry but never creates one.
	wantCache(t, s.get("/q", "Cookie", "consent=yes"), "bypass")
	wantCache(t, s.get("/q"), "miss")
}

func TestPageAuthorizationBypasses(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody))
	wantCache(t, s.get("/p"), "miss")
	rec := s.get("/p", "Authorization", "Bearer secret")
	wantCache(t, rec, "bypass")
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("an authorized request was answered from the page cache (app saw %d)", n)
	}
	wantCache(t, s.get("/q", "Authorization", "Bearer secret"), "bypass")
	if n := s.pages(); n != 1 {
		t.Fatalf("%d pages stored, want only the anonymous one", n)
	}
}

// ---- hit behaviour ---------------------------------------------------------

// Review Focus 1: a Range request bypasses, a HEAD hit gets headers and no
// body, a matching If-None-Match gets 304, and a HEAD miss is not stored.
func TestPageHeadRangeConditional(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody, "ETag", `"p-1"`))
	wantCache(t, s.get("/p"), "miss")

	head := s.do(http.MethodHead, "http://"+pcHost+"/p")
	wantCache(t, head, "hit")
	if head.Code != 200 || head.Body.Len() != 0 {
		t.Fatalf("HEAD hit = %d with %d body bytes", head.Code, head.Body.Len())
	}
	if cl := head.Header().Get("Content-Length"); cl != strconv.Itoa(len(pcBody)) {
		t.Fatalf("HEAD Content-Length = %q", cl)
	}

	cond := s.get("/p", "If-None-Match", `"p-1"`)
	wantCache(t, cond, "hit")
	if cond.Code != http.StatusNotModified || cond.Body.Len() != 0 {
		t.Fatalf("conditional hit = %d with %d bytes, want 304", cond.Code, cond.Body.Len())
	}
	if n := s.b.n.Load(); n != 1 {
		t.Fatalf("the app saw %d requests, want 1", n)
	}

	rng := s.get("/p", "Range", "bytes=0-3")
	wantCache(t, rng, "bypass")
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("a Range request was answered from the page cache (app saw %d)", n)
	}

	headMiss := s.do(http.MethodHead, "http://"+pcHost+"/h")
	wantCache(t, headMiss, "bypass")
	if n := s.pages(); n != 1 {
		t.Fatalf("a HEAD miss was stored (%d pages)", n)
	}
	wantCache(t, s.get("/h"), "miss")
}

// ---- inputs (R2-1, R2-2) ---------------------------------------------------

// sleepingChangeMisses caches /p, sleeps the route, applies change with no
// spawn, and then asks only for /p: it misses, and the activator is asked to
// wake. The process the wake starts publishes the new inputs, and the page
// is cached afresh from it.
func sleepingChangeMisses(t *testing.T, change func(s *pcScene)) {
	s := newPCScene(t, pageOK(pcBody))
	wantCache(t, s.get("/p"), "miss")
	wantCache(t, s.get("/p"), "hit")
	s.setRoute(func(r *registry.Route) { r.Hibernate = true })
	wantCache(t, s.get("/p"), "hit") // asleep and unchanged: still a hit, no wake
	if n := s.act.served.Load(); n != 0 {
		t.Fatalf("a hit reached the activator (%d asks)", n)
	}
	change(s)
	rec := s.get("/p")
	if rec.Header().Get(assetCacheHeader) == "hit" {
		t.Fatal("a page rendered from the old inputs was served after they changed")
	}
	wantBody(t, rec, 200, pcBody)
	if n := s.act.served.Load(); n != 1 {
		t.Fatalf("the activator was asked %d times, want 1 (a wake)", n)
	}
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("the app saw %d requests, want 2", n)
	}
	wantCache(t, s.get("/p"), "miss")
	wantCache(t, s.get("/p"), "hit")
}

func TestPageSleepingNewBuildMisses(t *testing.T) {
	sleepingChangeMisses(t, func(s *pcScene) {
		s.setRoute(func(r *registry.Route) { r.Version = "v2" })
	})
}

func TestPageSleepingConfigChangeMisses(t *testing.T) {
	t.Run("edited", func(t *testing.T) {
		sleepingChangeMisses(t, func(s *pcScene) { s.writeConfig("GREETING=bonjour\n") })
	})
	t.Run("removed", func(t *testing.T) {
		sleepingChangeMisses(t, func(s *pcScene) {
			if err := os.Remove(s.cfg); err != nil {
				t.Fatal(err)
			}
		})
	})
}

func TestPageSameInputsWakeKeepsHits(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody), func(r *registry.Route) { r.Hibernate = true })
	wantCache(t, s.get("/p"), "miss")
	wantCache(t, s.get("/p"), "hit")
	// Another URL wakes the instance; nothing changed, so the new process
	// publishes the same inputs.
	wantCache(t, s.get("/other"), "miss")
	if n := s.act.served.Load(); n != 2 {
		t.Fatalf("the activator was asked %d times, want 2", n)
	}
	rec := s.get("/p")
	wantCache(t, rec, "hit")
	wantBody(t, rec, 200, pcBody)
	if n := s.act.served.Load(); n != 2 {
		t.Fatalf("a hit after a same-inputs wake reached the activator")
	}
}

// The current inputs change while the answering process still runs the old
// ones (a staging window): its marked response is bypass and is not stored.
// The same holds when either changes while the response is being written.
func TestPageOldProcessDuringStagingNotStored(t *testing.T) {
	t.Run("before the request", func(t *testing.T) {
		s := newPCScene(t, pageOK(pcBody))
		s.writeConfig("GREETING=bonjour\n")
		rec := s.get("/p")
		wantCache(t, rec, "bypass")
		wantBody(t, rec, 200, pcBody)
		s.wantNothingStored("an old process's answer")
		s.publish() // the new process becomes current
		wantCache(t, s.get("/p"), "miss")
		wantCache(t, s.get("/p"), "hit")
	})
	t.Run("current inputs change mid-response", func(t *testing.T) {
		var s *pcScene
		var once sync.Once
		s = newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { s.writeConfig("GREETING=bonjour\n") })
			pageOK(pcBody)(w, r)
		})
		wantBody(t, s.get("/p"), 200, pcBody)
		s.wantNothingStored("an answer whose inputs changed under it")
	})
	t.Run("process replaced mid-response", func(t *testing.T) {
		var s *pcScene
		var once sync.Once
		s = newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { s.e.cache.NoteProcessInputs(pcHost, "someone else") })
			pageOK(pcBody)(w, r)
		})
		wantBody(t, s.get("/p"), 200, pcBody)
		s.wantNothingStored("an answer whose process was replaced under it")
	})
	t.Run("route reloaded mid-response", func(t *testing.T) {
		var s *pcScene
		var once sync.Once
		s = newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { s.setRoute(func(r *registry.Route) { r.Version = "v2" }) })
			pageOK(pcBody)(w, r)
		})
		wantBody(t, s.get("/p"), 200, pcBody)
		s.wantNothingStored("an answer whose route changed build under it")
	})
}

// R2-3: a unit-backed instance is refused.
func TestPageUnitBackedBypasses(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody), func(r *registry.Route) { r.Backing = registry.BackingUnit })
	wantPageRefused(t, s, "/p", 200, pcBody, "bypass")
}

// ---- failed delivery (P1-8) ------------------------------------------------

func TestPageEvictedBetweenLookupAndOpenFallsThrough(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody))
	wantCache(t, s.get("/p"), "miss")
	var evicted atomic.Int64
	pageAfterLookup = func(ent *assetcache.Entry) {
		if s.store.Delete(ent.Meta.Key) {
			evicted.Add(1)
		}
	}
	t.Cleanup(func() { pageAfterLookup = nil })
	rec := s.get("/p")
	if evicted.Load() != 1 {
		t.Fatal("the seam evicted nothing")
	}
	wantBody(t, rec, 200, pcBody)
	if rec.Header().Get(assetCacheHeader) == "hit" {
		t.Fatal("an evicted page was answered hit")
	}
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("the app saw %d requests, want 2", n)
	}
	pageAfterLookup = nil
	wantCache(t, s.get("/p"), "hit")
}

// ---- opt-in and the LRU ----------------------------------------------------

// Once an instance is opted in, the LRU is off for it: what it stored before
// the mark is not served, and nothing new is stored, marked or not.
func TestOptedInInstanceSkipsLRU(t *testing.T) {
	s := newPCScene(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/p" {
			pageOK(pcBody)(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "public, max-age=600")
		io.WriteString(w, "plain "+r.URL.Path)
	})
	// Before the mark, the LRU is today's.
	s.get("/q")
	if rec := s.get("/q"); rec.Body.String() != "plain /q" || s.b.n.Load() != 1 {
		t.Fatalf("before the mark the LRU did not serve /q (app saw %d)", s.b.n.Load())
	}
	wantCache(t, s.get("/p"), "miss")
	if !s.idx.OptedIn(s.scope()) {
		t.Fatal("not opted in")
	}
	lru := s.lruLen()
	before := s.b.n.Load()
	for _, p := range []string{"/q", "/r", "/r"} {
		rec := s.get(p)
		wantCache(t, rec, "bypass")
		wantBody(t, rec, 200, "plain "+p)
	}
	if n := s.b.n.Load() - before; n != 3 {
		t.Fatalf("the app saw %d of 3 requests: the LRU answered an opted-in instance", n)
	}
	if n := s.lruLen(); n != lru {
		t.Fatalf("the LRU grew from %d to %d entries for an opted-in instance", lru, n)
	}
}

// ---- path routing (P1-6) ---------------------------------------------------

func TestPagePathRoutedHostRefused(t *testing.T) {
	const front = "front.example.com"
	var s *pcScene
	s = newPCScene(t, pageOK(pcBody))
	if err := s.reg.Upsert(registry.Route{Host: front, Kind: "instance", Addr: s.b.srv.Listener.Addr().String(),
		Status: "ready", Account: "abc", App: "front", Version: pcBuild}); err != nil {
		t.Fatal(err)
	}
	if err := s.reg.UpsertPath(registry.RoutePath{Host: front, Prefix: "blog", Target: pcHost}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	s.publishFor(registry.Route{Host: front, Version: pcBuild})
	for _, path := range []string{"/blog/x", "/elsewhere"} {
		for i := 0; i < 2; i++ {
			rec := s.do(http.MethodGet, "http://"+front+path)
			wantBody(t, rec, 200, pcBody)
			wantCache(t, rec, "bypass")
		}
	}
	if n := s.b.n.Load(); n != 4 {
		t.Fatalf("the app saw %d of 4 requests", n)
	}
	s.wantNothingStored("a path-routed host")
	// The target's own hostname is not path-routed and caches.
	wantCache(t, s.get("/blog/x"), "miss")
	wantCache(t, s.get("/blog/x"), "hit")
}

// ---- asset prefixes (P2-9, R2-5) -------------------------------------------

func TestPageAssetPrefixWinsWhenAssetsOff(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody), func(r *registry.Route) { r.AssetsOff = true })
	wantPageRefused(t, s, "/assets/app.css", 200, pcBody, "bypass")
	wantCache(t, s.get("/p"), "miss")
	wantCache(t, s.get("/p"), "hit")
}

func TestPageDeclarationsLoadInBackground(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody), func(r *registry.Route) { r.AssetsOff = true })
	s.decl.forget(pcBuild)
	wantCache(t, s.get("/p"), "bypass")
	s.wantNothingStored("unknown declarations")
	if n := s.decl.reads.Load(); n != 0 {
		t.Fatalf("%d declaration reads happened on the request path", n)
	}
	if w := s.decl.wanted(); !slices.Contains(w, pcDeclKey("abc", "blog", pcBuild)) {
		t.Fatalf("the request queued no background read (wanted %q)", w)
	}
	s.decl.load(pcBuild, "/assets/") // the background read
	wantCache(t, s.get("/p"), "miss")
	wantCache(t, s.get("/p"), "hit")
	for i := 0; i < 2; i++ {
		wantCache(t, s.get("/assets/x"), "bypass")
	}
	if n := s.pages(); n != 1 {
		t.Fatalf("%d pages stored, want only /p", n)
	}
	if n := s.decl.reads.Load(); n != 1 {
		t.Fatalf("%d declaration reads, want the one background read", n)
	}
}

// The declarations asked about are the serving route's own app's: another
// app's build of the same name, declaring the page's path, changes nothing,
// and the route's own declaration of it does.
func TestPageDeclarationsAreTheServingApps(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody), func(r *registry.Route) { r.AssetsOff = true })
	s.decl.loadFor("abc", "shop", pcBuild, "/p")
	s.decl.loadFor("other", "blog", pcBuild, "/p")
	wantCache(t, s.get("/p"), "miss")
	wantCache(t, s.get("/p"), "hit")
	s.decl.load(pcBuild, "/q")
	wantCache(t, s.get("/q"), "bypass")
	wantCache(t, s.get("/q"), "bypass")
	if n := s.pages(); n != 1 {
		t.Fatalf("%d pages stored, want only /p", n)
	}
}

// ---- diagnostics (P2-10, R2-6, R3-7) ---------------------------------------

func TestPageDiagnostics(t *testing.T) {
	// /p answers a marked page; anything else an unmarked cacheable one.
	app := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/p" {
			pageOK(pcBody)(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "public, max-age=600")
		io.WriteString(w, "plain")
	}
	optIn := func(t *testing.T, s *pcScene) {
		t.Helper()
		wantCache(t, s.get("/p"), "miss")
	}
	for _, c := range []struct {
		name string
		run  func(t *testing.T, s *pcScene) *httptest.ResponseRecorder
		want string
	}{
		{"hit", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			optIn(t, s)
			return s.get("/p")
		}, "hit"},
		{"stored miss", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			return s.get("/p")
		}, "miss"},
		{"cookie-rejected lookup", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			optIn(t, s)
			return s.get("/p", "Cookie", "session=1")
		}, "bypass"},
		{"first marked POST", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			rec := s.do(http.MethodPost, "http://"+pcHost+"/p")
			if s.idx.OptedIn(s.scope()) {
				t.Fatal("a POST opted the instance in")
			}
			return rec
		}, "bypass"},
		{"marked GET, inputs unknown", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			s.inputsUnknown.Store(true)
			return s.get("/p")
		}, "bypass"},
		{"HEAD miss", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			return s.do(http.MethodHead, "http://"+pcHost+"/p")
		}, "bypass"},
		{"opted in, temporarily ineligible", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			optIn(t, s)
			s.decl.forget(pcBuild)
			return s.get("/plain")
		}, "bypass"},
		{"opted in, unmarked", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			optIn(t, s)
			return s.get("/plain")
		}, "bypass"},
		{"unarmed, marked GET", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			s.e.EnablePageCache(nil)
			rec := s.get("/p")
			s.wantNothingStored("an unarmed box")
			return rec
		}, "bypass"},
		{"unarmed, marked POST", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			s.e.EnablePageCache(nil)
			return s.do(http.MethodPost, "http://"+pcHost+"/p")
		}, "bypass"},
		{"unrelated app", func(t *testing.T, s *pcScene) *httptest.ResponseRecorder {
			return s.get("/plain")
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newPCScene(t, app)
			rec := c.run(t, s)
			if got, ok := rec.Header()[assetCacheHeader]; c.want == "" && ok {
				t.Fatalf("Carlos-Cache = %q, want none", got)
			}
			if c.want != "" {
				wantCache(t, rec, c.want)
			}
			if rec.Code != 200 {
				t.Fatalf("status %d", rec.Code)
			}
		})
	}
}

// The branches that proxy before the LRU point carry the same diagnostics
// (P2-10, R2-6): an upgrade request the app answers with a final status, and
// a held stream, whether its head is the app's first leg or the edge's own.
// A real 101 carries none.
func TestPageDiagnosticsBeforeTheLRU(t *testing.T) {
	// /p is a marked page; /plain an unmarked one; /sse an event stream,
	// marked when asked with ?mark=1; an upgrade to /ws switches protocols.
	app := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/p":
			pageOK(pcBody)(w, r)
		case "/sse":
			if r.URL.Query().Get("mark") == "1" {
				w.Header().Set(pageCacheHeader, "on")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "/ws":
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" + pageCacheHeader + ": on\r\n\r\n")
			buf.Flush()
			io.Copy(io.Discard, conn)
		default:
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "plain")
		}
	}
	upgrade := []string{"Connection", "Upgrade", "Upgrade", "websocket"}

	t.Run("upgrade answered 200", func(t *testing.T) {
		for _, c := range []struct {
			name, path string
			optIn      bool
			unarmed    bool
			want       string
		}{
			{"marked, not opted in", "/p", false, false, "bypass"},
			{"marked, unarmed", "/p", false, true, "bypass"},
			{"unmarked, opted in", "/plain", true, false, "bypass"},
			{"unmarked, not opted in", "/plain", false, false, ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				s := newPCScene(t, app)
				if c.optIn {
					wantCache(t, s.get("/p"), "miss")
				}
				if c.unarmed {
					s.e.EnablePageCache(nil)
				}
				rec := s.get(c.path, upgrade...)
				if rec.Code != 200 {
					t.Fatalf("status %d", rec.Code)
				}
				if got, ok := rec.Header()[assetCacheHeader]; c.want == "" && ok {
					t.Fatalf("Carlos-Cache = %q, want none", got)
				}
				if c.want != "" {
					wantCache(t, rec, c.want)
				}
			})
		}
	})

	t.Run("a real 101 carries none", func(t *testing.T) {
		s := newPCScene(t, app)
		wantCache(t, s.get("/p"), "miss") // opted in
		srv := httptest.NewServer(s.e)
		t.Cleanup(srv.Close)
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: "+pcHost+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("status %d, want 101", resp.StatusCode)
		}
		if v, ok := resp.Header[assetCacheHeader]; ok {
			t.Fatalf("a 101 carries Carlos-Cache %q", v)
		}
		wantNoPageMark(t, "the 101", resp.Header)
	})

	held := func(t *testing.T, s *pcScene, path string) http.Header {
		t.Helper()
		srv := httptest.NewServer(s.e)
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = pcHost
		req.Header.Set("Accept", "text/event-stream")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("held answer = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		wantNoPageMark(t, "a held answer", resp.Header)
		return resp.Header
	}
	t.Run("held, opted in, the edge's own head", func(t *testing.T) {
		s := newPCScene(t, app, func(r *registry.Route) { r.Hibernate = true })
		wantCache(t, s.get("/p"), "miss") // opted in
		if got := held(t, s, "/sse?carlos_hold=1").Get(assetCacheHeader); got != "bypass" {
			t.Fatalf("Carlos-Cache = %q, want bypass", got)
		}
	})
	t.Run("held, a marked first leg", func(t *testing.T) {
		s := newPCScene(t, app, func(r *registry.Route) { r.Hibernate = true })
		s.act.admit.Store(true)
		if got := held(t, s, "/sse?mark=1&carlos_hold=1").Get(assetCacheHeader); got != "bypass" {
			t.Fatalf("Carlos-Cache = %q, want bypass", got)
		}
		if s.idx.OptedIn(s.scope()) {
			t.Fatal("a held stream opted the instance in")
		}
	})
	t.Run("held, an unmarked first leg", func(t *testing.T) {
		s := newPCScene(t, app, func(r *registry.Route) { r.Hibernate = true })
		s.act.admit.Store(true)
		if v, ok := held(t, s, "/sse?carlos_hold=1")[assetCacheHeader]; ok {
			t.Fatalf("Carlos-Cache = %q, want none", v)
		}
	})
}

// ---- the account throttle (R3-9) -------------------------------------------

func TestPageThrottledAccountBypasses(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody))
	wantCache(t, s.get("/p"), "miss")
	wantCache(t, s.get("/p"), "hit")
	s.e.SetPlanThrottleFor(func(rt registry.Route) (plans.Throttle, bool) {
		return plans.Throttle{Bandwidth: true, Until: time.Now().Add(time.Hour)}, true
	})
	rec := s.get("/p")
	wantBody(t, rec, 200, pcBody) // a token let it through planThrottleAdmit
	wantCache(t, rec, "bypass")
	if n := s.b.n.Load(); n != 2 {
		t.Fatalf("a throttled account was served a stored page (app saw %d)", n)
	}
	wantCache(t, s.get("/q"), "bypass")
	if n := s.pages(); n != 1 {
		t.Fatalf("a throttled account's page was stored (%d pages)", n)
	}
}

// ---- ineligible routes -----------------------------------------------------

func TestPageIneligibleRoutes(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody))
	// A second route with no path rows, so a request for pcHost dispatched
	// to it is refused for the dispatch alone.
	if err := s.reg.Upsert(registry.Route{Host: "other.example.com", Kind: "instance", Addr: s.b.srv.Listener.Addr().String(),
		Status: "ready", Account: "abc", App: "other", Version: pcBuild}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	s.decl.loadFor("abc", "other", pcBuild, "/assets/")
	other, ok := s.e.current()["other.example.com"]
	if !ok {
		t.Fatal("no upstream for the second route")
	}
	if _, ok := s.e.pageRouteEligible("other.example.com", "/p", other); !ok {
		t.Fatal("the second route is not eligible on its own hostname")
	}
	base, ok := s.e.current()[pcHost]
	if !ok {
		t.Fatal("no upstream")
	}
	if in, ok := s.e.pageRouteEligible(pcHost, "/p", base); !ok || in != s.inputs() {
		t.Fatalf("the base route is not eligible: %q %v", in, ok)
	}
	for _, c := range []struct {
		name string
		mod  func(up *upstream)
		path string
	}{
		{"static", func(up *upstream) { up.route.Kind = "static" }, "/p"},
		{"status", func(up *upstream) { up.route.Kind = "status" }, "/p"},
		{"forward", func(up *upstream) { up.route.Kind = registry.KindForward }, "/p"},
		{"sidecar", func(up *upstream) { up.route.Kind = "sidecar" }, "/p"},
		{"HA", func(up *upstream) { up.route.HA = true }, "/p"},
		{"unit-backed", func(up *upstream) { up.route.Backing = registry.BackingUnit }, "/p"},
		{"not ready", func(up *upstream) { up.route.Status = "stopped" }, "/p"},
		{"gated", func(up *upstream) { up.route.Gate = "$2a$hash" }, "/p"},
		{"import gate", func(up *upstream) { up.route.ImportGate = "import-1" }, "/p"},
		{"pages off", func(up *upstream) { up.route.PagesOff = true }, "/p"},
		{"via tunnel", func(up *upstream) { up.viaTunnel = true }, "/p"},
		{"another route's dispatch", func(up *upstream) { *up = other }, "/p"},
		{"declared prefix", func(up *upstream) {}, "/assets/x"},
		{"undeclared build", func(up *upstream) { up.route.Version = "v9" }, "/p"},
		{"no build", func(up *upstream) { up.route.Version = "" }, "/p"},
	} {
		t.Run(c.name, func(t *testing.T) {
			up := base
			c.mod(&up)
			if in, ok := s.e.pageRouteEligible(pcHost, c.path, up); ok {
				t.Fatalf("eligible with inputs %q", in)
			}
		})
	}
	t.Run("inputs unknown", func(t *testing.T) {
		s.inputsUnknown.Store(true)
		defer s.inputsUnknown.Store(false)
		if _, ok := s.e.pageRouteEligible(pcHost, "/p", base); ok {
			t.Fatal("eligible with unknown inputs")
		}
	})
	t.Run("throttled", func(t *testing.T) {
		s.e.SetPlanThrottleFor(func(registry.Route) (plans.Throttle, bool) { return plans.Throttle{Awake: true}, true })
		defer s.e.SetPlanThrottleFor(nil)
		if _, ok := s.e.pageRouteEligible(pcHost, "/p", base); ok {
			t.Fatal("eligible while the account is throttled")
		}
	})
	t.Run("no asset state", func(t *testing.T) {
		st := s.e.assets.Swap(nil)
		defer s.e.assets.Store(st)
		if _, ok := s.e.pageRouteEligible(pcHost, "/p", base); ok {
			t.Fatal("eligible with no asset state")
		}
	})
	t.Run("a policy without declarations", func(t *testing.T) {
		st := s.e.assets.Load()
		s.e.assets.Store(&assetState{store: st.store, local: &st.local.(*pcDecl).fakeLocalAssets, now: time.Now})
		defer s.e.assets.Store(st)
		if _, ok := s.e.pageRouteEligible(pcHost, "/p", base); ok {
			t.Fatal("eligible with no declarations source")
		}
	})
	t.Run("unarmed", func(t *testing.T) {
		s.e.EnablePageCache(nil)
		defer s.e.EnablePageCache(s.idx)
		if _, ok := s.e.pageRouteEligible(pcHost, "/p", base); ok {
			t.Fatal("eligible on an unarmed box")
		}
	})
	if _, ok := s.e.pageRouteEligible(pcHost, "/p", base); !ok {
		t.Fatal("the base route is not eligible after the table")
	}
}
