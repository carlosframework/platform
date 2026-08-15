package console

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/usage"
)

// TestLoadEconomicsGolden reuses TestStatementsPassGolden's golden objects
// (economicspass_test.go) — one box, one route, cpu 0.5/mem 1e9 avg over 60
// samples in one hour, 2GB/4000req edge traffic for the same route's
// account — plus a named scenario ("test") set active, and asserts
// LoadEconomics prices it: the active scenario loads by name, the account
// shows up with real cost, box1's allocation reconstructs its own cost via
// the very same economics.AllocateBox call used for the golden fixture, and
// the embedded payload names its "meters" field for Task 13's inline JS.
//
// Dates are relative to the real wall clock (today), not a fixed 2026-08
// date, because LoadEconomics has no `now` parameter — it reads real time —
// mirroring how metricsview_test.go seeds LoadMetrics fixtures.
func TestLoadEconomicsGolden(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()

	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "instance",
		Status: "ready", App: fixtureApp, Version: "v1"}); err != nil {
		t.Fatal(err)
	}

	date := usage.DayOf(time.Now())
	cpu, mem := 0.5, 1e9
	roll := metrics.DayRollup{V: 1, Box: "box1", Date: date, Hours: map[string]metrics.HourAgg{
		"09": {Units: map[string]map[string]metrics.Agg{
			"carlos-app@a.example.com.service": {
				"cpu":       {Avg: cpu, N: 60},
				"mem_bytes": {Avg: mem, N: 60},
			},
		}},
	}}
	putStoreJSON(t, fx.rel, metrics.DayKey("box1", date), roll)

	putStoreJSON(t, fx.rel, usage.EdgeDayKey("box1", date), usage.EdgeDay{
		V: 1, Box: "box1", Date: date,
		Hours: map[string]map[string]usage.EdgeRow{"09": {
			"a.example.com": {Account: fixtureAcct, App: fixtureApp, Requests: 4000, BytesOut: 2e9},
		}},
	})

	// One day of storage (31 GB) and census (2 apps) for today, to prove
	// buildEconomicsView folds MeterStorageGBMonth/MeterAppMonths in — the
	// MAJOR fix-round finding: the view path used to call sweepUsage alone
	// and never see these meters at all. Expected contribution uses the
	// controller's denominator ruling: divide by days in THIS day's own
	// calendar month, computed the same way production code does, so the
	// assertion holds regardless of which real month the test runs in.
	now := time.Now().UTC()
	daysInMonth := time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	putStoreJSON(t, fx.rel, usage.StorageDayKey(date), usage.StorageDay{
		V: 1, Date: date, Apps: map[string]usage.AppStorage{
			fixtureAcct + "/" + fixtureApp: {BucketBytes: 31 * 1e9},
		},
	})
	putStoreJSON(t, fx.rel, usage.CensusDayKey(date), usage.CensusDay{
		V: 1, Date: date, Accounts: map[string]usage.CensusAccount{
			fixtureAcct: {Apps: 2, Routes: 3},
		},
	})

	sc := economics.DefaultScenario()
	sc.Name = "test"
	putStoreJSON(t, fx.rel, economics.ScenarioKey("test"), sc)
	putStoreJSON(t, fx.rel, economics.ActiveKey, economics.Active{Schema: 1, Name: "test"})

	view, err := fx.srv.LoadEconomics(ctx, "mtd")
	if err != nil {
		t.Fatal(err)
	}

	if view.Scenario.Name != "test" {
		t.Fatalf("Scenario.Name = %q, want %q", view.Scenario.Name, "test")
	}
	if view.ScenarioWarning != "" {
		t.Fatalf("ScenarioWarning = %q, want empty (a named, valid active scenario)", view.ScenarioWarning)
	}

	var acctRow *economics.AccountEconomics
	for i := range view.Accounts {
		if view.Accounts[i].Account == fixtureAcct {
			acctRow = &view.Accounts[i]
		}
	}
	if acctRow == nil {
		t.Fatalf("no AccountEconomics row for %q in %+v", fixtureAcct, view.Accounts)
	}
	if acctRow.CostUSD <= 0 {
		t.Fatalf("acctRow.CostUSD = %v, want > 0", acctRow.CostUSD)
	}

	var boxRow *BoxEconomics
	for i := range view.Boxes {
		if view.Boxes[i].Box == "box1" {
			boxRow = &view.Boxes[i]
		}
	}
	if boxRow == nil {
		t.Fatalf("no BoxEconomics row for box1 in %+v", view.Boxes)
	}
	if boxRow.Hours != 1 {
		t.Fatalf("boxRow.Hours = %v, want 1 (one hour bucket, \"09\", in the golden day)", boxRow.Hours)
	}

	// Independently recompute the same box's allocation via
	// economics.AllocateBox with hand-built load matching the golden
	// fixture's cpu/mem averages, and confirm LoadEconomics's box row agrees
	// — idle + allocated reconstructs the box's own total cost.
	load := economics.BoxLoad{
		Box:   "box1",
		Hours: 1,
		ByAccount: map[string]economics.BoxAccountLoad{
			fixtureAcct: {CPUCoreHours: 0.5, MemGBHours: 1.0},
		},
	}
	perAcct, idleUSD, totalUSD := economics.AllocateBox(sc.RateCard, sc.Allocation, load)
	allocated := perAcct[fixtureAcct]
	if math.Abs((idleUSD+allocated)-totalUSD) > 1e-9 {
		t.Fatalf("idle+allocated = %v, want totalUSD %v", idleUSD+allocated, totalUSD)
	}
	if math.Abs(boxRow.CostUSD-totalUSD) > 1e-9 {
		t.Fatalf("boxRow.CostUSD = %v, want %v", boxRow.CostUSD, totalUSD)
	}
	if math.Abs(boxRow.IdleUSD-idleUSD) > 1e-9 {
		t.Fatalf("boxRow.IdleUSD = %v, want %v", boxRow.IdleUSD, idleUSD)
	}

	if !strings.Contains(string(view.DataJSON), "meters") {
		t.Fatalf("DataJSON missing %q: %s", "meters", view.DataJSON)
	}

	wantStorage := 31.0 / float64(daysInMonth)
	if got := view.Meters[fixtureAcct][usage.MeterStorageGBMonth]; math.Abs(got-wantStorage) > 1e-9 {
		t.Fatalf("Meters[%q][storage_gb_month] = %v, want %v (31 GB / %d days in month)", fixtureAcct, got, wantStorage, daysInMonth)
	}
	wantAppMonths := 2.0 / float64(daysInMonth)
	if got := view.Meters[fixtureAcct][usage.MeterAppMonths]; math.Abs(got-wantAppMonths) > 1e-9 {
		t.Fatalf("Meters[%q][app_months] = %v, want %v (2 apps / %d days in month)", fixtureAcct, got, wantAppMonths, daysInMonth)
	}
	// AccountEconomics.CostUSD is derived from Meters, so the storage line
	// must be priced in too — the MAJOR finding's other symptom (cost
	// dropping the S3-storage line entirely).
	if got, want := acctRow.CostUSD, wantStorage*sc.RateCard.StorageGBMonthUSD; got < want {
		t.Fatalf("acctRow.CostUSD = %v, want >= %v (must include the storage line)", got, want)
	}
}

