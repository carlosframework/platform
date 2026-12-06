package console

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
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
	streamFixture(t, fx)
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.CreateFleet(registry.Fleet{Name: "prod", Account: "cdef", Bucket: "prod-bucket"}); err != nil {
		t.Fatal(err)
	}
	addFleetBox(t, reg, "prod", "box-a")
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
	putRecordFor(t, fx, "cdef", "widgets", "widgets.cdef.oncarlos.test")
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

// TestAPIStatusInstancesSurvivesHostileFleetReadings: a fleet box is its
// owner's hardware and can publish any number JSON allows. A CPU reading
// past float32's range (infinite in the compact series), memory readings
// and request counts whose sums overflow int64: the listing still answers
// with every row, and every figure it gives is finite and non-negative
// where the reading was.
func TestAPIStatusInstancesSurvivesHostileFleetReadings(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-hostile")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	tenancyFixture(t, fx)
	streamFixture(t, fx)
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.CreateFleet(registry.Fleet{Name: "prod", Account: "cdef", Bucket: "prod-bucket"}); err != nil {
		t.Fatal(err)
	}
	addFleetBox(t, reg, "prod", "box-a")
	ctx := context.Background()
	// Inside one hour whatever the clock says: the strict decoder refuses a
	// chunk with a sample outside its hour.
	at := time.Now().UTC().Truncate(time.Hour).Add(10 * time.Second)
	huge, maxMem := 1e100, int64(math.MaxInt64)
	unit := activator.ExecName("widgets.cdef.oncarlos.test")
	var samples []metrics.Sample
	for i := 3; i >= 1; i-- {
		samples = append(samples, metrics.Sample{At: at.Add(-time.Duration(i) * time.Second), Units: map[string]metrics.UnitSample{
			unit: {CPUFrac: &huge, MemBytes: &maxMem, Owner: &metrics.Owner{Account: "cdef", App: "widgets"}},
		}})
	}
	fleetStore := release.NewPrefixStore(fx.rel, "fleets/prod/")
	if err := metrics.WriteRaw(ctx, fleetStore, metrics.RawChunk{V: 1, Box: "box-a", Hour: metrics.HourOf(at), Samples: samples}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	putRecordFor(t, fx, "cdef", "widgets", "widgets.cdef.oncarlos.test")
	putInstanceDay(t, fleetStore, "box-a", now.AddDate(0, 0, -1).Format("2006-01-02"), "cdef", "widgets", map[string]int64{"widgets.cdef.oncarlos.test": math.MaxInt64})
	putInstanceDay(t, fleetStore, "box-a", now.Format("2006-01-02"), "cdef", "widgets", map[string]int64{"widgets.cdef.oncarlos.test": math.MaxInt64})

	rows := statusInstanceRows(t, fx, token, "")
	by := statusRowsByFleetUnit(rows)
	if len(rows) != 4 {
		t.Fatalf("rows = %d %+v, want the three platform rows and the fleet's one", len(rows), rows)
	}
	r := by[[3]string{"prod", "box-a", unit}]
	for name, v := range map[string]*float64{"cpu_mean": r.CPUMean, "cpu_peak": r.CPUPeak, "requests_per_hour": r.RequestsPerHour} {
		if v != nil && (math.IsInf(*v, 0) || math.IsNaN(*v) || *v < 0) {
			t.Errorf("%s = %v, want a finite non-negative figure or none", name, *v)
		}
	}
	if r.MemMean == nil || *r.MemMean < 0 || r.MemPeak == nil || *r.MemPeak != math.MaxInt64 {
		t.Errorf("mem mean/peak = %v/%v, want a non-overflowed mean and the peak reading", r.MemMean, r.MemPeak)
	}
}

// addFleetBox registers an active box in a fleet, with a token hash of its
// own.
func addFleetBox(t *testing.T, reg consoleRegistry, fleet, label string) {
	t.Helper()
	h := fmt.Sprintf("%064x", len(fleet)*1000+len(label)*10+int(label[len(label)-1]))
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: fleet, Label: label, TokenHash: h, Status: "active", AddedAt: time.Now().UnixNano()}); err != nil {
		t.Fatal(err)
	}
}

