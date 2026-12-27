package edge

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/usage"
)

// Counting and refusing on the edge (probe-burst plan Task 3), through real
// edges serving the embedded catalogue. The limiter runs on a hand-driven
// clock, so the window and the cool-down are exact; everything else is the
// production path.

const (
	burstHost  = "shop.example.com" // bdk/shop
	burstOther = "blog.example.com" // bab/blog
)

// httptest.NewRequest comes from 192.0.2.1, so that is the scanner here.
var burstScanner = netip.MustParsePrefix("192.0.2.1/32")

// burstRig is a real Edge built by New, so CARLOS_EDGE_PROTECT is read as on
// a box, with a mesh key (codes are sealed), a usage meter and a recorder.
type burstRig struct {
	e        *Edge
	rec      *memRecorder
	meter    *UsageMeter
	key      []byte
	clock    *burstClock
	upstream *atomic.Int32
}

// burstArm gives e a mesh key and the hand-driven limiter clock, and wires
// a meter and a recorder.
func burstArm(t *testing.T, e *Edge) *burstRig {
	t.Helper()
	s := meshTestStore(t)
	if err := mintMeshKey(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m)
	e.homes.Store(m)
	g := &burstRig{e: e, rec: &memRecorder{}, meter: NewUsageMeter(), clock: newBurstClock(), upstream: new(atomic.Int32)}
	g.key, _ = m.meshKeys()
	e.burst = newBurstLimiter(g.clock.now)
	e.EnableUsage(g.meter)
	e.EnableRequestRecords(g.rec)
	return g
}

