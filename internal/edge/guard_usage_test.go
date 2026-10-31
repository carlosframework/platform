package edge

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/tunnelclient"
	"github.com/carlosframework/platform/internal/usage"
)

// Protection counts in the usage meter (console Protection tab, plan Task
// 2), through real edges serving the embedded catalogue. Each scenario below
// is one request; it returns what the box's recorder filed for it and what
// its meter counted, so every test can check that the counts follow the
// records, and TestGuardUsageCountsFollowRecords checks it for all of them.

const guHost = "shop.example.com"

// guardUsage is one request's outcome on the box that answered it: the
// Match records filed for it (recorded false when records were off) and the
// meter's flush.
type guardUsage struct {
	w        *httptest.ResponseRecorder
	recorded bool
	matches  []reqrec.Match
	flush    usage.EdgeFlush
}

// guardUsageEdge is a real Edge, built by New so CARLOS_EDGE_PROTECT is read
// as on a box, over one instance route for guHost owned by bdk/shop, with a
// usage meter and, when records is set, a recorder.
func guardUsageEdge(t *testing.T, protect string, records bool) (*Edge, *UsageMeter, *memRecorder) {
	t.Helper()
	t.Setenv("CARLOS_EDGE_PROTECT", protect)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "the app's own 404")
	}))
	t.Cleanup(backend.Close)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: guHost, Kind: "instance", Addr: backend.Listener.Addr().String(),
		Status: "ready", Account: "bdk", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, &fakeActivator{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	m := NewUsageMeter()
	e.EnableUsage(m)
	var rec *memRecorder
	if records {
		rec = &memRecorder{}
		e.EnableRequestRecords(rec)
	}
	return e, m, rec
}

// localGuardUsage serves GET path on guardUsageEdge, delivered by a tunnel
// when tunnel is set.
func localGuardUsage(t *testing.T, protect string, records, tunnel bool, path string) guardUsage {
	t.Helper()
	e, m, rec := guardUsageEdge(t, protect, records)
	var h http.Handler = e
	if tunnel {
		h = tunnelclient.Mark(e)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://"+guHost+path, nil))
	g := guardUsage{w: w, flush: m.Drain(), recorded: rec != nil}
	if rec != nil {
		g.matches = rec.match
	}
	return g
}

// farBlockGuardUsage is a probe on a declared asset path of a host homed on
// another box, answered by this far edge's block page.
func farBlockGuardUsage(t *testing.T) guardUsage {
	t.Helper()
	t.Setenv("CARLOS_EDGE_PROTECT", "block")
	s := newFarScene(t, assetOK(laBody))
	rec := &memRecorder{}
	s.e.EnableRequestRecords(rec)
	w := s.get(t, "/assets/.env")
	if w.Code != http.StatusNotFound || w.Header().Get("X-Carlos-Ref") == "" {
		t.Fatalf("far probe = %d ref %q, want the block page", w.Code, w.Header().Get("X-Carlos-Ref"))
	}
	if n := s.rec.get().n; n != 0 {
		t.Fatalf("the home saw %d request(s), want none", n)
	}
	return guardUsage{w: w, recorded: true, matches: rec.match, flush: s.meter.Drain()}
}

// farHitGuardUsage is a plain request for an asset the far edge already
// stored, answered from its store.
func farHitGuardUsage(t *testing.T) guardUsage {
	t.Helper()
	t.Setenv("CARLOS_EDGE_PROTECT", "")
	s := newFarScene(t, assetOK(laBody))
	wantCache(t, s.get(t, "/assets/app.js"), "miss")
	s.meter.Drain()
	rec := &memRecorder{}
	s.e.EnableRequestRecords(rec)
	w := s.get(t, "/assets/app.js")
	wantCache(t, w, "hit")
	return guardUsage{w: w, recorded: true, matches: rec.match, flush: s.meter.Drain()}
}

// farReachedHomeGuardUsage is a watched probe on a cold asset path: the far
// edge fills it from a real home edge, so the request reaches the home,
// which checks, records and counts it. far is the far edge's outcome, home
// the home's.
func farReachedHomeGuardUsage(t *testing.T) (far, home guardUsage) {
	t.Helper()
	t.Setenv("CARLOS_EDGE_PROTECT", "")
	homeMeter, homeRec := NewUsageMeter(), &memRecorder{}
	// homeDone is signalled once the home's ServeHTTP has returned, so its
	// observer defer has recorded and counted the fill. The far edge's
	// client can have the last byte before that, so the response alone is
	// no barrier.
	homeDone := make(chan struct{}, 1)
	s := newFarEdge(t, func(key []byte, m *homeMap) http.Handler {
		h := newLAScene(t, assetOK(laBody))
		hm := newHomeMap(m.s, "betty")
		refreshHomeMap(t, hm)
		h.e.homes.Store(hm)
		h.e.EnableUsage(homeMeter)
		h.e.EnableRequestRecords(homeRec)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() { homeDone <- struct{}{} }()
			h.e.ServeHTTP(w, r)
		})
	})
	farRec := &memRecorder{}
	s.e.EnableRequestRecords(farRec)
	w := s.get(t, "/assets/app.php")
	wantCache(t, w, "miss")
	select {
	case <-homeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the home to finish serving the fill")
	}
	far = guardUsage{w: w, recorded: true, matches: farRec.match, flush: s.meter.Drain()}
	home = guardUsage{recorded: true, matches: homeRec.match, flush: homeMeter.Drain()}
	return far, home
}

