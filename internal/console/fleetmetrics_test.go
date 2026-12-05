package console

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// fleetTenancyFixture is tenancyFixture plus one fleet, "prod", owned by
// cdef, whose box "box-a" publishes under fleets/prod/ the way every
// door-backed fleet box does (internal/host resolveStatusPrefix). The box
// samples four units:
//
//   - cdef's own instance, tagged cdef/widgets: cdef's;
//   - an instance tagged with ANOTHER account (fx.sqid/kass): a fleet box is
//     its owner's hardware and writes whatever tags it likes under its own
//     prefix, so a tag naming someone else proves nothing and the row is
//     unattributed;
//   - an untagged instance on a host in cdef's namespace: cdef's, by the
//     namespace rule, since cdef owns the fleet too;
//   - carlos-edge.service: the box's own overhead, charged to the fleet's
//     owner rather than the platform's ops account, since the box is theirs.
//
// The fleet box is named box-a, and the root gets a box-a too, so a sweep
// that keyed anything by label alone would mix the two.
func fleetTenancyFixture(t *testing.T, fx *consoleFixture) {
	t.Helper()
	tenancyFixture(t, fx)
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.CreateFleet(registry.Fleet{Name: "prod", Account: "cdef", Bucket: "prod-bucket"}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Minute)
	earlier := at.Add(-2 * time.Minute)
	lo, hi := 0.10, 0.30
	small, big := int64(100<<20), int64(300<<20)
	theirs := activator.ExecName("widgets.cdef.oncarlos.test")
	spoof := activator.ExecName("kass." + fx.sqid + ".oncarlos.test")
	untagged := activator.ExecName("other.cdef.oncarlos.test")
	sample := func(when time.Time, cpu *float64, mem *int64) metrics.Sample {
		return metrics.Sample{At: when, Units: map[string]metrics.UnitSample{
			theirs:                {CPUFrac: cpu, MemBytes: mem, Owner: &metrics.Owner{Account: "cdef", App: "widgets"}},
			spoof:                 {CPUFrac: &lo, Owner: &metrics.Owner{Account: fx.sqid, App: "kass"}},
			untagged:              {CPUFrac: &lo},
			"carlos-edge.service": {CPUFrac: &lo},
		}}
	}
	fleetStore := release.NewPrefixStore(fx.rel, "fleets/prod/")
	if err := metrics.WriteRaw(ctx, fleetStore, metrics.RawChunk{
		V: 1, Box: "box-a", Hour: metrics.HourOf(at),
		Samples: []metrics.Sample{sample(earlier, &hi, &big), sample(at, &lo, &small)},
	}); err != nil {
		t.Fatal(err)
	}
	if earlier.Hour() != at.Hour() {
		// The two samples straddle an hour: put the earlier one in its own
		// chunk, as the box would have.
		if err := metrics.WriteRaw(ctx, fleetStore, metrics.RawChunk{
			V: 1, Box: "box-a", Hour: metrics.HourOf(earlier),
			Samples: []metrics.Sample{sample(earlier, &hi, &big)},
		}); err != nil {
			t.Fatal(err)
		}
		if err := metrics.WriteRaw(ctx, fleetStore, metrics.RawChunk{
			V: 1, Box: "box-a", Hour: metrics.HourOf(at),
			Samples: []metrics.Sample{sample(at, &lo, &small)},
		}); err != nil {
			t.Fatal(err)
		}
	}
	// A root box with the fleet box's label.
	if err := metrics.WriteRaw(ctx, fx.rel, metrics.RawChunk{
		V: 1, Box: "box-a", Hour: metrics.HourOf(at),
		Samples: []metrics.Sample{{At: at, Units: map[string]metrics.UnitSample{"console.service": {}}}},
	}); err != nil {
		t.Fatal(err)
	}
}

func statusRowsByFleetUnit(rows []apiStatusInstance) map[[3]string]apiStatusInstance {
	out := map[[3]string]apiStatusInstance{}
	for _, r := range rows {
		out[[3]string{r.Fleet, r.Box, r.Unit}] = r
	}
	return out
}

