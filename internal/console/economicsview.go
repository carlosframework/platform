// Console-side read path for unit economics: assembling what the operator
// /fleet/economics dashboard (Task 13) renders out of sweepUsage's per-day
// accumulation (economicspass.go), an active pricing scenario
// (internal/economics), and the two most recent real bills. Like
// metricsview.go this is a bucket sweep plus an in-process cache — nothing
// here writes anything.
package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/usage"
)

// economicsCacheTTL/economicsStaleServeCeiling/economicsSweepTimeout mirror
// metricsview.go's metricsCacheTTL/metricsStaleServeCeiling/
// metricsSweepTimeout exactly (same 60s freshness window, same 2-minute
// stale-while-revalidate ceiling) — see those constants' doc comments for
// the full reasoning, which applies here unchanged: LoadEconomics is called
// from the same kind of per-request path (the dashboard page) and must not
// make every request pay for a fresh bucket sweep.
const (
	economicsCacheTTL          = 60 * time.Second
	economicsStaleServeCeiling = 2 * time.Minute
	economicsSweepTimeout      = 15 * time.Second
)

// EconomicsView is one priced period, ready to render.
type EconomicsView struct {
	GeneratedAt time.Time
	Period      string
	Scenario    economics.Scenario // active (bucket) or DefaultScenario fallback
	// ScenarioWarning is set when active.json named a scenario that could
	// not be loaded/parsed/validated — never set when active.json is simply
	// absent (a fresh deployment, not a fault; see loadActiveScenario).
	ScenarioWarning string
	// Warning is set when the SWEEP itself degraded — currently only "no
	// registry configured/reachable", which makes every sampled unit
	// attribute to release.OpsAccount instead of its real account (see
	// loadRoutesForEconomics). Distinct from ScenarioWarning: the two can
	// both be set at once and Task 13 renders them as separate notices.
	Warning                 string
	Scenarios               []string                      // names under economics/scenarios/
	Accounts                []economics.AccountEconomics  // priced under Scenario, sorted by CostUSD desc, Account asc on ties
	Meters                  map[string]map[string]float64 // account -> meter (for embedding)
	Boxes                   []BoxEconomics
	Bills                   []economics.Bill // this month + previous, if present
	CoveredDays, PeriodDays int
	// DaysInMonth is the CURRENT real calendar month's length (statementsPass's
	// own daysInMonth derivation: time.Date(y, mo+1, 0, ...).Day()) —
	// deliberately NOT PeriodDays, which on "mtd" is only the number of days
	// elapsed so far this month. economics.Project's mtd->full-month
	// projection needs the FULL month's length as its target denominator's
	// mate; PeriodDays there would make the projected figure equal plain MTD
	// whenever coverage is complete, which is a labelled projection that
	// doesn't project (the honesty rule's whole point). Populated on every
	// view regardless of Period — only "mtd" ever renders it.
	DaysInMonth int
	DataJSON    template.JS // the embedded payload — see economicsPayload
}

// BoxEconomics is one box, priced under Scenario over the period.
type BoxEconomics struct {
	Box           string
	Hours         float64
	CostUSD       float64
	IdleUSD       float64
	RevenueUSD    float64 // Σ over tenants: their revenue × (this box's allocated share / their total allocated cost)
	Utilization   float64 // 1 - IdleUSD/CostUSD (0 when CostUSD is 0)
	EgressMetered bool
}

