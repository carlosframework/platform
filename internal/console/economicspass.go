package console

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// economicsPassInterval is how often the pass wakes. Each day's objects are
// create-only, so waking hourly costs one conditional GET per family once
// the day is written — and catches up promptly after a console restart.
const economicsPassInterval = time.Hour

// catalogSetAtLayout is the wire format of the catalog save form's hidden
// "set_at" field (the lost-update guard, review finding — Task 6
// follow-up): server.go's catalogSetAtHidden template func writes it,
// handleEconomicsCatalogSave below parses it back with the identical
// layout. RFC3339Nano rather than time.RFC3339 only because it round-trips
// ANY precision without loss; release.SetCatalog always truncates SetAt to
// the second in practice, so the fractional part is simply absent on the
// wire either way.
const catalogSetAtLayout = time.RFC3339Nano

// StartEconomicsPass runs economicsPass immediately and then hourly until
// ctx is done. Started from cmd/console's serve(), deliberately NOT from
// NewServer — the StartAlertWatcher rule: test servers never grow
// goroutines (alertwatch.go:44).
func (s *Server) StartEconomicsPass(ctx context.Context) {
	t := time.NewTicker(economicsPassInterval)
	defer t.Stop()
	for {
		if err := s.economicsPass(ctx, time.Now()); err != nil {
			log.Printf("console: economics pass: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// economicsPass runs the daily economics writes for now's UTC day: census,
// storage sweep, statements, bill pull. Each stage degrades independently —
// a failed stage logs and the next still runs, because a missing census day
// must not cost the month's statements (spec: error handling).
func (s *Server) economicsPass(ctx context.Context, now time.Time) error {
	date := usage.DayOf(now)
	if err := s.censusPass(ctx, date); err != nil {
		log.Printf("console: census pass %s: %v", date, err)
	}
	if err := s.storagePass(ctx, date); err != nil {
		log.Printf("console: storage pass %s: %v", date, err)
	}
	if err := s.statementsPass(ctx, now); err != nil {
		log.Printf("console: statements pass: %v", err)
	}
	if err := s.billPass(ctx, now); err != nil {
		log.Printf("console: bill pass: %v", err)
	}
	// Managed-box retention (private-instances, Task 10): reap parked, expired,
	// fully-terminated fleets. Same degrade-independently posture — a reap
	// failure logs and the pass still returns nil.
	if err := s.reapRetiredFleets(ctx, now); err != nil {
		log.Printf("console: reap retired fleets: %v", err)
	}
	return nil
}

// openPassRegistry opens the console's registry for a daily pass, refusing
// early rather than letting registry.Open's sql.Open silently create and
// migrate an EMPTY sqlite file at an unconfigured or unmounted path — a
// pass that read that as "zero routes" would write a permanent, uncorrectable
// all-zero day (create-only) and leave a stray sqlite file behind. Shared by
// every pass that reads routes (censusPass, statementsPass); mirrors
// instanceHealth's same-shaped guard for the empty-string case
// (apiinstances.go:207).
func (s *Server) openPassRegistry() (*registry.Registry, error) {
	if s.cfg.Registry == "" {
		return nil, fmt.Errorf("no registry configured")
	}
	if _, err := os.Stat(s.cfg.Registry); err != nil {
		return nil, fmt.Errorf("registry %s: %w", s.cfg.Registry, err)
	}
	return openRegistry(s.cfg.Registry)
}

// censusPass snapshots per-account app/route counts, create-only. Counted by
// account SQID (release.RouteAccount's output, e.g. "bab" — never the
// console store's display Name, e.g. "ops"): release.RouteAccount normalizes
// a route with no account (Route.Account == "") to release.OpsAccount, the
// deployment operator's built-in account — so pre-accounts routes land in
// one place instead of scattering under "".
func (s *Server) censusPass(ctx context.Context, date string) error {
	key := usage.CensusDayKey(date)
	if _, _, err := s.cfg.Releases.Get(ctx, key); err == nil {
		return nil // today already written (by us or a sibling console)
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return fmt.Errorf("console: census pass: %w", err)
	}
	routes, err := reg.List()
	if err != nil {
		return err
	}
	accounts := map[string]usage.CensusAccount{}
	apps := map[string]map[string]bool{}
	for _, rt := range routes {
		acct := release.RouteAccount(rt)
		c := accounts[acct]
		c.Routes++
		if apps[acct] == nil {
			apps[acct] = map[string]bool{}
		}
		if rt.App != "" && !apps[acct][rt.App] {
			apps[acct][rt.App] = true
			c.Apps++
		}
		accounts[acct] = c
	}
	day := usage.CensusDay{V: 1, Date: date, Accounts: accounts}
	_, err = usage.CreateDayObject(ctx, s.cfg.Releases, key, day)
	return err
}

// storagePass sizes every app's deployment-bucket prefix, plus its tenant
// object store when one is provisioned, create-only per day. Requires the
// bucket to support sized listings (release.SizeLister); a store that
// cannot answer marks the day's sweep absent rather than lying with zeros.
func (s *Server) storagePass(ctx context.Context, date string) error {
	key := usage.StorageDayKey(date)
	if _, _, err := s.cfg.Releases.Get(ctx, key); err == nil {
		return nil // today already written (by us or a sibling console)
	}
	sizer, ok := s.cfg.Releases.(release.SizeLister)
	if !ok {
		log.Printf("console: storage pass: bucket store does not support sized listings; skipping")
		return nil
	}
	// ListDirs (both DirStore and S3Store) returns each child as a FULL,
	// slash-terminated prefix — "apps/bab/", not "bab" — so the next level's
	// call takes that string straight back as its own prefix, and the bare
	// name for map keys/AppPrefix is recovered by trimming both ends.
	acctPrefixes, err := s.cfg.Releases.ListDirs(ctx, "apps/")
	if err != nil {
		return err
	}
	day := usage.StorageDay{V: 1, Date: date, Apps: map[string]usage.AppStorage{}}
	for _, acctPrefix := range acctPrefixes {
		acct := strings.TrimSuffix(strings.TrimPrefix(acctPrefix, "apps/"), "/")
		appPrefixes, err := s.cfg.Releases.ListDirs(ctx, acctPrefix)
		if err != nil {
			return err
		}
		for _, appPrefix := range appPrefixes {
			app := strings.TrimSuffix(strings.TrimPrefix(appPrefix, acctPrefix), "/")
			sizes, err := sizer.ListSizes(ctx, release.AppPrefix(acct, app))
			if err != nil {
				return err
			}
			var st usage.AppStorage
			for _, ks := range sizes {
				st.BucketBytes += ks.Size
			}
			rec, _, gerr := objstore.Get(ctx, s.cfg.Releases, acct, app)
			if gerr != nil {
				// Absent is (nil, "", nil) — objstore.Get's own idiom — so a
				// non-nil error here is a REAL failure (transient bucket
				// read, malformed store.json), not "no store". Treating it
				// as "no store" would write StoreBytes:0/StoreUnswept:false
				// into a create-only object, indistinguishable from an app
				// that never had a store and never correctable afterward.
				log.Printf("console: storage pass: store record %s/%s: %v", acct, app, gerr)
				st.StoreUnswept = true
			} else if rec != nil && rec.Provisioned != nil {
				n, serr := s.sizeStore(ctx, rec.Provisioned)
				if serr != nil {
					log.Printf("console: storage pass: store %s/%s: %v", acct, app, serr)
					st.StoreUnswept = true
				} else {
					st.StoreBytes = n
				}
			}
			day.Apps[acct+"/"+app] = st
		}
	}
	_, err = usage.CreateDayObject(ctx, s.cfg.Releases, key, day)
	return err
}

// unitOwner attributes a sampled systemd unit (or exec-child cgroup name) to
// its route's account/app. Matching mirrors OwnerAppMetrics (metricsview.go
// ~698-730): rather than parse a host back out of the unit string, it builds
// each route's OWN expected unit names — activator.UnitName/ExecName for a
// unit-backed or exec-backed instance route, plus the route's stamped Unit
// column (#110's bespoke unit) — and compares those forward against the
// sampled name. (Read first per the brief: neither UnitName nor ExecName
// systemd-escapes the host — activator.UnitName is a bare string
// concatenation and cgroup.ExecName likewise — so there is no unescaping
// helper to reuse; building the expected name forward, the same direction
// OwnerAppMetrics does it, is what keeps a hyphenated or dotted host correct
// with no separate escaping step.) A unit matching no route — the console's
// own unit, system units — attributes to release.OpsAccount, app "": platform
// overhead.
func unitOwner(routes []registry.Route, unit string) (acct, app string, ok bool) {
	for _, rt := range routes {
		if rt.Unit != "" && rt.Unit == unit {
			return release.RouteAccount(rt), rt.App, true
		}
		if rt.Host != "" && (unit == activator.UnitName(rt.Host) || unit == activator.ExecName(rt.Host)) {
			return release.RouteAccount(rt), rt.App, true
		}
	}
	return release.OpsAccount, "", false
}

// usageSweep is sweepUsage's result: the box- and account-shaped meters
// accumulated by reading metrics and edge days over [from, to], plus enough
// coverage bookkeeping for callers to label a total honestly. It deliberately
// does NOT include storage or census meters — see sweepUsage's doc comment —
// every caller folds those in afterward via foldStorageAndCensus.
type usageSweep struct {
	PerAccount map[string]map[string]float64 // account -> meter -> value
	PerBox     map[string]economics.BoxLoad  // box -> period load (Hours, per-account CPU/mem)
	BoxDays    map[string]int                // box -> days with any metrics rollup
	// CoveredDays counts UTC days in [from, to] with at least one PLATFORM
	// (root-scoped) source object — a metrics day rollup on a root-level
	// box, an edge day on a root-level box, or the day's storage sweep
	// (checked here for validity only, never accumulated — see below) — out
	// of PeriodDays. A day with none of those contributes nothing, uncovered,
	// never a zero standing in for missing data (package usage's "modelling,
	// not invoice" posture). A fleet-scoped box's day rollup still feeds
	// PerAccount/PerBox/BoxDays/EgressMetered below, exactly like a
	// root-level box's — it just never flips a day covered on its own: a
	// fleet's deployment cadence has nothing to do with whether THIS
	// platform's own telemetry landed, and letting it count would change
	// what CoveredDays has always meant to every existing statement.
	CoveredDays, PeriodDays int
	// EgressMetered marks every box that has EVER written a usage/edge day
	// (discovered via ListDirs on usage.EdgeBoxesPrefix, independent of
	// [from, to]) — a box that reports metrics but has no edge component at
	// all is simply absent from this map, so `sweep.EgressMetered[box]`
	// defaults to false for it, matching the honesty rule: a caller must
	// show "unmetered", never a zero that reads as "confirmed no egress".
	EgressMetered map[string]bool
}

// sweepUsage reads every UTC day in [from, to] (both truncated to midnight,
// inclusive) from metrics and edge day objects and accumulates them into
// account- and box-shaped meters — the per-day reading/accumulation shared
// by statementsPass (whole month to date, create-or-replace statements) and
// Task 11's LoadEconomics (arbitrary period, priced live under a scenario).
//
// routes is the registry snapshot unitOwner attributes sampled units
// against — the CALLER resolves it, deliberately not sweepUsage itself,
// because the two callers need opposite failure behaviour on a
// missing/unmounted registry: statementsPass (a WRITE pass) must refuse
// outright rather than write a permanent all-zero day off an empty
// registry.Open (openPassRegistry's own doc comment), while LoadEconomics
// (a READ path) degrades instead — see loadRoutesForEconomics
// (economicsview.go). A nil/empty routes therefore isn't an error here:
// every sampled unit simply falls through unitOwner's unmatched-unit case
// to release.OpsAccount, same as any other unmatched unit.
//
// Storage and census are deliberately NOT accumulated here: storage's
// account attribution needs a ValidAccount guard with pass-scoped dedup
// logging that only makes sense once per whole call, and census never gates
// coverage at all — both stay in foldStorageAndCensus, called separately by
// every caller on top of this sweep's result. Storage's day objects ARE
// still consulted here, for CoveredDays only: a day with a valid storage
// sweep and nothing else is still a covered day, exactly as before this
// function existed, even though the bytes themselves are read again by
// foldStorageAndCensus.
//
// unitOwner attributes a sampled unit against routes, which — for both
// current callers — is this CONSOLE's own box-local registry, while this
// sweep iterates units published by every box under metrics/boxes/, root
// and fleet-prefixed alike. On a multi-box deployment a unit sampled on a
// box other than this console's own can fail to match any route in this
// registry and silently fall to release.OpsAccount, indistinguishable from
// the intended platform-overhead fallback. Multi-box attribution rides
// route records: only once every pass reads a registry view spanning boxes,
// instead of one box's local file, does this stop being inert on anything
// but a single-box deployment.
//
// A fleet-scoped box is the one case that does NOT wait on that structural
// fix: unlike a second platform box, a fleet is owned by exactly one
// account already on record (registry.Fleet.Account), so sweepScopes
// resolves it directly and the metrics loop below attributes every unit
// sampled on that box to it, bypassing unitOwner (and this registry's route
// list, which was never going to contain the fleet box's routes) entirely.
//
// boxRef names one box's telemetry inside a scope (the platform root or one
// fleet's namespace under fleets/<name>/, per CARLOS_STATUS_PREFIX): label
// is the bare box name as published, the argument metrics.DayKey and
// usage.EdgeDayKey expect; root is the key prefix ("" at the platform root,
// "fleets/<name>/" under a fleet) placed in front of their output to reach
// the actual object; display is the PerBox/EgressMetered/BoxDays key —
// label unchanged at the root, "<fleet>/<label>" under a fleet, so a fleet
// box can never collide with a root-level box of the same label (that key
// also feeds RateCard.Boxes lookups and the dashboard); account is the
// fleet's owning account (empty at the root, where unitOwner decides
// per-unit instead) — release.OpsAccount when the fleet's registry row is
// missing or unreadable, fail-visible rather than fail-wrong.
type boxRef struct {
	display, label, root, account string
}

// sweepScopes returns the platform root plus one scope per fleet discovered
// under fleets/. A failure listing fleets/ ITSELF is logged and treated as
// "no fleets" rather than failing the whole sweep — both Store
// implementations answer (nil, nil) for a prefix with nothing under it
// (DirStore: os.ReadDir's fs.ErrNotExist; S3Store: an empty page, no
// CommonPrefixes), so an error here is always a genuine bucket failure, not
// the ordinary "no fleets provisioned yet" case. A fleet whose OWN
// metrics/edge listing fails logs and drops just that fleet, mirroring
// provision.Reconcile's removal-phase idiom (reconcile.go): a transient
// read failure on one fleet must never blank out telemetry for every other
// box. reg resolves each fleet's owning account (registry.Fleet.Account);
// nil is legal (mirrors sweepUsage's own routes parameter) and, like a
// missing/unreadable fleet row, falls to release.OpsAccount.
func (s *Server) sweepScopes(ctx context.Context, reg *registry.Registry) (metricsBoxes, edgeBoxes []boxRef, err error) {
	rootMetrics, err := s.cfg.Releases.ListDirs(ctx, metricsBoxesPrefix)
	if err != nil {
		return nil, nil, fmt.Errorf("console: sweep usage: %w", err)
	}
	rootEdge, err := s.cfg.Releases.ListDirs(ctx, usage.EdgeBoxesPrefix)
	if err != nil {
		return nil, nil, fmt.Errorf("console: sweep usage: %w", err)
	}
	for _, p := range rootMetrics {
		label := strings.TrimSuffix(strings.TrimPrefix(p, metricsBoxesPrefix), "/")
		metricsBoxes = append(metricsBoxes, boxRef{display: label, label: label})
	}
	for _, p := range rootEdge {
		label := strings.TrimSuffix(strings.TrimPrefix(p, usage.EdgeBoxesPrefix), "/")
		edgeBoxes = append(edgeBoxes, boxRef{display: label, label: label})
	}

	fleetDirs, ferr := s.cfg.Releases.ListDirs(ctx, "fleets/")
	if ferr != nil {
		log.Printf("console: sweep usage: list fleets/: %v", ferr)
		fleetDirs = nil
	}
	for _, fd := range fleetDirs {
		fleet := strings.TrimSuffix(strings.TrimPrefix(fd, "fleets/"), "/")
		fMetricsPrefix := fd + metricsBoxesPrefix
		fEdgePrefix := fd + usage.EdgeBoxesPrefix
		fMetrics, ferr := s.cfg.Releases.ListDirs(ctx, fMetricsPrefix)
		if ferr != nil {
			log.Printf("console: sweep usage: fleet %s: list metrics boxes: %v", fleet, ferr)
			continue
		}
		// A failure here drops fMetrics too — this fleet's already-listed
		// metrics boxes are discarded along with its edge boxes, not kept
		// half-scoped. Acceptable: the pass runs hourly, so a transient
		// listing failure self-heals on the next tick rather than needing
		// partial-scope bookkeeping here.
		fEdge, ferr := s.cfg.Releases.ListDirs(ctx, fEdgePrefix)
		if ferr != nil {
			log.Printf("console: sweep usage: fleet %s: list edge boxes: %v", fleet, ferr)
			continue
		}

		account := release.OpsAccount
		if reg == nil {
			log.Printf("console: sweep usage: fleet %s: no registry available; attributing its usage to %s", fleet, release.OpsAccount)
		} else if f, gerr := reg.GetFleet(fleet); gerr != nil {
			log.Printf("console: sweep usage: fleet %s: get fleet: %v; attributing its usage to %s", fleet, gerr, release.OpsAccount)
		} else if f == nil {
			log.Printf("console: sweep usage: fleet %s: no such fleet in the registry; attributing its usage to %s", fleet, release.OpsAccount)
		} else if f.Account != "" {
			account = f.Account
		}

		for _, p := range fMetrics {
			label := strings.TrimSuffix(strings.TrimPrefix(p, fMetricsPrefix), "/")
			metricsBoxes = append(metricsBoxes, boxRef{display: fleet + "/" + label, label: label, root: fd, account: account})
		}
		for _, p := range fEdge {
			label := strings.TrimSuffix(strings.TrimPrefix(p, fEdgePrefix), "/")
			edgeBoxes = append(edgeBoxes, boxRef{display: fleet + "/" + label, label: label, root: fd, account: account})
		}
	}
	return metricsBoxes, edgeBoxes, nil
}

// reg resolves a fleet-scoped box's owning account (registry.Fleet.Account)
// for direct attribution — see boxRef's doc comment. It is independent of
// routes (unitOwner's own argument, root-scope only) for the same reason
// routes is caller-resolved: the two callers need opposite failure
// behaviour on a missing/unmounted registry, so reg, like routes, may be
// nil — sweepScopes degrades every fleet's account to release.OpsAccount
// rather than erroring.
func (s *Server) sweepUsage(ctx context.Context, from, to time.Time, routes []registry.Route, reg *registry.Registry) (*usageSweep, error) {
	metricsBoxes, edgeBoxes, err := s.sweepScopes(ctx, reg)
	if err != nil {
		return nil, err
	}

	sweep := &usageSweep{
		PerAccount:    map[string]map[string]float64{},
		PerBox:        map[string]economics.BoxLoad{},
		BoxDays:       map[string]int{},
		EgressMetered: map[string]bool{},
	}
	// A box is metered for egress the moment it has EVER written a day —
	// independent of the swept period, matching the struct's "wrote any
	// usage/edge day" contract.
	for _, b := range edgeBoxes {
		sweep.EgressMetered[b.display] = true
	}

	touch := func(acct string) map[string]float64 {
		mm := sweep.PerAccount[acct]
		if mm == nil {
			mm = map[string]float64{}
			sweep.PerAccount[acct] = mm
		}
		return mm
	}
	boxLoad := func(box string) economics.BoxLoad {
		bl, ok := sweep.PerBox[box]
		if !ok {
			bl = economics.BoxLoad{Box: box, ByAccount: map[string]economics.BoxAccountLoad{}}
		}
		return bl
	}

	fromDay := from.UTC().Truncate(24 * time.Hour)
	toDay := to.UTC().Truncate(24 * time.Hour)
	for d := fromDay; !d.After(toDay); d = d.AddDate(0, 0, 1) {
		date := usage.DayOf(d)
		covered := false

		for _, b := range metricsBoxes {
			box := b.display
			key := b.root + metrics.DayKey(b.label, date)
			raw, _, gerr := s.cfg.Releases.Get(ctx, key)
			if gerr != nil {
				continue // missing = skip, uncovered by this box
			}
			var roll metrics.DayRollup
			if jerr := json.Unmarshal(raw, &roll); jerr != nil {
				log.Printf("console: sweep usage: parse %s: %v", key, jerr)
				continue
			}
			if b.root == "" {
				covered = true // platform telemetry only — see CoveredDays's doc comment
			}
			sweep.BoxDays[box]++
			bl := boxLoad(box)
			bl.Hours += float64(len(roll.Hours))
			for _, hour := range roll.Hours {
				for unit, um := range hour.Units {
					// A fleet-scoped box's units are attributed to its
					// fleet's owning account directly (boxRef.account,
					// resolved in sweepScopes) — unitOwner matches against
					// THIS console's own local registry, which never has
					// routes for a box that isn't this box.
					acct := b.account
					if b.root == "" {
						acct, _, _ = unitOwner(routes, unit)
					}
					mm := touch(acct)
					var instN int
					var cpuCoreHours, memGBHours float64
					if cpu, ok := um["cpu"]; ok {
						cpuCoreHours = cpu.Avg * float64(cpu.N) / 60
						mm[usage.MeterCPUCoreHours] += cpuCoreHours
						instN = cpu.N
					}
					if mem, ok := um["mem_bytes"]; ok {
						memGBHours = mem.Avg * float64(mem.N) / 60 / 1e9
						mm[usage.MeterMemGBHours] += memGBHours
						if instN == 0 {
							instN = mem.N
						}
					}
					mm[usage.MeterInstanceHours] += float64(instN) / 60
					al := bl.ByAccount[acct]
					al.CPUCoreHours += cpuCoreHours
					al.MemGBHours += memGBHours
					bl.ByAccount[acct] = al
				}
			}
			sweep.PerBox[box] = bl
		}

		for _, b := range edgeBoxes {
			key := b.root + usage.EdgeDayKey(b.label, date)
			raw, _, gerr := s.cfg.Releases.Get(ctx, key)
			if gerr != nil {
				continue // missing = skip, uncovered by this box
			}
			var ed usage.EdgeDay
			if jerr := json.Unmarshal(raw, &ed); jerr != nil {
				log.Printf("console: sweep usage: parse %s: %v", key, jerr)
				continue
			}
			if b.root == "" {
				covered = true // platform telemetry only — see CoveredDays's doc comment
			}
			for _, rows := range ed.Hours {
				for _, row := range rows {
					acct := row.Account
					if acct == "" {
						acct = release.OpsAccount
					}
					mm := touch(acct)
					mm[usage.MeterEgressGB] += float64(row.BytesOut) / 1e9
					mm[usage.MeterRequests1k] += float64(row.Requests) / 1000
				}
			}
		}

		// Storage is consulted here for coverage ONLY — a valid day object
		// makes the day covered, exactly as before this sweep existed — but
		// its bytes are not accumulated: that needs statementsPass's
		// ValidAccount guard and pass-scoped dedup logging. Missing = skip,
		// uncovered by storage (metrics/edge may still have covered it).
		if raw, _, gerr := s.cfg.Releases.Get(ctx, usage.StorageDayKey(date)); gerr == nil {
			var sd usage.StorageDay
			if jerr := json.Unmarshal(raw, &sd); jerr == nil {
				covered = true
			}
		}

		if covered {
			sweep.CoveredDays++
		}
		sweep.PeriodDays++
	}

	return sweep, nil
}

// foldStorageAndCensus reads each UTC day's storage and census objects in
// [from, to] (both truncated to midnight, inclusive) and folds their meters
// into dst (account -> meter -> value) — MeterStorageGBMonth and
// MeterAppMonths, the two families sweepUsage deliberately leaves out (see
// its doc comment). Shared by statementsPass and buildEconomicsView
// (economicsview.go) so the two never disagree about a period's storage/
// app-existence numbers — the bug this fixes: the view path used to call
// sweepUsage alone and never see these meters at all.
//
// Denominator ruling (review, Task 11 fix round): each day's contribution
// divides by the number of days in THAT DAY's own calendar month — not one
// daysInMonth computed once for the whole range. For statementsPass, whose
// range is always "whole month to date", every day shares one month, so
// this is identical byte-for-byte to the pre-refactor single daysInMonth
// constant (proven by its unmodified tests). For LoadEconomics's "7d"
// period, which can straddle a month boundary, a day still accrues
// (bytes/1e9)/daysInMonth(that day) and apps/daysInMonth(that day) — meters
// stay "accrued GB-months/app-months in the period", pricing correctly
// under monthly rates regardless of which days the period spans.
//
// badStorageKeys dedups a malformed storage-day key's log line at most once
// per key for this ONE CALL — matching the pre-split pass-scoped behaviour,
// since each of statementsPass and buildEconomicsView calls this exactly
// once per invocation.
func (s *Server) foldStorageAndCensus(ctx context.Context, from, to time.Time, dst map[string]map[string]float64) error {
	touch := func(acct string) map[string]float64 {
		mm := dst[acct]
		if mm == nil {
			mm = map[string]float64{}
			dst[acct] = mm
		}
		return mm
	}
	badStorageKeys := map[string]bool{}

	fromDay := from.UTC().Truncate(24 * time.Hour)
	toDay := to.UTC().Truncate(24 * time.Hour)
	for d := fromDay; !d.After(toDay); d = d.AddDate(0, 0, 1) {
		date := usage.DayOf(d)
		y, mo, _ := d.Date()
		daysInMonth := time.Date(y, mo+1, 0, 0, 0, 0, 0, time.UTC).Day()

		if raw, _, gerr := s.cfg.Releases.Get(ctx, usage.StorageDayKey(date)); gerr == nil {
			var sd usage.StorageDay
			if jerr := json.Unmarshal(raw, &sd); jerr != nil {
				log.Printf("console: fold storage/census: parse %s: %v", usage.StorageDayKey(date), jerr)
			} else {
				for key, ap := range sd.Apps {
					acct := key
					if i := strings.IndexByte(key, '/'); i >= 0 {
						acct = key[:i]
					}
					// A legacy unqualified app prefix (apps/<app>/releases/,
					// no account segment) makes storagePass mint a StorageDay
					// key whose segment before "/" is an APP name, not an
					// account sqid. Left unguarded, that mints a bogus
					// statement (e.g. usage/accounts/kass/2026-08.json)
					// polluting the sqid-keyed space Task 11 joins on — so an
					// account segment that doesn't pass release.ValidAccount
					// attributes to release.OpsAccount instead, same as an
					// unmatched unit.
					if !release.ValidAccount(acct) {
						if !badStorageKeys[key] {
							badStorageKeys[key] = true
							log.Printf("console: fold storage/census: storage day %s: key %q has an invalid account segment %q; attributing to %s", date, key, acct, release.OpsAccount)
						}
						acct = release.OpsAccount
					}
					bytesTotal := ap.BucketBytes + ap.StoreBytes
					touch(acct)[usage.MeterStorageGBMonth] += (float64(bytesTotal) / 1e9) / float64(daysInMonth)
				}
			}
		} // missing = skip; sweepUsage already counted the day's coverage

		// Census does not gate coverage (sweepUsage's covered-day sources are
		// metrics/edge/storage only) but still feeds app_months when present.
		if raw, _, gerr := s.cfg.Releases.Get(ctx, usage.CensusDayKey(date)); gerr == nil {
			var cd usage.CensusDay
			if jerr := json.Unmarshal(raw, &cd); jerr != nil {
				log.Printf("console: fold storage/census: parse %s: %v", usage.CensusDayKey(date), jerr)
			} else {
				for acct, ca := range cd.Accounts {
					touch(acct)[usage.MeterAppMonths] += float64(ca.Apps) / float64(daysInMonth)
				}
			}
		}
	}
	return nil
}

// accrueBoxHours folds each rented box's month-to-date existence into the
// box_hours meter of its owning account. It mirrors app_months (the other
// whole-month-shaped meter statementsPass writes): the value is the
// MONTH-TO-DATE TOTAL, recomputed from the box records every pass and folded
// into the fresh meters map — never a delta added onto whatever was stored.
// UpsertStatement replaces the whole statement, so a re-run recomputes the
// same total and cannot double-count (the idempotence property
// TestStatementsPassAccruesBoxHours pins).
//
// Every RentedBox row is a platform-managed box — CreateRentedBox is reached
// only by the managed-provision walk (boxes.go), never for a BYO fleet — so
// there is no Managed/BYO discriminator here. That split matters only for the
// dashboard COST model (buildEconomicsView), where the bucket sweep discovers
// fleet boxes the platform does NOT own and must not price at its own rate.
func accrueBoxHours(meters map[string]map[string]float64, boxes []RentedBox, from, to time.Time) {
	for _, b := range boxes {
		h := boxHoursInWindow(b, from, to)
		if h <= 0 {
			continue
		}
		mm := meters[b.Account]
		if mm == nil {
			mm = map[string]float64{}
			meters[b.Account] = mm
		}
		mm[usage.MeterBoxHours] += h
	}
}

// boxHoursInWindow is a box's existence within [from, to] in hours:
// min(to, TerminatedAt) - max(from, ProvisionedAt), clamped to zero for a box
// provisioned after the window or terminated before it.
func boxHoursInWindow(b RentedBox, from, to time.Time) float64 {
	start := b.ProvisionedAt
	if from.After(start) {
		start = from
	}
	end := to
	if b.TerminatedAt != nil && b.TerminatedAt.Before(end) {
		end = *b.TerminatedAt
	}
	if d := end.Sub(start); d > 0 {
		return d.Hours()
	}
	return 0
}

// statementsPass folds the month's metrics, edge and storage days (plus
// census, for app_months) into one usage.Statement per account, create-or-
// replace via usage.UpsertStatement — safe to run repeatedly as new days'
// objects appear. It is a thin caller: open the registry (refusing early —
// see openPassRegistry — since this is the WRITE pass), sweep the whole
// month to date (sweepUsage), fold in storage/census meters
// (foldStorageAndCensus), then upsert.
//
// Known shortfall, recorded rather than fixed at modelling grade: an account
// deleted mid-month drops out of s.store.Accounts() (its query filters
// deleted_at), so this pass stops upserting its statement from the day of
// deletion onward — the account's last statement object simply stops moving
// forward, rather than the month closing it out explicitly.
func (s *Server) statementsPass(ctx context.Context, now time.Time) error {
	reg, err := s.openPassRegistry()
	if err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}
	routes, err := reg.List()
	if err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}

	nowUTC := now.UTC()
	y, mo, _ := nowUTC.Date()
	daysInMonth := time.Date(y, mo+1, 0, 0, 0, 0, 0, time.UTC).Day()
	month := usage.MonthOf(nowUTC)
	monthStart := time.Date(y, mo, 1, 0, 0, 0, 0, time.UTC)

	sweep, err := s.sweepUsage(ctx, monthStart, nowUTC, routes, reg)
	if err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}
	meters := sweep.PerAccount // account -> meter -> value; folded into below
	if err := s.foldStorageAndCensus(ctx, monthStart, nowUTC, meters); err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}
	// box_hours: month-to-date existence per rented box, folded into its
	// owning account's meters (accrueBoxHours) so the union below picks the
	// account up even if it has no other usage this month.
	boxes, err := s.store.ListRentedBoxes("")
	if err != nil {
		return fmt.Errorf("console: statements pass: list rented boxes: %w", err)
	}
	accrueBoxHours(meters, boxes, monthStart, nowUTC)
	coveredDays := sweep.CoveredDays

	// Every account gets a statement this pass, even one with zero usage —
	// the accounts page must list it (brief step 3). The union is the
	// accumulated meter keys (already RouteAccount()-shaped, e.g.
	// release.OpsAccount == "bab" — see censusPass/storagePass, same key
	// space) plus every live console account's Sqid. Deliberately NOT the
	// console account's display Name: Name ("ops") and RouteAccount's sqid
	// output ("bab") are different strings for the SAME built-in account
	// (Task 8's census golden pins "bab" as the key), so a name-keyed union
	// would never actually join a zero-usage account into the sqid-keyed
	// universe census/edge/storage already write under — see task-10-report
	// for the full reasoning.
	accounts, err := s.store.Accounts()
	if err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}
	universe := map[string]bool{}
	for acct := range meters {
		universe[acct] = true
	}
	for _, a := range accounts {
		universe[a.Sqid] = true
	}

	for acct := range universe {
		mm := meters[acct]
		if mm == nil {
			mm = map[string]float64{}
		}
		st := usage.Statement{
			V:           1,
			Account:     acct,
			Month:       month,
			Meters:      mm,
			CoveredDays: coveredDays,
			DaysInMonth: daysInMonth,
			UpdatedAt:   nowUTC,
		}
		if err := usage.UpsertStatement(ctx, s.cfg.Releases, st); err != nil {
			return fmt.Errorf("console: statements pass: upsert %s: %w", acct, err)
		}
	}
	return nil
}

