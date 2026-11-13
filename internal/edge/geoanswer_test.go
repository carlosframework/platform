package edge

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The visitor's country for a site's own pages (discussion #962): every site
// this edge serves answers GeoPath itself, from the request's one geo answer
// (geoip spec §8.1), with nothing cached, counted or stored.

const (
	geoTestDB   = "../geo/testdata/GeoIP2-City-Test.mmdb"
	geoTestGB   = "81.2.69.142" // GB in the MaxMind test database
	geoGBAnswer = `{"country":"GB","source":"GeoIP2-City"}`
	geoNull     = `{"country":null,"source":null}`
)

// loadTestDB installs the MaxMind test database as e's reader, the way the
// mirror's hot swap does.
func loadTestDB(t *testing.T, e *Edge) {
	t.Helper()
	db, err := geo.OpenMMDB(geoTestDB)
	if err != nil {
		t.Fatal(err)
	}
	e.geo.Swap(db)
}

// geoAsk drives one request for target at e from the address from.
func geoAsk(e *Edge, method, host, target, from string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://"+host+target, nil)
	r.RemoteAddr = net.JoinHostPort(from, "4444")
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	return w
}

// wantGeoAnswer checks one answer: status, body and every header the answer
// promises (no-store, private, Vary *, JSON, no cookie).
func wantGeoAnswer(t *testing.T, what string, w *httptest.ResponseRecorder, body string) {
	t.Helper()
	if w.Code != http.StatusOK || w.Body.String() != body {
		t.Fatalf("%s: %d %q, want 200 %q", what, w.Code, w.Body.String(), body)
	}
	wantGeoHeaders(t, what, w.Header(), len(body))
}

func wantGeoHeaders(t *testing.T, what string, h http.Header, n int) {
	t.Helper()
	for k, want := range map[string]string{
		"Cache-Control":          "no-store, private",
		"Vary":                   "*",
		"Content-Type":           "application/json",
		"X-Content-Type-Options": "nosniff",
		"Content-Length":         fmt.Sprint(n),
	} {
		if got := strings.Join(h.Values(k), ", "); got != want {
			t.Errorf("%s: %s = %q, want %q", what, k, got, want)
		}
	}
	if v := h.Values("Set-Cookie"); len(v) != 0 {
		t.Errorf("%s: Set-Cookie %q", what, v)
	}
	if h.Get("X-Carlos-Version") != "" || h.Get("Carlos-Cache") != "" {
		t.Errorf("%s: carried a site's headers: %v", what, h)
	}
}

// countingApp is an app that counts every request that reaches it.
func countingApp(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<h1>the app</h1>")
	}))
	t.Cleanup(ts.Close)
	return ts, &n
}

// geoAppEdge serves host (an app, kind kind) from a counting app.
func geoAppEdge(t *testing.T, host, kind string) (*Edge, *atomic.Int64) {
	t.Helper()
	app, n := countingApp(t)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: host, Kind: kind, Addr: app.Listener.Addr().String(), Status: "ready", App: "web"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	return e, n
}

func TestIsGeoPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/.carlos/geo":         true,
		"/.carlos/geo/":        true,
		"//.carlos/geo":        true,
		"/.carlos/./geo":       true,
		"/x/../.carlos/geo":    true,
		".carlos/geo":          true,
		"/.carlos/geo/x":       false,
		"/.carlos/geography":   false,
		"/.carlos/":            false,
		"/.well-known/carlos/": false,
		"/":                    false,
		"":                     false,
	} {
		if got := isGeoPath(p); got != want {
			t.Errorf("isGeoPath(%q) = %v, want %v", p, got, want)
		}
	}
}