// newBurstRig serves two apps from one backend: burstHost (bdk/shop) and
// burstOther (bab/blog). The backend answers 200 for each "host/path" in
// pages and 404 for everything else.
func newBurstRig(t *testing.T, protect string, pages ...string) *burstRig {
	t.Helper()
	t.Setenv("CARLOS_EDGE_PROTECT", protect)
	have := map[string]bool{}
	for _, p := range pages {
		have[p] = true
	}
	upstream := new(atomic.Int32)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.Add(1)
		if have[r.Host+r.URL.Path] {
			io.WriteString(w, "page "+r.URL.Path)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "the app's own 404")
	}))
	t.Cleanup(backend.Close)
	reg := openReg(t)
	for _, rt := range []registry.Route{
		{Host: burstHost, Kind: "instance", Addr: backend.Listener.Addr().String(), Status: "ready", Account: "bdk", App: "shop"},
		{Host: burstOther, Kind: "instance", Addr: backend.Listener.Addr().String(), Status: "ready", Account: "bab", App: "blog"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	e, err := New(reg, &fakeActivator{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	g := burstArm(t, e)
	g.upstream = upstream
	return g
}

// newBurstStaticRig is one static site on burstHost holding files.
func newBurstStaticRig(t *testing.T, protect string, files map[string]string) *burstRig {
	t.Helper()
	t.Setenv("CARLOS_EDGE_PROTECT", protect)
	store := release.NewDirStore(filepath.Join(t.TempDir(), "store"))
	priv, pub := testKeys(t)
	shipSite(t, store, "shop", "v1", files)
	if err := release.Promote(context.Background(), store, priv, release.OpsAccount, "shop", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: burstHost, Kind: "static", App: "shop", Channel: "canary/x", Status: "ready"}); err != nil {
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
	return burstArm(t, e)
}

func (g *burstRig) get(host, path string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "http://"+host+path, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	g.e.ServeHTTP(w, r)
	return w
}

// scanPath is the i'th missing catalogue path a scanner asks for.
func scanPath(i int) string { return fmt.Sprintf("/wp-admin/setup-%d.php", i) }

// scan asks host for n missing catalogue paths, as a scanner does.
func (g *burstRig) scan(host string, n int, hdr ...string) {
	for i := 0; i < n; i++ {
		g.get(host, scanPath(i), hdr...)
	}
}

// trip scans host until the scanner trips, checks the trip's record, and
// returns when its cool-down ends.
func (g *burstRig) trip(t *testing.T, host string) time.Time {
	t.Helper()
	before := len(g.rec.trips)
	g.scan(host, burstThreshold-1)
	if _, _, ok := g.e.burst.cooling(burstScanner); ok || len(g.rec.trips) != before {
		t.Fatalf("tripped after %d not-founds, want %d", burstThreshold-1, burstThreshold)
	}
	g.scan(host, 1)
	until, _, ok := g.e.burst.cooling(burstScanner)
	if !ok || len(g.rec.trips) != before+1 {
		t.Fatalf("not tripped after %d not-founds (cooling %v, trips %d)", burstThreshold, ok, len(g.rec.trips)-before)
	}
	if want := g.clock.now().Add(burstCooldown); !until.Equal(want) {
		t.Fatalf("cool-down ends %v, want %v", until, want)
	}
	return until
}

// lastMatch is the last Match filed, which must be for path.
func (g *burstRig) lastMatch(t *testing.T, path string) reqrec.Match {
	t.Helper()
	if len(g.rec.match) == 0 {
		t.Fatalf("no match filed for %s", path)
	}
	m := g.rec.match[len(g.rec.match)-1]
	if m.Path != path {
		t.Fatalf("last match is for %s, want %s", m.Path, path)
	}
	return m
}

func wantBurstMatch(t *testing.T, m reqrec.Match, kind reqrec.Kind, from string, until time.Time) {
	t.Helper()
	if m.Tier != reqrec.TierBurst || m.RuleID != edgeguard.BurstRule.ID || m.Kind != kind ||
		m.CooldownFrom != from || !m.CooldownUntil.Equal(until) {
		t.Fatalf("match %+v, want a burst %s from %q until %v", m, kind, from, until)
	}
}

// wantRefused checks a refusal: 429, Retry-After the cool-down's remaining
// whole seconds, never stored, and the deck's body carrying the same sealed
// burst code as the header. It returns the code.
func (g *burstRig) wantRefused(t *testing.T, w *httptest.ResponseRecorder, until time.Time) string {
	t.Helper()
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d (%q), want 429", w.Code, w.Body.String())
	}
	ra, err := strconv.Atoi(w.Header().Get("Retry-After"))
	// The remaining seconds, rounded up.
	if want := int((until.Sub(g.clock.now()) + time.Second - 1) / time.Second); err != nil || ra != want || ra > 600 {
		t.Fatalf("Retry-After %q, want %d", w.Header().Get("Retry-After"), want)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q", cc)
	}
	code := w.Header().Get("X-Carlos-Ref")
	ref, err := reqrec.ParseRef(code, g.key)
	if err != nil || !ref.Verified || ref.Tier != reqrec.TierBurst || ref.RuleHash != reqrec.RuleHash(edgeguard.BurstRule.ID) {
		t.Fatalf("code %q: %+v %v", code, ref, err)
	}
	if want := strings.ReplaceAll(burstRefusalCopy, "{code}", code); strings.TrimSuffix(w.Body.String(), "\n") != want {
		t.Fatalf("body %q, want %q", w.Body.String(), want)
	}
	return code
}

// The scanner's 60th not-found trips it. In watch mode its 61st catalogue
// request still reaches the app, and is recorded as the refusal it would
// have been, saying the cool-down started on this app.
func TestBurstTripsAndRecordsWouldRefuse(t *testing.T) {
	g := newBurstRig(t, "watch")
	until := g.trip(t, burstHost)
	tr := g.rec.trips[0]
	ref, err := reqrec.ParseRef(tr.Ref, g.key)
	if err != nil || !ref.Verified || ref.Tier != reqrec.TierBurst || !tr.Until.Equal(until) || tr.App != "shop" || tr.Acct != "bdk" {
		t.Fatalf("trip %+v (%+v, %v)", tr, ref, err)
	}
	n := g.upstream.Load()
	w := g.get(burstHost, "/wp-login.php")
	if w.Code != 404 || w.Body.String() != "the app's own 404" || g.upstream.Load() != n+1 {
		t.Fatalf("watch mode: %d %q, upstream %d; want the app's answer", w.Code, w.Body.String(), g.upstream.Load()-n)
	}
	m := g.lastMatch(t, "/wp-login.php")
	wantBurstMatch(t, m, reqrec.KindWatch, reqrec.CooldownFromThisApp, until)
	if m.Ref != "" || m.Status != 404 {
		t.Fatalf("watch: %+v", m)
	}
}

func TestBurstRefusesInBlockMode(t *testing.T) {
	g := newBurstRig(t, "block")
	until := g.trip(t, burstHost)
	g.clock.advance(90*time.Second + 300*time.Millisecond)
	n := g.upstream.Load()
	w := g.get(burstHost, "/wp-login.php")
	code := g.wantRefused(t, w, until)
	if w.Header().Get("Retry-After") != "510" {
		t.Fatalf("Retry-After %q, want 510 (509.7 s rounded up)", w.Header().Get("Retry-After"))
	}
	if g.upstream.Load() != n {
		t.Fatal("a refused request reached the app")
	}
	m := g.lastMatch(t, "/wp-login.php")
	wantBurstMatch(t, m, reqrec.KindBlock, reqrec.CooldownFromThisApp, until)
	if m.Ref != code || m.Status != 429 {
		t.Fatalf("block: %+v", m)
	}
}

// The promotion (#491): in the default mode the burst rule refuses. After
// the trip the cooling client's next catalogue request is refused on the
// app it tripped on and on another app, an ordinary page still reaches the
// app, and the probe rules themselves still only watch for a client that is
// not cooling. The app's record-only switch turns the refusal off for that
// app alone.
func TestBurstCatalogueRefusesByDefault(t *testing.T) {
	g := newBurstRig(t, "", burstHost+"/about")
	if g.e.guard != guardCatalogue {
		t.Fatalf("guard mode %v, want the catalogue's", g.e.guard)
	}
	until := g.trip(t, burstHost)
	n := g.upstream.Load()
	code := g.wantRefused(t, g.get(burstHost, "/wp-login.php"), until)
	m := g.lastMatch(t, "/wp-login.php")
	wantBurstMatch(t, m, reqrec.KindBlock, reqrec.CooldownFromThisApp, until)
	if m.Ref != code || m.Status != 429 || g.upstream.Load() != n {
		t.Fatalf("this app: %+v, upstream %d; want the refusal", m, g.upstream.Load()-n)
	}
	g.wantRefused(t, g.get(burstOther, "/xmlrpc.php"), until)
	wantBurstMatch(t, g.lastMatch(t, "/xmlrpc.php"), reqrec.KindBlock, reqrec.CooldownFromOtherApp, until)
	if w := g.get(burstHost, "/about"); w.Code != 200 || w.Body.String() != "page /about" {
		t.Fatalf("/about: %d %q, want the page", w.Code, w.Body.String())
	}

	r := httptest.NewRequest("GET", "http://"+burstHost+"/wp-login.php", nil)
	r.RemoteAddr = "198.51.100.7:4000"
	w := httptest.NewRecorder()
	g.e.ServeHTTP(w, r)
	if w.Code != 404 || w.Body.String() != "the app's own 404" {
		t.Fatalf("a client not cooling: %d %q, want the app's answer", w.Code, w.Body.String())
	}
	if m := g.lastMatch(t, "/wp-login.php"); m.Kind != reqrec.KindWatch || m.Tier != reqrec.TierProbe {
		t.Fatalf("a client not cooling: match %+v, want the probe watch", m)
	}

	g.e.SetProtectionSwitches(recordOnlyFor("bdk/shop"))
	n = g.upstream.Load()
	if w := g.get(burstHost, "/wp-login.php"); w.Code != 404 || w.Body.String() != "the app's own 404" || g.upstream.Load() != n+1 {
		t.Fatalf("record only: %d %q, want the app's answer", w.Code, w.Body.String())
	}
	wantBurstMatch(t, g.lastMatch(t, "/wp-login.php"), reqrec.KindWatch, reqrec.CooldownFromThisApp, until)
	g.wantRefused(t, g.get(burstOther, "/wp-login.php"), until)
}

// Review Focus 1: a page that is not in the catalogue is never refused,
// whoever shares the address.
func TestBurstNeverRefusesAnOrdinaryPage(t *testing.T) {
	g := newBurstRig(t, "block", burstHost+"/about")
	g.trip(t, burstHost)
	w := g.get(burstHost, "/about")
	if w.Code != 200 || w.Body.String() != "page /about" {
		t.Fatalf("%d %q, want the page", w.Code, w.Body.String())
	}
	if len(g.rec.resp) == 0 || g.rec.resp[len(g.rec.resp)-1].Path != "/about" {
		t.Fatalf("/about was not filed as a plain response")
	}
}

// Review Focus 4: a static site's own file is served to a cooling client
// even when its path is in the catalogue; a missing catalogue path is
// refused.
func TestBurstNeverRefusesAnExistingStaticFile(t *testing.T) {
	g := newBurstStaticRig(t, "block", map[string]string{"index.html": "home", "admin/index.html": "our admin"})
	until := g.trip(t, burstHost)
	if w := g.get(burstHost, "/admin/"); w.Code != 200 || w.Body.String() != "our admin" {
		t.Fatalf("/admin/: %d %q, want the site's page", w.Code, w.Body.String())
	}
	if r := g.rec.resp[len(g.rec.resp)-1]; r.Path != "/admin/" || r.Status != 200 {
		t.Fatalf("/admin/ filed as %+v", r)
	}
	g.wantRefused(t, g.get(burstHost, "/wp-login.php"), until)
	wantBurstMatch(t, g.lastMatch(t, "/wp-login.php"), reqrec.KindBlock, reqrec.CooldownFromThisApp, until)
}

// The cool-down is the client's, on every app on the box. The record on the
// other app says where it came from without naming the app.
func TestBurstCooldownCoversOtherApps(t *testing.T) {
	g := newBurstRig(t, "block")
	until := g.trip(t, burstHost)
	g.wantRefused(t, g.get(burstOther, "/xmlrpc.php"), until)
	m := g.lastMatch(t, "/xmlrpc.php")
	wantBurstMatch(t, m, reqrec.KindBlock, reqrec.CooldownFromOtherApp, until)
	if m.App != "blog" || m.Acct != "bab" {
		t.Fatalf("filed under %s/%s, want bab/blog", m.Acct, m.App)
	}
}

// A browser's requests never count, however many of them miss.
func TestBurstBrowserRequestsNeverCount(t *testing.T) {
	g := newBurstRig(t, "")
	for i := 0; i < 100; i++ {
		g.get(burstHost, fmt.Sprintf("/missing-%d", i), "Sec-Fetch-Mode", "navigate")
	}
	g.scan(burstHost, 100, "Sec-Fetch-Mode", "navigate")
	if _, _, ok := g.e.burst.cooling(burstScanner); ok || len(g.rec.trips) != 0 || g.e.burst.counterCount() != 0 {
		t.Fatalf("browser requests counted: cooling %v, trips %d, counters %d", ok, len(g.rec.trips), g.e.burst.counterCount())
	}
}

// Missing site icons never count (Paul, #491): a fetcher that asks for
// favicons and touch icons an app does not have is not a scanner, however
// many it misses. Every icon spelling below is a 404 from the app; the same
// number of other misses still trips.
func TestBurstIconMissesNeverCount(t *testing.T) {
	icons := []string{"/favicon.ico", "/favicon.png", "/favicon.svg", "/Favicon.ICO", "/favicon-32x32.png",
		"/apple-touch-icon.png", "/apple-touch-icon-precomposed.png", "/apple-touch-icon-120x120.png",
		"/apple-touch-icon-152x152-precomposed.png", "/static/favicon.ico", "/img/apple-touch-icon.png"}
	g := newBurstRig(t, "")
	for i := 0; i < burstThreshold+10; i++ {
		if w := g.get(burstHost, icons[i%len(icons)]); w.Code != 404 {
			t.Fatalf("%s: %d", icons[i%len(icons)], w.Code)
		}
	}
	shop := burstAppKey(registry.Route{Account: "bdk", App: "shop"})
	if n := g.e.burst.ringLen(shop, burstScanner); n != 0 || len(g.rec.trips) != 0 {
		t.Fatalf("icon misses counted %d times, %d trips", n, len(g.rec.trips))
	}
	// Names that only look like icons count as any other miss.
	for _, p := range []string{"/favicon.php", "/apple-touch-icon.php", "/favicon.ico/x", "/myfavicon.ico"} {
		if burstIconPath(p) {
			t.Fatalf("%s read as an icon", p)
		}
	}
	// The control: ordinary misses from the same client trip.
	for i := 0; i < burstThreshold; i++ {
		g.get(burstHost, fmt.Sprintf("/missing-%d", i))
	}
	if _, _, ok := g.e.burst.cooling(burstScanner); !ok || len(g.rec.trips) != 1 {
		t.Fatalf("ordinary misses: cooling %v, trips %d; want one trip", ok, len(g.rec.trips))
	}
}

// An admin page is a page real admins open: a match on it counts only when
// the app has no such page.
func TestBurstAdminCountsOnlyOn404(t *testing.T) {
	g := newBurstRig(t, "", burstHost+"/admin")
	shop, blog := burstAppKey(registry.Route{Account: "bdk", App: "shop"}), burstAppKey(registry.Route{Account: "bab", App: "blog"})
	for i := 0; i < 5; i++ {
		if w := g.get(burstHost, "/admin"); w.Code != 200 {
			t.Fatalf("/admin on shop: %d", w.Code)
		}
	}
	if n := g.e.burst.ringLen(shop, burstScanner); n != 0 {
		t.Fatalf("an answered /admin counted %d times", n)
	}
	for i := 0; i < 5; i++ {
		if w := g.get(burstOther, "/admin"); w.Code != 404 {
			t.Fatalf("/admin on blog: %d", w.Code)
		}
	}
	if n := g.e.burst.ringLen(blog, burstScanner); n != 5 {
		t.Fatalf("a missing /admin counted %d times, want 5", n)
	}
}

// burstHub is forwardHubAndBox in block mode with a forward row for
// burstHost and a recorder that takes records from the hub's server
// goroutines, with the test client already tripped on the hub. The hub keeps
// the limiter New built, on the real clock: it is serving by now, and sixty
// loopback requests take well under the window.
func burstHub(t *testing.T) (hubURL string, hub *Edge, rec *lockedRecorder, box *countingBox) {
	t.Helper()
	t.Setenv("CARLOS_EDGE_PROTECT", "block")
	box = &countingBox{}
	hubURL, hub, _ = forwardHubAndBox(t, []registry.Route{forwardRow(burstHost, "home", fwdOwner)}, nil, box)
	rec = &lockedRecorder{}
	hub.EnableRequestRecords(rec)
	// The hub sees the test client's loopback address.
	client := netip.MustParsePrefix("127.0.0.1/32")
	for i := 0; i < burstThreshold; i++ {
		fwdDo(t, hubURL, "GET", burstHost, scanPath(i), "", nil)
	}
	laWaitFor(t, "the scanner to trip on the hub", func() bool {
		_, _, ok := hub.burst.cooling(client)
		return ok
	})
	return hubURL, hub, rec, box
}

// matchFor waits for the hub's one Match for path and returns it.
func matchFor(t *testing.T, rec *lockedRecorder, path string) reqrec.Match {
	t.Helper()
	var got []reqrec.Match
	laWaitFor(t, "the match for "+path, func() bool {
		got = got[:0]
		for _, m := range rec.matches() {
			if m.Path == path {
				got = append(got, m)
			}
		}
		return len(got) > 0
	})
	if len(got) != 1 {
		t.Fatalf("%d matches for %s, want 1: %+v", len(got), path, got)
	}
	return got[0]
}

// A fleet app is never refused by the burst limit: the hub cannot see what
// the fleet box serves. Its request is forwarded and recorded.
func TestBurstFleetAppNeverRefused(t *testing.T) {
	hubURL, _, rec, box := burstHub(t)
	before := box.count(burstHost)
	resp, body := fwdDo(t, hubURL, "GET", burstHost, "/admin", "", nil)
	if resp.StatusCode != 200 || box.count(burstHost) != before+1 || !strings.HasPrefix(string(body), "call ") {
		t.Fatalf("%d %q, box %d; want the box's answer", resp.StatusCode, body, box.count(burstHost)-before)
	}
	m := matchFor(t, rec, "/admin")
	if m.Tier != reqrec.TierBurst || m.Kind != reqrec.KindWatch || m.CooldownFrom != reqrec.CooldownFromThisApp || m.Ref != "" {
		t.Fatalf("match %+v, want a burst watch", m)
	}
}

// One request has one verdict, one record and one Protection count, however
// many rules it meets. In the default mode that count is a block: the burst
// rule refuses, and the Protection tab counts a refusal as blocked.
func TestBurstOneVerdictPerRequest(t *testing.T) {
	for _, tc := range []struct {
		protect      string
		kind         reqrec.Kind
		watch, block int64
	}{
		{"", reqrec.KindBlock, 0, 1},
		{"watch", reqrec.KindWatch, 1, 0},
	} {
		g := newBurstRig(t, tc.protect)
		until := g.trip(t, burstHost)
		g.meter.Drain()
		matches := len(g.rec.match)
		g.get(burstHost, "/wp-login.php")
		if len(g.rec.match) != matches+1 {
			t.Fatalf("mode %q: %d matches for one request", tc.protect, len(g.rec.match)-matches)
		}
		wantBurstMatch(t, g.lastMatch(t, "/wp-login.php"), tc.kind, reqrec.CooldownFromThisApp, until)
		f := g.meter.Drain()
		d, ok := f.Guard[usage.GuardKey(burstHost, "bdk", "shop")]
		if len(f.Guard) != 1 || !ok || d.Checked != 1 || d.Watch != tc.watch || d.Block != tc.block || !maps.Equal(d.Groups, map[string]int64{"burst/probe-burst": 1}) {
			t.Fatalf("mode %q: guard counts %+v, want one %s burst/probe-burst", tc.protect, f.Guard, tc.kind)
		}
	}
}

// R1-1: a burst verdict that does not block never takes the place of one
// that does. On a fleet app (never refused by the burst limit) a hard path is
// still blocked; on a static site whose rewrite would send a file the hard
// tier blocks, the burst watch on the request path does not save the file.
func TestBurstWatchNeverWeakensABlock(t *testing.T) {
	t.Run("fleet", func(t *testing.T) {
		hubURL, _, rec, box := burstHub(t)
		before := box.count(burstHost)
		resp, _ := fwdDo(t, hubURL, "GET", burstHost, "/.env", "", nil)
		if resp.StatusCode != 404 || resp.Header.Get("X-Carlos-Ref") == "" || box.count(burstHost) != before {
			t.Fatalf("%d ref %q, box %d; want the block page", resp.StatusCode, resp.Header.Get("X-Carlos-Ref"), box.count(burstHost)-before)
		}
		m := matchFor(t, rec, "/.env")
		if m.Kind != reqrec.KindBlock || m.RuleID != "hard.secrets.env" || m.Ref != resp.Header.Get("X-Carlos-Ref") {
			t.Fatalf("match %+v, want the hard block", m)
		}
	})
	t.Run("static rewrite", func(t *testing.T) {
		// The default mode with the burst rule watching, as an app's own
		// exemption will make it, and the .env rule blocking. The .git rule
		// watches here, so a hard-tier request path whose own verdict does
		// not block still reaches the static handler.
		demoteBurstRule(t)
		g := newBurstStaticRig(t, "", map[string]string{".env": "SECRET=1", "_redirects": "/* /.env 200\n"})
		until := g.trip(t, burstHost)
		env, ok := edgeguard.RuleByID("hard.secrets.env")
		if !ok {
			t.Fatal("no hard.secrets.env")
		}
		git, ok := edgeguard.RuleByID("hard.secrets.git")
		if !ok {
			t.Fatal("no hard.secrets.git")
		}
		envMode, gitMode := env.Mode, git.Mode
		env.Mode, git.Mode = edgeguard.ModeBlock, edgeguard.ModeWatch
		t.Cleanup(func() { env.Mode, git.Mode = envMode, gitMode })
		matches := len(g.rec.match)
		w := g.get(burstHost, "/wp-login.php")
		if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || strings.Contains(w.Body.String(), "SECRET") {
			t.Fatalf("%d ref %q body %q; want the block page", w.Code, w.Header().Get("X-Carlos-Ref"), w.Body.String())
		}
		m := g.lastMatch(t, "/wp-login.php")
		if len(g.rec.match) != matches+1 || m.Kind != reqrec.KindBlock || m.RuleID != "hard.secrets.env" {
			t.Fatalf("match %+v, want the one hard block", m)
		}
		// A hard-tier request path is offered the burst rule in ServeHTTP,
		// before the static handler runs; the handler must still check
		// what the rewrite would send.
		w = g.get(burstHost, "/.git/config")
		if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || strings.Contains(w.Body.String(), "SECRET") {
			t.Fatalf("/.git/config: %d ref %q body %q; want the block page", w.Code, w.Header().Get("X-Carlos-Ref"), w.Body.String())
		}
		if m := g.lastMatch(t, "/.git/config"); m.Kind != reqrec.KindBlock || m.RuleID != "hard.secrets.env" {
			t.Fatalf("/.git/config: match %+v, want the hard block", m)
		}
		// With the .env rule watching too, the burst watch stands, as the
		// first verdict that does not block.
		env.Mode = edgeguard.ModeWatch
		g.get(burstHost, "/wp-login.php")
		wantBurstMatch(t, g.lastMatch(t, "/wp-login.php"), reqrec.KindWatch, reqrec.CooldownFromThisApp, until)
	})
}

// burstFar is a far edge and a real home edge (betty) for laHost, both on
// the hand-driven limiter clock, with recorders. served counts the home's
// finished ServeHTTP calls, so a test can wait for the home's defers.
type burstFar struct {
	s       *farScene
	home    *laScene
	served  *atomic.Int32
	farRec  *lockedRecorder
	homeRec *lockedRecorder
}

func newBurstFar(t *testing.T, app http.HandlerFunc) *burstFar {
	t.Helper()
	return newBurstFarIn(t, "", app)
}

// newBurstFarIn is newBurstFar with both edges in the protection mode protect.
func newBurstFarIn(t *testing.T, protect string, app http.HandlerFunc) *burstFar {
	t.Helper()
	t.Setenv("CARLOS_EDGE_PROTECT", protect)
	clock := newBurstClock()
	x := &burstFar{served: new(atomic.Int32), farRec: &lockedRecorder{}, homeRec: &lockedRecorder{}}
	x.s = newFarEdge(t, func(key []byte, m *homeMap) http.Handler {
		x.home = newLAScene(t, app)
		hm := newHomeMap(m.s, "betty")
		refreshHomeMap(t, hm)
		x.home.e.homes.Store(hm)
		x.home.e.burst = newBurstLimiter(clock.now)
		x.home.e.EnableRequestRecords(x.homeRec)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer x.served.Add(1)
			x.home.e.ServeHTTP(w, r)
		})
	})
	x.s.e.burst = newBurstLimiter(clock.now)
	x.s.e.EnableRequestRecords(x.farRec)
	return x
}