// billCEDayGrace is how many days into the FOLLOWING month a closed month's
// bill must have been pulled before billPass stops re-pulling it forever —
// CE's late-arriving line items settle by then, so a pull on or after this
// day is treated as final. Below this day, the closed month is pulled at
// most once per UTC day, same as the current (open) month.
const billCEDayGrace = 3

// billPass pulls this month and last month's whole-account bill through the
// ceCosts seam (cepull.go) and writes each, manual-wins. It ALWAYS returns
// nil: a Cost Explorer failure (no billing IAM grant, a disabled seam, AWS
// down) is degraded state, not a pass failure — the spec's posture is "a
// deployment that never pulled shows manual entry, not an error"
// (economicsview.go's loadRecentBills carries the same posture for a bill
// object that simply isn't there yet). Each month's pull/write is
// independent — a failure on one must not skip the other.
//
// The open (current) month's TimePeriod.End is tomorrow's UTC date, not
// now — CE's End is EXCLUSIVE and must be strictly after Start
// (firstOfThisMonth): on day 1 of any month, now truncated to its own day
// equals firstOfThisMonth, which would send Start==End and CE would refuse
// the whole request with a ValidationException. Bumping End to the day
// AFTER now's UTC day (CE accepts a request that reaches into "today",
// not-yet-complete) sidesteps day 1 without a special case. The extra
// Format-equality check below is belt and braces against any other path
// that could still produce a same-day Start/End.
func (s *Server) billPass(ctx context.Context, now time.Time) error {
	nowUTC := now.UTC()
	today := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
	tomorrow := today.AddDate(0, 0, 1)
	firstOfThisMonth := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	firstOfLastMonth := firstOfThisMonth.AddDate(0, -1, 0)

	periods := []struct {
		month       string
		start, end  time.Time
		closedMonth bool // the just-finished month: eligible for the day-3 settle-and-stop rule
	}{
		{usage.MonthOf(nowUTC), firstOfThisMonth, tomorrow, false},
		{usage.MonthOf(firstOfLastMonth), firstOfLastMonth, firstOfThisMonth, true},
	}
	for _, p := range periods {
		if p.start.Format("2006-01-02") == p.end.Format("2006-01-02") {
			log.Printf("console: bill pass %s: start/end both %s; CE requires start<end, skipping this tick", p.month, p.start.Format("2006-01-02"))
			continue
		}
		if err := s.pullBillMonth(ctx, p.month, p.start, p.end, nowUTC, p.closedMonth); err != nil {
			log.Printf("console: bill pass %s: %v", p.month, err)
		}
	}
	return nil
}

