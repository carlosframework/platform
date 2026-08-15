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

// TestSweepUsageDiscoversFleetPrefixedBoxes: a fleet box publishes under
// fleets/<name>/… (CARLOS_STATUS_PREFIX) — the same metrics/boxes and
// usage/edge day-rollup object shapes as a root-level box, just prefixed —
// and sweepUsage must find it under a key namespaced "<fleet>/<label>", not
// the bare label, so it can never collide with a root-level box of the same
// name (that key feeds RateCard.Boxes lookups and the dashboard). Reuses
// TestStatementsPassGolden's golden day-rollup bytes (same cpu/mem avgs, one
// hour bucket) rather than inventing a second shape.
func TestSweepUsageDiscoversFleetPrefixedBoxes(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	date := "2026-08-10"

	cpu, mem := 0.5, 1e9
	roll := metrics.DayRollup{V: 1, Box: "pi-1", Date: date, Hours: map[string]metrics.HourAgg{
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
	putStoreJSON(t, fx.rel, "fleets/pi/"+metrics.DayKey("pi-1", date), roll)
	// fleets/pi/usage/edge/pi-1/days/2026-08-10.json
	putStoreJSON(t, fx.rel, "fleets/pi/"+usage.EdgeDayKey("pi-1", date), usage.EdgeDay{
		V: 1, Box: "pi-1", Date: date,
		Hours: map[string]map[string]usage.EdgeRow{"09": {
			"a.example.com": {Account: fixtureAcct, App: fixtureApp, Requests: 4000, BytesOut: 2e9},
		}},
	})

	from := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	to := from
	sweep, err := fx.srv.sweepUsage(ctx, from, to, nil)
	if err != nil {
		t.Fatal(err)
	}

	bl, ok := sweep.PerBox["pi/pi-1"]
	if !ok {
		t.Fatalf("PerBox missing %q: %+v", "pi/pi-1", sweep.PerBox)
	}
	if bl.Hours != 1 {
		t.Fatalf("PerBox[%q].Hours = %v, want 1 (one hour bucket, %q, in the golden day)", "pi/pi-1", bl.Hours, "09")
	}
	if !sweep.EgressMetered["pi/pi-1"] {
		t.Fatalf("EgressMetered[%q] = false, want true (fleets/pi/usage/edge/pi-1/ has a day)", "pi/pi-1")
	}

	// A root-level box sharing the bare label must never be shadowed by, or
	// collide with, the fleet-scoped one.
	if _, ok := sweep.PerBox["pi-1"]; ok {
		t.Fatal(`PerBox contains bare "pi-1" — a fleet box must be namespaced "<fleet>/<label>", never bare`)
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