// economicsPayload is DataJSON's shape: everything Task 13's inline knob JS
// needs to redo AllocateBox/PriceAccount client-side when an operator tweaks
// a scenario knob live, without a server round trip. Field names are frozen
// by that JS — change both together (economics.go's PriceAccount doc carries
// the same warning for the pricing formulas themselves). Every field,
// including the nested economics.BoxLoad/BoxAccountLoad values inside
// BoxLoads, carries an explicit snake_case json tag (compute.go) — one
// convention for the whole payload, not a mix of Go field names and
// snake_case. json.Marshal HTML-escapes '<', '>' and '&' by default (unlike
// an Encoder with SetEscapeHTML(false)) — that default is exactly what
// keeps this safe to embed inside a literal <script> block, so it must stay
// in effect: never swap this for an Encoder with escaping turned off.
type economicsPayload struct {
	Scenario economics.Scenario            `json:"scenario"`
	Meters   map[string]map[string]float64 `json:"meters"`
	BoxLoads map[string]economics.BoxLoad  `json:"boxLoads"`
	BoxSpecs map[string]economics.BoxSpec  `json:"boxSpecs"`
	// RentedRevenue is the captured-rate rental revenue (Hours × HourlyUSD)
	// for each rented box, keyed by its "<fleet>/<label>" sweep name. The
	// knob-drawer recompute (economics.html) uses it verbatim for a rented
	// box's Revenue/Profit cells instead of the tenant-attribution formula —
	// the rate is captured data, invariant under a scenario tweak. Additive
	// (omitempty): a box absent from the map is priced by attribution, exactly
	// as before this field existed.
	RentedRevenue map[string]float64 `json:"rentedRevenue,omitempty"`
	Bills         []economics.Bill   `json:"bills"`
	CoveredDays   int                `json:"coveredDays"`
	PeriodDays    int                `json:"periodDays"`
	// DaysInMonth mirrors EconomicsView.DaysInMonth (this struct's doc
	// comment above explains why it must NOT be confused with PeriodDays) —
	// additive key, the JS twin of the Go-side project() call's third
	// argument.
	DaysInMonth int `json:"daysInMonth"`
}

// economicsCacheEntry is one period's cached sweep — the metricsCache
// pattern (metricsview.go:187-338) copied per period rather than once: mu
// guards the fields and is never held across bucket IO; sweeping/done
// serialise the IO instead, so a cold sweep for "mtd" never blocks a caller
// asking for "last". See metricsCache's doc comment for the full reasoning
// behind every field here — it applies verbatim, just keyed by period.
type economicsCacheEntry struct {
	mu       sync.Mutex
	at       time.Time
	view     *EconomicsView
	sweeping bool
	done     chan struct{}
}

// economicsCache holds one economicsCacheEntry per period ("mtd", "last",
// "7d") — a small map rather than three named fields, since LoadEconomics
// normalizes any period string to one of those three before ever touching
// the cache (normalizeEconomicsPeriod), so the map never grows past three
// entries. entries itself is guarded by mu; each entry's own mu guards that
// entry's fields, exactly as metricsCache guards its single set.
type economicsCache struct {
	mu      sync.Mutex
	entries map[string]*economicsCacheEntry
}

// entry returns the stable cache slot for period, creating it on first use.
func (s *Server) economicsCacheEntry(period string) *economicsCacheEntry {
	c := &s.economicsCache
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]*economicsCacheEntry{}
	}
	e := c.entries[period]
	if e == nil {
		e = &economicsCacheEntry{}
		c.entries[period] = e
	}
	return e
}

// normalizeEconomicsPeriod maps any unrecognized period string to "mtd" —
// the brief's default, and the shape that keeps the cache map bounded to
// exactly three entries regardless of what a caller passes.
func normalizeEconomicsPeriod(period string) string {
	switch period {
	case "mtd", "last", "7d":
		return period
	default:
		return "mtd"
	}
}

// economicsPeriodBounds turns a normalized period into a [from, to] range,
// evaluated against now: "mtd" is the first of this month through now;
// "last" is the WHOLE previous calendar month; "7d" is now-7d through now.
// Previous-month arithmetic goes through the first of THIS month rather than
// now.AddDate(0, -1, 0) directly, to dodge time.AddDate's day-overflow
// behaviour (e.g. Mar 31 minus one month normalizing to Mar 3, not Feb 28) —
// day 1 never overflows.
func economicsPeriodBounds(period string, now time.Time) (from, to time.Time) {
	now = now.UTC()
	firstOfThisMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	switch period {
	case "last":
		firstOfLastMonth := firstOfThisMonth.AddDate(0, -1, 0)
		lastOfLastMonth := firstOfThisMonth.AddDate(0, 0, -1)
		return firstOfLastMonth, lastOfLastMonth
	case "7d":
		return now.AddDate(0, 0, -7), now
	default: // "mtd"
		return firstOfThisMonth, now
	}
}