// pullBillMonth pulls one month's whole-account by-service costs through
// the ceCosts seam and writes it, manual-wins (upsertBill's manualWins=true)
// — but first checks whether a pull is even worth making: CE bills
// $0.01/request, and the hourly pass tick would otherwise burn roughly
// $14/mo (2 months × 24 ticks/day × 30 days) pulling data that, most hours,
// hasn't changed since the last pull. shouldSkipCEPull enforces "at most
// once per UTC day" for both months, plus the day-3-of-next-month
// settle-and-stop rule for closedMonth.
func (s *Server) pullBillMonth(ctx context.Context, month string, start, end, now time.Time, closedMonth bool) error {
	existing, err := s.getBill(ctx, month)
	if err != nil {
		return fmt.Errorf("read existing bill: %w", err)
	}
	if shouldSkipCEPull(existing, closedMonth, now) {
		return nil
	}

	costs, err := s.resolveCECosts(ctx, start, end)
	if err != nil {
		return fmt.Errorf("cost explorer: %w", err)
	}
	var total float64
	for _, v := range costs {
		total += v
	}
	bill := economics.Bill{
		Schema:   1,
		Month:    month,
		TotalUSD: total,
		Services: costs,
		Source:   economics.SourceCostExplorer,
		PulledAt: now,
	}
	return s.upsertBill(ctx, bill, true)
}