// A static site, through the real wiring (EnableStatic, Reload, ServeHTTP)
// and the real reader: the visitor's country, and the site's own file at the
// path is never served.
func TestGeoAnswerForAStaticSite(t *testing.T) {
	storeRoot := filepath.Join(t.TempDir(), "store")
	store := release.NewDirStore(storeRoot)
	priv, pub := testKeys(t)
	shipSite(t, store, "site", "v1", map[string]string{
		"index.html":  "home",
		".carlos/geo": `{"country":"KP"}`,
	})
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "site.example.com", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.EnableStatic(store, pub, filepath.Join(t.TempDir(), "cache"))
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	loadTestDB(t, e)

	for _, p := range []string{"/.carlos/geo", "/.carlos/geo/", "//.carlos/geo", "/.carlos/geo?x=1"} {
		wantGeoAnswer(t, "static "+p, geoAsk(e, "GET", "site.example.com", p, geoTestGB), geoGBAnswer)
	}
	// The site is still served beside it.
	if w := geoAsk(e, "GET", "site.example.com", "/", geoTestGB); w.Code != 200 || w.Body.String() != "home" {
		t.Fatalf("the site's own page = %d %q", w.Code, w.Body.String())
	}
}

// An app site: the same answer, and the app never sees the request, whatever
// the visitor forged.
func TestGeoAnswerForAnAppSite(t *testing.T) {
	for _, kind := range []string{"service", "instance"} {
		e, n := geoAppEdge(t, "app.test", kind)
		loadTestDB(t, e)
		wantGeoAnswer(t, kind, geoAsk(e, "GET", "app.test", GeoPath, geoTestGB,
			geoip.HeaderCountry, "KP", geoip.HeaderSource, "forged", geoip.HeaderHop, "hit;src=forged"), geoGBAnswer)
		if n.Load() != 0 {
			t.Fatalf("%s: the app saw %d requests for the geo path", kind, n.Load())
		}
		// The app still serves everything else.
		if w := geoAsk(e, "GET", "app.test", "/", geoTestGB); w.Code != 200 || n.Load() != 1 {
			t.Fatalf("%s: the app's page = %d, app requests %d", kind, w.Code, n.Load())
		}
	}
}

// Geo is off when the deployment has no database, and unknown when the
// database cannot place the address: both answer null, never a forged value.
func TestGeoAnswerIsNullWhenGeoIsOffOrUnknown(t *testing.T) {
	e, _ := geoAppEdge(t, "app.test", "service")
	wantGeoAnswer(t, "no database", geoAsk(e, "GET", "app.test", GeoPath, geoTestGB, geoip.HeaderCountry, "KP"), geoNull)

	loadTestDB(t, e)
	wantGeoAnswer(t, "unplaced address", geoAsk(e, "GET", "app.test", GeoPath, "192.0.2.1", geoip.HeaderCountry, "KP"), geoNull)

	// A hit with only a point and no country: still no country.
	e.geoLookup = func(net.IP) geo.Snapshot {
		return geo.Snapshot{Loaded: true, Found: true, Source: "TestDB", Result: geo.Result{Point: geo.Point{Lat: 1, Lon: 2}, HasPoint: true}}
	}
	wantGeoAnswer(t, "point only", geoAsk(e, "GET", "app.test", GeoPath, geoTestGB), geoNull)
}

// GET and HEAD only; HEAD has the GET's headers and no body; anything else is
// 405 and never reaches the app.
func TestGeoAnswerMethods(t *testing.T) {
	e, n := geoAppEdge(t, "app.test", "service")
	loadTestDB(t, e)
	head := geoAsk(e, "HEAD", "app.test", GeoPath, geoTestGB)
	if head.Code != 200 || head.Body.Len() != 0 {
		t.Fatalf("HEAD = %d %q", head.Code, head.Body.String())
	}
	wantGeoHeaders(t, "HEAD", head.Header(), len(geoGBAnswer))
	for _, m := range []string{"POST", "PUT", "DELETE", "OPTIONS"} {
		w := geoAsk(e, m, "app.test", GeoPath, geoTestGB)
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" ||
			w.Header().Get("Cache-Control") != "no-store, private" {
			t.Fatalf("%s = %d Allow %q Cache-Control %q", m, w.Code, w.Header().Get("Allow"), w.Header().Get("Cache-Control"))
		}
	}
	if n.Load() != 0 {
		t.Fatalf("the app saw %d requests", n.Load())
	}
}