// oneDelta is the flush's only guard delta, which must be the one for key.
func oneDelta(t *testing.T, f usage.EdgeFlush, key string) usage.GuardDelta {
	t.Helper()
	if len(f.Guard) != 1 {
		t.Fatalf("guard = %+v, want one delta", f.Guard)
	}
	d, ok := f.Guard[key]
	if !ok {
		t.Fatalf("guard = %+v, want the delta under %q", f.Guard, key)
	}
	return d
}

// followsRecords checks one request's counts against its records: the Match
// records filed for it, burst rules aside, equal its watches and blocks.
func followsRecords(t *testing.T, name string, g guardUsage) {
	t.Helper()
	if !g.recorded {
		return
	}
	var filed, counted int64
	for _, m := range g.matches {
		if catalogueRule(t, m.RuleID).Mode != edgeguard.ModeBurst {
			filed++
		}
	}
	for _, d := range g.flush.Guard {
		counted += d.Watch + d.Block
	}
	if filed != counted {
		t.Fatalf("%s: %d match record(s) beyond burst rules, but %d counted caught (%+v)", name, filed, counted, g.flush.Guard)
	}
}

var guKey = usage.GuardKey(guHost, "bdk", "shop")

func TestGuardUsageCountsAProbe(t *testing.T) {
	g := localGuardUsage(t, "", true, false, "/wp-login.php")
	followsRecords(t, "probe", g)
	d := oneDelta(t, g.flush, guKey)
	if d.Checked != 1 || d.Watch != 1 || d.Block != 0 || !maps.Equal(d.Groups, map[string]int64{"probe/wordpress": 1}) {
		t.Fatalf("delta = %+v, want one watched probe/wordpress", d)
	}
	if row := g.flush.Rows[guHost]; row.Requests != 1 {
		t.Fatalf("row = %+v, want the request metered once as traffic", row)
	}
}

func TestGuardUsagePlainRequestCountsChecked(t *testing.T) {
	g := localGuardUsage(t, "", true, false, "/")
	followsRecords(t, "plain", g)
	d := oneDelta(t, g.flush, guKey)
	if d.Checked != 1 || d.Watch != 0 || d.Block != 0 || len(d.Groups) != 0 {
		t.Fatalf("delta = %+v, want checked only", d)
	}
}

func TestGuardUsageBurstRuleNotCaught(t *testing.T) {
	g := localGuardUsage(t, "", true, false, "/admin")
	if len(g.matches) != 1 || g.matches[0].RuleID != "probe.admin.admin" {
		t.Fatalf("matches %+v, want the burst rule recorded", g.matches)
	}
	followsRecords(t, "burst", g)
	d := oneDelta(t, g.flush, guKey)
	if d.Checked != 1 || d.Watch != 0 || d.Block != 0 || len(d.Groups) != 0 {
		t.Fatalf("delta = %+v, want checked and not caught", d)
	}
}

// The hub that forwarded a tunnel delivery checked it, recorded it and
// counted it; this box does none of the three.
func TestGuardUsageTunnelDeliveredNotCounted(t *testing.T) {
	g := localGuardUsage(t, "", true, true, "/wp-login.php")
	followsRecords(t, "tunnel", g)
	if len(g.flush.Guard) != 0 {
		t.Fatalf("guard = %+v, want nothing counted for a tunnel delivery", g.flush.Guard)
	}
}

// Counting does not depend on records: a box with no recorder still counts
// what its guard caught.
func TestGuardUsageCountsWithRecordsOff(t *testing.T) {
	g := localGuardUsage(t, "", false, false, "/wp-login.php")
	d := oneDelta(t, g.flush, guKey)
	if d.Checked != 1 || d.Watch != 1 || !maps.Equal(d.Groups, map[string]int64{"probe/wordpress": 1}) {
		t.Fatalf("delta = %+v, want the probe counted with records off", d)
	}
}

func TestGuardUsageModeOff(t *testing.T) {
	g := localGuardUsage(t, "off", true, false, "/wp-login.php")
	followsRecords(t, "off", g)
	if len(g.flush.Guard) != 0 {
		t.Fatalf("guard = %+v, want nothing counted with protection off", g.flush.Guard)
	}
	if row := g.flush.Rows[guHost]; row.Requests != 1 {
		t.Fatalf("row = %+v, want the request still metered as traffic", row)
	}
}

