package console

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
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
	// Task 12 adds: s.billPass(ctx, now)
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
	// CoveredDays counts UTC days in [from, to] with at least one source
	// object — a metrics day rollup on any box, an edge day on any box, or
	// the day's storage sweep (checked here for validity only, never
	// accumulated — see below) — out of PeriodDays. A day with none of
	// those contributes nothing, uncovered, never a zero standing in for
	// missing data (package usage's "modelling, not invoice" posture).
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
// sweep iterates units published by every box under metrics/boxes/. On a
// multi-box deployment a unit sampled on a box other than this console's own
// can fail to match any route in this registry and silently fall to
// release.OpsAccount, indistinguishable from the intended platform-overhead
// fallback. Both production deployments are single-box today, so this is
// currently inert; the structural fix is routes-as-bucket-records (PR #137,
// unmerged), which would give every pass a registry view that spans boxes
// instead of one box's local file.
func (s *Server) sweepUsage(ctx context.Context, from, to time.Time, routes []registry.Route) (*usageSweep, error) {
	metricsBoxes, err := s.cfg.Releases.ListDirs(ctx, metricsBoxesPrefix)
	if err != nil {
		return nil, fmt.Errorf("console: sweep usage: %w", err)
	}
	edgeBoxes, err := s.cfg.Releases.ListDirs(ctx, usage.EdgeBoxesPrefix)
	if err != nil {
		return nil, fmt.Errorf("console: sweep usage: %w", err)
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
	for _, boxPrefix := range edgeBoxes {
		box := strings.TrimSuffix(strings.TrimPrefix(boxPrefix, usage.EdgeBoxesPrefix), "/")
		sweep.EgressMetered[box] = true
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

		for _, boxPrefix := range metricsBoxes {
			box := strings.TrimSuffix(strings.TrimPrefix(boxPrefix, metricsBoxesPrefix), "/")
			raw, _, gerr := s.cfg.Releases.Get(ctx, metrics.DayKey(box, date))
			if gerr != nil {
				continue // missing = skip, uncovered by this box
			}
			var roll metrics.DayRollup
			if jerr := json.Unmarshal(raw, &roll); jerr != nil {
				log.Printf("console: sweep usage: parse %s: %v", metrics.DayKey(box, date), jerr)
				continue
			}
			covered = true
			sweep.BoxDays[box]++
			bl := boxLoad(box)
			bl.Hours += float64(len(roll.Hours))
			for _, hour := range roll.Hours {
				for unit, um := range hour.Units {
					acct, _, _ := unitOwner(routes, unit)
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

		for _, boxPrefix := range edgeBoxes {
			box := strings.TrimSuffix(strings.TrimPrefix(boxPrefix, usage.EdgeBoxesPrefix), "/")
			raw, _, gerr := s.cfg.Releases.Get(ctx, usage.EdgeDayKey(box, date))
			if gerr != nil {
				continue // missing = skip, uncovered by this box
			}
			var ed usage.EdgeDay
			if jerr := json.Unmarshal(raw, &ed); jerr != nil {
				log.Printf("console: sweep usage: parse %s: %v", usage.EdgeDayKey(box, date), jerr)
				continue
			}
			covered = true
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

	sweep, err := s.sweepUsage(ctx, monthStart, nowUTC, routes)
	if err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}
	meters := sweep.PerAccount // account -> meter -> value; folded into below
	if err := s.foldStorageAndCensus(ctx, monthStart, nowUTC, meters); err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}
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