// Nothing stores it: on an instance opted into the page cache, with the LRU
// and the asset cache armed and the site declaring /.carlos/ as an asset
// path, three asks reach no app and leave every store empty.
func TestGeoAnswerIsNeverCached(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody))
	s.decl.decls[pcDeclKey("abc", "blog", pcBuild)] = []string{"/.carlos/", "/assets/"}
	loadTestDB(t, s.e)
	// Opt the instance in, as a marked page does.
	wantCache(t, s.get("/p"), "miss")
	if !s.idx.OptedIn(s.scope()) {
		t.Fatal("precondition: the instance is not opted in")
	}
	before := s.b.n.Load()
	pagesBefore := s.pages()
	for i := 0; i < 3; i++ {
		r := httptest.NewRequest("GET", "http://"+pcHost+GeoPath, nil)
		r.RemoteAddr = net.JoinHostPort(geoTestGB, "4444")
		w := httptest.NewRecorder()
		s.e.ServeHTTP(w, r)
		wantGeoAnswer(t, fmt.Sprintf("ask %d", i), w, geoGBAnswer)
	}
	if n := s.b.n.Load() - before; n != 0 {
		t.Fatalf("the app saw %d geo asks", n)
	}
	if n := s.pages(); n != pagesBefore {
		t.Fatalf("pages stored %d -> %d", pagesBefore, n)
	}
	n := 0
	s.store.Retain(func(k assetcache.Key) bool {
		if strings.HasPrefix(k.Path, "/.carlos/") {
			n++
		}
		return true
	})
	if n != 0 || s.store.Stats().Reserved != 0 {
		t.Fatalf("the asset store holds %d geo entries, %d bytes reserved", n, s.store.Stats().Reserved)
	}

	// A service route with the LRU on: nothing stored either.
	e, _ := geoAppEdge(t, "app.test", "service")
	e.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
	loadTestDB(t, e)
	wantGeoAnswer(t, "lru", geoAsk(e, "GET", "app.test", GeoPath, geoTestGB), geoGBAnswer)
	if cachedVariants(e, "app.test", GeoPath) != 0 {
		t.Fatal("the LRU stored the geo answer")
	}
}

// Not counted: like the other answers the edge makes itself (the load
// balancer health, the steering probe, the HA control paths), it is never
// metered, counted in analytics or filed as a request record.
func TestGeoAnswerIsNotCountedOrMetered(t *testing.T) {
	e, _ := geoAppEdge(t, "app.test", "service")
	loadTestDB(t, e)
	m := &memAnalytics{}
	e.EnableAnalytics(m)
	e.SetAnalyticsOn(map[string]bool{release.OpsAccount + "/web": true})
	meter := NewUsageMeter()
	e.EnableUsage(meter)
	wantGeoAnswer(t, "geo", geoAsk(e, "GET", "app.test", GeoPath, geoTestGB), geoGBAnswer)
	if obs := m.snap(); len(obs) != 0 {
		t.Fatalf("analytics observed %+v", obs)
	}
	if row, ok := meter.Drain().Rows["app.test"]; ok {
		t.Fatalf("the meter billed %+v", row)
	}
	// The wiring is live: a page is counted.
	geoAsk(e, "GET", "app.test", "/", geoTestGB)
	if len(m.snap()) != 1 {
		t.Fatalf("a page was observed %d times, want 1", len(m.snap()))
	}
}

// A custom domain (a route_aliases row) gets the same answer.
func TestGeoAnswerOnACustomDomain(t *testing.T) {
	app, n := countingApp(t)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "app.acct.oncarlos.com", Kind: "service", Addr: app.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	upsertAlias(t, reg, "www.customer.example", "app.acct.oncarlos.com")
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	loadTestDB(t, e)
	wantGeoAnswer(t, "alias", geoAsk(e, "GET", "www.customer.example", GeoPath, geoTestGB), geoGBAnswer)
	if n.Load() != 0 {
		t.Fatal("the app saw the geo ask")
	}
}