// R2 finding 1: the far edge's own block page is a check and a catch on the
// far edge, under the owner the home published.
func TestGuardUsageFarAssetBlockCounted(t *testing.T) {
	g := farBlockGuardUsage(t)
	followsRecords(t, "far block", g)
	d := oneDelta(t, g.flush, usage.GuardKey(laHost, "abc", "shop"))
	if d.Checked != 1 || d.Block != 1 || d.Watch != 0 || !maps.Equal(d.Groups, map[string]int64{"hard/secrets": 1}) {
		t.Fatalf("delta = %+v, want one block in hard/secrets", d)
	}
}

func TestGuardUsageFarAssetHitCounted(t *testing.T) {
	g := farHitGuardUsage(t)
	followsRecords(t, "far hit", g)
	d := oneDelta(t, g.flush, usage.GuardKey(laHost, "abc", "shop"))
	if d.Checked != 1 || d.Watch != 0 || d.Block != 0 {
		t.Fatalf("delta = %+v, want checked only", d)
	}
}

// A fill that reached the home is the home's to check, record and count,
// as for any backhauled request; the far edge counts nothing for it.
func TestGuardUsageFarAssetReachedHomeNotCountedHere(t *testing.T) {
	far, home := farReachedHomeGuardUsage(t)
	followsRecords(t, "far edge, fill reached the home", far)
	followsRecords(t, "home, fill", home)
	if len(far.flush.Guard) != 0 {
		t.Fatalf("far guard = %+v, want nothing counted on the far edge", far.flush.Guard)
	}
	d := oneDelta(t, home.flush, usage.GuardKey(laHost, "abc", "shop"))
	if d.Checked != 1 || d.Watch != 1 || !maps.Equal(d.Groups, map[string]int64{"probe/php": 1}) {
		t.Fatalf("home delta = %+v, want the home to count the probe once", d)
	}
}

// Review Focus 1: a probe backhauled over a verified hop is checked by one
// box, the home, so the two edges together count it once.
func TestGuardUsageHopCountsOnce(t *testing.T) {
	t.Setenv("CARLOS_EDGE_PROTECT", "")
	s := newBackhaulScene(t)
	s.converge(t)
	home, sender := NewUsageMeter(), NewUsageMeter()
	s.a.edge.EnableUsage(home)
	s.b.edge.EnableUsage(sender)

	resp, _ := s.get(t, s.b, "https://"+e2eHomedHost+"/wp-login.php", nil, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want the home app's 200", resp.StatusCode)
	}
	// The client's last byte is no barrier for the servers' own defers,
	// where the meters count: wait until every request each edge took has
	// returned from ServeHTTP.
	laWaitFor(t, "both edges to finish serving", func() bool {
		return s.a.served.Load() == s.a.calls.Load() && s.b.served.Load() == s.b.calls.Load()
	})
	var checked, caught int64
	for _, f := range []usage.EdgeFlush{home.Drain(), sender.Drain()} {
		for _, d := range f.Guard {
			checked += d.Checked
			caught += d.Watch + d.Block
		}
	}
	if checked != 1 || caught != 1 {
		t.Fatalf("checked %d, caught %d across both edges, want 1 and 1", checked, caught)
	}
}

// Counts follow records: for every request above that runs with a
// recorder, the Match records filed for it, burst rules aside, equal its
// watches and blocks, on the box that answered it.
func TestGuardUsageCountsFollowRecords(t *testing.T) {
	type scenario func(t *testing.T) []guardUsage
	local := func(protect string, tunnel bool, path string) scenario {
		return func(t *testing.T) []guardUsage {
			return []guardUsage{localGuardUsage(t, protect, true, tunnel, path)}
		}
	}
	for _, tc := range []struct {
		name string
		run  scenario
	}{
		{"probe", local("", false, "/wp-login.php")},
		{"plain", local("", false, "/")},
		{"burst", local("", false, "/admin")},
		{"burst in block mode", local("block", false, "/admin")},
		{"block", local("block", false, "/.git/config")},
		{"watch mode", local("watch", false, "/.env")},
		{"tunnel", local("", true, "/wp-login.php")},
		{"off", local("off", false, "/wp-login.php")},
		{"far block", func(t *testing.T) []guardUsage { return []guardUsage{farBlockGuardUsage(t)} }},
		{"far hit", func(t *testing.T) []guardUsage { return []guardUsage{farHitGuardUsage(t)} }},
		{"far fill reached the home", func(t *testing.T) []guardUsage {
			far, home := farReachedHomeGuardUsage(t)
			return []guardUsage{far, home}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, g := range tc.run(t) {
				followsRecords(t, tc.name, g)
			}
		})
	}
}