// shouldSkipCEPull decides whether pullBillMonth should skip calling Cost
// Explorer THIS tick, given the bill currently stored for the month (nil if
// none) — see pullBillMonth's doc comment for why this exists at all. Only
// ever consults a SourceCostExplorer bill: a SourceManual bill is a
// different caller's business (upsertBill's manualWins check handles it at
// write time), not a reason to skip a pull here.
func shouldSkipCEPull(existing *economics.Bill, closedMonth bool, now time.Time) bool {
	if existing == nil || existing.Source != economics.SourceCostExplorer {
		return false
	}
	if closedMonth && usage.MonthOf(existing.PulledAt) > existing.Month && existing.PulledAt.Day() >= billCEDayGrace {
		// Settled: a closed month pulled on or after day 3 of a LATER
		// month has already seen CE's late-arriving line items land. Its
		// numbers don't move again — re-pulling it forever would be pure
		// waste, unlike the open month, which keeps changing all month.
		//
		// The month check matters on its own: a pull made from WITHIN the
		// closing month (e.g. the month's own last daily pull, July 31)
		// can land on day >= billCEDayGrace purely by calendar coincidence
		// (Day()==31) without the month having closed at all yet — that
		// is not settlement, and must not be treated as such.
		return true
	}
	return usage.DayOf(existing.PulledAt) == usage.DayOf(now)
}

