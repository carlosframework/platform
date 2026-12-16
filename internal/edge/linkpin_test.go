package edge

// Linked deployments slice 1, Task 8: the pinned pipeline (ServeLinked).
// The pin changes upstream selection at exactly one site, selectUpstream;
// this scan keeps it that way.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
)

// The functions allowed to call lookupUpstream or lookupUpstreamPath, and
// why none of them selects where a request goes. selectUpstream calls
// neither: it selects through pathMatch (selectionEntrySites).
// lookupUpstreamPath is a test helper now (pathselect_test.go), so no
// production function may call it.
var lookupNonRequestSites = map[string]string{
	"httpFallbackHandler": "the :80 listener asks only whether this box serves a hostname before redirecting it to https; it never dispatches",
	"demoTrafficAllowed":  "re-reads the row of a demo route already selected, by that route's own host",
}

// The selection functions (pathselect.go, path routes across boxes #186)
// and the only functions that may call each. Exact: a caller missing here
// fails, and so does an entry that no longer calls.
var selectionEntrySites = map[string]map[string]string{
	"pathMatch": {
		"selectUpstream": "THE selection: the pinned branch first, then pathMatch on the local map",
	},
	"selectAcross": {
		"selectUpstream": "cases 2 and 3 run only inside the one selection, after the pinned branch and pathMatch, where the arrived-hop rule is settled",
	},
	"selectFromServedFront": {
		"selectAcross": "case 2, after the door check and pathMatch's same-box refusal",
	},
	"selectForUnservedFront": {
		"selectAcross": "case 3, after the door and door-hop checks, with the remote map selectAcross read",
	},
	"unservedFrontTarget": {
		"selectForUnservedFront": "case 3's eligibility of a target served here",
	},
}

// The other ways to read the routing map by host, and where each may be
// used. None of them is a request's upstream selection: a pinned request's
// upstream comes only from selectUpstream.
var mapReadSites = map[string]map[string]string{
	// lookupIn(m, host): the host half of the lookup, wildcard fallback
	// included.
	"lookupIn": {
		"lookupDemoAware":      "the lookup primitive itself, under lookupUpstream and pathMatch",
		"importGateAdmit":      "reads the request host's own row only to refuse an import-gated front host; it can only refuse, never pick an upstream",
		"instanceHostsIn":      "the page cache's purge expansion over hosts an app's response named; a linked request never records a page",
		"pageRouteEligible":    "the page cache's eligibility of the upstream already selected; never reached by a linked request",
		"pageHostsFor":         "the pages a purge declaration clears, from the response's own route",
		"resolvePurgeOwnersIn": "validates the hosts a Carlos-Purge-Host names against the serving route's tenancy",
		"purgeOwns":            "the owner check of a purge target host",
	},
	// lookupDemoAware(m, host): the demo zone's exact-only lookup.
	"lookupDemoAware": {
		"lookupUpstream": "the lookup primitive",
		"pathMatch":      "the host half of the selection's local match, so the demo namespace rules hold for every request",
	},
	// e.current()[host]: the exact map entry.
	"current()[]": {
		"Allowed":        "autocert's host policy, not a request",
		"servesExactly":  "an exact-key test for the alias and catch-all ownership block, which a linked request skips",
		"pinnedUpstream": "the pin's own exact entry, reached only from selectUpstream",
		"takeHost":       "the HA take control path, an edge-owned handler a linked request never reaches",
	},
	// routeTable.remote: the remote path map (pathremote.go), read or set.
	// The purge owner check for a front this box does not serve
	// (purgeOwnsIn, resolvePurgeOwnersIn) joins when it reads the map.
	"routeTable.remote": {
		"selectAcross":   "case 3 of the one selection, reached only from selectUpstream",
		"selectUpstream": "THE selection: whether a host it answers only through a catch-all has a remote map, so case 3 runs for it",
		"Reload":         "the one publisher of the table (TestReloadIsTheOnlyPublisher) sets it beside hosts",
	},
}