// writeFleetChunk writes one sample of units for a fleet box.
func writeFleetChunk(t *testing.T, fx *consoleFixture, fleet, box string, units map[string]metrics.UnitSample) {
	t.Helper()
	at := time.Now().UTC().Add(-time.Minute)
	if err := metrics.WriteRaw(context.Background(), release.NewPrefixStore(fx.rel, "fleets/"+fleet+"/"), metrics.RawChunk{
		V: 1, Box: box, Hour: metrics.HourOf(at), Samples: []metrics.Sample{{At: at, Units: units}},
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAPIStatusInstancesSweepsOnlyRegisteredFleetBoxes (review round 1,
// P2-2): the boxes read are the fleet's active boxes in the registry, not
// whatever labels exist under its prefix. A fleet box can write under any
// label in its fleet's prefix, and a detached box's last readings are old.
func TestAPIStatusInstancesSweepsOnlyRegisteredFleetBoxes(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-registered")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	addFleetBox(t, reg, "prod", "box-gone")
	if err := reg.SetFleetBoxStatus("prod", "box-gone", "detached"); err != nil {
		t.Fatal(err)
	}
	cpu := 0.5
	writeFleetChunk(t, fx, "prod", "box-invented", map[string]metrics.UnitSample{"invented.service": {CPUFrac: &cpu}})
	writeFleetChunk(t, fx, "prod", "box-gone", map[string]metrics.UnitSample{"gone.service": {CPUFrac: &cpu}})

	for _, r := range statusInstanceRows(t, fx, token, "") {
		if r.Box == "box-invented" || r.Box == "box-gone" {
			t.Errorf("row %+v from a box that is not an active registered box of its fleet", r)
		}
	}
}

// TestAPIStatusInstancesOversizeFleetChunk (review round 1, P2-2): a chunk
// past the read cap is not read into memory; that box's hour is skipped and
// the fleet's other boxes are still listed.
func TestAPIStatusInstancesOversizeFleetChunk(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-oversize")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	addFleetBox(t, reg, "prod", "box-b")
	defer func(old int64) { fleetChunkReadCap = old }(fleetChunkReadCap)
	fleetChunkReadCap = 4 << 10
	units := map[string]metrics.UnitSample{}
	cpu := 0.1
	for i := 0; i < 200; i++ {
		units[fmt.Sprintf("filler-%03d.service", i)] = metrics.UnitSample{CPUFrac: &cpu}
	}
	writeFleetChunk(t, fx, "prod", "box-b", units)

	status, body := getBearer(t, fx.ts.URL+"/api/cli/status/instances", token)
	if status != http.StatusOK {
		t.Fatalf("status = %d %s", status, body)
	}
	var out struct {
		Instances    []apiStatusInstance `json:"instances"`
		FleetsUnread []string            `json:"fleets_unread"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	var boxA bool
	for _, r := range out.Instances {
		if r.Box == "box-b" {
			t.Errorf("row %+v read from a chunk past the cap", r)
		}
		boxA = boxA || (r.Fleet == "prod" && r.Box == "box-a")
	}
	if !boxA || len(out.FleetsUnread) != 0 {
		t.Errorf("box-a listed %v, unread %v: want the fleet's other box listed and nothing unread", boxA, out.FleetsUnread)
	}
}

// TestAPIStatusInstancesFleetUnitNameNotPrintable (review round 1, P2-3): a
// fleet box names its units, and a name with control bytes would draw rows
// of its own in the operator's terminal. It is listed unattributed, under
// a quoted form with no control bytes in it.
func TestAPIStatusInstancesFleetUnitNameNotPrintable(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-ctl")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)
	cpu := 0.2
	evil := "carlos-exec@x.cdef.oncarlos.test\n" + "prod\tbox-a\tforged\x1b[2J"
	evil = strings.NewReplacer(`\n`, "\n", `\t`, "\t", `\x1b`, "\x1b").Replace(evil)
	writeFleetChunk(t, fx, "prod", "box-a", map[string]metrics.UnitSample{evil: {CPUFrac: &cpu, Owner: &metrics.Owner{Account: "cdef", App: "widgets"}}})

	var found bool
	for _, r := range statusInstanceRows(t, fx, token, "") {
		for _, f := range []string{r.Unit, r.Host, r.Account, r.App} {
			if strings.ContainsAny(f, "\n\t\x1b") {
				t.Errorf("row %+v carries a control byte", r)
			}
		}
		if r.Fleet == "prod" && strings.Contains(r.Unit, "forged") {
			found = true
			if !r.Unattributed || r.Account != "" {
				t.Errorf("row %+v, want unattributed", r)
			}
		}
	}
	if !found {
		t.Error("the reading was dropped; want it listed, quoted")
	}
}

// fleetChunkSamples is n samples inside the current hour, each with the
// given number of units, the newest one minute ago or later in the hour.
func fleetChunkSamples(n, units int, shift time.Duration) (string, []metrics.Sample) {
	now := time.Now().UTC()
	hourStart := now.Truncate(time.Hour)
	cpu := 0.01
	out := make([]metrics.Sample, n)
	for i := range out {
		at := hourStart.Add(time.Duration(i) * time.Second).Add(shift)
		u := map[string]metrics.UnitSample{}
		for k := 0; k < units; k++ {
			u[fmt.Sprintf("u%04d.service", k)] = metrics.UnitSample{CPUFrac: &cpu}
		}
		out[i] = metrics.Sample{At: at, Units: u}
	}
	return metrics.HourOf(hourStart), out
}

// TestAPIStatusInstancesFleetChunkLimits is the guard test for the strict
// fleet-chunk decoder (#1716 stopping rule 2, Paul's option 1): a fleet
// chunk with more than 120 samples, a sample outside the chunk's hour, or
// a sample with more than 512 units reads as empty, and its box is
// reported; a chunk at exactly the limits is read.
func TestAPIStatusInstancesFleetChunkLimits(t *testing.T) {
	cases := []struct {
		name    string
		samples int
		units   int
		shift   time.Duration
		refused bool
	}{
		// Each limit at its edge on its own: both at once, indented as
		// WriteRaw writes it, is past fleetChunkReadCap, which is the other
		// ceiling (a real box's hour is about 100 KB).
		{"samples at the limit", 120, 1, 0, false},
		{"units at the limit", 1, 512, 0, false},
		{"too many samples", 121, 1, 0, true},
		{"too many units", 1, 513, 0, true},
		{"sample after its hour", 1, 1, time.Hour, true},
		{"sample before its hour", 1, 1, -time.Second, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-limits")
			if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
				t.Fatal(err)
			}
			fleetTenancyFixture(t, fx)
			reg, err := openRegistry(fx.regPath)
			if err != nil {
				t.Fatal(err)
			}
			addFleetBox(t, reg, "prod", "box-b")
			hour, samples := fleetChunkSamples(c.samples, c.units, c.shift)
			if err := metrics.WriteRaw(context.Background(), release.NewPrefixStore(fx.rel, "fleets/prod/"), metrics.RawChunk{
				V: 1, Box: "box-b", Hour: hour, Samples: samples,
			}); err != nil {
				t.Fatal(err)
			}

			status, body := getBearer(t, fx.ts.URL+"/api/cli/status/instances", token)
			if status != http.StatusOK {
				t.Fatalf("status = %d %s", status, body)
			}
			var out struct {
				Instances    []apiStatusInstance `json:"instances"`
				FleetsUnread []string            `json:"fleets_unread"`
				BoxesRefused []string            `json:"fleet_boxes_refused"`
			}
			if err := json.Unmarshal(body, &out); err != nil {
				t.Fatal(err)
			}
			var boxB, boxA int
			for _, r := range out.Instances {
				if r.Fleet == "prod" && r.Box == "box-b" {
					boxB++
				}
				if r.Fleet == "prod" && r.Box == "box-a" {
					boxA++
				}
			}
			if boxA == 0 || len(out.FleetsUnread) != 0 {
				t.Errorf("box-a rows %d, unread %v: want the fleet's other box listed", boxA, out.FleetsUnread)
			}
			if c.refused {
				if boxB != 0 || len(out.BoxesRefused) != 1 || out.BoxesRefused[0] != "prod/box-b" {
					t.Errorf("box-b rows %d, refused %v: want no rows and prod/box-b reported", boxB, out.BoxesRefused)
				}
				// Reported again on the next call, though the cache holds it.
				_, body = getBearer(t, fx.ts.URL+"/api/cli/status/instances", token)
				if !strings.Contains(string(body), `"prod/box-b"`) {
					t.Errorf("second call did not report the box: %s", body)
				}
			} else if boxB != c.units || len(out.BoxesRefused) != 0 {
				t.Errorf("box-b rows %d (want %d), refused %v (want none)", boxB, c.units, out.BoxesRefused)
			}
		})
	}
}

// TestFleetChunkStrictDecoderFoldsKeys: encoding/json matches field names
// without regard to case, so the strict reader must too, or "SAMPLES" would
// pass the check and be decoded.
func TestFleetChunkStrictDecoderFoldsKeys(t *testing.T) {
	hour := time.Now().UTC().Truncate(time.Hour)
	var b strings.Builder
	b.WriteString(`{"v":1,"SAMPLES":[`)
	for i := 0; i < 121; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"At":%q,"Units":{}}`, hour.Add(time.Duration(i)*time.Second).Format(time.RFC3339Nano))
	}
	b.WriteString(`]}`)
	if err := fleetChunkAdmissible([]byte(b.String()), hour); err == nil {
		t.Error("121 samples under SAMPLES admitted")
	}
	wide := `{"samples":[{"at":"` + hour.Format(time.RFC3339Nano) + `","UNITS":{` + strings.Repeat(`"a":{},`, 513) + `"b":{}}}]}`
	if err := fleetChunkAdmissible([]byte(wide), hour); err == nil {
		t.Error("514 unit keys under UNITS admitted")
	}
}

// putRecordFor writes a minimal instance record, so appNames lists the
// account's app: the account's manifest, the record and its live host
// slot, which the record walk requires.
func putRecordFor(t *testing.T, fx *consoleFixture, account, app, host string) {
	t.Helper()
	// The record walk covers accounts with a manifest in the bucket, whose
	// id must encode to the sqid; cdef is the fixture's only other account.
	if account != "cdef" {
		t.Fatalf("putRecordFor knows only cdef's id, not %s", account)
	}
	if err := WriteAccountManifest(context.Background(), fx.rel, 25489, account, "Widgets", time.Now()); err != nil {
		t.Fatal(err)
	}
	yes := true
	body, err := json.Marshal(provision.Record{Host: host, Account: account, App: app, Hibernate: &yes, Incarnation: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), provision.RecordKey(account, app, host), body, ""); err != nil {
		t.Fatal(err)
	}
	writeSlot(t, fx.rel, host, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: account, App: app})
}

// TestAPIStatusInstancesFleetRatesOnlyForRecordedApps: a fleet box tags its
// readings with any app name under its fleet's account, and each would cost
// two usage-day reads. Request rates are read for a fleet row only when the
// fleet's account has a record for that app.
func TestAPIStatusInstancesFleetRatesOnlyForRecordedApps(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-rates-recorded")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)
	putRecordFor(t, fx, "cdef", "widgets", "widgets.cdef.oncarlos.test")
	cpu := 0.1
	writeFleetChunk(t, fx, "prod", "box-a", map[string]metrics.UnitSample{
		activator.ExecName("widgets.cdef.oncarlos.test"): {CPUFrac: &cpu, Owner: &metrics.Owner{Account: "cdef", App: "widgets"}},
		activator.ExecName("ghost.cdef.oncarlos.test"):   {CPUFrac: &cpu, Owner: &metrics.Owner{Account: "cdef", App: "ghost"}},
	})
	today := time.Now().UTC().Format("2006-01-02")
	fleetStore := release.NewPrefixStore(fx.rel, "fleets/prod/")
	putInstanceDay(t, fleetStore, "box-a", today, "cdef", "widgets", map[string]int64{"widgets.cdef.oncarlos.test": 100})
	putInstanceDay(t, fleetStore, "box-a", today, "cdef", "ghost", map[string]int64{"ghost.cdef.oncarlos.test": 100})

	by := statusRowsByFleetUnit(statusInstanceRows(t, fx, token, ""))
	if r := by[[3]string{"prod", "box-a", activator.ExecName("widgets.cdef.oncarlos.test")}]; r.RequestsPerHour == nil {
		t.Errorf("recorded app's row = %+v, want a request rate", r)
	}
	if r := by[[3]string{"prod", "box-a", activator.ExecName("ghost.cdef.oncarlos.test")}]; r.RequestsPerHour != nil {
		t.Errorf("unrecorded app's row = %+v, want no request rate read", r)
	}
}

// TestAPIStatusInstancesFleetChunkUnitBudget: Paul's round-4 budget, at
// most 8,192 units across a chunk's samples, alongside the per-chunk and
// per-sample limits.
func TestAPIStatusInstancesFleetChunkUnitBudget(t *testing.T) {
	cases := []struct {
		name           string
		samples, units int
		refused        bool
	}{
		{"budget exactly", 16, 512, false},
		{"budget plus one sample", 17, 512, true},
		{"many narrow samples", 120, 69, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hour := time.Now().UTC().Truncate(time.Hour)
			_, samples := fleetChunkSamples(c.samples, c.units, 0)
			body, err := json.Marshal(metrics.RawChunk{V: 1, Box: "box-b", Hour: metrics.HourOf(hour), Samples: samples})
			if err != nil {
				t.Fatal(err)
			}
			if err := fleetChunkAdmissible(body, hour); (err != nil) != c.refused {
				t.Errorf("admissible = %v, want refused %v", err, c.refused)
			}
		})
	}
}

// TestFleetChunkStrictDecoderFailsClosed (review round 3, P1): a shape the
// walk does not expect, or a body that does not decode, is refused rather
// than left to encoding/json, which skips a mistyped field and still builds
// the rest.
func TestFleetChunkStrictDecoderFailsClosed(t *testing.T) {
	hour := time.Now().UTC().Truncate(time.Hour)
	at := hour.Format(time.RFC3339Nano)
	many := strings.Repeat(`{},`, 200) + `{}`
	for name, body := range map[string]string{
		"samples an object, then an array":  `{"samples":{"x":1},"samples":[` + many + `]}`,
		"units an array, then many samples": `{"samples":[{"at":"` + at + `","units":["a",1]},` + many + `]}`,
		"samples a string":                  `{"samples":"x"}`,
		"top level an array":                `[` + many + `]`,
		"top level null":                    `null`,
		"trailing data":                     `{"samples":[]} {"samples":[` + many + `]}`,
		"cut short":                         `{"samples":[{"at":"` + at + `","units":{}}`,
		"at a number":                       `{"samples":[{"at":1,"units":{}}]}`,
		"cpu a string":                      `{"samples":[{"at":"` + at + `","units":{"a":{"cpu":"x"}}}]}`,
	} {
		if err := fleetChunkAdmissible([]byte(body), hour); err == nil {
			t.Errorf("%s: admitted", name)
		}
	}
	for name, body := range map[string]string{
		"empty":         `{"v":1,"samples":[]}`,
		"null samples":  `{"v":1,"samples":null}`,
		"one sample":    `{"samples":[{"at":"` + at + `","host":{"cpu":0.1},"units":{"a":{"cpu":0.1}}}]}`,
		"null units":    `{"samples":[{"at":"` + at + `","units":null}]}`,
		"unknown field": `{"extra":{"deep":[1,2,{"x":null}]},"samples":[]}`,
	} {
		if err := fleetChunkAdmissible([]byte(body), hour); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
}

// TestAPIStatusInstancesFleetBoxesNotListed (review round 3, Astra P2):
// nothing under a fleet's metrics prefix is listed, so keys a box writes
// beside its chunks cost nothing; each registered box's 48 window keys are
// read by name.
func TestAPIStatusInstancesFleetBoxesNotListed(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-nolist")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)
	for i := 0; i < 300; i++ {
		if _, err := fx.rel.Put(context.Background(), fmt.Sprintf("fleets/prod/metrics/boxes/box-a/raw/junk-%03d.json", i), []byte(`{}`), ""); err != nil {
			t.Fatal(err)
		}
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs

	var fleetRows int
	for _, r := range statusInstanceRows(t, fx, token, "") {
		if r.Fleet == "prod" {
			fleetRows++
		}
	}
	if fleetRows == 0 {
		t.Fatal("no fleet rows: the box was not read")
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for prefix, n := range cs.lists {
		if strings.HasPrefix(prefix, "fleets/") {
			t.Errorf("listed %s %d time(s); want no listing under a fleet's prefix", prefix, n)
		}
	}
	var gets int
	for key, n := range cs.gets {
		if strings.HasPrefix(key, "fleets/prod/metrics/") {
			gets += n
			if strings.Contains(key, "junk") {
				t.Errorf("read %s", key)
			}
		}
	}
	if gets > metricsSweepHours {
		t.Errorf("read %d fleet metrics objects for one box, want at most %d", gets, metricsSweepHours)
	}
}

// TestAPIStatusInstancesUsageDayOverCap (review round 3, Astra P2): a usage
// day past usageDayReadCap gives no rate, and is streamed rather than read
// whole first.
func TestAPIStatusInstancesUsageDayOverCap(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-status-fleet-usagecap")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleetTenancyFixture(t, fx)
	putRecordFor(t, fx, "cdef", "widgets", "widgets.cdef.oncarlos.test")
	big := map[string]int64{"widgets.cdef.oncarlos.test": 100}
	for i := 0; i < 50; i++ {
		big[fmt.Sprintf("pad-%03d.cdef.oncarlos.test", i)] = 1
	}
	putInstanceDay(t, release.NewPrefixStore(fx.rel, "fleets/prod/"), "box-a", time.Now().UTC().Format("2006-01-02"), "cdef", "widgets", big)
	defer func(old int64) { usageDayReadCap = old }(usageDayReadCap)
	usageDayReadCap = 256

	by := statusRowsByFleetUnit(statusInstanceRows(t, fx, token, ""))
	if r := by[[3]string{"prod", "box-a", activator.ExecName("widgets.cdef.oncarlos.test")}]; r.RequestsPerHour != nil {
		t.Errorf("rate %v from a usage day over the cap, want none", *r.RequestsPerHour)
	}
}

// TestStatusRequestRatesNeedStreaming: a store that cannot stream is not
// read whole as a fallback; the rate is left out.
func TestStatusRequestRatesNeedStreaming(t *testing.T) {
	fx := newConsoleFixture(t)
	putInstanceDay(t, fx.rel, "box-x", time.Now().UTC().Format("2006-01-02"), "cdef", "widgets", map[string]int64{"h.example": 10})
	cs := newCountStore(fx.rel) // Get only: no Open
	fx.srv.cfg.Releases = cs
	rows := []apiStatusInstance{{Box: "box-x", Host: "h.example", Account: "cdef", App: "widgets"}}
	fx.srv.statusRequestRates(context.Background(), rows, time.Now(), nil)
	if rows[0].RequestsPerHour != nil {
		t.Errorf("rate %v read through a store that cannot stream", *rows[0].RequestsPerHour)
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for key := range cs.gets {
		if strings.HasPrefix(key, "usage/instances/") {
			t.Errorf("read %s whole", key)
		}
	}
}

// streamFixture makes the fixture's store stream as the production store
// does: usage days are read only through a stream (readUsageDayCapped).
func streamFixture(t *testing.T, fx *consoleFixture) {
	t.Helper()
	ds, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("fixture store is %T, not *deletableStore", fx.rel)
	}
	ds.streams.Store(true)
}
