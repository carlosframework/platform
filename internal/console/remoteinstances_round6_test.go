package console

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/status"
)

// Astra round 6, P1 #1: remote rows took no metrics. Since
// remote-instance-metrics they take only samples their box tagged with the
// record's tenant, so this is now the untagged case (a box built before
// tagging): every box that could hold a sample of the remote host's unit
// has a fresh, untagged one (its own box, the console's box, a third box),
// and its own box's rollout says it is asleep. No remote row on any page,
// nor `carlos instances list`, may carry a reading, a graph or a Running
// word drawn from a sample. The local row on the console's box keeps its
// readings.
func TestRemoteRowsNeverCarrySamples(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	unit := "carlos-exec@" + remoteHost
	for _, box := range []string{status.Label("box-b"), "box-console", status.Label("box-c")} {
		sweep(t, tb.fx.rel, box, map[string]metrics.UnitSample{
			unit:                       {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
			"carlos-exec@" + localHost: {CPUFrac: p(0.12), MemBytes: pi64(5 << 20)},
		})
	}
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096) // asleep
	tb.fx.srv.boxReports.expire()
	tb.fx.srv.metricsCache = metricsCache{}

	views, err := tb.fx.srv.assembleApps(context.Background(), tb.sqid, []string{"shop"})
	if err != nil {
		t.Fatal(err)
	}
	remote := map[string]bool{}
	for _, rt := range views[0].Routes {
		if rt.remote {
			remote[rt.Host] = true
		}
	}
	if !remote[remoteHost] || remote[localHost] {
		t.Fatalf("fixture: remote rows = %v", remote)
	}
	local := false
	for _, m := range tb.fx.srv.appResourceMetrics(context.Background(), &views[0], tb.account(t)) {
		// Since remote-instance-metrics a remote row has a metrics row, but
		// an untagged sample is never its reading.
		if remote[m.Host] && (m.Reporting() || m.CPUFrac != nil || m.MemBytes != nil || m.SparkCPU != "") {
			t.Fatalf("a remote row carries an untagged reading: %+v", m)
		}
		if m.Host == localHost && m.Reporting() && m.CPUFrac != nil {
			local = true
		}
	}
	if !local {
		t.Fatal("the local row lost its readings")
	}

	for _, path := range []string{"/apps/shop", "/apps/shop/instances", "/apps/shop/instances/" + remoteHost} {
		body := tb.page(t, path)
		for _, bad := range []string{"66%", "7.0 MB", "27%", "3.0 MB"} {
			if strings.Contains(body, bad) {
				t.Fatalf("%s shows a remote reading %q:\n%s", path, bad, body)
			}
		}
	}
	if row := instanceRow(t, tb.page(t, "/apps/shop/instances"), remoteHost); strings.Contains(row, "Running") || strings.Contains(row, "<polyline") {
		t.Fatalf("a sample made the remote row Running or drew its graph: %s", row)
	}
	if ov := tb.page(t, "/apps/shop"); !strings.Contains(overviewFact(t, ov, stateCopy["fact.memory"]), "<small>1 copy</small>") {
		t.Fatalf("overview lost the local row's reading:\n%s", ov)
	}
	// Two records, and only the local one is Running from its sample.
	if code, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); code != http.StatusOK ||
		strings.Count(out, `"health":"Running"`) != 1 {
		t.Fatalf("instances list = %d %s", code, out)
	}
}

// Astra round 6, P2 #3: a page view's record read, slot reads included, is
// held for the minute and no longer. Here the host's lifetime ends without
// its record changing: within the minute the row is still the held read's,
// and after it the next page view judges afresh and drops the row.
func TestHeldRecordReadExpiresAfterTheMinute(t *testing.T) {
	ltClock := useLifetimesClock(t)
	tb := newTwoBoxes(t)
	turnLifetimesOn(t, tb.fx.srv, ltClock)
	tb.setUp(t, false)
	clock := time.Now()
	tb.fx.srv.boxReports.now = func() time.Time { return clock }
	if run := tb.page(t, "/apps/shop/instances"); !strings.Contains(run, remoteHost) {
		t.Fatalf("fixture: the remote row is missing:\n%s", run)
	}
	ctx := context.Background()
	slot, slotETag, err := provision.ReadHostIncarnation(ctx, tb.fx.rel, remoteHost)
	if err != nil || slot == nil {
		t.Fatalf("fixture: slot %+v %v", slot, err)
	}
	slot.State = provision.SlotRetired
	if _, err := provision.WriteHostIncarnation(ctx, tb.fx.rel, remoteHost, *slot, slotETag); err != nil {
		t.Fatal(err)
	}
	if run := tb.page(t, "/apps/shop/instances"); !strings.Contains(run, remoteHost) {
		t.Fatalf("within the minute the page read records again:\n%s", run)
	}
	clock = clock.Add(boxReportTTL + time.Second)
	if run := tb.page(t, "/apps/shop/instances"); strings.Contains(run, remoteHost) {
		t.Fatalf("after the minute a retired lifetime still shows:\n%s", run)
	}
}