// TestSelectUpstreamIsTheOnlySite: selectUpstream is the one function that
// chooses a request's upstream. The scan pins who calls each lookup and
// selection function and who reads the routing map by host or its remote
// map, against the exact lists above.
func TestSelectUpstreamIsTheOnlySite(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	callers := map[string][]string{}            // enclosing function -> positions
	entries := map[string]map[string][]string{} // selection function -> enclosing function -> positions
	reads := map[string]map[string][]string{}   // kind -> enclosing function -> positions
	note := func(kind, fn string, pos token.Pos) {
		if reads[kind] == nil {
			reads[kind] = map[string][]string{}
		}
		reads[kind][fn] = append(reads[kind][fn], fset.Position(pos).String())
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				var ident *ast.Ident
				switch x := n.(type) {
				case *ast.SelectorExpr:
					ident = x.Sel
					if x.Sel.Name == "remote" {
						note("routeTable.remote", fn.Name.Name, x.Pos())
					}
				case *ast.CompositeLit:
					if typ, ok := x.Type.(*ast.Ident); ok && typ.Name == "routeTable" {
						for _, elt := range x.Elts {
							if kv, ok := elt.(*ast.KeyValueExpr); ok {
								if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "remote" {
									note("routeTable.remote", fn.Name.Name, kv.Pos())
								}
							}
						}
					}
					return true
				case *ast.Ident:
					ident = x
				case *ast.IndexExpr:
					if c, ok := x.X.(*ast.CallExpr); ok && len(c.Args) == 0 {
						if se, ok := c.Fun.(*ast.SelectorExpr); ok && se.Sel.Name == "current" {
							note("current()[]", fn.Name.Name, x.Pos())
						}
					}
					return true
				default:
					return true
				}
				switch ident.Name {
				case "lookupUpstream", "lookupUpstreamPath":
					callers[fn.Name.Name] = append(callers[fn.Name.Name], fset.Position(ident.Pos()).String())
				case "lookupIn", "lookupDemoAware":
					note(ident.Name, fn.Name.Name, ident.Pos())
				case "pathMatch", "selectAcross", "selectFromServedFront", "selectForUnservedFront", "unservedFrontTarget":
					if ident == n {
						entries[ident.Name] = appendSite(entries[ident.Name], fn.Name.Name, fset.Position(ident.Pos()).String())
					}
				}
				return true
			})
		}
		// A method value taken at package level (var x = (*Edge).lookupUpstream)
		// would escape the walk above; refuse any reference outside a body.
		for _, decl := range f.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok {
				ast.Inspect(gd, func(n ast.Node) bool {
					if id, ok := n.(*ast.Ident); ok {
						switch id.Name {
						case "lookupUpstream", "lookupUpstreamPath", "lookupIn", "lookupDemoAware",
							"pathMatch", "selectAcross", "selectFromServedFront", "selectForUnservedFront", "unservedFrontTarget":
							t.Errorf("%s: %s referenced outside a function", fset.Position(id.Pos()), id.Name)
						}
					}
					return true
				})
			}
		}
	}
	if len(entries["pathMatch"]["selectUpstream"]) == 0 {
		t.Fatal("selectUpstream does not call pathMatch: the scan has nothing to anchor on")
	}
	var names []string
	for fn := range callers {
		names = append(names, fn)
	}
	sort.Strings(names)
	for _, fn := range names {
		if _, ok := lookupNonRequestSites[fn]; !ok {
			t.Errorf("%s calls lookupUpstream/lookupUpstreamPath at %v: a request must select its upstream through selectUpstream, so a link pin is honoured", fn, callers[fn])
		}
	}
	for fn := range lookupNonRequestSites {
		if len(callers[fn]) == 0 {
			t.Errorf("lookupNonRequestSites lists %s, which no longer calls a lookup: drop it", fn)
		}
	}
	for name, allowed := range selectionEntrySites {
		for fn, at := range entries[name] {
			if _, ok := allowed[fn]; !ok {
				t.Errorf("%s calls %s at %v: a request's upstream is chosen only by selectUpstream", fn, name, at)
			}
		}
		for fn := range allowed {
			if len(entries[name][fn]) == 0 {
				t.Errorf("selectionEntrySites[%s] lists %s, which no longer calls it: drop it", name, fn)
			}
		}
	}
	for kind, allowed := range mapReadSites {
		for fn, at := range reads[kind] {
			if _, ok := allowed[fn]; !ok {
				t.Errorf("%s reads the routing map by host (%s) at %v: select a request's upstream through selectUpstream, or add the function to mapReadSites with the reason it is not a selection", fn, kind, at)
			}
		}
		for fn := range allowed {
			if len(reads[kind][fn]) == 0 {
				t.Errorf("mapReadSites[%s] lists %s, which no longer reads that way: drop it", kind, fn)
			}
		}
	}
}

// appendSite records one position of a call made from fn.
func appendSite(m map[string][]string, fn, at string) map[string][]string {
	if m == nil {
		m = map[string][]string{}
	}
	m[fn] = append(m[fn], at)
	return m
}

// linkedGet serves GET path on e as a link channel would deliver it, pinned
// to want.
func linkedGet(e *Edge, want LinkedTarget, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.ServeLinked(rec, httptest.NewRequest(http.MethodGet, "http://"+want.PublicHost+path, nil), want)
	return rec
}