// getBill reads and parses the stored bill for month, or (nil, nil) if none
// exists yet — the "no bill pulled yet" state loadRecentBills
// (economicsview.go) also treats as normal, not an error.
func (s *Server) getBill(ctx context.Context, month string) (*economics.Bill, error) {
	raw, _, err := s.cfg.Releases.Get(ctx, economics.BillKey(month))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var b economics.Bill
	if jerr := json.Unmarshal(raw, &b); jerr != nil {
		return nil, jerr
	}
	return &b, nil
}

// upsertBill is one CAS read-etag-then-put attempt at economics.BillKey(bill
// .Month) — appconfig's applyAt pattern (internal/appconfig/store.go:162-190),
// one attempt, no retry loop: a lost race surfaces as release.ErrCASConflict
// to the caller, who decides what "try again" means for their context (a
// background pass logs and waits for its next tick; a write door turns it
// into a flash message). When manualWins is true (billPass's own calls,
// via pullBillMonth) an existing SourceManual bill is left untouched —
// manual entry always beats an automatic pull. The manual write doors
// (handleEconomicsBillSave, handleAPIEconomicsBill) call this with
// manualWins=false: manual entry always overwrites whatever is there,
// a previous CE pull or an earlier manual entry alike.
func (s *Server) upsertBill(ctx context.Context, bill economics.Bill, manualWins bool) error {
	key := economics.BillKey(bill.Month)
	raw, etag, err := s.cfg.Releases.Get(ctx, key)
	switch {
	case err == nil:
		if manualWins {
			var existing economics.Bill
			if jerr := json.Unmarshal(raw, &existing); jerr == nil && existing.Source == economics.SourceManual {
				return nil
			}
		}
	case errors.Is(err, os.ErrNotExist):
		etag = ""
	default:
		return fmt.Errorf("console: bill %s: read: %w", key, err)
	}
	body, err := json.Marshal(bill)
	if err != nil {
		return fmt.Errorf("console: bill %s: marshal: %w", key, err)
	}
	if _, err := s.cfg.Releases.Put(ctx, key, body, etag); err != nil {
		return fmt.Errorf("console: bill %s: write: %w", key, err)
	}
	return nil
}