// LoadEconomics prices usage over period ("mtd" default, "last", "7d") under
// the active scenario, caching the result per period in-process — the same
// three-state freshness logic as LoadMetrics (metricsview.go:257-338):
// FRESH within economicsCacheTTL returns immediately; STALE-WITHIN-CEILING
// (past the TTL but within economicsStaleServeCeiling) also returns
// immediately and kicks a background refresh; COLD or STALE-PAST-THE-CEILING
// blocks for a real sweep and surfaces its error. See LoadMetrics's doc
// comment for the full reasoning — it applies here verbatim, just against a
// per-period cache entry instead of one shared cache.
//
// The returned *EconomicsView is otherwise READ-ONLY: it (or its unexported
// twin) is shared with the in-process cache and any other concurrent caller
// of the same period. copyEconomicsView gives each caller its own Accounts
// backing array and top-level Meters map specifically so a caller may
// freely sort.Slice(view.Accounts, ...) or add/remove top-level Meters
// entries without racing the cache or another caller doing the same —
// Task 13's dashboard sort is the motivating case. Every OTHER field
// (Scenario, Boxes, Bills, Scenarios, DataJSON, ...) is still shared: treat
// those, and the inner per-account meter maps Meters' values point at, as
// immutable.
func (s *Server) LoadEconomics(ctx context.Context, period string) (*EconomicsView, error) {
	period = normalizeEconomicsPeriod(period)
	c := s.economicsCacheEntry(period)
	for {
		c.mu.Lock()
		if !c.at.IsZero() && time.Since(c.at) < economicsCacheTTL {
			view := c.view
			c.mu.Unlock()
			return copyEconomicsView(view), nil
		}
		if !c.at.IsZero() && time.Since(c.at) <= economicsStaleServeCeiling {
			view := c.view
			if !c.sweeping {
				s.startBackgroundEconomicsSweep(c, period)
			}
			c.mu.Unlock()
			return copyEconomicsView(view), nil
		}
		if c.sweeping {
			wait := c.done
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		c.sweeping = true
		c.done = make(chan struct{})
		done := c.done
		c.mu.Unlock()

		var (
			view *EconomicsView
			err  = errors.New("console: economics sweep did not complete")
		)
		func() {
			defer func() {
				c.mu.Lock()
				if err == nil {
					c.at = time.Now()
					c.view = view
				}
				c.sweeping = false
				close(done)
				c.mu.Unlock()
			}()
			view, err = s.buildEconomicsView(ctx, period)
		}()

		if err != nil {
			return nil, err
		}
		return copyEconomicsView(view), nil
	}
}

// copyEconomicsView returns a shallow copy of v safe for a caller to sort or
// otherwise rearrange in place without racing the cache: Accounts gets a
// fresh backing array (Task 14's dashboard sorts it) and Meters gets a fresh
// top-level map (inner per-account maps are still shared by reference —
// cheap at this size, and no known caller rewrites a meter value in place
// rather than reading it). See LoadEconomics's doc comment for the full
// read-only contract this exists to enforce.
func copyEconomicsView(v *EconomicsView) *EconomicsView {
	cp := *v
	cp.Accounts = append([]economics.AccountEconomics(nil), v.Accounts...)
	cp.Meters = make(map[string]map[string]float64, len(v.Meters))
	for acct, mm := range v.Meters {
		cp.Meters[acct] = mm
	}
	return &cp
}

// startBackgroundEconomicsSweep mirrors startBackgroundSweep
// (metricsview.go:361-391): launches buildEconomicsView on its own
// goroutine, detached (context.Background(), since there is no caller
// behind it — buildEconomicsView bounds itself with economicsSweepTimeout),
// with an explicit recover since no net/http per-connection recover sits
// above it. A failed or panicked background sweep is only logged: no caller
// is waiting on its error, and the stale cache it leaves untouched is still
// valid data. Must be called with c.mu held.
func (s *Server) startBackgroundEconomicsSweep(c *economicsCacheEntry, period string) {
	c.sweeping = true
	c.done = make(chan struct{})
	done := c.done
	go func() {
		var (
			view *EconomicsView
			err  = errors.New("console: background economics sweep did not complete")
		)
		defer func() {
			rec := recover()
			c.mu.Lock()
			if err == nil {
				c.at = time.Now()
				c.view = view
			}
			c.sweeping = false
			close(done)
			c.mu.Unlock()
			switch {
			case rec != nil:
				log.Printf("console: background economics sweep panic, cache left at its last good sweep: %v", rec)
			case err != nil:
				log.Printf("console: background economics sweep: %v", err)
			}
		}()
		view, err = s.buildEconomicsView(context.Background(), period)
	}()
}

// buildEconomicsView is the bucket half of LoadEconomics: sweepUsage over
// the period's bounds, the active scenario, priced accounts and boxes, the
// two most recent bills, and the embedded payload — on a context detached
// from the caller's (WithoutCancel) and bounded by economicsSweepTimeout,
// exactly like sweepAll (metricsview.go:404-411). It holds no lock.
func (s *Server) buildEconomicsView(ctx context.Context, period string) (*EconomicsView, error) {
	sweepCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), economicsSweepTimeout)
	defer cancel()

	now := time.Now().UTC()
	from, to := economicsPeriodBounds(period, now)
	// daysInMonth is the CURRENT real month's length, statementsPass's own
	// derivation (economicspass.go) — see EconomicsView.DaysInMonth's doc
	// comment for why this must be the full month, not PeriodDays.
	daysInMonth := time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()

	routes, reg, warning := s.loadRoutesForEconomics(sweepCtx)

	sweep, err := s.sweepUsage(sweepCtx, from, to, routes, reg)
	if err != nil {
		return nil, fmt.Errorf("console: load economics: %w", err)
	}
	if err := s.foldStorageAndCensus(sweepCtx, from, to, sweep.PerAccount); err != nil {
		return nil, fmt.Errorf("console: load economics: %w", err)
	}

	sc, scenarioWarning := s.loadActiveScenario(sweepCtx)

	scenarioNames, err := s.listScenarioNames(sweepCtx)
	if err != nil {
		return nil, fmt.Errorf("console: load economics: %w", err)
	}

	// Union of accounts to price: every account with usage this period plus
	// every live console account — the same "an account with zero usage
	// still gets a row" reasoning statementsPass documents (economicspass.go)
	// applies to the dashboard just as much as to statements.
	accounts, err := s.store.Accounts()
	if err != nil {
		return nil, fmt.Errorf("console: load economics: %w", err)
	}
	universe := map[string]bool{}
	for acct := range sweep.PerAccount {
		universe[acct] = true
	}
	for _, a := range accounts {
		universe[a.Sqid] = true
	}

	// Rented (platform-managed) boxes: their captured per-hour rate is both the
	// cost basis (synthesized into the rate card when the operator hasn't named
	// an explicit spec) and, at Hours × HourlyUSD, the revenue this box earns.
	// Keyed by the sweep display name "<fleet>/<label>" (sweepScopes), the same
	// key sweep.PerBox and RateCard.Boxes use.
	rented, err := s.store.ListRentedBoxes("")
	if err != nil {
		return nil, fmt.Errorf("console: load economics: list rented boxes: %w", err)
	}
	rentedByName := make(map[string]RentedBox, len(rented))
	for _, b := range rented {
		rentedByName[b.Fleet+"/"+b.Label] = b
	}

	// The cost model prices only boxes the platform actually pays for: its own
	// root-level boxes, and MANAGED fleets' boxes. A BYO fleet's box is
	// telemetry we see but hardware we neither own nor rent out, so it never
	// enters the cost model at our own rate (Task 3's deferred #3). Managed
	// rented boxes with no explicit RateCard.Boxes entry get a spec synthesized
	// from their captured rate (sc gets a private, copied Boxes map first, so
	// the augmentation never mutates a shared scenario or the DefaultScenario).
	managed := map[string]bool{}
	sc.RateCard.Boxes = augmentBoxSpecs(sc.RateCard.Boxes, rentedByName, sweep.PerBox)
	costLoads := make(map[string]economics.BoxLoad, len(sweep.PerBox))
	for box, load := range sweep.PerBox {
		if boxCostEligible(box, reg, rentedByName, managed) {
			costLoads[box] = load
		}
	}

	// Allocate each cost-eligible box's period cost across the accounts that
	// used it (economics.AllocateBox), and remember each account's TOTAL
	// allocated cost across every box it touched — PriceAccount needs that
	// total, and the per-box revenue attribution below needs each box's SHARE.
	type boxAlloc struct {
		perAccount        map[string]float64
		idleUSD, totalUSD float64
	}
	allocByBox := make(map[string]boxAlloc, len(costLoads))
	totalAllocated := map[string]float64{}
	for box, load := range costLoads {
		perAcct, idle, total := economics.AllocateBox(sc.RateCard, sc.Allocation, load)
		allocByBox[box] = boxAlloc{perAccount: perAcct, idleUSD: idle, totalUSD: total}
		for acct, usd := range perAcct {
			totalAllocated[acct] += usd
		}
	}

	meters := make(map[string]map[string]float64, len(universe))
	accountRows := make([]economics.AccountEconomics, 0, len(universe))
	for acct := range universe {
		mm := sweep.PerAccount[acct]
		if mm == nil {
			mm = map[string]float64{}
		}
		meters[acct] = mm
		accountRows = append(accountRows, economics.PriceAccount(sc, acct, mm, totalAllocated[acct]))
	}
	// CostUSD desc, Account asc on ties — a stable tie-break so the
	// zero-cost tail (every account with no usage this period, all tied at
	// 0) doesn't visibly reshuffle on every 60s background sweep.
	sort.Slice(accountRows, func(i, j int) bool {
		if accountRows[i].CostUSD != accountRows[j].CostUSD {
			return accountRows[i].CostUSD > accountRows[j].CostUSD
		}
		return accountRows[i].Account < accountRows[j].Account
	})

	// Revenue per box. A rented (managed) box earns its captured rental rate
	// directly — Hours × HourlyUSD (economics.PriceRentedBoxes), never the
	// allocation attribution and never a rate-sheet rate — which is what makes
	// its margin (revenue − cost) visible on the dashboard. rentedRevenue
	// carries that same figure into the payload so the knob-drawer recompute
	// (economics.html) uses it verbatim: the rental rate is captured data, not
	// a knob, so it is invariant under a scenario tweak. Every OTHER box (a
	// root-level platform box shared across tenants) keeps the attribution
	// formula: boxShare = allocated[box][acct] / totalAllocated[acct] (0 when
	// the total is 0), box.RevenueUSD += acct.RevenueUSD × boxShare.
	rentedRevenue := map[string]float64{}
	boxRows := make([]BoxEconomics, 0, len(costLoads))
	for box, load := range costLoads {
		alloc := allocByBox[box]
		var revenue float64
		if rb, ok := rentedByName[box]; ok {
			revenue = economics.PriceRentedBoxes([]economics.RentedBoxHours{
				{Account: rb.Account, Hours: load.Hours, HourlyUSD: rb.HourlyUSD},
			})
			rentedRevenue[box] = revenue
		} else {
			for _, ae := range accountRows {
				total := totalAllocated[ae.Account]
				if total == 0 {
					continue
				}
				share := alloc.perAccount[ae.Account] / total
				revenue += ae.RevenueUSD * share
			}
		}
		util := 0.0
		if alloc.totalUSD > 0 {
			util = 1 - alloc.idleUSD/alloc.totalUSD
		}
		boxRows = append(boxRows, BoxEconomics{
			Box:           box,
			Hours:         load.Hours,
			CostUSD:       alloc.totalUSD,
			IdleUSD:       alloc.idleUSD,
			RevenueUSD:    revenue,
			Utilization:   util,
			EgressMetered: sweep.EgressMetered[box], // absent boxes default false — see usageSweep.EgressMetered
		})
	}
	sort.Slice(boxRows, func(i, j int) bool { return boxRows[i].Box < boxRows[j].Box })

	bills, err := s.loadRecentBills(sweepCtx, now)
	if err != nil {
		return nil, fmt.Errorf("console: load economics: %w", err)
	}

	payload := economicsPayload{
		Scenario:      sc,
		Meters:        meters,
		BoxLoads:      costLoads,
		BoxSpecs:      sc.RateCard.Boxes,
		RentedRevenue: rentedRevenue,
		Bills:         bills,
		CoveredDays:   sweep.CoveredDays,
		PeriodDays:    sweep.PeriodDays,
		DaysInMonth:   daysInMonth,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("console: load economics: marshal payload: %w", err)
	}

	return &EconomicsView{
		GeneratedAt:     now,
		Period:          period,
		Scenario:        sc,
		ScenarioWarning: scenarioWarning,
		Warning:         warning,
		Scenarios:       scenarioNames,
		Accounts:        accountRows,
		Meters:          meters,
		Boxes:           boxRows,
		Bills:           bills,
		CoveredDays:     sweep.CoveredDays,
		PeriodDays:      sweep.PeriodDays,
		DaysInMonth:     daysInMonth,
		DataJSON:        template.JS(raw),
	}, nil
}