// A host this box does not serve: the ingress backhauls it to the home,
// which answers with the INGRESS's lookup, carried on the hop (spec §8.2).
func TestGeoAnswerThroughABackhaul(t *testing.T) {
	s := newBackhaulScene(t)
	s.converge(t)
	homeSpy, senderSpy := spyGeo(s.a.edge, "XX"), spyGeo(s.b.edge, "IE")
	resp, body := s.get(t, s.b, "https://"+e2eHomedHost+GeoPath, nil, true)
	if resp.StatusCode != 200 || body != `{"country":"IE","source":"TestDB-IE"}` {
		t.Fatalf("backhauled geo = %d %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store, private" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if homeSpy.Load() != 0 || senderSpy.Load() != 1 {
		t.Fatalf("lookups home=%d sender=%d, want 0 and 1", homeSpy.Load(), senderSpy.Load())
	}
}

// The far asset catch never takes the geo path, even under a declared
// /.carlos/ prefix: it is backhauled plainly, carrying the ingress's answer,
// and nothing is stored on the far box.
func TestGeoAnswerIsNeverAFarAsset(t *testing.T) {
	s := newFarScene(t, assetOK(laBody))
	putJSON(t, s.m.s, "control/edges/betty.json", fmt.Sprintf(
		`{"v":1,"box":"betty","eip":%q,"hosts":{%q:{"role":"home","account":"abc","app":"shop",`+
			`"assets":{"paths":["/.carlos/"],"gen":%q,"at":%d,"primary":%q}}}}`,
		s.eip, laHost, laGen, time.Now().Unix(), laHost))
	refreshHomeMap(t, s.m)
	// Precondition: the catch is live for the declared prefix.
	wantCache(t, s.get(t, "/.carlos/app.js"), "miss")
	before := s.rec.get().n

	rec := s.get(t, GeoPath)
	if rec.Header().Get("Carlos-Cache") != "" {
		t.Fatalf("the far catch answered the geo path: Carlos-Cache %q", rec.Header().Get("Carlos-Cache"))
	}
	seen := s.rec.get()
	if seen.n != before+1 || seen.fill != "" {
		t.Fatalf("the home saw %d more requests (fill %q), want one plain backhaul", seen.n-before, seen.fill)
	}
	if _, ok := s.store.Get(s.key(GeoPath)); ok {
		t.Fatal("the far store holds the geo path")
	}
}

// A tunnel hub (a fleet's public edge) answers for a route it sends down a
// tunnel, from its own lookup; the remote box never sees the request.
func TestGeoAnswerAtATunnelHub(t *testing.T) {
	hubReg := tunnelRoute(t, registry.Route{Host: "demo.example", Kind: "instance", Status: "ready", Tunnel: "pi-box"})
	hub, err := New(hubReg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.probers.Stop)
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	th := NewTunnelHub(u.Hostname(), map[string]string{"pi-box": "sekrit"})
	hub.EnableTunnels(th)
	if err := hub.Reload(); err != nil {
		t.Fatal(err)
	}
	remote, remoteN := geoAppEdge(t, "demo.example", "service")
	stop := startFakeRemoteHost(t, srv.URL, "pi-box", "sekrit", remote)
	t.Cleanup(stop)
	waitForTunnelState(t, th, "pi-box", "connected", e2eReconnectBound)
	hubSpy, remoteSpy := spyGeo(hub, "FR"), spyGeo(remote, "XX")

	req, _ := http.NewRequest("GET", srv.URL+GeoPath, nil)
	req.Host = "demo.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != `{"country":"FR","source":"TestDB-FR"}` {
		t.Fatalf("hub geo = %d %q", resp.StatusCode, b)
	}
	if hubSpy.Load() != 1 || remoteSpy.Load() != 0 || remoteN.Load() != 0 {
		t.Fatalf("lookups hub=%d remote=%d, remote app requests %d", hubSpy.Load(), remoteSpy.Load(), remoteN.Load())
	}
}

// A door caller is the platform itself, not a visitor: null, as the headers
// are absent on a door call.
func TestGeoAnswerForADoorCallerIsNull(t *testing.T) {
	s := newDoorScene(t)
	spy := spyGeo(s.e, "GB")
	rec := s.do(t, "GET", doorOwnHost, GeoPath, s.key, nil, nil)
	wantGeoAnswer(t, "door", rec, geoNull)
	if spy.Load() != 0 {
		t.Fatal("a door call was looked up")
	}
}

// A rejected hop is answered with no geo at all: its RemoteAddr is the
// sending edge, so neither its claim nor a lookup is believed (codex R2-1).
func TestGeoAnswerForARejectedHopIsNull(t *testing.T) {
	e, _ := meshGeoEdge(t, "app.test")
	spy := spyGeo(e, "XX")
	r := geoReq("app.test", geoTestGB)
	r.URL.Path = GeoPath
	r.Header.Set(hopHeader, "1")
	r.Header.Set(hopAuthHeader, signHop([]byte("not-the-mesh-key-not-the-mesh-key"), "app.test", time.Now()))
	r.Header.Set(geoip.HeaderHop, "hit;src=GeoLite2-City")
	r.Header.Set(geoip.HeaderCountry, "FR")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	wantGeoAnswer(t, "rejected hop", w, geoNull)
	if spy.Load() != 0 {
		t.Fatal("a rejected hop was looked up")
	}
}

// The tunnel client's side: a request a tunnel delivered carries the hub's
// answer (spec §8.4), which this edge adopts without a lookup of its own.
func TestGeoAnswerOnATunnelClientAdoptsTheHubs(t *testing.T) {
	e, n := geoAppEdge(t, "app.test", "service")
	spy := spyGeo(e, "XX")
	saved := fromTunnel
	fromTunnel = func(context.Context) bool { return true }
	t.Cleanup(func() { fromTunnel = saved })
	w := geoAsk(e, "GET", "app.test", GeoPath, "127.0.0.1",
		geoip.HeaderHop, "hit;src=GeoLite2-City", geoip.HeaderCountry, "DE")
	wantGeoAnswer(t, "tunnel client", w, `{"country":"DE","source":"GeoLite2-City"}`)
	if spy.Load() != 0 || n.Load() != 0 {
		t.Fatalf("lookups %d, app requests %d; want 0 and 0", spy.Load(), n.Load())
	}
}

// A linked request is the pinned app's alone (ServeLinked): the path goes on
// to the app, as every other edge-owned handler is skipped for it.
func TestGeoAnswerSkipsALinkedRequest(t *testing.T) {
	s := newPCScene(t, pageOK(pcBody), func(r *registry.Route) { r.Hibernate = true })
	loadTestDB(t, s.e)
	rec := linkedGet(s.e, LinkedTarget{Host: pcHost, Account: "abc", App: "blog", PublicHost: "blog.pub.example.com"}, GeoPath)
	wantBody(t, rec, 200, pcBody)
	if n := s.b.n.Load(); n != 1 {
		t.Fatalf("the app saw %d requests, want the linked geo path", n)
	}
}

// A catch-all custom domain (a wildcard route_aliases row) answers too.
func TestGeoAnswerOnAWildcardDomain(t *testing.T) {
	app, n := countingApp(t)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "relay.bab.oncarlos.com", Kind: "service", Addr: app.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	upsertAlias(t, reg, "*.woodstar.app", "relay.bab.oncarlos.com")
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	loadTestDB(t, e)
	wantGeoAnswer(t, "wildcard", geoAsk(e, "GET", "paul.woodstar.app", GeoPath, geoTestGB), geoGBAnswer)
	if n.Load() != 0 {
		t.Fatal("the app saw the geo ask")
	}
}

// A live demo answers it too, through the demo's response policy (its
// Cache-Control is no-store), without spending the demo's traffic
// allowance, reaching the app, or being counted.
func TestGeoAnswerOnADemo(t *testing.T) {
	var n atomic.Int64
	e, rt, c := demoTrafficFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Write([]byte("app"))
	}))
	loadTestDB(t, e)
	m := &memAnalytics{}
	e.EnableAnalytics(m)
	e.SetAnalyticsOn(map[string]bool{release.RouteAccount(rt) + "/" + rt.App: true})
	meter := NewUsageMeter()
	e.EnableUsage(meter)
	r := httptest.NewRequest("GET", "https://"+rt.Host+GeoPath, nil)
	r.RemoteAddr = net.JoinHostPort(geoTestGB, "4444")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, r)
	if rec.Code != 200 || rec.Body.String() != geoGBAnswer {
		t.Fatalf("demo geo = %d %q", rec.Code, rec.Body.String())
	}
	assertDemoPolicy(t, rec.Header())
	h := rec.Header()
	if h.Get("Cache-Control") != "no-store" || h.Get("Vary") != "*" || h.Get("Content-Type") != "application/json" || len(h.Values("Set-Cookie")) != 0 {
		t.Fatalf("demo geo headers %v", h)
	}
	if n.Load() != 0 || c.requests != 0 {
		t.Fatalf("app requests %d, demo allowance spent %d", n.Load(), c.requests)
	}
	if len(m.snap()) != 0 || len(meter.Drain().Rows) != 0 {
		t.Fatal("the demo's geo answer was counted or metered")
	}
}

