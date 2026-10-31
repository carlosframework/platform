package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Regional custom-domain placements (#447): the names W1, W9 and W10 turn on.
// The claim, its account and app, and the two bound targets are the ones the
// writer-pinned goldens (internal/edgesfile/testdata/regional-box*.golden.json)
// were generated from.
const (
	rgApex   = "shop.example.com"
	rgStar   = "*.shop.example.com"
	rgUnder  = "alice.shop.example.com"
	rgTie    = "shop-ie.example.net"
	rgTuk    = "shop-uk.example.net"
	rgTother = "shop-api.example.net"
	// rgExactElsewhere is a distinct exact name under the regional star,
	// served by another box: never regional (§7.1).
	rgExactElsewhere = "bob.shop.example.com"
	rgAccount        = "abc"
	rgApp            = "shop"
)

// rgClaim is the regional claim: Wildcard and Catchall (fixed at creation,
// ruling 6), home bound to rgTie and uk to rgTuk.
func rgClaim() domains.Claim {
	return domains.Claim{
		Schema: 2, Host: rgApex, Account: rgAccount, App: rgApp, Route: rgTie,
		Wildcard: true, Catchall: true,
		CreatedAt: "2026-10-29T00:00:00Z", CreatedBy: "owner@example.com",
		Placements: []domains.Placement{
			{Region: "", Host: rgTie},
			{Region: "uk", Host: rgTuk},
		},
	}
}

// rgWriteClaim writes c through the production writer.
func rgWriteClaim(t *testing.T, s release.Store, c domains.Claim) {
	t.Helper()
	if changed, err := domains.SetClaimPlacements(context.Background(), s, c, nil, ""); err != nil || !changed {
		t.Fatalf("SetClaimPlacements: changed=%v err=%v", changed, err)
	}
}

// rgPass runs the domains pass for a box in region, as the agent's
// aliasPassReporting does, and returns its report.
func rgPass(t *testing.T, s release.Store, reg *registry.Registry, region string) domains.AliasReport {
	t.Helper()
	rep := domains.AliasReport{Region: region}
	if err := domains.ReconcileAliasesReport(context.Background(), s, reg, time.Now, map[string]bool{}, nil, &rep); err != nil {
		t.Fatalf("alias pass (region %q): %v", region, err)
	}
	return rep
}

// rgRows is the box's regional_domains rows by host.
func rgRows(t *testing.T, reg *registry.Registry) map[string]registry.RegionalDomain {
	t.Helper()
	rows, err := reg.ListRegional()
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]registry.RegionalDomain, len(rows))
	for _, r := range rows {
		out[r.Host] = r
	}
	return out
}

// rgUnreadableStore is the deployment bucket with one key's GET failing:
// the claim listed but unreadable (spec §7.2).
type rgUnreadableStore struct {
	release.Store
	failKey string
}

func (s rgUnreadableStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.failKey {
		return nil, "", errors.New("synthetic 403")
	}
	return s.Store.Get(ctx, key)
}

// rgBackend is a counting HTTP server on a unix socket: an instance's
// process. Every request it answers moves n; its body is its name.
type rgBackend struct {
	sock string
	n    atomic.Int64
}

func rgSocketBackend(t *testing.T, dir, name string) *rgBackend {
	t.Helper()
	b := &rgBackend{sock: filepath.Join(dir, name+".sock")}
	ln, err := net.Listen("unix", b.sock)
	if err != nil {
		t.Fatalf("listen unix %s: %v", b.sock, err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.n.Add(1)
		io.WriteString(w, name)
	})}}
	srv.Start()
	t.Cleanup(srv.Close)
	return b
}

// rgTCPCounter is a TCP listener on 127.0.0.1 that counts accepted
// connections and answers nothing: the backend of a hand route.
func rgTCPCounter(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	var n atomic.Int64
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			conn.Close()
		}
	}()
	return ln.Addr().String(), &n
}

// rgInstance is a bound target's route row: a ready, provisioned instance of
// the claim's account, served from a socket, in region.
func rgInstance(host, sock, app, region string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Socket: sock, Provisioned: true, Status: "ready",
		Account: rgAccount, App: app, Region: region}
}