// The production backend arm: an activator-owned, hibernating instance
// reached through its current generation (appSocketProxy). A pin to it is
// admitted, the activator is handed the pinned proxy and the app sees the
// public host; a pin naming another app is refused before the activator.
func TestLinkPinActivatorBackend(t *testing.T) {
	dir := genSockDir(t)
	var mu sync.Mutex
	var seen []string
	app := startGenApp(t, filepath.Join(dir, "a.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Host+" "+r.Header.Get("X-Forwarded-Host")+" "+r.Header.Get("X-Forwarded-Proto"))
		mu.Unlock()
		io.WriteString(w, "gen")
	}))
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: laHost, Kind: "instance", Hibernate: true, Socket: filepath.Join(dir, "canon.sock"),
		Status: "ready", Version: "v0", Account: "abc", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	act := &genActivator{fakeGens: newFakeGens(true)}
	act.switchTo(laHost, GenInfo{Socket: app.sock, N: 1, Build: laBuild})
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	if up := e.current()[laHost]; !up.hibernating || !up.genManaged || !up.localBackend {
		t.Fatalf("the entry is hibernating=%v genManaged=%v localBackend=%v; want the activator's generation arm", up.hibernating, up.genManaged, up.localBackend)
	}
	want := LinkedTarget{Host: laHost, Account: "abc", App: "shop", PublicHost: "shop.pub.example.com"}
	rec := linkedGet(e, want, "/p")
	if rec.Code != http.StatusOK || rec.Body.String() != "gen" {
		t.Fatalf("pinned GET = %d %q, want the generation's answer", rec.Code, rec.Body.String())
	}
	if n := act.served.Load(); n != 1 {
		t.Fatalf("the activator was handed %d requests, want 1", n)
	}
	mu.Lock()
	got := strings.Join(seen, "|")
	mu.Unlock()
	if want := "shop.pub.example.com shop.pub.example.com https"; got != want {
		t.Fatalf("the app saw %q, want %q", got, want)
	}

	other := want
	other.App = "blog"
	rec = linkedGet(e, other, "/p")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), copyLD51) {
		t.Fatalf("pin for another app = %d %q, want 502", rec.Code, rec.Body.String())
	}
	if n := act.served.Load(); n != 1 {
		t.Fatalf("a refused pin reached the activator (%d)", n)
	}
}

// An instance opted into the page cache: a linked answer is never stored as
// a page, and a page the tailnet stored is never replayed to a linked
// request.
func TestLinkPinNoPageCacheReplay(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody), func(r *registry.Route) { r.Hibernate = true })
	want := LinkedTarget{Host: pcHost, Account: "abc", App: "blog", PublicHost: "blog.pub.example.com"}
	linked := func(n int64) {
		t.Helper()
		rec := linkedGet(s.e, want, "/p")
		wantBody(t, rec, 200, pcBody)
		if c := rec.Header().Get("Carlos-Cache"); c == "hit" {
			t.Fatal("a linked request was answered from the page cache")
		}
		if got := s.b.n.Load(); got != n {
			t.Fatalf("the app saw %d requests, want %d", got, n)
		}
	}
	linked(1)
	if n := s.pages(); n != 0 {
		t.Fatalf("a linked answer stored %d pages", n)
	}
	wantCache(t, s.get("/p"), "miss")
	if !s.idx.OptedIn(s.scope()) {
		t.Fatal("the tailnet answer did not opt the instance in")
	}
	wantCache(t, s.get("/p"), "hit")
	if got := s.b.n.Load(); got != 2 {
		t.Fatalf("the app saw %d requests, want 2", got)
	}
	linked(3)
	linked(4)
	if n := s.lruLen(); n != 0 {
		t.Fatalf("the LRU holds %d entries", n)
	}
}