// augmentBoxSpecs returns a COPY of base with a spec synthesized from each
// rented box's captured rate, for any rented box that is actually swept this
// period and has no explicit entry already. Copying first is deliberate: base
// is a scenario's live Boxes map (a DefaultScenario's or an unmarshalled one),
// and mutating it in place would leak synthesized rows into a shared or reused
// scenario. An explicit operator-set spec always wins — this only fills the
// gap.
//
// The synthesized spec inherits the default ("") box's Cores/MemGB — the ONLY
// fields AllocateBox uses to split a shared box's cost by resource share, so
// inheriting them keeps that split working (the pre-existing behaviour when an
// unlisted box fell back to the "" spec) — and overrides HourUSD to the box's
// captured catalog rate. EBSGB is deliberately zeroed: AllocateBox adds
// EBSGB×EBSGBMonthUSD×Hours/730 to the box TOTAL but never to the per-account
// split, so inheriting the default's EBSGB would purely inflate cost with no
// allocation benefit and invent a LOSS (money review, Important 1) — the
// captured HourlyUSD is already the platform's all-in per-hour box rate.
// Pricing at that rate yields margin ≈ 0 (cost ≈ revenue) until the operator
// names their real (lower) cost, the honest default rather than an invented
// profit OR loss. A RentedBox record carries no capacity of its own, so the
// default spec's Cores/MemGB are the best available estimate for the split.
func augmentBoxSpecs(base map[string]economics.BoxSpec, rentedByName map[string]RentedBox, swept map[string]economics.BoxLoad) map[string]economics.BoxSpec {
	out := make(map[string]economics.BoxSpec, len(base)+len(rentedByName))
	for k, v := range base {
		out[k] = v
	}
	for name, b := range rentedByName {
		if _, swept := swept[name]; !swept {
			continue
		}
		if _, named := out[name]; named {
			continue
		}
		spec := out[""] // the default Cores/MemGB; "" is guaranteed present by Scenario.Validate
		spec.HourUSD = b.HourlyUSD
		spec.EBSGB = 0 // captured HourlyUSD is already all-in; EBS is not split, only inflates cost
		out[name] = spec
	}
	return out
}

