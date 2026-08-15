package console

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// putStoreJSON marshals v and writes it straight to the fixture bucket at
// key, create-only. Named distinctly from apiconfig_test.go's putJSON (an
// HTTP PUT helper against the running server) — same package, so a same-
// named bucket-level helper would collide with it.
func putStoreJSON(t *testing.T, s release.Store, key string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), key, raw, ""); err != nil {
		t.Fatal(err)
	}
}

// fixtureAcct/fixtureApp are the account and app buildFixtures (view_test.go)
// actually ships releases under: release.OpsAccount ("bab") owns both "kass"
// and "otherapp" routes, but only "kass" gets shipped artifacts
// (apps/bab/kass/releases/...) — "otherapp" has a registry route and no
// bucket prefix at all, so it never appears in a storage sweep.
const (
	fixtureAcct = release.OpsAccount
	fixtureApp  = "kass"
)

func TestEconomicsPassWritesCensusOnce(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 11, 3, 0, 0, 0, time.UTC)

	if err := fx.srv.economicsPass(ctx, now); err != nil {
		t.Fatal(err)
	}
	raw, _, err := fx.rel.Get(ctx, usage.CensusDayKey("2026-08-11"))
	if err != nil {
		t.Fatal(err)
	}
	var day usage.CensusDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	// buildFixtures (view_test.go) seeds three routes with no Account set —
	// release.RouteAccount normalizes all of them to release.OpsAccount — two
	// distinct apps (kass, otherapp) and three routes total (kass instance,
	// kass static docs, otherapp instance).
	want := usage.CensusAccount{Apps: 2, Routes: 3}
	if got := day.Accounts[release.OpsAccount]; got != want {
		t.Fatalf("day.Accounts[%q] = %+v, want %+v", release.OpsAccount, got, want)
	}
	// Idempotence: a second run the same day must not error or rewrite.
	before := string(raw)
	if err := fx.srv.economicsPass(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	after, _, _ := fx.rel.Get(ctx, usage.CensusDayKey("2026-08-11"))
	if string(after) != before {
		t.Fatal("second pass rewrote the census")
	}
}

// TestCensusPassRefusesMissingRegistry: a console booted with an unmounted
// or misconfigured registry volume must refuse the census rather than read
// registry.Open's freshly-created, empty sqlite DB as "zero routes" and
// write a permanent, uncorrectable all-zero day (create-only). It must also
// leave no stray file behind at the path it didn't open.
func TestCensusPassRefusesMissingRegistry(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "nonexistent-registry.db")
	fx.srv.cfg.Registry = missing

	if err := fx.srv.censusPass(ctx, "2026-08-11"); err == nil {
		t.Fatal("censusPass with a missing registry succeeded, want an error")
	}
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("censusPass created a file at the missing registry path")
	}
	if _, _, err := fx.rel.Get(ctx, usage.CensusDayKey("2026-08-11")); err == nil {
		t.Fatal("censusPass with a missing registry wrote a census object")
	}
}