// TestLoadEconomicsWarnsOnMissingNamedScenario: active.json naming a
// scenario that doesn't exist under economics/scenarios/ is a WARNING, not
// silence — the spec distinguishes "no active.json at all" (fresh
// deployment, silent DefaultScenario) from "active.json points at
// something broken" (visible warning, still DefaultScenario so the page
// still renders).
func TestLoadEconomicsWarnsOnMissingNamedScenario(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	putStoreJSON(t, fx.rel, economics.ActiveKey, economics.Active{Schema: 1, Name: "missing"})

	view, err := fx.srv.LoadEconomics(ctx, "mtd")
	if err != nil {
		t.Fatal(err)
	}
	if view.Scenario.Name != economics.DefaultScenario().Name {
		t.Fatalf("Scenario.Name = %q, want default %q", view.Scenario.Name, economics.DefaultScenario().Name)
	}
	if view.ScenarioWarning == "" {
		t.Fatal("ScenarioWarning is empty, want a warning naming the unloadable scenario")
	}
}

// TestLoadEconomicsDefaultsSilentlyWithNoActiveFile: a fresh deployment with
// no economics/active.json at all must fall back to DefaultScenario with NO
// warning — that absence is the expected initial state, not a fault.
func TestLoadEconomicsDefaultsSilentlyWithNoActiveFile(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()

	view, err := fx.srv.LoadEconomics(ctx, "mtd")
	if err != nil {
		t.Fatal(err)
	}
	if view.Scenario.Name != economics.DefaultScenario().Name {
		t.Fatalf("Scenario.Name = %q, want default %q", view.Scenario.Name, economics.DefaultScenario().Name)
	}
	if view.ScenarioWarning != "" {
		t.Fatalf("ScenarioWarning = %q, want empty (missing active.json is a fresh deployment, not a fault)", view.ScenarioWarning)
	}
}