// boxCostEligible reports whether a swept box enters the platform cost model.
// A root-level box (no "/") is the platform's own and always counts. A
// fleet-scoped box "<fleet>/<label>" counts only when its fleet is
// platform-MANAGED (registry.Fleet.Managed): a BYO fleet's box is telemetry
// the platform sees but hardware it does not own or pay for, so pricing it at
// the platform's own rate would invent a cost that isn't ours (Task 3's
// deferred #3). A box with a rented_box record is recognized as managed
// without a registry read (that record exists only for a managed provision),
// which also keeps it eligible when the registry is degraded (reg nil); any
// other fleet box with no registry to consult is excluded, failing toward NOT
// inventing cost. managed memoizes FleetManaged across boxes of one sweep.
func boxCostEligible(box string, reg *registry.Registry, rentedByName map[string]RentedBox, managed map[string]bool) bool {
	fleet, _, isFleet := strings.Cut(box, "/")
	if !isFleet {
		return true
	}
	if _, ok := rentedByName[box]; ok {
		return true
	}
	if reg == nil {
		return false
	}
	m, ok := managed[fleet]
	if !ok {
		var err error
		if m, err = reg.FleetManaged(fleet); err != nil {
			log.Printf("console: load economics: fleet %s managed lookup: %v; excluding its box from the cost model", fleet, err)
			m = false
		}
		managed[fleet] = m
	}
	return m
}