func TestStoreAccountsListsAll(t *testing.T) {
	fx := newConsoleFixture(t)
	accts, err := fx.st.Accounts()
	if err != nil {
		t.Fatal(err)
	}
	if len(accts) == 0 {
		t.Fatal("Accounts() returned nothing — the fixture's ops account should appear")
	}
	var ops *Account
	for i := range accts {
		a := accts[i]
		if a.ID == 0 || a.Sqid == "" || a.Name == "" {
			t.Fatalf("incomplete account row: %+v", a)
		}
		if a.Sqid == release.OpsAccount {
			ops = &accts[i]
		}
	}
	if ops == nil {
		t.Fatal("Accounts() is missing the fixture's built-in ops account")
	}
	if ops.Name != "ops" {
		t.Fatalf("ops account name = %q, want %q", ops.Name, "ops")
	}

	// A soft-deleted account, tombstoned the way the store's own member-facing
	// delete path does it (DeleteAccount sets deleted_at), must disappear
	// from Accounts() — pinning the deviation from the brief's literal query.
	id := testAccountID()
	sqid := "test-deleted-1"
	now := time.Now()
	if err := fx.st.CreateAccount(id, sqid, "Deadco", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.DeleteAccount(id, now); err != nil {
		t.Fatal(err)
	}
	accts, err = fx.st.Accounts()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accts {
		if a.Sqid == sqid {
			t.Fatalf("Accounts() returned a soft-deleted account: %+v", a)
		}
	}
}

func TestStoragePassSizesAppsAndDegradesStores(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()

	// The fixture bucket already has releases under apps/<acct>/<app>/ from
	// buildFixtures; add a known-size object under one of those app prefixes
	// and read its acct/app from the fixture rather than hardcoding.
	if _, err := fx.rel.Put(ctx, "apps/"+fixtureAcct+"/"+fixtureApp+"/releases/x.tgz", make([]byte, 2048), ""); err != nil {
		t.Fatal(err)
	}

	fx.srv.storeSizer = func(ctx context.Context, p *objstore.Provisioned) (int64, error) {
		return 0, errors.New("endpoint down")
	}

	if err := fx.srv.storagePass(ctx, "2026-08-11"); err != nil {
		t.Fatal(err)
	}
	raw, _, err := fx.rel.Get(ctx, usage.StorageDayKey("2026-08-11"))
	if err != nil {
		t.Fatal(err)
	}
	var day usage.StorageDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	app := day.Apps[fixtureAcct+"/"+fixtureApp]
	if app.BucketBytes < 2048 {
		t.Fatalf("bucket bytes = %d, want >= 2048", app.BucketBytes)
	}
	// buildFixtures provisions no object store for this app — the injected
	// storeSizer (which always errors) must never even be consulted, so the
	// app must not come back marked unswept.
	if app.StoreUnswept {
		t.Fatal("app with no provisioned store came back StoreUnswept")
	}

	// Idempotence: a second run the same day must not error or rewrite.
	before := string(raw)
	if err := fx.srv.storagePass(ctx, "2026-08-11"); err != nil {
		t.Fatal(err)
	}
	after, _, _ := fx.rel.Get(ctx, usage.StorageDayKey("2026-08-11"))
	if string(after) != before {
		t.Fatal("second storage pass rewrote the day")
	}
}

// TestStoragePassMarksUnreachableStoreUnswept: buildFixtures seeds no
// provisioned object store, so this test writes a minimal objstore.Record
// with a Provisioned block directly and confirms a sizer failure marks the
// day's entry StoreUnswept rather than lying with a zero byte count.
func TestStoragePassMarksUnreachableStoreUnswept(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()

	rec := &objstore.Record{
		Provisioned: &objstore.Provisioned{
			Bucket: "test-tenant-bucket",
			Region: "us-east-1",
		},
	}
	if _, err := objstore.Put(ctx, fx.rel, fixtureAcct, fixtureApp, rec, ""); err != nil {
		t.Fatal(err)
	}

	fx.srv.storeSizer = func(ctx context.Context, p *objstore.Provisioned) (int64, error) {
		return 0, errors.New("endpoint down")
	}

	if err := fx.srv.storagePass(ctx, "2026-08-11"); err != nil {
		t.Fatal(err)
	}
	raw, _, err := fx.rel.Get(ctx, usage.StorageDayKey("2026-08-11"))
	if err != nil {
		t.Fatal(err)
	}
	var day usage.StorageDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	app := day.Apps[fixtureAcct+"/"+fixtureApp]
	if !app.StoreUnswept {
		t.Fatalf("app with unreachable store = %+v, want StoreUnswept", app)
	}
	if app.StoreBytes != 0 {
		t.Fatalf("app.StoreBytes = %d, want 0 when unswept", app.StoreBytes)
	}
}

// TestStoragePassDegradesOnStoreRecordReadError: objstore.Get's "absent"
// return is (nil, "", nil) — a non-nil error means a REAL failure (bucket
// read, malformed store.json), not "no store". A pass that treated the two
// alike would write StoreBytes:0/StoreUnswept:false into a create-only
// object, forever indistinguishable from an app that never had a store.
func TestStoragePassDegradesOnStoreRecordReadError(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()

	// Corrupt the record directly so objstore.Get's json.Unmarshal fails —
	// the fixture bucket makes this easier than injecting a wrapped store
	// whose Get errors, and it exercises the exact malformed-store.json case
	// the finding names.
	if _, err := fx.rel.Put(ctx, objstore.Key(fixtureAcct, fixtureApp), []byte("{not valid json"), ""); err != nil {
		t.Fatal(err)
	}

	if err := fx.srv.storagePass(ctx, "2026-08-11"); err != nil {
		t.Fatal(err)
	}
	raw, _, err := fx.rel.Get(ctx, usage.StorageDayKey("2026-08-11"))
	if err != nil {
		t.Fatal(err)
	}
	var day usage.StorageDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	app := day.Apps[fixtureAcct+"/"+fixtureApp]
	if !app.StoreUnswept {
		t.Fatalf("app with an unreadable store record = %+v, want StoreUnswept", app)
	}
	if app.StoreBytes != 0 {
		t.Fatalf("app.StoreBytes = %d, want 0 when unswept", app.StoreBytes)
	}
}

// TestStatementsPassGolden pins the canonical meter derivations end to end
// off bucket objects alone — no live boxes needed. cpu avg 0.5 for 60
// samples (60s apart) in one hour is 0.5 core-hours; mem avg 1e9 bytes over
// the same 60 samples is 1 GB-hour and, from the same sample count,
// 1 instance-hour. The route is unit-backed (Host=a.example.com, no
// Route.Unit), so unitOwner must match it via activator.UnitName, exactly
// the forward-construction OwnerAppMetrics uses.
func TestStatementsPassGolden(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 11, 6, 0, 0, 0, time.UTC)

	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "instance",
		Status: "ready", App: fixtureApp, Version: "v1"}); err != nil {
		t.Fatal(err)
	}

	// One box, one day of metrics: unit carlos-app@a.example.com with
	// cpu avg 0.5 for 60 samples in hour 09 (= 0.5 core-hours), mem avg
	// 1e9 bytes (= 1 GB-hour, 1 instance-hour).
	cpu, mem := 0.5, 1e9
	roll := metrics.DayRollup{V: 1, Box: "box1", Date: "2026-08-10", Hours: map[string]metrics.HourAgg{
		"09": {Units: map[string]map[string]metrics.Agg{
			"carlos-app@a.example.com.service": {
				"cpu":       {Avg: cpu, N: 60},
				"mem_bytes": {Avg: mem, N: 60},
			},
		}},
	}}
	putStoreJSON(t, fx.rel, metrics.DayKey("box1", "2026-08-10"), roll)

	// Edge day: 2 GB out, 4000 requests for the same route's account.
	putStoreJSON(t, fx.rel, usage.EdgeDayKey("box1", "2026-08-10"), usage.EdgeDay{
		V: 1, Box: "box1", Date: "2026-08-10",
		Hours: map[string]map[string]usage.EdgeRow{"09": {
			"a.example.com": {Account: fixtureAcct, App: fixtureApp, Requests: 4000, BytesOut: 2e9},
		}},
	})

	if err := fx.srv.statementsPass(ctx, now); err != nil {
		t.Fatal(err)
	}

	raw, _, err := fx.rel.Get(ctx, usage.StatementKey(fixtureAcct, "2026-08"))
	if err != nil {
		t.Fatal(err)
	}
	var st usage.Statement
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	approxF := func(name string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("%s = %v, want %v", name, got, want)
		}
	}
	approxF("cpu", st.Meters[usage.MeterCPUCoreHours], 0.5)
	approxF("mem", st.Meters[usage.MeterMemGBHours], 1.0)
	approxF("instance_hours", st.Meters[usage.MeterInstanceHours], 1.0)
	approxF("egress", st.Meters[usage.MeterEgressGB], 2.0)
	approxF("requests", st.Meters[usage.MeterRequests1k], 4.0)
	if st.DaysInMonth != 31 || st.CoveredDays < 1 {
		t.Fatalf("coverage = %d/%d", st.CoveredDays, st.DaysInMonth)
	}
}