// TestAPIStatusInstancesIncludesFleetBoxes is #1716: a fleet box's readings
// are in the listing, tagged with their fleet and box (the copy), and owned
// by an account only when that account owns the fleet.
func TestAPIStatusInstancesIncludesFleetBoxes(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)

	rows := statusInstanceRows(t, fx, token, "")
	by := statusRowsByFleetUnit(rows)
	// tenancyFixture's three root rows, the root box-a's one, and the fleet
	// box's four.
	if len(rows) != 8 || len(by) != 8 {
		t.Fatalf("rows = %d %+v, want 8", len(rows), rows)
	}

	theirs := by[[3]string{"prod", "box-a", activator.ExecName("widgets.cdef.oncarlos.test")}]
	if theirs.Account != "cdef" || theirs.App != "widgets" || theirs.Host != "widgets.cdef.oncarlos.test" || theirs.Platform || theirs.Unattributed {
		t.Errorf("fleet tenant row = %+v, want cdef's widgets on fleet prod", theirs)
	}
	if theirs.CPU == nil || *theirs.CPU != 0.10 || theirs.Mem == nil || *theirs.Mem != 100<<20 {
		t.Errorf("fleet tenant row readings = %+v, want the latest sample's", theirs)
	}

	spoof := by[[3]string{"prod", "box-a", activator.ExecName("kass." + fx.sqid + ".oncarlos.test")}]
	if !spoof.Unattributed || spoof.Account != "" || spoof.App != "" || spoof.Host != "kass."+fx.sqid+".oncarlos.test" {
		t.Errorf("row tagged with an account that does not own the fleet = %+v, want unattributed", spoof)
	}

	untagged := by[[3]string{"prod", "box-a", activator.ExecName("other.cdef.oncarlos.test")}]
	if untagged.Account != "cdef" || untagged.Unattributed || untagged.Platform {
		t.Errorf("untagged row in the fleet owner's namespace = %+v, want cdef's", untagged)
	}

	edge := by[[3]string{"prod", "box-a", "carlos-edge.service"}]
	if !edge.Platform || edge.Account != "cdef" {
		t.Errorf("fleet box overhead = %+v, want platform overhead on cdef's box", edge)
	}

	root := by[[3]string{"", "box-a", "console.service"}]
	if !root.Platform || root.Account != release.OpsAccount {
		t.Errorf("root box-a = %+v, want the root box's own row, apart from the fleet's", root)
	}
	if _, mixed := by[[3]string{"", "box-a", "carlos-edge.service"}]; mixed {
		t.Error("a fleet box's unit was listed under the root box with its label")
	}
}

// TestAPIStatusInstancesFleetAccountFilter: --account narrows fleet rows by
// the same rule as root rows, and a spoofed tag does not let a row reach
// the account it names.
func TestAPIStatusInstancesFleetAccountFilter(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-filter")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)

	cdef := statusRowsByFleetUnit(statusInstanceRows(t, fx, token, "?account=cdef"))
	// The root theirs row, and the fleet's tenant, untagged and edge rows.
	if len(cdef) != 4 {
		t.Fatalf("?account=cdef = %d rows %+v, want 4", len(cdef), cdef)
	}
	for k, r := range statusRowsByFleetUnit(statusInstanceRows(t, fx, token, "?account="+fx.sqid)) {
		if k[0] != "" {
			t.Errorf("?account=%s includes fleet row %+v; the fleet is cdef's", fx.sqid, r)
		}
	}
}

// TestAPIStatusInstancesWindowStats: each row carries its 48h mean and peak,
// from the samples tagged as its latest is (the fixture's first sample is
// the high one).
func TestAPIStatusInstancesWindowStats(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-stats")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)

	by := statusRowsByFleetUnit(statusInstanceRows(t, fx, token, ""))
	r := by[[3]string{"prod", "box-a", activator.ExecName("widgets.cdef.oncarlos.test")}]
	if r.CPUPeak == nil || !closeTo(*r.CPUPeak, 0.30) || r.CPUMean == nil || !closeTo(*r.CPUMean, 0.20) {
		t.Errorf("cpu mean/peak = %v/%v, want 0.20/0.30", deref(r.CPUMean), deref(r.CPUPeak))
	}
	if r.MemPeak == nil || *r.MemPeak != 300<<20 || r.MemMean == nil || *r.MemMean != 200<<20 {
		t.Errorf("mem mean/peak = %v/%v, want 200MiB/300MiB", r.MemMean, r.MemPeak)
	}
	// A unit with one CPU reading and no memory: mean = peak = that reading,
	// and no memory figures at all rather than zeros.
	plain := by[[3]string{"", "box-tenancy", activator.UnitName("theirs.cdef.oncarlos.test")}]
	if plain.CPUPeak == nil || !closeTo(*plain.CPUPeak, 0.25) || plain.MemPeak != nil || plain.MemMean != nil {
		t.Errorf("single-sample row = %+v, want cpu 0.25 and no memory figures", plain)
	}
}

