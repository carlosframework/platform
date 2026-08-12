package console

import (
	"context"
	"math"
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