// rgEvents counts the regional test hook's events (regionalObserve).
type rgEvents struct {
	mu sync.Mutex
	n  map[string]int
}

func armRegionalObserve(t *testing.T) *rgEvents {
	t.Helper()
	ev := &rgEvents{n: map[string]int{}}
	fn := func(event, host string) {
		ev.mu.Lock()
		ev.n[event]++
		ev.mu.Unlock()
	}
	regionalObserve.Store(&fn)
	t.Cleanup(func() { regionalObserve.Store(nil) })
	return ev
}

func (ev *rgEvents) snapshot() map[string]int {
	ev.mu.Lock()
	defer ev.mu.Unlock()
	out := make(map[string]int, len(ev.n))
	for k, v := range ev.n {
		out[k] = v
	}
	return out
}

// since is the events counted after before was taken.
func (ev *rgEvents) since(before map[string]int) map[string]int {
	out := map[string]int{}
	for k, v := range ev.snapshot() {
		if d := v - before[k]; d != 0 {
			out[k] = d
		}
	}
	return out
}

// rgGolden reads one box's hosts block from the writer-pinned golden, as
// host → entry JSON.
func rgGolden(t *testing.T, name string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "edgesfile", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var hosts map[string]json.RawMessage
	if err := json.Unmarshal(raw, &hosts); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(hosts))
	for h, entry := range hosts {
		var c bytes.Buffer
		if err := json.Compact(&c, entry); err != nil {
			t.Fatal(err)
		}
		out[h] = c.String()
	}
	return out
}

// rgLogBuffer is a log writer safe to read while the edge writes.
type rgLogBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *rgLogBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *rgLogBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// rgDo drives one request at one box through its client and reads the body.
func rgDo(t *testing.T, be *backhaulEdge, method, rawURL string, headers map[string]string, form url.Values) (*http.Response, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, rawURL, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c := *be.client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read %s: %v", rawURL, err)
	}
	return resp, string(b)
}

