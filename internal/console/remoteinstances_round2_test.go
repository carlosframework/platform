package console

// Round 2 review fixes (Astra, 02edd585): each test here failed against
// that tip.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// twoSamples writes box's chunk with an old sample of unit (another
// tenant's, before the current owner existed) and a current one.
func twoSamples(t *testing.T, rel release.Store, box, unit string, old, cur time.Time) {
	t.Helper()
	ctx := context.Background()
	// Separate hours keep each sample in its own chunk, as a real sweep would.
	for _, s := range []struct {
		at  time.Time
		cpu float64
		mem int64
	}{{old, 0.90, 64 << 20}, {cur, 0.27, 3 << 20}} {
		at := s.at.UTC()
		if err := metrics.WriteRaw(ctx, rel, metrics.RawChunk{V: 1, Box: box, Hour: metrics.HourOf(at),
			Samples: []metrics.Sample{{At: at, Units: map[string]metrics.UnitSample{unit: {CPUFrac: p(s.cpu), MemBytes: pi64(s.mem)}}}}}); err != nil {
			t.Fatal(err)
		}
	}
}

func points(spark string) int {
	if spark == "" {
		return 0
	}
	return len(strings.Fields(spark))
}

// P1, the same leak on the console's own box: an instance created now
// whose hostname another tenant's unit used earlier in the window. Its
// record's created_at bounds the local row's history too. (A hand route
// with no record has no such start and stays unbounded, as before.)
func TestLocalMetricsHistoryBoundedByRecord(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", localHost, "ie", "")
	tb.reconcile(t, "v3")
	twoSamples(t, tb.fx.rel, "box-console", "carlos-exec@"+localHost, time.Now().Add(-3*time.Hour), time.Now())
	views, err := tb.fx.srv.assembleApps(context.Background(), tb.sqid, []string{"shop"})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range tb.fx.srv.appResourceMetrics(context.Background(), &views[0], tb.account(t)) {
		if m.Host != localHost {
			continue
		}
		if n := points(m.SparkCPU); n != 1 || strings.Contains(m.SparkCPU, ",4.00") {
			t.Fatalf("local CPU graph carries samples from before the record (%d points): %q", n, m.SparkCPU)
		}
		return
	}
	t.Fatal("no metrics row for the local instance")
}

// P1: with no ownership start, no readings; a current sample older than the
// ownership start is not this owner's either.
func TestOwnerMetricsSinceRules(t *testing.T) {
	fx := newConsoleFixture(t)
	const host = "h.example.com"
	twoSamples(t, fx.rel, "box-x", "carlos-exec@"+host, time.Now().Add(-3*time.Hour), time.Now().Add(-90*time.Second))
	for name, since := range map[string]time.Time{"unknown start": {}, "start after the newest sample": time.Now().Add(-time.Minute)} {
		fx.srv.metricsCache = metricsCache{}
		am, err := fx.srv.ownerAppMetricsFrom(context.Background(), []string{host}, nil, map[string]time.Time{host: since}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(am) != 1 || am[0].Reporting() || am[0].SparkCPU != "" || am[0].SparkMem != "" {
			t.Fatalf("%s: metrics = %+v, want none", name, am)
		}
	}
}

// heldReport writes box B's report with one host's rollout entry shaped by
// edit.
func heldReport(t *testing.T, tb *twoBoxes, edit func(*status.HostRollout)) {
	t.Helper()
	routes, err := tb.regB.List()
	if err != nil {
		t.Fatal(err)
	}
	ro := &status.RolloutReport{Hosts: map[string]status.HostRollout{}}
	for _, rt := range routes {
		hr := status.HostRollout{Account: rt.Account, App: rt.App, Installed: rt.Version, Good: rt.Version}
		edit(&hr)
		ro.Hosts[rt.Host] = hr
	}
	b := status.CollectBox(routes, status.Probes{MachineID: "box-b", Region: "uk", Rollout: ro}, time.Now())
	if err := status.WriteBox(context.Background(), tb.fx.rel, b); err != nil {
		t.Fatal(err)
	}
}

// P2: a hibernating remote instance held down by a failed hold-mode build
// is not asleep and not all good.
func TestRemoteHeldDownIsUnhealthy(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	heldReport(t, tb, func(hr *status.HostRollout) {
		hr.Attempt, hr.AttemptBuild, hr.HeldBy, hr.Reason = status.AttemptDown, "v4", "v4", status.ReasonExit
	})
	row := instanceRow(t, tb.page(t, "/apps/shop/instances"), remoteHost)
	if !strings.Contains(row, ">Failed<") || strings.Contains(row, "Asleep") {
		t.Fatalf("Running row for a held-down remote instance = %s", row)
	}
	inst := tb.page(t, "/apps/shop/instances/"+remoteHost)
	if strings.Contains(inst, "wakes on the next request") || !strings.Contains(inst, "<dt>Health</dt><dd>Failed</dd>") {
		t.Fatalf("instance page for a held-down remote instance:\n%s", inst)
	}
	if ov := tb.page(t, "/apps/shop"); strings.Contains(ov, "shop is running") || !strings.Contains(ov, "shop isn&#39;t responding") || !strings.Contains(ov, stateCopy["lead.failed"]) {
		t.Fatalf("overview for a held-down remote instance:\n%s", ov)
	}
	if status, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); status != http.StatusOK || !strings.Contains(out, `"health":"Failed"`) {
		t.Fatalf("instances list = %d %s", status, out)
	}
}

