package console

// The overview's Running tile for instances on other boxes (Paul,
// 2026-10-26). An app whose every instance runs on another box takes no
// readings on the console's box (appResourceMetrics skips remote rows), so
// the metrics read is nil. That nil used to read as a failed sweep, and the
// tile said "?" and "no data right now" while the Running tab and
// `carlos instances list` said Running. The tile now counts a remote
// instance from the one box report remoteFacts accepts for it: awake is
// running, a hibernating one that is not awake is asleep. No remote metrics
// sample is read, and "?" stays for state nobody can vouch for.

import (
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

const asleepHost = "eu2.shop.example.com"

// runningTile is the overview's Running tile, value and detail.
func runningTile(t *testing.T, ov string) string {
	t.Helper()
	i := strings.Index(ov, "<h2>Running</h2>")
	if i < 0 {
		t.Fatalf("no Running tile:\n%s", ov)
	}
	j := strings.Index(ov[i:], "</a>")
	if j < 0 {
		t.Fatalf("Running tile not closed:\n%s", ov[i:])
	}
	return ov[i : i+j]
}

// TestRunningTileCountsInstancesOnOtherBoxes: two instances on box B, one
// awake and one asleep by B's rollout report, nothing on the console's box.
// Box C reports the asleep host as awake for another account, and that
// report is ignored.
func TestRunningTileCountsInstancesOnOtherBoxes(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.create(t, tb.token, tb.sqid, "shop", asleepHost, "uk", "")
	tb.reconcile(t, "v3")
	regA, err := registry.Open(tb.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if rt, err := regA.Get(asleepHost); err != nil || rt != nil {
		t.Fatalf("the console's box minted %s: %+v %v", asleepHost, rt, err)
	}
	// B samples both units: the tile must not need (or show) them.
	sweep(t, tb.fx.rel, status.Label("box-b"), map[string]metrics.UnitSample{
		"carlos-exec@" + remoteHost: {CPUFrac: p(0.27), MemBytes: pi64(3 << 20)},
	})
	report(t, tb.fx.rel, regA, "box-a", "ie", time.Now(), nil, 1024)
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), map[string]bool{remoteHost: true}, 4096)
	regC, err := registry.Open(t.TempDir() + "/registry-c.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { regC.Close() })
	if err := regC.Upsert(registry.Route{Host: asleepHost, Kind: "instance", App: "shop", Account: "rvl",
		Channel: "stable", Version: "v8", Provisioned: true, Status: "ready", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	report(t, tb.fx.rel, regC, "box-c", "uk", time.Now().Add(time.Second), map[string]bool{asleepHost: true}, 70<<20)

	ov := tb.page(t, "/apps/shop")
	tile := runningTile(t, ov)
	if !strings.Contains(tile, `<p class="tile-value">1 of 2</p>`) || !strings.Contains(tile, "copies reporting · 1 asleep") {
		t.Fatalf("Running tile for one awake and one asleep remote instance:\n%s", tile)
	}
	if strings.Contains(tile, "?") || strings.Contains(tile, "no data right now") {
		t.Fatalf("Running tile says it cannot tell:\n%s", tile)
	}
	// The verdict follows the tile: every instance accounted for.
	if strings.Contains(ov, "Can&#39;t tell right now") {
		t.Fatalf("overview says it can't tell with every remote state known:\n%s", ov)
	}
	// The samples are untagged (remote-instance-metrics): no remote reading.
	for _, bad := range []string{"27%", "3.0 MB", "v8", "70.0 MB"} {
		if strings.Contains(ov, bad) {
			t.Fatalf("overview shows %q, a remote reading or another account's report:\n%s", bad, ov)
		}
	}
	// The Database tile sums B's accepted sizes only: 4 KB each.
	if !strings.Contains(ov, "8.0 KB") {
		t.Fatalf("Database tile is not B's two sizes:\n%s", ov)
	}
	// The sweep was read (remote rows read it too since
	// remote-instance-metrics) and none of its samples is tagged with this
	// tenant: no readings, "no recent data", not a failed sweep.
	if i := strings.Index(ov, "<h2>Resources</h2>"); i < 0 || !strings.Contains(ov[i:], "— · —</p>\n    <p class=\"tile-detail\">no recent data</p>") {
		t.Fatalf("Resources tile changed:\n%s", ov)
	}
}

// TestRunningTileAwakeRemoteInstance: one remote instance, awake.
func TestRunningTileAwakeRemoteInstance(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	tile := runningTile(t, tb.page(t, "/apps/shop"))
	if !strings.Contains(tile, `<p class="tile-value">1 of 1</p>`) || !strings.Contains(tile, "copies reporting") || strings.Contains(tile, "asleep") {
		t.Fatalf("Running tile for one awake remote instance:\n%s", tile)
	}
}

// TestRunningTileOtherAccountsReportOnly: the only report naming the host
// says another account's. Its awake state is not this app's, so the tile
// cannot tell.
func TestRunningTileOtherAccountsReportOnly(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	if err := tb.regB.Upsert(registry.Route{Host: remoteHost, Kind: "instance", App: "shop", Account: "rvl",
		Channel: "stable", Version: "v8", Provisioned: true, Status: "ready", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), map[string]bool{remoteHost: true}, 4096)
	tile := runningTile(t, tb.page(t, "/apps/shop"))
	if !strings.Contains(tile, `<p class="tile-value">?</p>`) || !strings.Contains(tile, "no data right now") {
		t.Fatalf("Running tile with only another account's report:\n%s", tile)
	}
}

// TestOverviewRunningFromRemoteState pins assembleOverview: a nil metrics
// read with no instance on the console's box is not a failed sweep, and
// one with a local instance still is.
func TestOverviewRunningFromRemoteState(t *testing.T) {
	remote := []RouteView{
		{Host: "a.example.com", Account: "x", Kind: "instance", Hibernate: true, Status: "ready", Version: "v1", remote: true, box: "b", boxAwake: true},
		{Host: "b.example.com", Account: "x", Kind: "instance", Hibernate: true, Status: "ready", Version: "v1", remote: true, box: "b"},
		{Host: "c.example.com", Account: "x", Kind: "instance", Hibernate: true, remote: true, unknown: true},
	}
	st := assembleOverview(&AppView{Routes: remote[:2]}, "x", nil, nil, boxJoin{})
	if st.MetricsUnavailable || st.InstanceReporting != 1 || st.InstanceAsleep != 1 || st.InstanceCounted != 2 || !st.ResourcesUnavailable {
		t.Fatalf("remote only = %+v", st)
	}
	if st.Verdict != "ok" {
		t.Fatalf("remote only verdict = %q", st.VerdictLabel)
	}
	st = assembleOverview(&AppView{Routes: remote}, "x", nil, nil, boxJoin{})
	if st.MetricsUnavailable || st.InstanceCounted != 2 || st.InstanceUnknown != 1 || st.Verdict != "unknown" {
		t.Fatalf("remote with one unknown = %+v", st)
	}
	st = assembleOverview(&AppView{Routes: remote[2:]}, "x", nil, nil, boxJoin{})
	if st.MetricsUnavailable || st.InstanceCounted != 0 || st.InstanceUnknown != 1 {
		t.Fatalf("remote all unknown = %+v", st)
	}
	local := append([]RouteView{{Host: "l.example.com", Account: "x", Kind: "instance", Hibernate: true, Provisioned: true}}, remote[:2]...)
	if st = assembleOverview(&AppView{Routes: local}, "x", nil, nil, boxJoin{}); !st.MetricsUnavailable || !st.ResourcesUnavailable {
		t.Fatalf("a failed sweep with a local instance = %+v", st)
	}
	// Another account's rows count for nothing, local or remote.
	other := []RouteView{{Host: "o.example.com", Account: "y", Kind: "instance", Hibernate: true}, remote[0]}
	if st = assembleOverview(&AppView{Routes: other}, "x", nil, nil, boxJoin{}); st.MetricsUnavailable || st.InstanceTotal != 1 || st.InstanceReporting != 1 {
		t.Fatalf("another account's local row = %+v", st)
	}
}

// TestRunningTileSettingUpIsNotAsleep (Astra round 1, P2): a remote
// instance no box reports yet is "Setting up" on the Running tab. Its
// hibernate setting is not evidence of sleep: the tile cannot tell.
func TestRunningTileSettingUpIsNotAsleep(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	regA, err := registry.Open(tb.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	// A complete read of the box reports, none of which names the host.
	report(t, tb.fx.rel, regA, "box-a", "ie", time.Now(), nil, 1024)
	if row := instanceRow(t, tb.page(t, "/apps/shop/instances"), remoteHost); !strings.Contains(row, "Setting up") {
		t.Fatalf("Running row for an unminted remote instance = %s", row)
	}
	// For its first 15 minutes the Overview says only that it is on its way.
	if ov := tb.page(t, "/apps/shop"); !strings.Contains(ov, journeyCopy["rising"]) || strings.Contains(ov, "<h2>Running</h2>") {
		t.Fatal("a first release no box reports yet is not shown as on its way")
	}
	tb.fx.srv.opNow = func() time.Time { return time.Now().Add(16 * time.Minute) }
	tile := runningTile(t, tb.page(t, "/apps/shop"))
	if !strings.Contains(tile, `<p class="tile-value">?</p>`) || !strings.Contains(tile, "no data right now") || strings.Contains(tile, "asleep") {
		t.Fatalf("Running tile for an instance no box reports yet:\n%s", tile)
	}
	pending := RouteView{Host: "p.example.com", Account: "x", Kind: "instance", Hibernate: true, Status: "pending", remote: true}
	st := assembleOverview(&AppView{Routes: []RouteView{pending}}, "x", []InstanceMetrics{}, nil, boxJoin{})
	if st.InstanceAsleep != 0 || st.InstanceUnknown != 1 || st.InstanceCounted != 0 {
		t.Fatalf("a pending remote row = %+v", st)
	}
}