// TestRegionalNameNeverLeavesItsRegion is W1 (#447 spec §1, §13): a regional
// name is never served from, or backhauled to, another region, through
// production wiring: two real edges on one DirStore bucket, each with its own
// registry, the real domains pass with the box's region, the real Reload,
// home maps over the writer-pinned edges files, and real hop auth, all on
// 127.0.0.1 and unix sockets under the test's temp directory.
//
// Box A (annie) is the home region, named ie by the console, and runs Tie;
// box B (betty) is uk and runs Tuk. The claim shop.example.com is regional
// with a catch-all. Hooks count backhaulTo dials, far asset catches and the
// dial targets Home and ExactHome return; calls on each box count arrivals.
func TestRegionalNameNeverLeavesItsRegion(t *testing.T) {
	dir := shortSockDir(t)
	tie := rgSocketBackend(t, dir, "tie")
	tuk := rgSocketBackend(t, dir, "tuk")
	tother := rgSocketBackend(t, dir, "tother")
	bob := rgSocketBackend(t, dir, "bob")

	s := newBackhaulSceneWith(t, backhaulSceneExtra{
		homeRoutes: []registry.Route{
			rgInstance(rgTie, tie.sock, rgApp, ""),
			// Tother: a ready route of the same account on A, another app.
			rgInstance(rgTother, tother.sock, "api", ""),
			// An exact name under the regional star, another app's on A.
			rgInstance(rgExactElsewhere, bob.sock, "blog", ""),
		},
		farRoutes:   []registry.Route{rgInstance(rgTuk, tuk.sock, rgApp, "uk")},
		certs:       []string{rgApex, rgUnder, rgExactElsewhere},
		homeEntries: rgGolden(t, "regional-box.golden.json"),
		farEntries:  rgGolden(t, "regional-box-uk.golden.json"),
	})
	rgWriteClaim(t, s.seed, rgClaim())
	reload := func(t *testing.T, be *backhaulEdge) {
		t.Helper()
		if err := be.edge.Reload(); err != nil {
			t.Fatalf("Reload %s: %v", be.box, err)
		}
	}
	// Each box's own pass, with its own region, then its own Reload.
	passAndReload := func(t *testing.T, be *backhaulEdge, region string, st release.Store) domains.AliasReport {
		t.Helper()
		rep := rgPass(t, st, be.reg, region)
		reload(t, be)
		return rep
	}
	passAndReload(t, s.a, "", s.seed)
	passAndReload(t, s.b, "uk", s.seed)
	for _, c := range []struct {
		be     *backhaulEdge
		target string
	}{{s.a, rgTie}, {s.b, rgTuk}} {
		rows := rgRows(t, c.be.reg)
		if rows[rgApex].Target != c.target || rows[rgStar].Target != c.target {
			t.Fatalf("%s rows = %+v, want %s and %s bound to %s", c.be.box, rows, rgApex, rgStar, c.target)
		}
	}
	s.converge(t)
	ev := armRegionalObserve(t)

	type counts struct{ tie, tuk, tother, a, b int64 }
	now := func() counts {
		return counts{tie.n.Load(), tuk.n.Load(), tother.n.Load(), s.a.calls.Load(), s.b.calls.Load()}
	}
	// quiet asserts that nothing left a box since before: no dial, no far
	// catch, no dial target returned.
	quiet := func(t *testing.T, before map[string]int) {
		t.Helper()
		if got := ev.since(before); len(got) != 0 {
			t.Errorf("events %v, want no dial, fill or dial target", got)
		}
	}
	refused := func(t *testing.T, resp *http.Response, what string) {
		t.Helper()
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "2" {
			t.Errorf("%s: %d (Retry-After %q), want 503 with Retry-After: 2", what, resp.StatusCode, resp.Header.Get("Retry-After"))
		}
	}
	hop := func(host string) map[string]string {
		return map[string]string{hopHeader: "1", hopAuthHeader: signHop(s.key, host, time.Now())}
	}
	names := []string{rgApex, rgUnder}
	fresh := func(t *testing.T) *backhaulEdge {
		t.Helper()
		var from *net.TCPAddr
		if s.clientIP != "" {
			from = &net.TCPAddr{IP: net.ParseIP(s.clientIP)}
		}
		be := newBackhaulEdgeWith(t, s.bucket, "betty", s.ca, from, nil, nil)
		if err := be.mirror.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		refreshHomeMap(t, be.homes)
		return be
	}

	t.Run("a each box serves from its own region", func(t *testing.T) {
		for _, c := range []struct {
			be   *backhaulEdge
			want string
		}{{s.a, "tie"}, {s.b, "tuk"}} {
			before, evBefore := now(), ev.snapshot()
			for _, host := range names {
				for _, method := range []string{http.MethodGet, http.MethodPost} {
					var form url.Values
					if method == http.MethodPost {
						form = url.Values{"q": {"1"}}
					}
					resp, body := rgDo(t, c.be, method, "https://"+host+"/", nil, form)
					if resp.StatusCode != http.StatusOK || body != c.want {
						t.Errorf("%s %s at %s = %d %q, want 200 %q", method, host, c.be.box, resp.StatusCode, body, c.want)
					}
				}
			}
			after := now()
			moved := map[string]int64{"tie": after.tie - before.tie, "tuk": after.tuk - before.tuk}
			if moved[c.want] != 4 || after.tie-before.tie+after.tuk-before.tuk != 4 || after.tother != before.tother {
				t.Errorf("at %s: moved %+v (tother %d), want only %s, four times", c.be.box, moved, after.tother-before.tother, c.want)
			}
			if c.be == s.a && after.b != before.b || c.be == s.b && after.a != before.a {
				t.Errorf("at %s the other box was reached", c.be.box)
			}
			quiet(t, evBefore)
		}
	})

	t.Run("b far target not ready then removed", func(t *testing.T) {
		if err := s.b.reg.SetStatus(rgTuk, "moving"); err != nil {
			t.Fatal(err)
		}
		check := func(t *testing.T, what string) {
			t.Helper()
			before, evBefore := now(), ev.snapshot()
			for _, host := range names {
				resp, _ := rgDo(t, s.b, http.MethodGet, "https://"+host+"/", nil, nil)
				refused(t, resp, what+" "+host)
			}
			after := now()
			if after.tie != before.tie || after.tuk != before.tuk || after.a != before.a {
				t.Errorf("%s: moved %+v -> %+v, want no target or box reached", what, before, after)
			}
			quiet(t, evBefore)
		}
		// The Reload alone rechecks the kept row's target against the
		// routes it serves.
		reload(t, s.b)
		check(t, "not ready, before the pass")
		passAndReload(t, s.b, "uk", s.seed)
		if rows := rgRows(t, s.b.reg); rows[rgApex].Target != "" {
			t.Fatalf("rows = %+v, want no target", rows)
		}
		check(t, "not ready")
		if err := s.b.reg.Delete(rgTuk); err != nil {
			t.Fatal(err)
		}
		passAndReload(t, s.b, "uk", s.seed)
		check(t, "removed")
	})

	// An old-binary-shaped file for A, naming the regional apex and star as
	// dial-capable home rows.
	oldShape := map[string]string{rgApex: `{"role":"home"}`, rgStar: `{"role":"home"}`}
	t.Run("c old-binary map on B", func(t *testing.T) {
		s.publishHomeEdgesFile(t, oldShape)
		s.converge(t)
		if _, box, ok := s.b.homes.Home(rgApex); !ok || box != "annie" {
			t.Fatalf("precondition: B's map does not home %s on annie (%s %v)", rgApex, box, ok)
		}
		before, evBefore := now(), ev.snapshot()
		for _, host := range names {
			resp, _ := rgDo(t, s.b, http.MethodGet, "https://"+host+"/", nil, nil)
			refused(t, resp, host)
		}
		after := now()
		if after.a != before.a || after.tie != before.tie {
			t.Errorf("A reached from B: %+v -> %+v", before, after)
		}
		quiet(t, evBefore)
	})

	t.Run("d signed hop to A", func(t *testing.T) {
		before, evBefore := now(), ev.snapshot()
		for _, host := range names {
			resp, _ := rgDo(t, s.a, http.MethodGet, "https://"+host+"/", hop(host), nil)
			refused(t, resp, "hop "+host)
		}
		if after := now(); after.tie != before.tie || after.tother != before.tother {
			t.Errorf("a hop reached a target: %+v -> %+v", before, after)
		}
		quiet(t, evBefore)
	})

	t.Run("e restart with the claim unreadable, then a fresh box", func(t *testing.T) {
		unreadable := rgUnreadableStore{s.seed, domains.ClaimKey(rgApex)}
		if rep := rgPass(t, unreadable, s.b.reg, "uk"); rep.Complete {
			t.Error("a pass that could not read the claim reported complete")
		}
		if rows := rgRows(t, s.b.reg); len(rows) != 2 {
			t.Fatalf("rows after an unreadable pass = %+v, want both kept", rows)
		}
		s.b.restart(t)
		s.converge(t)
		before, evBefore := now(), ev.snapshot()
		for _, host := range names {
			resp, _ := rgDo(t, s.b, http.MethodGet, "https://"+host+"/", nil, nil)
			refused(t, resp, "restarted "+host)
		}
		if after := now(); after.a != before.a || after.tie != before.tie {
			t.Errorf("A reached from the restarted B: %+v -> %+v", before, after)
		}
		quiet(t, evBefore)

		// A fresh B, empty registry, with (c)'s map: it dials A, and A
		// refuses the hop.
		nb := fresh(t)
		before, evBefore = now(), ev.snapshot()
		for _, host := range names {
			resp, _ := rgDo(t, nb, http.MethodGet, "https://"+host+"/", nil, nil)
			refused(t, resp, "fresh "+host)
		}
		after := now()
		if after.tie != before.tie || after.tother != before.tother {
			t.Errorf("a fresh box's hop reached a target on A: %+v -> %+v", before, after)
		}
		if got := ev.since(evBefore); got["backhaul"] != 2 || after.a-before.a != 2 {
			t.Errorf("fresh box: events %v, A reached %d times, want two dials A refused", got, after.a-before.a)
		}
	})

	t.Run("f path row on the target", func(t *testing.T) {
		if err := s.a.reg.UpsertPath(registry.RoutePath{Host: rgTie, Prefix: "api", Target: rgTother}); err != nil {
			t.Fatal(err)
		}
		reload(t, s.a)
		// The direct assertion: no regional entry carries a path map, while
		// the target's own entry keeps its prefix.
		m := s.a.edge.current()
		for _, k := range []string{rgApex, rgStar} {
			if up := m[k]; up.regional != regionalServe || up.paths != nil {
				t.Errorf("%s entry: regional %d paths %v, want a serve entry with no path map", k, up.regional, up.paths)
			}
		}
		if got := m[rgTie].paths["api"]; got != rgTother {
			t.Errorf("%s paths = %v, want api -> %s", rgTie, m[rgTie].paths, rgTother)
		}

		before, evBefore := now(), ev.snapshot()
		resp, body := rgDo(t, s.a, http.MethodGet, "https://"+rgApex+"/api/x", nil, nil)
		if resp.StatusCode != http.StatusOK || body != "tie" {
			t.Errorf("GET %s/api/x = %d %q, want 200 tie", rgApex, resp.StatusCode, body)
		}
		if after := now(); after.tie-before.tie != 1 || after.tother != before.tother {
			t.Errorf("GET %s/api/x moved %+v -> %+v, want Tie only", rgApex, before, after)
		}
		quiet(t, evBefore)

		// A login POST re-resolves by next's path: it gets the regional entry
		// back (Tie's route, ungated, so a stray 404), billed to Tie.
		meter := NewUsageMeter()
		s.a.edge.EnableUsage(meter)
		before = now()
		resp, _ = rgDo(t, s.a, http.MethodPost, "https://"+rgApex+gate.LoginPath, nil, url.Values{"next": {"/api/x"}, "password": {"x"}})
		rows := meter.Drain().Rows
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("login POST = %d, want the ungated stray 404 of the regional entry", resp.StatusCode)
		}
		if _, ok := rows[rgTie]; !ok {
			t.Errorf("login POST metered %v, want %s", rows, rgTie)
		}
		if _, ok := rows[rgTother]; ok {
			t.Errorf("login POST resolved to %s: %v", rgTother, rows)
		}
		if after := now(); after.tie != before.tie || after.tother != before.tother {
			t.Errorf("login POST reached a target: %+v -> %+v", before, after)
		}
	})

	t.Run("g signed hop with a prefix", func(t *testing.T) {
		before, evBefore := now(), ev.snapshot()
		resp, _ := rgDo(t, s.a, http.MethodGet, "https://"+rgApex+"/api/x", hop(rgApex), nil)
		refused(t, resp, "hop "+rgApex+"/api/x")
		if after := now(); after.tie != before.tie || after.tother != before.tother {
			t.Errorf("a prefixed hop reached a target: %+v -> %+v", before, after)
		}
		quiet(t, evBefore)
	})

	t.Run("h fresh box with a covering old-binary star", func(t *testing.T) {
		s.publishHomeEdgesFile(t, map[string]string{"*.example.com": `{"role":"home"}`})
		nb := fresh(t)
		if _, box, ok := nb.homes.Home(rgApex); !ok || box != "annie" {
			t.Fatalf("precondition: the fresh map does not home %s on annie (%s %v)", rgApex, box, ok)
		}
		before, evBefore := now(), ev.snapshot()
		resp, _ := rgDo(t, nb, http.MethodGet, "https://"+rgApex+"/", nil, nil)
		refused(t, resp, "fresh "+rgApex)
		after := now()
		if after.tie != before.tie || after.tother != before.tother {
			t.Errorf("the hop reached a target on A: %+v -> %+v", before, after)
		}
		if got := ev.since(evBefore); got["backhaul"] != 1 || after.a-before.a != 1 {
			t.Errorf("events %v, A reached %d times, want one dial A refused", got, after.a-before.a)
		}
		s.publishHomeEdgesFile(t, rgGolden(t, "regional-box.golden.json"))
		s.converge(t)
	})

	t.Run("i a hand route at the regional keys", func(t *testing.T) {
		// Tuk back, the claim readable: B serves the name again.
		if err := s.b.reg.Upsert(rgInstance(rgTuk, tuk.sock, rgApp, "uk")); err != nil {
			t.Fatal(err)
		}
		passAndReload(t, s.b, "uk", s.seed)
		if resp, body := rgDo(t, s.b, http.MethodGet, "https://"+rgApex+"/", nil, nil); resp.StatusCode != http.StatusOK || body != "tuk" {
			t.Fatalf("precondition: B answers %d %q, want 200 tuk", resp.StatusCode, body)
		}

		logs := &rgLogBuffer{}
		log.SetOutput(logs)
		t.Cleanup(func() { log.SetOutput(io.Discard) })

		addr, accepts := rgTCPCounter(t)
		for _, h := range []string{rgStar, rgApex} {
			if err := s.b.reg.Upsert(registry.Route{Host: h, Kind: "service", Addr: addr, Status: "ready"}); err != nil {
				t.Fatal(err)
			}
		}
		// The pass still writes the rows over the routes, and every reload
		// denies both keys.
		passAndReload(t, s.b, "uk", s.seed)
		reload(t, s.b)
		reload(t, s.b)
		if rows := rgRows(t, s.b.reg); rows[rgApex].Target != rgTuk || rows[rgStar].Target != rgTuk {
			t.Fatalf("rows = %+v, want both bound to %s", rows, rgTuk)
		}

		before, evBefore := now(), ev.snapshot()
		for _, host := range names {
			resp, _ := rgDo(t, s.b, http.MethodGet, "https://"+host+"/", nil, nil)
			refused(t, resp, "hand route "+host)
		}
		after := now()
		if n := accepts.Load(); n != 0 {
			t.Errorf("the hand route's backend accepted %d connection(s), want none", n)
		}
		if after.tuk != before.tuk || after.a != before.a || after.tie != before.tie {
			t.Errorf("moved %+v -> %+v, want nothing reached", before, after)
		}
		quiet(t, evBefore)
		out := logs.String()
		for _, h := range []string{rgApex, rgStar} {
			line := fmt.Sprintf("route %s is not served: a regional domain holds that name", h)
			if n := strings.Count(out, line); n != 1 {
				t.Errorf("log names %s %d time(s), want once:\n%s", h, n, out)
			}
		}
	})

	// (§7.4) Another box's exact name beats a local regional star: the gate
	// lets a star match through when ExactHome names another box, and the
	// exact-home arm backhauls that distinct name, which is never regional.
	// B's star is a deny entry here (leg i's hand route), so this is the
	// exemption at its sharpest.
	t.Run("j another box's exact name under the regional star", func(t *testing.T) {
		entries := rgGolden(t, "regional-box.golden.json")
		entries[rgExactElsewhere] = `{"role":"home"}`
		s.publishHomeEdgesFile(t, entries)
		s.converge(t)
		if up := s.b.edge.current()[rgStar]; up.regional != regionalDeny {
			t.Fatalf("precondition: B's star is %d, want a deny entry", up.regional)
		}
		before, evBefore := now(), ev.snapshot()
		resp, body := rgDo(t, s.b, http.MethodGet, "https://"+rgExactElsewhere+"/", nil, nil)
		if resp.StatusCode != http.StatusOK || body != "bob" {
			t.Errorf("%s at B = %d %q, want 200 bob from A", rgExactElsewhere, resp.StatusCode, body)
		}
		after := now()
		if after.tuk != before.tuk || after.tie != before.tie || after.a-before.a != 1 {
			t.Errorf("moved %+v -> %+v, want one hop to A and no regional target reached", before, after)
		}
		if got := ev.since(evBefore); got["exact-home"] < 1 || got["backhaul"] != 1 {
			t.Errorf("events %v, want the exact-home arm's one dial", got)
		}
	})
}