// loadRoutesForEconomics resolves the routes sweepUsage needs to attribute
// sampled units to accounts, DEGRADING rather than failing when the
// registry is missing or unreadable — the opposite of openPassRegistry's
// refusal, and deliberately so: that refusal protects a WRITE pass from
// reading registry.Open's freshly-created empty sqlite as "zero routes" and
// writing a permanent, uncorrectable all-zero day. This is a READ path —
// there is nothing to protect by refusing. A nil routes list simply means
// unitOwner falls every sampled unit through to release.OpsAccount
// (indistinguishable from platform overhead, same as any other unmatched
// unit), and the dashboard still renders with a visible warning rather than
// a blank 500 — precedent: commit 0958fa3, instances health degrading on a
// console with no registry rather than failing the page.
//
// The same reg is also returned for sweepUsage's fleet-account lookups
// (boxRef.account, economicspass.go) — a second open would just re-read the
// same file for no reason, and reg degrades exactly like routes: nil on
// failure, sweepScopes falls every fleet's usage to release.OpsAccount.
func (s *Server) loadRoutesForEconomics(ctx context.Context) (routes []registry.Route, reg *registry.Registry, warning string) {
	reg, err := s.openPassRegistry()
	if err != nil {
		return nil, nil, fmt.Sprintf("no registry available (%v); usage cannot be attributed to accounts by route this sweep", err)
	}
	routes, err = reg.List()
	if err != nil {
		return nil, nil, fmt.Sprintf("registry: %v; usage cannot be attributed to accounts by route this sweep", err)
	}
	return routes, reg, ""
}