// sizeStore routes through the test seam or the real S3 sizer.
func (s *Server) sizeStore(ctx context.Context, p *objstore.Provisioned) (int64, error) {
	if s.storeSizer != nil {
		return s.storeSizer(ctx, p)
	}
	return sizeProvisionedStore(ctx, p)
}

// sizeProvisionedStore sums a tenant object store's live bytes with a
// paginated ListObjectsV2, using an S3 client built exactly the way
// objstore.NewAWSProvisioner builds its own (objstore.S3ClientFor: region +
// optional endpoint override for S3-compatible backends).
func sizeProvisionedStore(ctx context.Context, p *objstore.Provisioned) (int64, error) {
	client, err := objstore.S3ClientFor(ctx, p.Region, p.Endpoint)
	if err != nil {
		return 0, err
	}
	var total int64
	var token *string
	for {
		out, err := client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
			Bucket:            aws.String(p.Bucket),
			ContinuationToken: token,
		})
		if err != nil {
			return 0, err
		}
		for _, obj := range out.Contents {
			total += aws.ToInt64(obj.Size)
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		if out.NextContinuationToken == nil {
			// A misbehaving S3-compatible endpoint that claims IsTruncated
			// but omits the continuation token would otherwise refetch page
			// one forever: this pass runs synchronously inside
			// StartEconomicsPass, so that hang takes census/statements/
			// bill-pull down with it, permanently.
			break
		}
		token = out.NextContinuationToken
	}
	return total, nil
}