// TestStatementsPassAccruesBoxHours: a rented box provisioned mid-month
// accrues min(now, TerminatedAt) - max(monthStart, ProvisionedAt) in hours
// onto its owning account's box_hours statement line — the whole-month-shaped
// meter's month-to-date total, priced (by consumers) at the box's own captured
// rate, never here. Re-running the pass recomputes the same total and must not
// double-count (UpsertStatement replaces the whole statement). A box
// provisioned after the window contributes nothing.
func TestStatementsPassAccruesBoxHours(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)

	// Live box provisioned mid-month (Aug 10 06:00). Accrues from provision to
	// now: start = max(monthStart, prov) = prov (after the month start).
	prov := time.Date(2026, 8, 10, 6, 0, 0, 0, time.UTC)
	if err := fx.st.CreateRentedBox(RentedBox{
		Account: fixtureAcct, Fleet: "myfleet", Label: "box-a", Provider: "aws",
		Region: "eu-west-1", InstanceType: "t4g.small", CloudID: "i-aaa",
		HourlyUSD: 0.0184, ProvisionedAt: prov,
	}); err != nil {
		t.Fatal(err)
	}
	// A box provisioned AFTER now — must contribute nothing (clamped to zero).
	future := time.Date(2026, 8, 25, 0, 0, 0, 0, time.UTC)
	if err := fx.st.CreateRentedBox(RentedBox{
		Account: fixtureAcct, Fleet: "myfleet", Label: "box-future", Provider: "aws",
		Region: "eu-west-1", InstanceType: "t4g.small", CloudID: "i-fff",
		HourlyUSD: 0.0184, ProvisionedAt: future,
	}); err != nil {
		t.Fatal(err)
	}

	if err := fx.srv.statementsPass(ctx, now); err != nil {
		t.Fatal(err)
	}
	readBoxHours := func() float64 {
		t.Helper()
		raw, _, err := fx.rel.Get(ctx, usage.StatementKey(fixtureAcct, "2026-08"))
		if err != nil {
			t.Fatal(err)
		}
		var st usage.Statement
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
		return st.Meters[usage.MeterBoxHours]
	}

	want := now.Sub(prov).Hours() // only the live mid-month box counts
	if got := readBoxHours(); math.Abs(got-want) > 1e-9 {
		t.Fatalf("box_hours = %v, want %v (mid-month provision to now; future box excluded)", got, want)
	}

	// Idempotence: a second pass at the SAME now recomputes the same total,
	// never a doubled one — the statement stores the MTD value, not a delta add.
	if err := fx.srv.statementsPass(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := readBoxHours(); math.Abs(got-want) > 1e-9 {
		t.Fatalf("box_hours after a second pass = %v, want %v (re-run must not double-count)", got, want)
	}
}