// waitHome waits until the home has finished n requests.
func (x *burstFar) waitHome(t *testing.T, n int32) {
	t.Helper()
	laWaitFor(t, fmt.Sprintf("the home to finish %d requests", n), func() bool { return x.served.Load() >= n })
	if got := x.served.Load(); got != n {
		t.Fatalf("the home served %d requests, want %d", got, n)
	}
}

// burstNotes is how many not-founds b holds, over every app and client.
func burstNotes(b *burstLimiter) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for el := b.counterLRU.Front(); el != nil; el = el.Next() {
		n += len(el.Value.(*burstCounter).ts)
	}
	return n
}

// missingAsset answers 404 for every asset.
func missingAsset(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	io.WriteString(w, "no such asset")
}

// R2-1: a far edge's fill rebuilds the request's headers, so only the far
// edge, which saw the visitor's own, may count it. A browser's misses count
// nowhere; a scanner's count on the far edge and never at the home.
func TestBurstAssetFillCountedOnlyAtTheFarEdge(t *testing.T) {
	x := newBurstFar(t, missingAsset)
	for i := 0; i < burstThreshold; i++ {
		if w := x.s.get(t, fmt.Sprintf("/assets/missing-%d.js", i), "Sec-Fetch-Mode", "no-cors"); w.Code != 404 {
			t.Fatalf("browser asset %d: %d", i, w.Code)
		}
	}
	x.waitHome(t, burstThreshold)
	if far, home := burstNotes(x.s.e.burst), burstNotes(x.home.e.burst); far != 0 || home != 0 {
		t.Fatalf("browser misses counted: far %d, home %d", far, home)
	}
	for i := 0; i < burstThreshold; i++ {
		x.s.get(t, fmt.Sprintf("/assets/gone-%d.js", i))
	}
	x.waitHome(t, 2*burstThreshold)
	if _, _, ok := x.s.e.burst.cooling(burstScanner); !ok {
		t.Fatal("the scanner did not trip on the far edge")
	}
	x.farRec.mu.Lock()
	trips := len(x.farRec.trips)
	x.farRec.mu.Unlock()
	if trips != 1 {
		t.Fatalf("%d trip records on the far edge, want 1", trips)
	}
	if n, cool := burstNotes(x.home.e.burst), x.home.e.burst.cooldownCount(); n != 0 || cool != 0 {
		t.Fatalf("the home counted fills: %d notes, %d cool-downs", n, cool)
	}
}