// ---- unit economics: scenario/bill write doors -----------------------------

// putScenario CAS-writes economics.ScenarioKey(sc.Name) — appconfig's
// applyAt read-etag-then-put shape (internal/appconfig/store.go:162-190),
// one attempt: a lost race surfaces release.ErrCASConflict to the caller
// (handleEconomicsScenarioSave), which turns it into a retryable flash
// error rather than silently overwriting or retrying blind.
func (s *Server) putScenario(ctx context.Context, sc economics.Scenario) error {
	key := economics.ScenarioKey(sc.Name)
	_, etag, err := s.cfg.Releases.Get(ctx, key)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		etag = ""
	default:
		return fmt.Errorf("console: scenario %s: read: %w", key, err)
	}
	body, err := json.Marshal(sc)
	if err != nil {
		return fmt.Errorf("console: scenario %s: marshal: %w", key, err)
	}
	if _, err := s.cfg.Releases.Put(ctx, key, body, etag); err != nil {
		return fmt.Errorf("console: scenario %s: write: %w", key, err)
	}
	return nil
}

// putActiveScenario CAS-writes economics.ActiveKey to name it — same
// one-attempt shape as putScenario, same ErrCASConflict contract.
func (s *Server) putActiveScenario(ctx context.Context, name string) error {
	_, etag, err := s.cfg.Releases.Get(ctx, economics.ActiveKey)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		etag = ""
	default:
		return fmt.Errorf("console: active scenario: read: %w", err)
	}
	body, err := json.Marshal(economics.Active{Schema: 1, Name: name})
	if err != nil {
		return fmt.Errorf("console: active scenario: marshal: %w", err)
	}
	if _, err := s.cfg.Releases.Put(ctx, economics.ActiveKey, body, etag); err != nil {
		return fmt.Errorf("console: active scenario: write: %w", err)
	}
	return nil
}

// handleEconomicsScenarioSave writes a named pricing scenario (and,
// optionally, activates it). Registered without a method prefix
// (server.go), so the FIRST check is r.Method — a GET (or anything but
// POST) is byte-identical to an unknown route, never a 405 + Allow, which
// would leak that this path exists to someone who merely guessed it. Method
// check comes before EVERYTHING else, including the session gate: a
// wrong-method request must be indistinguishable from an unknown route
// regardless of who's asking. Past that, gate is handleFleet's exact shape
// — session -> IsOperator -> a bare http.NotFound byte-identical with an
// unknown route — BEFORE the CSRF check, per the console security rule:
// role existence must never be probeable, and a CSRF rejection would leak
// that this route exists to a non-operator who merely guessed the URL.
func (s *Server) handleEconomicsScenarioSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	addr, raw, ok := s.session(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: economics scenario save: is-operator: %v", err)
		http.NotFound(w, r)
		return
	}
	if !isOp {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	var sc economics.Scenario
	if err := json.Unmarshal([]byte(r.FormValue("scenario")), &sc); err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Invalid scenario", "Could not parse the scenario JSON: "+err.Error())
		return
	}
	// The form's name field wins over whatever the JSON body carries — the
	// name is the bucket key (ScenarioKey), so it must come from the one
	// place a CSRF-protected form field lives, not from a value a client
	// could otherwise mismatch against the URL a link points at.
	sc.Name = name
	if err := sc.Validate(); err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Invalid scenario", err.Error())
		return
	}

	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, "/fleet/economics", http.StatusSeeOther)
	}

	if err := s.putScenario(r.Context(), sc); err != nil {
		if errors.Is(err, release.ErrCASConflict) {
			back("err", "Someone else saved a scenario — try again.")
			return
		}
		log.Printf("console: economics scenario save: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not save the scenario. Please try again.")
		return
	}

	if r.FormValue("activate") == "1" {
		if err := s.putActiveScenario(r.Context(), name); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				back("err", "Scenario saved, but someone else changed the active scenario — try again.")
				return
			}
			log.Printf("console: economics scenario save: activate %s: %v", name, err)
			back("err", "Scenario saved, but could not activate it. Please try again.")
			return
		}
	}

	back("ok", "Saved scenario "+name+".")
}

// parseBillLines parses the manual-bill form's "lines" textarea: one
// "Service=123.45" per line, blank lines skipped. A malformed line is a
// hard error naming the offending line — silently dropping it would
// understate the bill with no visible sign, the same reasoning
// applyAt's ValidVarValue check documents for config values.
func parseBillLines(text string) (map[string]float64, error) {
	services := map[string]float64{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, amtStr, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %q: want Service=123.45", line)
		}
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, fmt.Errorf("line %q: empty service name", line)
		}
		amt, err := strconv.ParseFloat(strings.TrimSpace(amtStr), 64)
		if err != nil {
			return nil, fmt.Errorf("line %q: %w", line, err)
		}
		services[name] = amt
	}
	return services, nil
}

// handleEconomicsBillSave writes a manually-entered bill for one month —
// SourceManual, always overwriting whatever is there (upsertBill's
// manualWins=false). Same gate shape as handleEconomicsScenarioSave,
// including the method check before everything else.
func (s *Server) handleEconomicsBillSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	addr, raw, ok := s.session(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: economics bill save: is-operator: %v", err)
		http.NotFound(w, r)
		return
	}
	if !isOp {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}

	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, "/fleet/economics", http.StatusSeeOther)
	}

	month := strings.TrimSpace(r.FormValue("month"))
	if _, err := time.Parse("2006-01", month); err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Invalid bill", "Month must be formatted YYYY-MM.")
		return
	}
	total, err := strconv.ParseFloat(strings.TrimSpace(r.FormValue("total")), 64)
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Invalid bill", "Total must be a number.")
		return
	}
	services, err := parseBillLines(r.FormValue("lines"))
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Invalid bill", err.Error())
		return
	}

	bill := economics.Bill{
		Schema:   1,
		Month:    month,
		TotalUSD: total,
		Services: services,
		Source:   economics.SourceManual,
	}
	if err := s.upsertBill(r.Context(), bill, false); err != nil {
		if errors.Is(err, release.ErrCASConflict) {
			back("err", "Someone else saved a bill for this month — try again.")
			return
		}
		log.Printf("console: economics bill save: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not save the bill. Please try again.")
		return
	}
	back("ok", "Saved the "+month+" bill.")
}