// TestLoadEconomicsDegradesWithoutRegistry: a console with no registry
// configured/mounted (MINOR 2, fix round) must still render the dashboard —
// sweepUsage simply attributes every sampled unit to release.OpsAccount,
// same as any other unmatched unit — with a visible Warning, never a hard
// error. This is the opposite of censusPass/statementsPass's own registry
// guard (TestCensusPassRefusesMissingRegistry): those are WRITE passes
// protecting a create-only day object from a bogus all-zero write; this is
// a READ path with nothing to protect by refusing.
func TestLoadEconomicsDegradesWithoutRegistry(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	fx.srv.cfg.Registry = filepath.Join(t.TempDir(), "nonexistent-registry.db")

	view, err := fx.srv.LoadEconomics(ctx, "mtd")
	if err != nil {
		t.Fatalf("LoadEconomics with no registry returned an error, want a degraded view: %v", err)
	}
	if view.Warning == "" {
		t.Fatal("Warning is empty, want a notice that the sweep degraded (no registry)")
	}
}

// TestLoadEconomicsAccountsSortStableOnTies: CostUSD-desc sorting must
// tie-break on Account ascending (MINOR 4, fix round) — otherwise the
// zero-cost tail (every account with no usage this period, all tied at 0)
// has no defined order and can visibly reshuffle on every background sweep.
func TestLoadEconomicsAccountsSortStableOnTies(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now()

	if err := fx.st.CreateAccount(testAccountID(), "zzzsqid", "Zedco", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.CreateAccount(testAccountID(), "aaasqid", "Aardco", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}

	view, err := fx.srv.LoadEconomics(ctx, "mtd")
	if err != nil {
		t.Fatal(err)
	}

	var order []string
	for _, a := range view.Accounts {
		if a.Account == "zzzsqid" || a.Account == "aaasqid" || a.Account == fixtureAcct {
			order = append(order, a.Account)
		}
	}
	want := []string{"aaasqid", fixtureAcct, "zzzsqid"}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v (Account ascending among CostUSD==0 ties)", order, want)
		}
	}
}