// loadActiveScenario resolves economics.ActiveKey -> named scenario ->
// Validate, per the spec's fallback rule: economics/active.json simply not
// existing yet is a FRESH DEPLOYMENT, not a fault — DefaultScenario with no
// warning. Every OTHER failure past that point (active.json unreadable or
// corrupt, the scenario it names missing, corrupt, or failing Validate) IS a
// fault worth a visible warning, but still degrades to DefaultScenario
// rather than failing the whole view — the dashboard must still render.
func (s *Server) loadActiveScenario(ctx context.Context) (sc economics.Scenario, warning string) {
	raw, _, err := s.cfg.Releases.Get(ctx, economics.ActiveKey)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return economics.DefaultScenario(), ""
		}
		return economics.DefaultScenario(), fmt.Sprintf("read %s: %v; using the default scenario", economics.ActiveKey, err)
	}
	var active economics.Active
	if jerr := json.Unmarshal(raw, &active); jerr != nil {
		return economics.DefaultScenario(), fmt.Sprintf("%s is corrupt: %v; using the default scenario", economics.ActiveKey, jerr)
	}

	scRaw, _, err := s.cfg.Releases.Get(ctx, economics.ScenarioKey(active.Name))
	if err != nil {
		return economics.DefaultScenario(), fmt.Sprintf("active scenario %q: %v; using the default scenario", active.Name, err)
	}
	var scenario economics.Scenario
	if jerr := json.Unmarshal(scRaw, &scenario); jerr != nil {
		return economics.DefaultScenario(), fmt.Sprintf("active scenario %q is corrupt: %v; using the default scenario", active.Name, jerr)
	}
	if verr := scenario.Validate(); verr != nil {
		return economics.DefaultScenario(), fmt.Sprintf("active scenario %q is invalid: %v; using the default scenario", active.Name, verr)
	}
	return scenario, ""
}

// listScenarioNames lists economics/scenarios/*.json and strips both the
// prefix and the extension — the flat set of names a scenario picker (Task
// 13) offers, alongside "default" (DefaultScenario is never itself stored).
func (s *Server) listScenarioNames(ctx context.Context) ([]string, error) {
	keys, err := s.cfg.Releases.List(ctx, economics.ScenariosPrefix)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", economics.ScenariosPrefix, err)
	}
	names := make([]string, 0, len(keys))
	for _, key := range keys {
		rest := strings.TrimPrefix(key, economics.ScenariosPrefix)
		name := strings.TrimSuffix(rest, ".json")
		if name == "" || name == rest || strings.Contains(name, "/") {
			continue // defensive: skip anything not a flat "<name>.json" scenario file
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// loadRecentBills reads economics.BillKey for now's month and the one
// before it — regardless of the requested period, per the brief — and
// simply omits a month with no bill object rather than erroring: a missing
// bill is a normal, ongoing state (this month's hasn't been pulled yet),
// not a fault.
func (s *Server) loadRecentBills(ctx context.Context, now time.Time) ([]economics.Bill, error) {
	firstOfThisMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	firstOfLastMonth := firstOfThisMonth.AddDate(0, -1, 0)
	months := []string{usage.MonthOf(now), usage.MonthOf(firstOfLastMonth)}

	var bills []economics.Bill
	for _, month := range months {
		raw, _, err := s.cfg.Releases.Get(ctx, economics.BillKey(month))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("bill %s: %w", month, err)
		}
		var b economics.Bill
		if jerr := json.Unmarshal(raw, &b); jerr != nil {
			log.Printf("console: load economics: parse %s: %v", economics.BillKey(month), jerr)
			continue
		}
		bills = append(bills, b)
	}
	return bills, nil
}