// TestLoadMetricsLeavesFleetBoxesOut: the operator dashboard, alerts and the
// owner pages read LoadMetrics, which stays the platform root's boxes only,
// even after the fleet sweep has run.
func TestLoadMetricsLeavesFleetBoxesOut(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-dashboard")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)
	statusInstanceRows(t, fx, token, "")

	boxes, _, err := fx.srv.LoadMetrics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range boxes {
		for _, u := range b.Units {
			if u.Unit == "carlos-edge.service" {
				t.Errorf("LoadMetrics box %s carries the fleet box's unit %s", b.Box, u.Unit)
			}
		}
	}
}

func closeTo(a, b float64) bool { d := a - b; return d < 1e-6 && d > -1e-6 }

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// putInstanceDay writes one app's per-instance request counts for a day,
// the object a box's edge writes (usage.InstanceDayKey).
func putInstanceDay(t *testing.T, st release.Store, box, date, account, app string, requests map[string]int64) {
	t.Helper()
	key, err := usage.InstanceDayKey(box, date, account, app)
	if err != nil {
		t.Fatal(err)
	}
	day := usage.InstanceDay{V: 1, Box: box, Date: date, Account: account, App: app, Instances: map[string]usage.InstanceCount{}}
	for host, n := range requests {
		day.Instances[host] = usage.InstanceCount{Requests: n}
	}
	raw, err := json.Marshal(day)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(context.Background(), key, raw, ""); err != nil {
		t.Fatal(err)
	}
}

// TestAPIStatusInstancesRequestsPerHour: a tenant row carries its requests
// per hour, averaged since 00:00 UTC yesterday, from its box's instance
// usage days: a fleet box's under its fleet's prefix, a platform box's at
// the root. A row with no usage object has no figure rather than a zero.
func TestAPIStatusInstancesRequestsPerHour(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-rph")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	fleetStore := release.NewPrefixStore(fx.rel, "fleets/prod/")
	putInstanceDay(t, fleetStore, "box-a", yesterday, "cdef", "widgets", map[string]int64{"widgets.cdef.oncarlos.test": 2400})
	putInstanceDay(t, fleetStore, "box-a", today, "cdef", "widgets", map[string]int64{"widgets.cdef.oncarlos.test": 600})
	putInstanceDay(t, fx.rel, "box-tenancy", today, "cdef", "widgets", map[string]int64{"theirs.cdef.oncarlos.test": 300})

	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	hours := time.Since(start).Hours()
	by := statusRowsByFleetUnit(statusInstanceRows(t, fx, token, ""))

	fleetRow := by[[3]string{"prod", "box-a", activator.ExecName("widgets.cdef.oncarlos.test")}]
	if fleetRow.RequestsPerHour == nil || !within(*fleetRow.RequestsPerHour, 3000/hours, 0.01) {
		t.Errorf("fleet row requests/hour = %v, want about %.2f", deref(fleetRow.RequestsPerHour), 3000/hours)
	}
	rootRow := by[[3]string{"", "box-tenancy", activator.UnitName("theirs.cdef.oncarlos.test")}]
	if rootRow.RequestsPerHour == nil || !within(*rootRow.RequestsPerHour, 300/hours, 0.01) {
		t.Errorf("root row requests/hour = %v, want about %.2f", deref(rootRow.RequestsPerHour), 300/hours)
	}
	none := by[[3]string{"prod", "box-a", activator.ExecName("other.cdef.oncarlos.test")}]
	if none.RequestsPerHour != nil {
		t.Errorf("row with no usage object = %v, want no figure", *none.RequestsPerHour)
	}
}

func within(got, want, frac float64) bool {
	d := got - want
	if d < 0 {
		d = -d
	}
	return d <= want*frac
}