// P2: a remote instance mid-start or mid-stop (transient) is not healthy
// sleep.
func TestRemoteTransientIsNotAsleep(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	heldReport(t, tb, func(hr *status.HostRollout) { hr.Transient = true })
	row := instanceRow(t, tb.page(t, "/apps/shop/instances"), remoteHost)
	if strings.Contains(row, "Asleep") || !strings.Contains(row, "Can&#39;t tell right now") {
		t.Fatalf("Running row for a transient remote instance = %s", row)
	}
	if ov := tb.page(t, "/apps/shop"); strings.Contains(ov, "All good") {
		t.Fatalf("overview calls a transient remote instance all good:\n%s", ov)
	}
	if status, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); status != http.StatusOK || strings.Contains(out, `"health":"Asleep"`) {
		t.Fatalf("instances list = %d %s", status, out)
	}
}

// Round 1 P2, completed: a static-only app whose remote state is unknown is
// neither "All good" nor "Served", and its account-home row can't tell.
func TestRemoteUnknownStaticIsNotServed(t *testing.T) {
	f := foldFleetReports(nil, false, time.Now())
	rv, dv := remoteRoute(provision.Record{Host: "s.example.com", App: "shop", Account: "a", Kind: "static"}, nil, factsOf(f, "a", "shop"), "a", DNSTargets{})
	view := &AppView{App: "shop", Routes: []RouteView{rv}, Domains: []DomainView{dv}}
	if st := assembleOverview(view, "a", []InstanceMetrics{}, nil, boxJoin{}); st.VerdictLabel != "Can't tell right now" || st.InstanceUnknown != 1 {
		t.Fatalf("static unknown overview = %q (unknown %d)", st.VerdictLabel, st.InstanceUnknown)
	}
	if row := summarize(*view, "a"); row.VerdictLabel != "Can't tell right now" {
		t.Fatalf("account home row = %q", row.VerdictLabel)
	}
}

// P1, `carlos instances list`: the box's newest sample of the hostname is
// from before this account's record existed (a previous tenant's process).
// It must not make this record Running.
func TestRemoteInstancesListIgnoresPreviousTenantSample(t *testing.T) {
	tb := newTwoBoxes(t)
	before := time.Now().Add(-30 * time.Second)
	sweepAt(t, tb.fx.rel, status.Label("box-b"), before, map[string]metrics.UnitSample{
		"carlos-exec@" + remoteHost: {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
	})
	time.Sleep(1100 * time.Millisecond) // created_at is whole seconds
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	if status, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); status != http.StatusOK || strings.Contains(out, `"health":"Running"`) {
		t.Fatalf("instances list = %d %s: a sample from before the record made it Running", status, out)
	}
}

// Codex round 2 (census review of d09ea830), P1: a provisioned local row
// whose record cannot be read has no known ownership start, so it shows no
// readings rather than the whole window.
func TestLocalMetricsUnknownStartHasNoReadings(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", localHost, "ie", "")
	tb.reconcile(t, "v3")
	sweepAt(t, tb.fx.rel, "box-console", time.Now(), map[string]metrics.UnitSample{"carlos-exec@" + localHost: {CPUFrac: p(0.5), MemBytes: pi64(1 << 20)}})
	tb.fx.srv.cfg.Releases = remoteFailingRecordStore{tb.fx.rel, "/instances/"}
	views, err := tb.fx.srv.assembleApps(context.Background(), tb.sqid, []string{"shop"})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range tb.fx.srv.appResourceMetrics(context.Background(), &views[0], tb.account(t)) {
		if m.Host == localHost && m.Reporting() {
			t.Fatalf("a provisioned local row with no readable record showed readings: %+v", m)
		}
	}
}

// listModHiding drops one key from ListMod: a record deleted between its
// read and the modification-time listing.
type listModHiding struct {
	*deletableStore
	hide string
}

func (s listModHiding) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	objs, err := s.deletableStore.ListMod(ctx, prefix)
	var out []release.KeyMod
	for _, o := range objs {
		if o.Key != s.hide {
			out = append(out, o)
		}
	}
	return out, err
}