// A fleet's forward row on the hub: the hub answers from its own lookup, and
// the fleet box never sees the request.
func TestGeoAnswerForAForwardRowAtTheHub(t *testing.T) {
	cb := &countingBox{}
	hubURL, hub, box := forwardHubAndBox(t, []registry.Route{forwardRow("shop.example.com", "home", fwdOwner)}, nil, cb)
	hubSpy, boxSpy := spyGeo(hub, "NL"), spyGeo(box, "XX")
	resp, body := fwdDo(t, hubURL, "GET", "shop.example.com", GeoPath, "", nil)
	if resp.StatusCode != 200 || string(body) != `{"country":"NL","source":"TestDB-NL"}` ||
		resp.Header.Get("Cache-Control") != "no-store, private" {
		t.Fatalf("forward row geo = %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if n := cb.count("shop.example.com"); n != 0 || hubSpy.Load() != 1 || boxSpy.Load() != 0 {
		t.Fatalf("box requests %d, lookups hub=%d box=%d", n, hubSpy.Load(), boxSpy.Load())
	}
}

// An HA host whose lease another box holds: the front edge forwards the geo
// path to the holder, which answers from the front edge's lookup carried on
// the hop, reaching neither app.
func TestGeoAnswerThroughAnHAFrontForward(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	aSpy, bSpy := spyGeo(x.a.edge, "PT"), spyGeo(x.b.edge, "XX")
	resp, body := x.fetch(t, fwHost, GeoPath)
	if resp.StatusCode != 200 || body != `{"country":"PT","source":"TestDB-PT"}` ||
		resp.Header.Get("Cache-Control") != "no-store, private" {
		t.Fatalf("HA forward geo = %d %q Cache-Control %q", resp.StatusCode, body, resp.Header.Get("Cache-Control"))
	}
	if aSpy.Load() != 1 || bSpy.Load() != 0 {
		t.Fatalf("lookups front=%d holder=%d, want 1 and 0", aSpy.Load(), bSpy.Load())
	}
	if x.aApp.n.Load() != 0 || x.bApp.n.Load() != 0 {
		t.Fatalf("app requests front=%d holder=%d", x.aApp.n.Load(), x.bApp.n.Load())
	}
	if got := x.aAct.asked.Load(); got != 1 {
		t.Fatalf("the front edge asked its activator %d times, want 1 (a forward)", got)
	}
}

// A regional name answers it where the name is bound, and a deny entry
// refuses it as it refuses every path (#447): it never answers for a region
// the name does not serve here.
func TestGeoAnswerOnARegionalName(t *testing.T) {
	tie := rgSocketBackend(t, shortSockDir(t), "tie")
	reg := openReg(t)
	if err := reg.Upsert(rgInstance(rgTie, tie.sock, rgApp, "")); err != nil {
		t.Fatal(err)
	}
	store := release.NewDirStore(t.TempDir())
	rgWriteClaim(t, store, rgClaim())
	rgPass(t, store, reg, "")
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	loadTestDB(t, e)
	wantGeoAnswer(t, "bound regional name", geoAsk(e, "GET", rgApex, GeoPath, geoTestGB), geoGBAnswer)
	if tie.n.Load() != 0 {
		t.Fatal("the regional target saw the geo ask")
	}
	// Moved to another region: the kept row is now a deny entry here.
	if err := reg.Delete(rgTie); err != nil {
		t.Fatal(err)
	}
	moved := rgInstance(rgTie, tie.sock, rgApp, "")
	moved.Region = "uk"
	if err := reg.Upsert(moved); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if w := geoAsk(e, "GET", rgApex, GeoPath, geoTestGB); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("deny entry geo = %d %q, want 503", w.Code, w.Body.String())
	}
}