// TestBuildEconomicsViewRentedBoxMarginAndBYOExclusion: a MANAGED fleet's
// rented box shows on the dashboard as BOTH a cost (its captured rate, priced
// through the synthesized rate-card spec) AND a revenue (Hours × HourlyUSD,
// its captured rental rate) — so its margin is visible. A BYO fleet's box,
// discovered by the same sweep, must NOT enter the cost model (Task 3's
// deferred #3): the platform neither owns nor rents it out, so pricing it at
// the platform's rate would invent a cost that isn't ours. It therefore has
// no box row at all.
func TestBuildEconomicsViewRentedBoxMarginAndBYOExclusion(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()

	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	// A managed fleet owned by the fixture account, and a BYO fleet.
	if err := reg.CreateManagedFleet("managed", fx.sqid, "managed-data"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.CreateFleet(registry.Fleet{Name: "byo", Account: "zzz", Bucket: "byo-data"}); err != nil {
		t.Fatal(err)
	}

	// The managed fleet's box has a priced rented_box record: HourlyUSD is the
	// captured catalog rate. No explicit RateCard.Boxes entry, so its cost spec
	// is synthesized from that captured rate.
	const captured = 0.10
	if err := fx.st.CreateRentedBox(RentedBox{
		Account: fx.sqid, Fleet: "managed", Label: "m-1", Provider: "aws",
		Region: "eu-west-1", InstanceType: "t4g.small", CloudID: "i-m1",
		HourlyUSD: captured, ProvisionedAt: time.Now().Add(-3 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	date := usage.DayOf(time.Now())
	roll := func(box string) metrics.DayRollup {
		return metrics.DayRollup{V: 1, Box: box, Date: date, Hours: map[string]metrics.HourAgg{
			"09": {Units: map[string]map[string]metrics.Agg{
				"carlos-app@some-fleet-host.service": {"cpu": {Avg: 0.5, N: 60}, "mem_bytes": {Avg: 1e9, N: 60}},
			}},
		}}
	}
	putStoreJSON(t, fx.rel, "fleets/managed/"+metrics.DayKey("m-1", date), roll("m-1"))
	putStoreJSON(t, fx.rel, "fleets/byo/"+metrics.DayKey("b-1", date), roll("b-1"))

	view, err := fx.srv.buildEconomicsView(ctx, "mtd")
	if err != nil {
		t.Fatal(err)
	}

	var managedRow *BoxEconomics
	for i := range view.Boxes {
		switch view.Boxes[i].Box {
		case "managed/m-1":
			managedRow = &view.Boxes[i]
		case "byo/b-1":
			t.Fatalf("a BYO fleet's box entered the cost model: %+v", view.Boxes[i])
		}
	}
	if managedRow == nil {
		t.Fatalf("no box row for the managed rented box %q in %+v", "managed/m-1", view.Boxes)
	}
	// One hour bucket in the rollup => Hours == 1.
	if managedRow.Hours != 1 {
		t.Fatalf("managed box Hours = %v, want 1", managedRow.Hours)
	}
	// Cost is priced (synthesized spec at the captured rate) — a real cost line.
	if managedRow.CostUSD <= 0 {
		t.Fatalf("managed box CostUSD = %v, want > 0 (cost side visible)", managedRow.CostUSD)
	}
	// Revenue is the captured rental rate, Hours × HourlyUSD — NOT attribution.
	if math.Abs(managedRow.RevenueUSD-1*captured) > 1e-9 {
		t.Fatalf("managed box RevenueUSD = %v, want %v (Hours × captured HourlyUSD)", managedRow.RevenueUSD, captured)
	}
	// Default-cost case (no operator rate-card override): the captured HourlyUSD
	// is the platform's all-in per-hour rate, so cost and revenue are the SAME
	// multiplication (Hours × captured) via two code paths — equal to float
	// precision, NOT merely close. Any inherited additive-cost field in the
	// synthesized spec (e.g. EBSGB, which AllocateBox adds to the total but
	// never to the split) would break this exact equality and invent a loss
	// (money review, Important 1). Tolerance is 1e-9, matching the RevenueUSD
	// assertion above — a cent-wide window would let the ~$0.0036/h EBS term
	// slip through at this 1-hour fixture, guarding nothing.
	if math.Abs(managedRow.CostUSD-managedRow.RevenueUSD) > 1e-9 {
		t.Fatalf("managed box CostUSD %v vs RevenueUSD %v: want exactly equal (default-cost margin ≈ 0, no fabricated loss)", managedRow.CostUSD, managedRow.RevenueUSD)
	}
}