// R3-2: each visitor response counts once. A scanner's missing asset filled
// through the far edge counts there; one the far edge re-forwards to the
// home as an ordinary hop (a buffered request whose fill stored nothing)
// counts at the home, which saw the visitor's headers on that hop.
func TestBurstFarCountsOnceIncludingReforward(t *testing.T) {
	x := newBurstFar(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ".php") {
			missingAsset(w, r)
			return
		}
		// Storable at the headers, vetoed by a Set-Cookie trailer: a
		// buffered initiator is then re-forwarded.
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Trailer", "Set-Cookie")
		io.WriteString(w, laBody)
		w.(http.Flusher).Flush()
		w.Header().Set("Set-Cookie", "late=1")
	})
	const n = 5
	for i := 0; i < n; i++ {
		if w := x.s.get(t, fmt.Sprintf("/assets/gone-%d.js", i)); w.Code != 404 {
			t.Fatalf("filled miss %d: %d", i, w.Code)
		}
	}
	x.waitHome(t, n)
	if far, home := burstNotes(x.s.e.burst), burstNotes(x.home.e.burst); far != n || home != 0 {
		t.Fatalf("filled: far %d, home %d; want %d and 0", far, home, n)
	}
	for i := 0; i < n; i++ {
		w := x.s.get(t, fmt.Sprintf("/assets/probe-%d.php", i), "Range", "bytes=0-6")
		wantCache(t, w, "bypass")
	}
	// Each one is a fill and then the re-forward.
	x.waitHome(t, 3*n)
	if far, home := burstNotes(x.s.e.burst), burstNotes(x.home.e.burst); far != n || home != n {
		t.Fatalf("re-forwarded: far %d, home %d; want %d and %d", far, home, n, n)
	}
}