// handleEconomicsCatalogSave writes the root-signed instance-type catalog
// (private-instances spec, Task 6) — same gate shape as
// handleEconomicsScenarioSave/handleEconomicsBillSave above: method check
// first (registered without a prefix, same "never leak the route via a 405"
// reasoning), then session -> IsOperator -> a bare http.NotFound
// byte-identical with an unknown route, BEFORE CSRF (role existence must
// never be probeable).
//
// Unlike the scenario/bill objects, the catalog is ROOT-SIGNED — it takes
// exactly the key handlePromote uses (s.cfg.Key), checked and refused the
// same way (503, "running read-only") on a deployment with no signing key
// configured. Rows are validated with release.ValidateCatalogRows BEFORE
// SetCatalog is ever called, so a bad row reports its own 4xx here rather
// than being indistinguishable from a genuine store failure inside
// SetCatalog's own error — the same split handleEconomicsScenarioSave makes
// by calling sc.Validate() ahead of putScenario.
func (s *Server) handleEconomicsCatalogSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	addr, raw, ok := s.session(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: economics catalog save: is-operator: %v", err)
		http.NotFound(w, r)
		return
	}
	if !isOp {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if s.cfg.Key == nil {
		s.renderMessage(w, r, http.StatusServiceUnavailable, "Catalog writes disabled",
			"No signing key on this host — the console is running read-only.")
		return
	}

	var rows []release.CatalogRow
	if err := json.Unmarshal([]byte(r.FormValue("rows")), &rows); err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Invalid catalog", "Could not parse the rows JSON: "+err.Error())
		return
	}
	if err := release.ValidateCatalogRows(rows); err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Invalid catalog", err.Error())
		return
	}

	// Lost-update guard (review finding, Task 6 follow-up): the hidden
	// "set_at" field carries the SetAt the operator's page was actually
	// rendered from (catalogSetAtHidden, server.go) — compared here
	// against whatever is stored RIGHT NOW, so a page loaded before
	// someone else's save landed refuses instead of silently replacing
	// their change wholesale. release.SetCatalog's own CAS only catches a
	// race against the millisecond of this handler's own write; it cannot
	// see a save that already landed and was already read back by this
	// operator's stale page load. An unverifiable current catalog refuses
	// too — there is nothing safe to compare a submitted SetAt against,
	// and treating "cannot verify" as "nothing to conflict with" would
	// repeat, one layer up, the exact mistake ReadCatalog's doc comment
	// warns callers against.
	current, err := release.ReadCatalog(r.Context(), s.cfg.Releases, s.cfg.ReleasePub)
	if err != nil {
		log.Printf("console: economics catalog save: read current: %v", err)
		s.renderMessage(w, r, http.StatusConflict, "Catalog changed",
			"The current catalog could not be verified, so this save cannot confirm it isn't overwriting a change you haven't seen. Reload the page once it can be read again.")
		return
	}
	if catalogSetAtStale(current, r.FormValue("set_at")) {
		s.renderMessage(w, r, http.StatusConflict, "Catalog changed",
			"Someone else saved the catalog since this page was loaded — reload /fleet/economics and try again.")
		return
	}

	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, "/fleet/economics", http.StatusSeeOther)
	}

	cat := &release.Catalog{Schema: 1, Rows: rows}
	if err := release.SetCatalog(r.Context(), s.cfg.Releases, s.cfg.Key, cat, addr); err != nil {
		if errors.Is(err, release.ErrCASConflict) {
			back("err", "Someone else saved the catalog — try again.")
			return
		}
		log.Printf("console: economics catalog save: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not save the catalog. Please try again.")
		return
	}
	back("ok", "Saved the instance catalog.")
}

// catalogSetAtStale is the lost-update guard's comparison
// (handleEconomicsCatalogSave): true when submitted (the hidden "set_at"
// field a save form was rendered with, catalogSetAtHidden's output —
// server.go) does not match what is stored right now. An empty submitted
// value is legal ONLY when current is also nil — the create case, where the
// operator's page genuinely had no catalog to carry a SetAt from. Any other
// mismatch, including a submitted value that fails to parse (a hand-crafted
// or corrupted form post), counts as stale: fail toward refusing the save,
// never toward silently accepting an unverifiable claim of freshness.
func catalogSetAtStale(current *release.Catalog, submitted string) bool {
	if current == nil {
		return submitted != ""
	}
	if submitted == "" {
		return true
	}
	parsed, err := time.Parse(catalogSetAtLayout, submitted)
	if err != nil {
		return true
	}
	return !parsed.Equal(current.SetAt)
}

// handleAPIEconomicsBill is the CLI's manual-bill door (issue: `carlos
// economics bill`, Task 15). Registered without a method prefix
// (server.go); the method check comes first, same reasoning as
// handleEconomicsScenarioSave — a GET here (no Authorization header) must
// not reach cliUser's 401, which would itself confirm the route exists.
// Past that, gate mirrors the console form's exactly, just through the
// bearer/cliUser identity instead of a session: cliUser -> IsOperator -> a
// bare http.NotFound byte-identical with an unknown API route, BEFORE the
// body is even read — same role-not-probeable reasoning as
// handleEconomicsScenarioSave.
func (s *Server) handleAPIEconomicsBill(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: api economics bill: is-operator: %v", err)
		http.NotFound(w, r)
		return
	}
	if !isOp {
		http.NotFound(w, r)
		return
	}

	var req struct {
		Month    string             `json:"month"`
		TotalUSD float64            `json:"total_usd"`
		Services map[string]float64 `json:"services"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if _, err := time.Parse("2006-01", req.Month); err != nil {
		jsonError(w, http.StatusBadRequest, "month must be formatted YYYY-MM")
		return
	}

	bill := economics.Bill{
		Schema:   1,
		Month:    req.Month,
		TotalUSD: req.TotalUSD,
		Services: req.Services,
		Source:   economics.SourceManual,
	}
	if err := s.upsertBill(r.Context(), bill, false); err != nil {
		if errors.Is(err, release.ErrCASConflict) {
			jsonError(w, http.StatusConflict, "someone else saved a bill for this month — try again")
			return
		}
		log.Printf("console: api economics bill: %v", err)
		jsonError(w, http.StatusInternalServerError, "could not save the bill")
		return
	}
	writeJSON(w, http.StatusOK, bill)
}