// The local asset catch: a linked request for a declared asset path is
// never answered from the asset store or filled into it, and an entry the
// tailnet filled is never replayed to a linked request.
func TestLinkPinNoAssetCatchReplay(t *testing.T) {
	dir := genSockDir(t)
	var hits atomic.Int64
	app := startGenApp(t, filepath.Join(dir, "a.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		assetOK(laBody)(w, r)
	}))
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: laHost, Kind: "instance", Hibernate: true, Socket: filepath.Join(dir, "canon.sock"),
		Status: "ready", Version: "v0", Account: "abc", App: "shop", AssetGen: laGen}); err != nil {
		t.Fatal(err)
	}
	act := &genActivator{fakeGens: newFakeGens(true)}
	act.switchTo(laHost, GenInfo{Socket: app.sock, N: 1, Build: laBuild})
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	local := &fakeLocalAssets{hosts: map[string]HostAssets{laHost: laAssets()}, builds: map[string]bool{laBuild: true}}
	store := openLAStore(t)
	e.assets.Store(&assetState{store: store, local: local, now: time.Now})
	stored := func() int {
		n := 0
		store.Retain(func(assetcache.Key) bool { n++; return true })
		return n
	}
	want := LinkedTarget{Host: laHost, Account: "abc", App: "shop", PublicHost: "shop.pub.example.com"}
	linked := func(n int64) {
		t.Helper()
		rec := linkedGet(e, want, "/assets/app.js")
		if rec.Code != 200 || rec.Body.String() != laBody || rec.Header().Get("Carlos-Cache") == "hit" {
			t.Fatalf("linked asset = %d %q (Carlos-Cache %q)", rec.Code, rec.Body.String(), rec.Header().Get("Carlos-Cache"))
		}
		if got := hits.Load(); got != n {
			t.Fatalf("the app saw %d requests, want %d", got, n)
		}
	}
	linked(1)
	linked(2)
	if n := stored(); n != 0 {
		t.Fatalf("linked requests filled %d asset entries", n)
	}
	s := &laScene{e: e}
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	wantCache(t, s.get(t, "/assets/app.js"), "hit")
	if got := hits.Load(); got != 3 {
		t.Fatalf("the app saw %d requests, want 3", got)
	}
	linked(4)
}

// A linked request's X-Forwarded-For becomes the app's view of the visitor,
// and the gate's attempt key, only when every entry is an IP address.
// Otherwise both fall back to the connection's peer, as for any request.
func TestLinkPinForwardedFallback(t *testing.T) {
	dir := genSockDir(t)
	var mu sync.Mutex
	var xff []string
	app := startGenApp(t, filepath.Join(dir, "a.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		xff = append(xff, strings.Join(r.Header.Values("X-Forwarded-For"), ", "))
		mu.Unlock()
		io.WriteString(w, "app")
	}))
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: laHost, Kind: "instance", Socket: app.sock, Status: "ready", Account: "abc", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	want := LinkedTarget{Host: laHost, Account: "abc", App: "shop", PublicHost: "shop.pub.example.com"}
	const peer = "192.0.2.10"
	serve := func(method, path, chain, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://"+want.PublicHost+path, strings.NewReader(body))
		req.RemoteAddr = peer + ":40000"
		if chain != "-" {
			req.Header.Set("X-Forwarded-For", chain)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		e.ServeLinked(rec, req, want)
		return rec
	}
	cases := []struct{ chain, app string }{
		{"198.51.100.7", "198.51.100.7"},
		{"203.0.113.5, 198.51.100.7", "203.0.113.5, 198.51.100.7"},
		{"198.51.100.7, invalid", peer},
		{"invalid, 198.51.100.7", peer},
		{"", peer},
		{"-", peer},
		{"198.51.100.7,", peer},
	}
	for _, c := range cases {
		mu.Lock()
		xff = nil
		mu.Unlock()
		if rec := serve("GET", "/", c.chain, ""); rec.Code != 200 {
			t.Fatalf("X-Forwarded-For %q: %d", c.chain, rec.Code)
		}
		mu.Lock()
		got := strings.Join(xff, "|")
		mu.Unlock()
		if got != c.app {
			t.Errorf("X-Forwarded-For %q: the app saw %q, want %q", c.chain, got, c.app)
		}
	}

	hash, err := gate.Hash("shop-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetGate(laHost, hash, ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	wrong := url.Values{"password": {"nope-nope-nope"}, "next": {"/"}}.Encode()
	login := func(chain string) int { return serve("POST", gate.LoginPath, chain, wrong).Code }
	// Eleven malformed or missing chains from one peer share the peer's
	// bucket of ten: exactly one is refused. They run at once: the bucket
	// refills a token every six seconds, and eleven bcrypts in a row under
	// -race take long enough to refill one (#1348). The bucket is spent
	// before bcrypt runs, so concurrent attempts reach it together.
	bad := []string{"198.51.100.7, invalid", "", "-", "x", "invalid, 198.51.100.8", "198.51.100.7, also-invalid"}
	codes := make(chan int, 11)
	var wg sync.WaitGroup
	for i := 0; i < 11; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- login(bad[i%len(bad)])
		}()
	}
	wg.Wait()
	close(codes)
	count := map[int]int{}
	for c := range codes {
		count[c]++
	}
	if count[http.StatusUnauthorized] != 10 || count[http.StatusTooManyRequests] != 1 {
		t.Fatalf("eleven malformed attempts from the peer answered %v, want ten 401s and one 429 (the peer's bucket)", count)
	}
	if code := login("198.51.100.9"); code != http.StatusUnauthorized {
		t.Fatalf("a well-formed visitor through the same peer: %d, want its own 401", code)
	}
}