// The trip's code finds its record the way the console's edge-ref lookup
// does (apiedgeref.go): through the box's log sink and shipped chunks, read
// back with that handler's window, stream and ref filter, and named as the
// burst rule by its hash and tier.
func TestBurstTripRefFindsItsRecord(t *testing.T) {
	g := newBurstRig(t, "")
	sink := applog.NewSink("annie", time.Now)
	g.e.EnableRequestRecords(reqrec.NewRecorder(sink, nil, nil))
	g.scan(burstHost, burstThreshold)
	if _, _, ok := g.e.burst.cooling(burstScanner); !ok {
		t.Fatal("no trip")
	}
	// Ship what the sink holds, as the box's shipper does (logship.go).
	store := release.NewDirStore(t.TempDir())
	var code string
	for k, recs := range sink.Drain() {
		for _, r := range recs {
			if r.Fields["kind"] == "trip" {
				code = r.Fields["ref"]
			}
		}
		body, err := applog.EncodeChunk(recs)
		if err != nil {
			t.Fatal(err)
		}
		key, err := applog.ChunkKey(k.Acct, k.App, recs[0].Box, applog.HourOf(recs[0].TS), recs[0].Seq, len(body))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Put(context.Background(), key, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	if code == "" {
		t.Fatal("no trip record in the sink")
	}
	ref, err := reqrec.ParseRef(code, g.key)
	if err != nil || !ref.Verified {
		t.Fatalf("code %q: %+v %v", code, ref, err)
	}
	canon, err := reqrec.CanonicalRef(code)
	if err != nil {
		t.Fatal(err)
	}
	recs, _, err := applog.ReadWindow(context.Background(), store, "bdk", "shop", applog.Filter{
		Since:  ref.At.Add(-time.Minute),
		Until:  ref.At.Add(2 * time.Minute),
		Stream: applog.StreamEdge,
		Fields: map[string]string{"ref": canon},
	}, 1000)
	if err != nil || len(recs) != 1 || recs[0].Fields["kind"] != "trip" || recs[0].Fields["rule"] != edgeguard.BurstRule.ID {
		t.Fatalf("lookup found %+v (%v), want the trip record", recs, err)
	}
	if rule, ok := edgeguard.RuleByHash(ref.RuleHash); !ok || rule.Tier != ref.Tier || rule != edgeguard.BurstRule {
		t.Fatalf("the code names %v, want the burst rule", rule)
	}
}

// The precedence rule, one place: a verdict that does not block gives way to
// a later one that does; a block is never replaced; among verdicts that do
// not block the first stands.
func TestBurstDecideVerdictPrecedence(t *testing.T) {
	watchA, watchB := &guardVerdict{rule: edgeguard.BurstRule}, &guardVerdict{rule: edgeguard.BurstRule}
	blockA, blockB := &guardVerdict{rule: edgeguard.BurstRule, block: true}, &guardVerdict{rule: edgeguard.BurstRule, block: true}
	for _, tc := range []struct {
		name        string
		first, next *guardVerdict
		applied     bool
		want        *guardVerdict
	}{
		{"none then watch", nil, watchA, true, watchA},
		{"watch then watch", watchA, watchB, false, watchA},
		{"watch then block", watchA, blockA, true, blockA},
		{"block then watch", blockA, watchA, false, blockA},
		{"block then block", blockA, blockB, false, blockA},
	} {
		st := &guardState{verdict: tc.first}
		if got := decideVerdict(st, tc.next); got != tc.applied || st.verdict != tc.want {
			t.Errorf("%s: applied %v, verdict %p; want %v, %p", tc.name, got, st.verdict, tc.applied, tc.want)
		}
	}
}

// The record-only switch (set by Task 5): with it on, nothing blocks, hard
// rules and the burst limit alike, and every match is still noted.
func TestBurstRecordOnlyBlocksNothing(t *testing.T) {
	g := newBurstRig(t, "block")
	until := g.clock.now().Add(burstCooldown)
	for _, tc := range []struct {
		name   string
		decide func(w http.ResponseWriter, r *http.Request) bool
		rule   string
	}{
		{"hard", func(w http.ResponseWriter, r *http.Request) bool {
			hit, _ := edgeguard.Check("/.env", "")
			return guardDecide(w, r, hit)
		}, "hard.secrets.env"},
		{"burst", func(w http.ResponseWriter, r *http.Request) bool {
			return burstDecide(w, r, until, reqrec.CooldownFromThisApp, false)
		}, edgeguard.BurstRule.ID},
	} {
		r, out := withOutcome(httptest.NewRequest("GET", "http://"+burstHost+"/.env", nil))
		out.guard = g.e.newGuardState(registry.Route{Host: burstHost, Account: "bdk", App: "shop", Kind: "instance"})
		out.guard.switches.RecordOnly = true
		w := httptest.NewRecorder()
		if tc.decide(w, r) || w.Code != 200 || w.Body.Len() != 0 {
			t.Fatalf("%s: answered %d %q with record-only on", tc.name, w.Code, w.Body.String())
		}
		if v := out.guard.verdict; v == nil || v.block || v.ref != "" || v.rule.ID != tc.rule {
			t.Fatalf("%s: verdict %+v, want a recorded %s", tc.name, v, tc.rule)
		}
	}
}

// memRecorder and lockedRecorder take trips too.
func (m *memRecorder) Trip(x reqrec.Trip) { m.trips = append(m.trips, x) }

func (l *lockedRecorder) Trip(x reqrec.Trip) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.trips = append(l.trips, x)
}

// Fix round 1, finding 1: a fill header the home cannot verify buys no
// exemption from counting. An older far edge passes a visitor's own
// X-Carlos-Asset-Fill inside a hop it signs properly (as
// TestAssetE2EOldFarEdgeForgedMarkerIsBilledAsAHop models); the home serves
// it as an ordinary hop and counts it.
func TestBurstForgedFillMarkerStillCounts(t *testing.T) {
	x := newBurstFar(t, missingAsset)
	mac := strings.Repeat("ab", 32)
	for i := 0; i < 3; i++ {
		now := time.Now()
		r := httptest.NewRequest("GET", "http://"+laHost+fmt.Sprintf("/assets/gone-%d.js", i), nil)
		r.Header.Set(hopHeader, "1")
		r.Header.Set(hopAuthHeader, signHop(x.s.meshKey, laHost, now))
		r.Header.Set(assetFillHeader, fmt.Sprintf("%d:%s", now.Unix(), mac))
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
		w := httptest.NewRecorder()
		x.home.e.ServeHTTP(w, r)
		if w.Code != 404 || w.Header().Get(assetAckHeader) != "" {
			t.Fatalf("forged marker %d: %d, ack %q; want an ordinary, unacknowledged 404", i, w.Code, w.Header().Get(assetAckHeader))
		}
	}
	if n := x.home.e.burst.ringLen(burstAppKey(registry.Route{Account: "abc", App: "shop"}), netip.MustParsePrefix("203.0.113.9/32")); n != 3 {
		t.Fatalf("the home counted %d of 3 hops carrying a forged fill marker", n)
	}
}

// publishGen lands betty's edges file as farScene.publish does, under gen:
// a far edge holding an older generation than the home's policy signs fills
// the home can no longer verify.
func (x *burstFar) publishGen(t *testing.T, gen string) {
	t.Helper()
	putJSON(t, x.s.m.s, "control/edges/betty.json", fmt.Sprintf(
		`{"v":1,"box":"betty","eip":%q,"hosts":{%q:{"role":"home","account":"abc","app":"shop",`+
			`"assets":{"paths":["/assets/"],"gen":%q,"at":%d,"primary":%q}}}}`,
		x.s.eip, laHost, gen, time.Now().Unix(), laHost))
	refreshHomeMap(t, x.s.m)
}

// A genuine fill the home rejects for stale metadata goes on there as an
// ordinary hop, unacknowledged: the home counts it, the far edge does not,
// so it still counts once.
func TestBurstStaleFillCountedOnceAtTheHome(t *testing.T) {
	x := newBurstFar(t, missingAsset)
	x.publishGen(t, "stale-gen")
	const n = 5
	for i := 0; i < n; i++ {
		if w := x.s.get(t, fmt.Sprintf("/assets/gone-%d.js", i)); w.Code != 404 {
			t.Fatalf("stale fill %d: %d", i, w.Code)
		}
	}
	x.waitHome(t, n)
	if far, home := burstNotes(x.s.e.burst), burstNotes(x.home.e.burst); far != 0 || home != n {
		t.Fatalf("stale fills: far %d, home %d; want 0 and %d", far, home, n)
	}
}

// demoteBurstRule sets the burst rule's catalogue mode back to watch for the
// test, as it was before the promotion (#491): in the default mode the burst
// rule then only records.
func demoteBurstRule(t *testing.T) {
	t.Helper()
	mode := edgeguard.BurstRule.Mode
	edgeguard.BurstRule.Mode = edgeguard.ModeWatch
	t.Cleanup(func() { edgeguard.BurstRule.Mode = mode })
}

// Fix round 1, finding 2: a static site's own file is never refused by the
// cool-down, hard tier included; whatever the hard tier itself decides
// stands. The same path missing from the site is refused.
func TestBurstNeverRefusesAnExistingStaticHardFile(t *testing.T) {
	withEnv := map[string]string{"index.html": "home", ".env": "SECRET=1"}
	without := map[string]string{"index.html": "home"}

	t.Run("block mode", func(t *testing.T) {
		// The hard tier blocks /.env whether or not the site has it, and a
		// block is never replaced: the hard block page, never a burst 429.
		for _, files := range []map[string]string{withEnv, without} {
			g := newBurstStaticRig(t, "block", files)
			g.trip(t, burstHost)
			w := g.get(burstHost, "/.env")
			if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || strings.Contains(w.Body.String(), "SECRET") {
				t.Fatalf("%d %q; want the hard block page", w.Code, w.Body.String())
			}
			if m := g.lastMatch(t, "/.env"); m.Kind != reqrec.KindBlock || m.RuleID != "hard.secrets.env" {
				t.Fatalf("match %+v, want the hard block", m)
			}
		}
	})
	t.Run("default mode", func(t *testing.T) {
		// With the .env rule watching (as an app's own allow rule will make
		// it), a burst refusal still never takes a file the site has.
		env, ok := edgeguard.RuleByID("hard.secrets.env")
		if !ok {
			t.Fatal("no hard.secrets.env")
		}
		envMode := env.Mode
		env.Mode = edgeguard.ModeWatch
		t.Cleanup(func() { env.Mode = envMode })
		g := newBurstStaticRig(t, "", withEnv)
		g.trip(t, burstHost)
		if w := g.get(burstHost, "/.env"); w.Code != 200 || w.Body.String() != "SECRET=1" {
			t.Fatalf("existing /.env: %d %q; want the hard tier's watch to stand", w.Code, w.Body.String())
		}
		if m := g.lastMatch(t, "/.env"); m.Kind != reqrec.KindWatch || m.RuleID != "hard.secrets.env" {
			t.Fatalf("existing /.env: match %+v, want the hard watch", m)
		}

		g = newBurstStaticRig(t, "", without)
		until := g.trip(t, burstHost)
		g.wantRefused(t, g.get(burstHost, "/.env"), until)
		wantBurstMatch(t, g.lastMatch(t, "/.env"), reqrec.KindBlock, reqrec.CooldownFromThisApp, until)
	})
}

// Fix round 2: the fill carries the visitor's Sec-Fetch-Mode, so a browser's
// missing assets count nowhere even when the far edge's mirror is stale and
// the home, unable to verify the fill, serves it as an ordinary hop.
func TestBurstStaleBrowserFillCountedNowhere(t *testing.T) {
	x := newBurstFar(t, missingAsset)
	x.publishGen(t, "stale-gen")
	for i := 0; i < burstThreshold+5; i++ {
		w := x.s.get(t, fmt.Sprintf("/assets/missing-%d.js", i), "Sec-Fetch-Mode", "no-cors")
		if w.Code != 404 || w.Header().Get(assetAckHeader) != "" {
			t.Fatalf("browser asset %d: %d", i, w.Code)
		}
	}
	x.waitHome(t, burstThreshold+5)
	if far, home := burstNotes(x.s.e.burst), burstNotes(x.home.e.burst); far != 0 || home != 0 {
		t.Fatalf("browser misses through a stale far edge counted: far %d, home %d", far, home)
	}
	if fc, hc := x.s.e.burst.cooldownCount(), x.home.e.burst.cooldownCount(); fc != 0 || hc != 0 {
		t.Fatalf("cool-downs: far %d, home %d; want none", fc, hc)
	}
	// The control: the same requests without the header count at the home.
	for i := 0; i < 3; i++ {
		x.s.get(t, fmt.Sprintf("/assets/gone-%d.js", i))
	}
	x.waitHome(t, burstThreshold+5+3)
	if far, home := burstNotes(x.s.e.burst), burstNotes(x.home.e.burst); far != 0 || home != 3 {
		t.Fatalf("scanner misses through a stale far edge: far %d, home %d; want 0 and 3", far, home)
	}
}

// Review Focus 5 (probe-burst plan Task 5): the record-only switch flipped
// while a client is cooling. In block mode the cooling scanner's next
// catalogue request to that app reaches the app and is recorded, and so does
// a hard-tier path from anyone; another app on the platform still refuses
// the cooling client, since the switch is per app.
func TestRecordOnlyNeverRefuses(t *testing.T) {
	g := newBurstRig(t, "block")
	until := g.trip(t, burstHost)
	g.e.SetProtectionSwitches(recordOnlyFor("bdk/shop"))

	n := g.upstream.Load()
	w := g.get(burstHost, "/wp-login.php")
	if w.Code != 404 || w.Body.String() != "the app's own 404" || g.upstream.Load() != n+1 {
		t.Fatalf("record only: %d %q, upstream %d; want the app's answer", w.Code, w.Body.String(), g.upstream.Load()-n)
	}
	m := g.lastMatch(t, "/wp-login.php")
	wantBurstMatch(t, m, reqrec.KindWatch, reqrec.CooldownFromThisApp, until)
	if m.Ref != "" {
		t.Fatalf("record only: a code was minted for %+v", m)
	}

	// The hard tier, from the cooling scanner and from a client that is not
	// cooling: both reach the app, both are recorded.
	for _, from := range []string{"", "198.51.100.7:4000"} {
		r := httptest.NewRequest("GET", "http://"+burstHost+"/.env", nil)
		if from != "" {
			r.RemoteAddr = from
		}
		w := httptest.NewRecorder()
		n := g.upstream.Load()
		g.e.ServeHTTP(w, r)
		if w.Code != 404 || w.Body.String() != "the app's own 404" || g.upstream.Load() != n+1 {
			t.Fatalf("/.env from %q: %d %q; want the app's answer", from, w.Code, w.Body.String())
		}
		m := g.lastMatch(t, "/.env")
		if m.Kind != reqrec.KindWatch || m.Ref != "" {
			t.Fatalf("/.env from %q: match %+v, want recorded", from, m)
		}
		if from != "" && m.RuleID != "hard.secrets.env" {
			t.Fatalf("/.env from a client not cooling: match %+v, want the hard rule", m)
		}
	}

	// Another app still refuses the cooling client.
	g.wantRefused(t, g.get(burstOther, "/wp-login.php"), until)

	// Off again: the same request is refused.
	g.e.SetProtectionSwitches(nil)
	g.wantRefused(t, g.get(burstHost, "/wp-login.php"), until)
}

// R1-2: an edge that serves an app only through the far asset catch has no
// route for it, so the switch reaches it through AssetOwners: the owners the
// telemetry pass resolves beside the edge's routes. With the switch on, the
// far edge's own guard (block mode) lets a hard-tier asset path go on to the
// home rather than answering the block page; with it off the far edge
// refuses, as before.
func TestRecordOnlyReachesFarAssetEdge(t *testing.T) {
	x := newBurstFarIn(t, "block", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "the app's own 404")
	})
	// The home serves the app from its own route, as the pass resolves it
	// there; the far edge has no route for it, only the published asset
	// block.
	x.home.e.SetProtectionSwitches(recordOnlyFor("abc/shop"))
	if _, ok := x.s.e.lookupUpstream(laHost); ok {
		t.Fatal("the far edge has a route for the app")
	}

	// Off on the far edge: its own block page, and the home never sees it.
	w := x.s.get(t, "/assets/.env")
	if w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" || x.served.Load() != 0 {
		t.Fatalf("switch off: %d ref %q, home served %d; want the far edge's block page", w.Code, w.Header().Get("X-Carlos-Ref"), x.served.Load())
	}

	// What the pass does with the owners: the same key it builds for a route.
	owners := x.s.e.AssetOwners()
	on := map[string]ProtectionSwitches{}
	for _, rt := range owners {
		on[release.RouteAccount(rt)+"/"+rt.App] = ProtectionSwitches{RecordOnly: true}
	}
	if len(owners) != 1 || !on["abc/shop"].RecordOnly || owners[0].Host != laHost {
		t.Fatalf("asset owners %+v, want abc/shop for %s", owners, laHost)
	}
	x.s.e.SetProtectionSwitches(on)

	w = x.s.get(t, "/assets/.env")
	x.waitHome(t, 1)
	if w.Code != 404 || w.Header().Get("X-Carlos-Ref") != "" || !strings.Contains(w.Body.String(), "the app's own 404") {
		t.Fatalf("switch on: %d ref %q body %q; want the app's answer", w.Code, w.Header().Get("X-Carlos-Ref"), w.Body.String())
	}
	x.homeRec.mu.Lock()
	defer x.homeRec.mu.Unlock()
	var got []reqrec.Match
	for _, m := range x.homeRec.match {
		if m.Path == "/assets/.env" {
			got = append(got, m)
		}
	}
	if len(got) != 1 || got[0].Kind != reqrec.KindWatch || got[0].RuleID != "hard.secrets.env" || got[0].Ref != "" {
		t.Fatalf("home matches %+v, want one recorded hard.secrets.env", got)
	}
}