// TestSweepUsageDiscoversFleetPrefixedBoxes: a fleet box publishes under
// fleets/<name>/… (CARLOS_STATUS_PREFIX) — the same metrics/boxes and
// usage/edge day-rollup object shapes as a root-level box, just prefixed —
// and sweepUsage must find it under a key namespaced "<fleet>/<label>", not
// the bare label, so it can never collide with a root-level box of the same
// name (that key feeds RateCard.Boxes lookups and the dashboard). Reuses
// TestStatementsPassGolden's golden day-rollup bytes for the fleet box's
// shape (same cpu/mem avgs, one hour bucket) rather than inventing a second
// shape, and additionally seeds a ROOT-level box under the SAME bare label
// "pi-1" with a DIFFERENT hour count (two buckets, not one) — proving the
// two are tracked as genuinely distinct entries, not that one is merely
// absent (a vacuous "no collision" check would still pass with nothing
// seeded at the root at all).
func TestSweepUsageDiscoversFleetPrefixedBoxes(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	date := "2026-08-10"

	cpu, mem := 0.5, 1e9
	fleetRoll := metrics.DayRollup{V: 1, Box: "pi-1", Date: date, Hours: map[string]metrics.HourAgg{
		"09": {Units: map[string]map[string]metrics.Agg{
			"carlos-app@a.example.com.service": {
				"cpu":       {Avg: cpu, N: 60},
				"mem_bytes": {Avg: mem, N: 60},
			},
		}},
	}}
	// fleets/pi/metrics/boxes/pi-1/days/2026-08-10.json — a fleet's day
	// rollup is the platform's own metrics.DayKey shape, just prefixed by
	// its fleet's namespace.
	putStoreJSON(t, fx.rel, "fleets/pi/"+metrics.DayKey("pi-1", date), fleetRoll)
	// fleets/pi/usage/edge/pi-1/days/2026-08-10.json
	putStoreJSON(t, fx.rel, "fleets/pi/"+usage.EdgeDayKey("pi-1", date), usage.EdgeDay{
		V: 1, Box: "pi-1", Date: date,
		Hours: map[string]map[string]usage.EdgeRow{"09": {
			"a.example.com": {Account: fixtureAcct, App: fixtureApp, Requests: 4000, BytesOut: 2e9},
		}},
	})

	// A ROOT-level box sharing the bare label "pi-1", two hour buckets this
	// time — its own distinct data, not a stand-in for "absent".
	rootRoll := metrics.DayRollup{V: 1, Box: "pi-1", Date: date, Hours: map[string]metrics.HourAgg{
		"09": {Units: map[string]map[string]metrics.Agg{
			"carlos-app@b.example.com.service": {"cpu": {Avg: cpu, N: 60}},
		}},
		"10": {Units: map[string]map[string]metrics.Agg{
			"carlos-app@b.example.com.service": {"cpu": {Avg: cpu, N: 60}},
		}},
	}}
	putStoreJSON(t, fx.rel, metrics.DayKey("pi-1", date), rootRoll)

	from := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	to := from
	sweep, err := fx.srv.sweepUsage(ctx, from, to, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	fleetBox, ok := sweep.PerBox["pi/pi-1"]
	if !ok {
		t.Fatalf("PerBox missing %q: %+v", "pi/pi-1", sweep.PerBox)
	}
	if fleetBox.Hours != 1 {
		t.Fatalf("PerBox[%q].Hours = %v, want 1 (one hour bucket, %q, in the golden day)", "pi/pi-1", fleetBox.Hours, "09")
	}
	if !sweep.EgressMetered["pi/pi-1"] {
		t.Fatalf("EgressMetered[%q] = false, want true (fleets/pi/usage/edge/pi-1/ has a day)", "pi/pi-1")
	}

	// The root-level "pi-1" must exist too, with ITS OWN two-hour value —
	// not shadowed by, merged with, or absent because of the fleet box.
	rootBox, ok := sweep.PerBox["pi-1"]
	if !ok {
		t.Fatalf("PerBox missing bare %q — the root-level box must still be tracked under its own key", "pi-1")
	}
	if rootBox.Hours != 2 {
		t.Fatalf("PerBox[%q].Hours = %v, want 2 (two hour buckets seeded at the root)", "pi-1", rootBox.Hours)
	}
}

// TestSweepUsageAttributesFleetUsageToItsOwningAccount: a unit sampled on a
// fleet box can never match a route in THIS console's own local registry —
// unitOwner checks against routes for boxes that dial in here, not for
// routes live on a remote fleet box — so an unmatched fleet unit must not
// fall through to release.OpsAccount the way an ordinary unmatched
// root-level unit does. A fleet is owned by exactly one account
// (registry.Fleet.Account); sweepUsage attributes every unit sampled on a
// fleet-scoped box straight to that account, bypassing unitOwner entirely.
// A second box on a fleet with NO registry row proves the fail-visible
// fallback: still release.OpsAccount, but because the fleet is unknown, not
// because unitOwner shrugged.
func TestSweepUsageAttributesFleetUsageToItsOwningAccount(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	date := "2026-08-10"

	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	const fleetOwner = "acme"
	if _, err := reg.CreateFleet(registry.Fleet{Name: "pi", Account: fleetOwner, Bucket: "acme-bucket"}); err != nil {
		t.Fatal(err)
	}
	// "ghost" is never registered — its box's usage must still land
	// SOMEWHERE visible (release.OpsAccount), not silently vanish.

	cpu := 0.5
	unitRoll := func(box string) metrics.DayRollup {
		return metrics.DayRollup{V: 1, Box: box, Date: date, Hours: map[string]metrics.HourAgg{
			"09": {Units: map[string]map[string]metrics.Agg{
				// A unit no route in THIS registry names — the whole point.
				"carlos-app@unknown-fleet-host.service": {"cpu": {Avg: cpu, N: 60}},
			}},
		}}
	}
	putStoreJSON(t, fx.rel, "fleets/pi/"+metrics.DayKey("pi-1", date), unitRoll("pi-1"))
	putStoreJSON(t, fx.rel, "fleets/ghost/"+metrics.DayKey("ghost-1", date), unitRoll("ghost-1"))

	from := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	sweep, err := fx.srv.sweepUsage(ctx, from, from, nil, reg)
	if err != nil {
		t.Fatal(err)
	}

	if got := sweep.PerAccount[fleetOwner][usage.MeterCPUCoreHours]; math.Abs(got-0.5) > 1e-9 {
		t.Fatalf("PerAccount[%q][cpu_core_hours] = %v, want 0.5 (the fleet's owning account)", fleetOwner, got)
	}
	if got := sweep.PerAccount[release.OpsAccount][usage.MeterCPUCoreHours]; math.Abs(got-0.5) > 1e-9 {
		t.Fatalf("PerAccount[%q][cpu_core_hours] = %v, want 0.5 (the unregistered fleet's fail-visible fallback)", release.OpsAccount, got)
	}
}

// TestSweepUsageCoveredDaysExcludesFleetOnlyDays: CoveredDays counts a day
// with PLATFORM (root-scoped) telemetry only — a fleet-scoped box's rollup
// still feeds PerBox/BoxDays/EgressMetered/PerAccount, but never flips a
// day covered on its own, matching usageSweep.CoveredDays's doc comment. A
// root-level box's day on the SAME date then flips it, proving the gate is
// on scope, not on the day simply lacking any object at all.
func TestSweepUsageCoveredDaysExcludesFleetOnlyDays(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	date := "2026-08-10"

	fleetRoll := metrics.DayRollup{V: 1, Box: "pi-1", Date: date, Hours: map[string]metrics.HourAgg{
		"09": {Units: map[string]map[string]metrics.Agg{
			"carlos-app@a.example.com.service": {"cpu": {Avg: 0.5, N: 60}},
		}},
	}}
	putStoreJSON(t, fx.rel, "fleets/pi/"+metrics.DayKey("pi-1", date), fleetRoll)

	from := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	sweep, err := fx.srv.sweepUsage(ctx, from, from, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sweep.CoveredDays != 0 {
		t.Fatalf("CoveredDays = %d, want 0 (a fleet-only day must not count as covered)", sweep.CoveredDays)
	}
	if sweep.BoxDays["pi/pi-1"] != 1 {
		t.Fatalf("BoxDays[%q] = %d, want 1 — a fleet-only day is excluded from COVERAGE, not dropped entirely", "pi/pi-1", sweep.BoxDays["pi/pi-1"])
	}

	// Add a root-level box's day, same date: covered flips to 1.
	rootRoll := metrics.DayRollup{V: 1, Box: "box1", Date: date, Hours: map[string]metrics.HourAgg{
		"09": {Units: map[string]map[string]metrics.Agg{
			"carlos-app@a.example.com.service": {"cpu": {Avg: 0.5, N: 60}},
		}},
	}}
	putStoreJSON(t, fx.rel, metrics.DayKey("box1", date), rootRoll)

	sweep2, err := fx.srv.sweepUsage(ctx, from, from, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sweep2.CoveredDays != 1 {
		t.Fatalf("CoveredDays = %d, want 1 once a root-level box also has this day", sweep2.CoveredDays)
	}
}

// fleetListFailingStore is a release.Store whose ListDirs fails for exactly
// one prefix and defers to the wrapped store for everything else — the
// erroringStore/legacyTripwire shape (internal/release/qualified_test.go),
// used here to prove one fleet's OWN listing failure logs and skips just
// that fleet, leaving every other scope (root, and any other fleet) intact.
type fleetListFailingStore struct {
	release.Store
	failPrefix string
	err        error
}

func (f *fleetListFailingStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if prefix == f.failPrefix {
		return nil, f.err
	}
	return f.Store.ListDirs(ctx, prefix)
}

// TestSweepUsageOneFleetListingFailureSkipsOnlyThatFleet: a bucket read
// failure listing ONE fleet's metrics/boxes/ must not fail sweepUsage as a
// whole (economicspass.go's removal-phase-style fail-safe) — it logs and
// drops that fleet while a second, healthy fleet's telemetry survives.
func TestSweepUsageOneFleetListingFailureSkipsOnlyThatFleet(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	date := "2026-08-10"

	roll := func(box string) metrics.DayRollup {
		return metrics.DayRollup{V: 1, Box: box, Date: date, Hours: map[string]metrics.HourAgg{
			"09": {Units: map[string]map[string]metrics.Agg{
				"u": {"cpu": {Avg: 0.5, N: 60}},
			}},
		}}
	}
	putStoreJSON(t, fx.rel, "fleets/broken/"+metrics.DayKey("b-1", date), roll("b-1"))
	putStoreJSON(t, fx.rel, "fleets/ok/"+metrics.DayKey("ok-1", date), roll("ok-1"))

	fx.srv.cfg.Releases = &fleetListFailingStore{
		Store:      fx.rel,
		failPrefix: "fleets/broken/metrics/boxes/",
		err:        errors.New("simulated bucket failure"),
	}

	from := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	sweep, err := fx.srv.sweepUsage(ctx, from, from, nil, nil)
	if err != nil {
		t.Fatalf("sweepUsage errored on a single fleet's listing failure, want it to log and continue: %v", err)
	}
	if _, ok := sweep.PerBox["broken/b-1"]; ok {
		t.Fatal(`PerBox contains "broken/b-1" — the failing fleet's box should have been skipped`)
	}
	if _, ok := sweep.PerBox["ok/ok-1"]; !ok {
		t.Fatalf("PerBox missing %q — a healthy fleet's telemetry must survive another fleet's listing failure", "ok/ok-1")
	}
}

// TestStatementsPassZeroUsageAccountListed: an account with a live route but
// no metrics/edge/storage data this month still gets a statement — the
// accounts page must be able to list every account, not just ones with
// usage — and unitOwner falls a completely unmatched unit through to
// release.OpsAccount rather than a bare "ops" literal.
func TestStatementsPassZeroUsageAccountListed(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 11, 6, 0, 0, 0, time.UTC)

	if err := fx.srv.statementsPass(ctx, now); err != nil {
		t.Fatal(err)
	}
	raw, _, err := fx.rel.Get(ctx, usage.StatementKey(release.OpsAccount, "2026-08"))
	if err != nil {
		t.Fatal(err)
	}
	var st usage.Statement
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.Account != release.OpsAccount {
		t.Fatalf("st.Account = %q, want %q", st.Account, release.OpsAccount)
	}
	for meter, v := range st.Meters {
		if v != 0 {
			t.Fatalf("zero-usage statement has non-zero %s = %v", meter, v)
		}
	}
}

// TestUnitOwnerUnmatchedFallsToOpsAccount pins the correction over the
// brief's literal text: the fallback is release.OpsAccount ("bab"), never
// the bare string "ops".
func TestUnitOwnerUnmatchedFallsToOpsAccount(t *testing.T) {
	acct, app, ok := unitOwner(nil, "console.service")
	if ok {
		t.Fatalf("unitOwner matched an empty route list: acct=%q app=%q", acct, app)
	}
	if acct != release.OpsAccount {
		t.Fatalf("unmatched unit acct = %q, want release.OpsAccount (%q)", acct, release.OpsAccount)
	}
	if app != "" {
		t.Fatalf("unmatched unit app = %q, want empty", app)
	}
}

// TestUnitOwnerMatchesStampedUnitColumn: a route with a non-empty Unit
// column matches that exact unit name, independent of Host.
func TestUnitOwnerMatchesStampedUnitColumn(t *testing.T) {
	routes := []registry.Route{
		{Host: "bespoke.example.com", App: "bespoke", Unit: "carlos-bespoke.service"},
	}
	acct, app, ok := unitOwner(routes, "carlos-bespoke.service")
	if !ok || app != "bespoke" || acct != release.OpsAccount {
		t.Fatalf("unitOwner(stamped unit) = %q %q %v", acct, app, ok)
	}
}

// TestStatementsPassRejectsInvalidStorageAccountSegment: a legacy
// unqualified app prefix (apps/<app>/releases/, no account segment) makes
// storagePass mint a StorageDay key whose segment before "/" is an APP
// name, not an account sqid. release.ValidAccount is letters-only 3-16
// chars, so a plain lowercase app name like "kass" happens to pass it too
// — this fixture uses "my-app" (a hyphen, legal for release.ValidApp,
// illegal for release.ValidAccount) as the bogus account segment, the same
// shape storagePass would actually produce for an app whose name isn't
// letters-only. statementsPass must not mint a statement under that bogus
// key; the bytes must land on release.OpsAccount instead.
func TestStatementsPassRejectsInvalidStorageAccountSegment(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 11, 6, 0, 0, 0, time.UTC)

	if release.ValidAccount("my-app") {
		t.Fatal("test fixture assumption broken: \"my-app\" passes release.ValidAccount")
	}

	putStoreJSON(t, fx.rel, usage.StorageDayKey("2026-08-10"), usage.StorageDay{
		V: 1, Date: "2026-08-10", Apps: map[string]usage.AppStorage{
			"my-app/releases": {BucketBytes: 31 * 1e9}, // 1 GB-month over 31 days
		},
	})

	if err := fx.srv.statementsPass(ctx, now); err != nil {
		t.Fatal(err)
	}

	if _, _, err := fx.rel.Get(ctx, usage.StatementKey("my-app", "2026-08")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("statement minted under the bogus account key \"my-app\": err=%v", err)
	}

	raw, _, err := fx.rel.Get(ctx, usage.StatementKey(release.OpsAccount, "2026-08"))
	if err != nil {
		t.Fatal(err)
	}
	var st usage.Statement
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if got, want := st.Meters[usage.MeterStorageGBMonth], 1.0; math.Abs(got-want) > 1e-9 {
		t.Fatalf("ops storage_gb_month = %v, want %v (invalid segment's bytes must land here)", got, want)
	}
}
