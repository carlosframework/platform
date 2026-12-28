package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/perf"
	"github.com/carlosframework/platform/internal/provision"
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
// NewServer — the StartAlertEngine rule: test servers never grow
// goroutines (alertwatch.go).
func (s *Server) StartEconomicsPass(ctx context.Context) {
	t := time.NewTicker(economicsPassInterval)
	defer t.Stop()
	for {
		if err := s.jobs.Run(ctx, "StartEconomicsPass", func(ctx context.Context) error { return s.economicsPass(ctx, time.Now()) }); err != nil {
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
	if err := s.analyticsPrunePass(ctx, now); err != nil {
		log.Printf("console: analytics prune: %v", err)
		jobFailed(ctx, err)
	}
	date := usage.DayOf(now)
	if err := s.censusPass(ctx, date); err != nil {
		log.Printf("console: census pass %s: %v", date, err)
		jobFailed(ctx, fmt.Errorf("census pass %s: %w", date, err))
	}
	if err := s.storagePass(ctx, date); err != nil {
		log.Printf("console: storage pass %s: %v", date, err)
		jobFailed(ctx, fmt.Errorf("storage pass %s: %w", date, err))
	}
	if err := s.statementsPass(ctx, now); err != nil {
		log.Printf("console: statements pass: %v", err)
		jobFailed(ctx, fmt.Errorf("statements pass: %w", err))
	}
	if err := s.billPass(ctx, now); err != nil {
		log.Printf("console: bill pass: %v", err)
		jobFailed(ctx, fmt.Errorf("bill pass: %w", err))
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
func (s *Server) openPassRegistry() (consoleRegistry, error) {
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
//
// What it counts (#390): every instance and sidecar record, wherever its box
// is, plus every console-box route no record covers (a hand route, an apex
// mint), one per host. Until #390 it counted the console box's routes
// alone, so an account whose instances all ran on other boxes dropped out of
// the census. Left out, though their hosts still count as covered so their
// console-box routes are not counted either: records of an app in the Trash
// (its routes are withdrawn while the record waits out the restore window),
// and records placed on a customer fleet (fleet boxes are metered by
// fleetMeters, and their routes were never counted here). Every read must
// succeed, a record that does not decode included: the day is create-only,
// so a partial read would be permanent.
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
	held, err := s.censusRecords(ctx)
	if err != nil {
		return fmt.Errorf("console: census pass: %w", err)
	}
	accounts := map[string]usage.CensusAccount{}
	apps := map[string]map[string]bool{}
	covered := map[string]bool{}
	count := func(acct, app string) {
		c := accounts[acct]
		c.Routes++
		if apps[acct] == nil {
			apps[acct] = map[string]bool{}
		}
		if app != "" && !apps[acct][app] {
			apps[acct][app] = true
			c.Apps++
		}
		accounts[acct] = c
	}
	for _, h := range held {
		if covered[h.host] {
			continue
		}
		covered[h.host] = true
		if h.counts {
			count(h.acct, h.app)
		}
	}
	for _, rt := range routes {
		if covered[rt.Host] {
			continue
		}
		covered[rt.Host] = true
		count(release.RouteAccount(rt), rt.App)
	}
	day := usage.CensusDay{V: 1, Date: date, Accounts: accounts}
	_, err = usage.CreateDayObject(ctx, s.cfg.Releases, key, day)
	return err
}

// censusTenancy is one record's host and tenant for the census; counts is
// false for a record the census covers but does not count (an app in the
// Trash, a customer-fleet placement).
type censusTenancy struct {
	host, acct, app string
	counts          bool
}

// censusRecords is every instance and sidecar record for the census, read
// through the record view when it is armed. Any read that fails, and any
// record that does not decode, is an error: the census day is create-only.
func (s *Server) censusRecords(ctx context.Context) ([]censusTenancy, error) {
	src, _ := s.recordWalkStore(ctx, s.cfg.Releases)
	recs, unreadable, err := provision.ListAllRecordsStrictJudged(ctx, src, provision.JudgeFrom(ctx))
	if err != nil {
		return nil, fmt.Errorf("instance records: %w", err)
	}
	if len(unreadable) > 0 {
		return nil, fmt.Errorf("instance records: %d could not be decoded", len(unreadable))
	}
	accts, err := s.store.Accounts()
	if err != nil {
		return nil, err
	}
	trashed := map[string]bool{}
	var out []censusTenancy
	for _, a := range accts {
		live, err := s.store.AppsIn(a.ID)
		if err != nil {
			return nil, err
		}
		gone, err := s.store.TrashedAppsIn(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		// Trashed apps' sidecars are listed too, so their hosts are covered
		// and a console-box route of theirs is not counted in their place.
		inTrash := map[string]bool{}
		names := append([]string(nil), live...)
		for _, t := range gone {
			trashed[a.Sqid+"/"+t.App] = true
			inTrash[t.App] = true
			names = append(names, t.App)
		}
		for _, app := range names {
			scs, err := provision.ListSidecarRecordsStrict(ctx, src, a.Sqid, app)
			if err != nil {
				return nil, fmt.Errorf("sidecar records %s/%s: %w", a.Sqid, app, err)
			}
			for _, sc := range scs {
				_, fleet := registry.FleetPlacement(sc.Region)
				out = append(out, censusTenancy{host: sc.Host, acct: sc.Account, app: sc.App, counts: !fleet && !inTrash[app]})
			}
		}
	}
	for _, rec := range recs {
		_, fleet := registry.FleetPlacement(rec.Region)
		out = append(out, censusTenancy{host: rec.Host, acct: rec.Account, app: rec.App, counts: !fleet && !trashed[rec.Account+"/"+rec.App]})
	}
	return out, nil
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
			// EVERY store this app has: its own, and one per config
			// environment (2026-09-19). They sum into ONE figure under the
			// app's usage key, so StorageDay's wire shape gains no dimension
			// and an account's bill is the same arithmetic over more buckets.
			// Per-store attribution is discussion #140's ask, and deliberately
			// not made here.
			envs, eerr := objstore.StoreEnvironments(ctx, s.cfg.Releases, acct, app)
			if eerr != nil {
				// Same rule as an unreadable record below: "could not ask" is
				// not "no store", and this object is create-only.
				log.Printf("console: storage pass: store environments %s/%s: %v", acct, app, eerr)
				jobFailed(ctx, fmt.Errorf("storage pass: store environments %s/%s: %w", acct, app, eerr))
				st.StoreUnswept = true
			}
			for _, env := range append([]string{""}, envs...) {
				rec, _, gerr := objstore.GetIn(ctx, s.cfg.Releases, acct, app, env)
				if gerr != nil {
					// Absent is (nil, "", nil) — objstore.GetIn's own idiom —
					// so a non-nil error here is a REAL failure (transient
					// bucket read, malformed store.json), not "no store".
					// Treating it as "no store" would write
					// StoreBytes:0/StoreUnswept:false into a create-only
					// object, indistinguishable from an app that never had a
					// store and never correctable afterward.
					log.Printf("console: storage pass: store record %s/%s%s: %v", acct, app, storeEnvSuffix(env), gerr)
					jobFailed(ctx, fmt.Errorf("storage pass: store record %s/%s%s: %w", acct, app, storeEnvSuffix(env), gerr))
					st.StoreUnswept = true
					continue
				}
				if rec == nil || rec.Provisioned == nil {
					continue
				}
				st.StoreProvisioned = true
				n, serr := s.sizeStore(ctx, rec, acct, app, env)
				if serr != nil {
					log.Printf("console: storage pass: store %s/%s%s: %v", acct, app, storeEnvSuffix(env), serr)
					jobFailed(ctx, fmt.Errorf("storage pass: store %s/%s%s: %w", acct, app, storeEnvSuffix(env), serr))
					st.StoreUnswept = true
					continue
				}
				st.StoreBytes += n
			}
			day.Apps[acct+"/"+app] = st
		}
	}
	_, err = usage.CreateDayObject(ctx, s.cfg.Releases, key, day)
	return err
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
	// ReadFailures counts the metrics, edge and storage day objects in
	// [from, to] that exist but could not be used: a Get that failed with
	// anything but os.ErrNotExist (an over-cap object included), or a body
	// that does not parse. An absent object is not a failure. A day can be
	// covered by one box's good object while another box's failed, so
	// CoveredDays alone cannot say a sweep read everything; a sweep with
	// ReadFailures above 0 is not a complete read.
	ReadFailures int
	// badStorage is the storage days counted in ReadFailures: each is read
	// twice (sweepUsage, then foldStorageAndCensus) and counted once.
	badStorage map[string]bool
}

// storageFailed counts date's storage day as a read failure, once. err is
// its read or its parse; nil and a missing object count nothing.
func (u *usageSweep) storageFailed(date string, err error) {
	if err == nil || errors.Is(err, os.ErrNotExist) || u.badStorage[date] {
		return
	}
	if u.badStorage == nil {
		u.badStorage = map[string]bool{}
	}
	u.badStorage[date] = true
	u.ReadFailures++
}

// sweepUsage reads every UTC day in [from, to] (both truncated to midnight,
// inclusive) from metrics and edge day objects and accumulates them into
// account- and box-shaped meters — the per-day reading/accumulation shared
// by statementsPass (whole month to date, create-or-replace statements) and
// Task 11's LoadEconomics (arbitrary period, priced live under a scenario).
//
// attrib says whose each sampled unit's hour is (usageattrib.go, #390): an
// instance's hour goes to the account its hostname names by construction
// (its account's platform namespace, or a sidecar's synthetic host),
// wherever the box was; a platform unit's to release.OpsAccount; and a
// tenant's hour whose account cannot be established to no account at all,
// tallied and logged once per sweep. The CALLER builds it, deliberately not
// sweepUsage itself, because the two callers need opposite failure
// behaviour: statementsPass (a WRITE pass) refuses outright when the console
// box's registry is missing (passAttribution), while LoadEconomics (a READ
// path) degrades with a warning (loadAttributionForEconomics,
// economicsview.go).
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
// Every read goes through st: the bucket itself for statementsPass (through
// the settled-day cache's filling wrapper, usagedays.go), and for the
// dashboard a concurrent reader over that cache (readEconomicsUsage). Which
// keys it reads follows from the two box listings and the dates alone,
// never from a body, which is what lets readConcurrently fetch them ahead.
func (s *Server) sweepUsage(ctx context.Context, st release.Store, from, to time.Time, attrib *usageAttribution) (*usageSweep, error) {
	var (
		metricsBoxes, edgeBoxes []string
		mErr, eErr              error
	)
	runConcurrently(
		func() { metricsBoxes, mErr = st.ListDirs(ctx, metricsBoxesPrefix) },
		func() { edgeBoxes, eErr = st.ListDirs(ctx, usage.EdgeBoxesPrefix) },
	)
	if mErr != nil {
		return nil, fmt.Errorf("console: sweep usage: %w", mErr)
	}
	if eErr != nil {
		return nil, fmt.Errorf("console: sweep usage: %w", eErr)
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

	unattributed := unattributedUsage{}
	defer unattributed.log(from, to)

	fromDay := from.UTC().Truncate(24 * time.Hour)
	toDay := to.UTC().Truncate(24 * time.Hour)
	for d := fromDay; !d.After(toDay); d = d.AddDate(0, 0, 1) {
		date := usage.DayOf(d)
		covered := false

		for _, boxPrefix := range metricsBoxes {
			box := strings.TrimSuffix(strings.TrimPrefix(boxPrefix, metricsBoxesPrefix), "/")
			raw, _, gerr := st.Get(ctx, metrics.DayKey(box, date))
			if gerr != nil {
				// Missing = skip, uncovered by this box. Any other
				// failure skips it too, but is counted.
				if !errors.Is(gerr, os.ErrNotExist) {
					sweep.ReadFailures++
				}
				continue
			}
			var roll metrics.DayRollup
			if jerr := json.Unmarshal(raw, &roll); jerr != nil {
				log.Printf("console: sweep usage: parse %s: %v", metrics.DayKey(box, date), jerr)
				jobFailed(ctx, fmt.Errorf("sweep usage: parse %s: %w", metrics.DayKey(box, date), jerr))
				sweep.ReadFailures++
				continue
			}
			covered = true
			sweep.BoxDays[box]++
			bl := boxLoad(box)
			bl.Hours += float64(len(roll.Hours))
			// charge adds one unit's aggregates for an hour to acct.
			charge := func(acct string, um map[string]metrics.Agg) {
				cpuCoreHours, memGBHours, instN, hasCPU, hasMem := unitHourUsage(um)
				mm := touch(acct)
				if hasCPU {
					mm[usage.MeterCPUCoreHours] += cpuCoreHours
				}
				if hasMem {
					mm[usage.MeterMemGBHours] += memGBHours
				}
				mm[usage.MeterInstanceHours] += float64(instN) / 60
				al := bl.ByAccount[acct]
				al.CPUCoreHours += cpuCoreHours
				al.MemGBHours += memGBHours
				bl.ByAccount[acct] = al
			}
			for _, hour := range roll.Hours {
				for unit, um := range hour.Units {
					who := attrib.attribute(unit, nil)
					switch who.class {
					case unitTenant:
						charge(who.owner.Account, um)
					case unitPlatform:
						charge(release.OpsAccount, um)
					default:
						// No hostname names this unit's account. The part
						// of the hour its box tagged with a tenant is that
						// tenant's, as a live tagged reading is (the box's
						// rollup aggregates each tenant's tagged samples
						// alone, metrics.HourAgg.Owned); the rest counts
						// against no account.
						var charged []map[string]metrics.Agg
						for _, oa := range hour.Owned[unit] {
							tag := oa.Owner
							if w := attrib.attribute(unit, &tag); w.class == unitTenant {
								charge(w.owner.Account, oa.Metrics)
								charged = append(charged, oa.Metrics)
							}
						}
						if n := unchargedSamples(um, charged); n > 0 {
							unattributed.add(box, unit, float64(n)/60)
						}
					}
				}
			}
			sweep.PerBox[box] = bl
		}

		for _, boxPrefix := range edgeBoxes {
			box := strings.TrimSuffix(strings.TrimPrefix(boxPrefix, usage.EdgeBoxesPrefix), "/")
			raw, _, gerr := st.Get(ctx, usage.EdgeDayKey(box, date))
			if gerr != nil {
				// Missing = skip, uncovered by this box; any other
				// failure is counted.
				if !errors.Is(gerr, os.ErrNotExist) {
					sweep.ReadFailures++
				}
				continue
			}
			var ed usage.EdgeDay
			if jerr := json.Unmarshal(raw, &ed); jerr != nil {
				log.Printf("console: sweep usage: parse %s: %v", usage.EdgeDayKey(box, date), jerr)
				jobFailed(ctx, fmt.Errorf("sweep usage: parse %s: %w", usage.EdgeDayKey(box, date), jerr))
				sweep.ReadFailures++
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
					// The hop SUBSET (usage.EdgeRow): traffic served through a
					// region edge and backhauled from the home box, so the
					// platform paid for its egress twice. Never added to the
					// totals above (it is inside them); priced nowhere — the
					// #284 ruling is "absorb, keep the data" — and surfaced as
					// its own meter so the economics pages and `carlos
					// economics backhaul` can show what that costs us (#288).
					mm[usage.MeterBackhaulGB] += float64(row.HopBytesOut) / 1e9
					mm[usage.MeterBackhaulRequests1k] += float64(row.HopRequests) / 1000
					// Image resizing, priced nowhere: there only for an account
					// that uses it.
					if row.ImageTransforms > 0 {
						mm[usage.MeterImageTransforms] += float64(row.ImageTransforms)
						mm[usage.MeterImageTransformMS] += float64(row.ImageTransformMS)
					}
				}
			}
		}

		// Storage is consulted here for coverage ONLY — a valid day object
		// makes the day covered, exactly as before this sweep existed — but
		// its bytes are not accumulated: that needs statementsPass's
		// ValidAccount guard and pass-scoped dedup logging. Missing = skip,
		// uncovered by storage (metrics/edge may still have covered it); any
		// other failure is counted.
		raw, _, serr := st.Get(ctx, usage.StorageDayKey(date))
		if serr == nil {
			var sd usage.StorageDay
			serr = json.Unmarshal(raw, &sd)
		}
		sweep.storageFailed(date, serr)
		if serr == nil {
			covered = true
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
// into sweep.PerAccount — MeterStorageGBMonth and MeterAppMonths, the two
// families sweepUsage deliberately leaves out (see its doc comment). A
// storage day it cannot read or parse counts in sweep.ReadFailures. Shared by statementsPass and buildEconomicsView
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
// once per invocation. Its reads go through st, as sweepUsage's do.
func (s *Server) foldStorageAndCensus(ctx context.Context, st release.Store, from, to time.Time, sweep *usageSweep) error {
	touch := func(acct string) map[string]float64 {
		mm := sweep.PerAccount[acct]
		if mm == nil {
			mm = map[string]float64{}
			sweep.PerAccount[acct] = mm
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

		raw, _, gerr := st.Get(ctx, usage.StorageDayKey(date))
		sweep.storageFailed(date, gerr)
		if gerr == nil {
			var sd usage.StorageDay
			if jerr := json.Unmarshal(raw, &sd); jerr != nil {
				sweep.storageFailed(date, jerr)
				log.Printf("console: fold storage/census: parse %s: %v", usage.StorageDayKey(date), jerr)
				jobFailed(ctx, fmt.Errorf("fold storage/census: parse %s: %w", usage.StorageDayKey(date), jerr))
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
		if raw, _, gerr := st.Get(ctx, usage.CensusDayKey(date)); gerr == nil {
			var cd usage.CensusDay
			if jerr := json.Unmarshal(raw, &cd); jerr != nil {
				log.Printf("console: fold storage/census: parse %s: %v", usage.CensusDayKey(date), jerr)
				jobFailed(ctx, fmt.Errorf("fold storage/census: parse %s: %w", usage.CensusDayKey(date), jerr))
			} else {
				for acct, ca := range cd.Accounts {
					touch(acct)[usage.MeterAppMonths] += float64(ca.Apps) / float64(daysInMonth)
				}
			}
		}
	}
	return nil
}

// unitHourUsage is one unit's hour of usage from its "cpu" and "mem_bytes"
// aggregates: core-hours, GB-hours and the sample count that makes its
// instance-minutes (the CPU count, else the memory count).
func unitHourUsage(um map[string]metrics.Agg) (cpuCoreHours, memGBHours float64, instN int, hasCPU, hasMem bool) {
	cpu, hasCPU := um["cpu"]
	if hasCPU {
		cpuCoreHours = cpu.Avg * float64(cpu.N) / 60
		instN = cpu.N
	}
	mem, hasMem := um["mem_bytes"]
	if hasMem {
		memGBHours = mem.Avg * float64(mem.N) / 60 / 1e9
		if instN == 0 {
			instN = mem.N
		}
	}
	return cpuCoreHours, memGBHours, instN, hasCPU, hasMem
}

// unchargedSamples is the instance-minutes of a unit's hour left over once
// the charged owners' parts are taken out: CPU and memory counts are
// subtracted separately, then the hour's own rule (the CPU count, else the
// memory count) applies to what remains, so a tagged sample that carried
// only memory never cancels an untagged one that carried CPU (Astra,
// rollup-tenant-tags round 1).
func unchargedSamples(um map[string]metrics.Agg, charged []map[string]metrics.Agg) int {
	cpuN, memN := um["cpu"].N, um["mem_bytes"].N
	for _, m := range charged {
		cpuN -= m["cpu"].N
		memN -= m["mem_bytes"].N
	}
	if cpuN > 0 {
		return cpuN
	}
	return max(memN, 0)
}

// rollupPresenceHours converts one box's day rollup into billable box-hours
// under the fleet-hours presence rule (task-3 brief): fleet-box rollups may
// carry only the host-level aggregate (no per-unit CPU sampling — the box
// runs no CARLOS-managed unit at all, just the remote-host-agent itself), so
// presence is derived from the Host aggs rather than Units. For each PRESENT
// hour (a key in d.Hours, regardless of what it carries):
//   - Host["cpu"].N minutes/60 when the host cpu agg is present;
//   - else the max N across whatever OTHER Host aggs the hour does carry;
//   - else — Host itself has no aggs at all for the hour — a flat 60-minute
//     (1.0h) fallback, since a present-but-metric-less hour key still means
//     the box was up and dialed in for that hour.
//
// Each hour's contribution is clamped to at most 1.0 (review, fix round 1):
// a mid-hour agent restart can land more than 60 samples in one hour bucket
// — mergeExistingChunk dedups exact-timestamp collisions only, not a
// restart's fresh cadence landing alongside the old one — and an N above 60
// must read as "fully present that hour", never as more than one hour billed
// for one hour of wall time.
func rollupPresenceHours(d metrics.DayRollup) float64 {
	var total float64
	for _, hour := range d.Hours {
		var minutes float64
		if cpu, ok := hour.Host["cpu"]; ok {
			minutes = float64(cpu.N)
		} else if maxN := maxHostAggN(hour.Host); maxN > 0 {
			minutes = float64(maxN)
		} else {
			minutes = 60
		}
		total += math.Min(1.0, minutes/60)
	}
	return total
}

// maxHostAggN returns the largest N across host's Agg entries, 0 for an
// empty (or nil) map.
func maxHostAggN(host map[string]metrics.Agg) int {
	maxN := 0
	for _, agg := range host {
		if agg.N > maxN {
			maxN = agg.N
		}
	}
	return maxN
}

// hasDeviceTag reports whether tags (FleetBox.Tags' comma-separated list)
// carries the literal segment "device" — the device-vs-server meter split.
func hasDeviceTag(tags string) bool {
	for _, tag := range strings.Split(tags, ",") {
		if tag == "device" {
			return true
		}
	}
	return false
}

// fleetMeters derives per-account fleet box-hours for [from, to]: for every
// box registered to every fleet (ALL statuses — a detached box's past hours
// still bill, same posture as a deleted-account's already-written days),
// account -> {fleet_box_hours_server, fleet_box_hours_device}, split by
// whether the box's Tags carry the literal "device" tag.
//
// Deliberately a SECOND bounded read over metrics day objects, not an
// extension of sweepUsage's single pass: sweepUsage iterates every box under
// metrics/boxes/ once and attributes by UNIT (usageAttribution), which has no
// concept of a fleet box at all — a fleet box's day rollup carries no units
// most of the time (see rollupPresenceHours's doc comment), only a host
// aggregate, so folding this in there would mean threading a
// (fleet,label)->owner map through sweepUsage's hot loop and its
// box-vs-fleet-box branching for a meter family only two of usageSweep's
// several callers need at all. This keeps sweepUsage and its existing tests
// completely untouched: the read here is bounded to exactly the boxes that
// ARE fleet boxes (one Get per (fleet,label) per day in range; a day with no
// rollup is skipped, same missing-means-skip convention sweepUsage itself
// uses).
//
// Fleet box rollups do NOT live at the platform root's metrics.DayKey(label,
// date) — a door-backed fleet box's write ACL admits only
// fleets/<own fleet>/** (internal/edge/storedoor.go's aclRead/aclWrite), and
// resolveStatusPrefix (internal/host/agent.go) defaults every door-backed
// box's publish prefix to "fleets/<fleet>/" for exactly that reason. This
// reads each fleet's rollups through the same
// release.NewPrefixStore(s.cfg.Releases, "fleets/"+fleet+"/") rebase the
// console's own fleet page already uses for heartbeats
// (loadFleetPage/fleets.go), with the plain metrics.DayKey(label, date)
// inside it — so the map below is keyed by (fleet, label), not label alone.
//
// (fleet, label) keying also means a same-labeled box in two DIFFERENT
// fleets is not a collision at all — each lives under its own fleet prefix
// at a distinct object key, so both are read and billed independently.
// (Review, fix round 1: an earlier version of this function keyed by label
// alone and resolved a same-label clash to the alphabetically-first fleet —
// which, under prefixed reads, would have been silent DATA LOSS for the
// second fleet's box-hours, not a display-only tie-break. Removed entirely,
// not just fixed, since the underlying ambiguity no longer exists.)
//
// Known gaps, recorded rather than fixed at modelling grade (review, fix
// round 1):
//   - A fleet box provisioned before this prefixing existed — a grandfathered
//     bucket-backed box publishing straight to the platform root, or one an
//     operator hand-configured with CARLOS_STATUS_PREFIX="" — is invisible to
//     this meter: its rollups never appear under fleets/<fleet>/, so it
//     contributes zero fleet box-hours, and its sampled units (if any) are
//     attributed like any platform box's (usageAttribution): an instance's
//     to the tenant its record names, anything else to release.OpsAccount. This
//     closes itself once the box (re)publishes under its fleet prefix — no
//     separate migration is needed.
//   - fleetMeters failing makes statementsPass itself fail (see
//     statementsPass's doc comment for why that's deliberate here).
//   - Retagging a box "device" mid-month re-prices the box's ENTIRE current
//     month the next time this pass runs, not just days after the retag —
//     statements are a create-OR-REPLACE snapshot of the whole month to
//     date, not an append-only ledger, so there is no "as of" boundary to
//     honor. Modelling-grade, matching every other meter this pass derives.
//
// Its reads go through st (see sweepUsage); the registry half is
// fleetMeterBoxes, so a caller reading concurrently asks the registry once.
func (s *Server) fleetMeters(ctx context.Context, st release.Store, from, to time.Time) (map[string]map[string]float64, error) {
	boxes, err := s.fleetMeterBoxes()
	if err != nil {
		return nil, err
	}
	return fleetMetersFrom(ctx, st, boxes, from, to), nil
}

// fleetMeterBox is one fleet box fleetMeters reads: its fleet and label,
// the account it bills and whether it is a device.
type fleetMeterBox struct {
	fleet, label, acct string
	device             bool
}

// fleetMeterBoxes is every box registered to every fleet, ALL statuses (see
// fleetMeters), in fleet then label order. The boxes we run for a member
// are left out, the ones since terminated too: they are paid for by the
// month (managed box billing, rule 15), so their hours would charge twice.
func (s *Server) fleetMeterBoxes() ([]fleetMeterBox, error) {
	reg, err := s.openPassRegistry()
	if err != nil {
		return nil, fmt.Errorf("console: fleet meters: %w", err)
	}
	fleets, err := reg.ListFleets()
	if err != nil {
		return nil, fmt.Errorf("console: fleet meters: %w", err)
	}

	managed, err := s.store.managedBoxKeys()
	if err != nil {
		return nil, fmt.Errorf("console: fleet meters: managed boxes: %w", err)
	}

	type boxKey struct{ fleet, label string }
	byKey := map[boxKey]fleetMeterBox{}
	for _, f := range fleets {
		fboxes, err := reg.ListFleetBoxes(f.Name)
		if err != nil {
			return nil, fmt.Errorf("console: fleet meters: list boxes %s: %w", f.Name, err)
		}
		for _, b := range fboxes {
			if managed[f.Name+"/"+b.Label] {
				continue
			}
			byKey[boxKey{fleet: f.Name, label: b.Label}] = fleetMeterBox{fleet: f.Name, label: b.Label, acct: f.Account, device: hasDeviceTag(b.Tags)}
		}
	}
	boxes := make([]fleetMeterBox, 0, len(byKey))
	for _, b := range byKey {
		boxes = append(boxes, b)
	}
	sort.Slice(boxes, func(i, j int) bool {
		if boxes[i].fleet != boxes[j].fleet {
			return boxes[i].fleet < boxes[j].fleet
		}
		return boxes[i].label < boxes[j].label
	})
	return boxes, nil
}

// fleetMetersFrom is fleetMeters's read over boxes: one Get per box per day
// in [from, to], through st.
func fleetMetersFrom(ctx context.Context, st release.Store, boxes []fleetMeterBox, from, to time.Time) map[string]map[string]float64 {
	out := map[string]map[string]float64{}
	touch := func(acct string) map[string]float64 {
		mm := out[acct]
		if mm == nil {
			mm = map[string]float64{}
			out[acct] = mm
		}
		return mm
	}

	fromDay := from.UTC().Truncate(24 * time.Hour)
	toDay := to.UTC().Truncate(24 * time.Hour)
	for _, bk := range boxes {
		meter := usage.MeterFleetBoxHoursServer
		if bk.device {
			meter = usage.MeterFleetBoxHoursDevice
		}
		fleetStore := release.NewPrefixStore(st, "fleets/"+bk.fleet+"/")
		for d := fromDay; !d.After(toDay); d = d.AddDate(0, 0, 1) {
			date := usage.DayOf(d)
			key := metrics.DayKey(bk.label, date)
			raw, _, gerr := fleetStore.Get(ctx, key)
			if gerr != nil {
				continue // missing = skip, same convention as sweepUsage
			}
			var roll metrics.DayRollup
			if jerr := json.Unmarshal(raw, &roll); jerr != nil {
				log.Printf("console: fleet meters: parse fleets/%s/%s: %v", bk.fleet, key, jerr)
				jobFailed(ctx, fmt.Errorf("fleet meters: parse fleets/%s/%s: %w", bk.fleet, key, jerr))
				continue
			}
			touch(bk.acct)[meter] += rollupPresenceHours(roll)
		}
	}
	return out
}

// statementsPass folds the month's metrics, edge and storage days (plus
// census, for app_months, and fleet box-hours, for fleet_box_hours_server/
// device) into one usage.Statement per account, create-or-replace via
// usage.UpsertStatement — safe to run repeatedly as new days' objects
// appear. It is a thin caller: build the attribution (passAttribution:
// refusing early when the console box's registry is missing — see
// openPassRegistry — since this is the WRITE pass), sweep the whole month to
// date (sweepUsage), fold in storage/census meters (foldStorageAndCensus),
// fold in fleet meters (fleetMeters — a union merge, since an account with
// ONLY fleet usage and no platform routes at all must still get every meter
// key it's owed), then upsert.
//
// Known shortfall, recorded rather than fixed at modelling grade: an account
// deleted mid-month drops out of s.store.Accounts() (its query filters
// deleted_at), so this pass stops upserting its statement from the day of
// deletion onward — the account's last statement object simply stops moving
// forward, rather than the month closing it out explicitly.
//
// Every run re-attributes the whole month (#390), by evidence that does not
// change with time: the account a hostname names by construction, not
// whoever routes the host today. So a move, a delete or a recreate never
// moves an hour between accounts. An instance on a hostname outside every
// account's namespace (a custom domain) carries no such evidence, and its
// hours are counted against no account and logged.
//
// fleetMeters failing (a bad registry read, a bucket hiccup under a fleet
// prefix) makes this WHOLE pass return an error rather than upsert
// statements missing that account's fleet hours — deliberate (review, fix
// round 1): a billing meter silently going to zero for a tick is worse than
// this hourly pass simply not moving the statement forward that tick and
// trying again next hour with the same last-good numbers still standing.
// This is the WRITE side's posture only — Task 5's read side
// (buildEconomicsView) must NOT inherit it: a live view degrading to "could
// not read fleet hours" for one request is fine, refusing the whole
// economics page over it is not, the same asymmetry sweepUsage's own doc
// comment draws between its two callers.
func (s *Server) statementsPass(ctx context.Context, now time.Time) error {
	attrib, err := s.passAttribution()
	if err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}

	nowUTC := now.UTC()
	y, mo, _ := nowUTC.Date()
	daysInMonth := time.Date(y, mo+1, 0, 0, 0, 0, 0, time.UTC).Day()
	month := usage.MonthOf(nowUTC)
	monthStart := time.Date(y, mo, 1, 0, 0, 0, 0, time.UTC)

	// The pass reads every day of the month from the bucket, as it always
	// has, and leaves each settled day it read in the dashboard's day cache
	// (usagedays.go): no read of its own is skipped or added, and the next
	// cold dashboard view finds the month's settled days already held.
	st := s.usageDayFiller(now)
	sweep, err := s.sweepUsage(ctx, st, monthStart, nowUTC, attrib)
	if err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}
	meters := sweep.PerAccount // account -> meter -> value; folded into below
	if err := s.foldStorageAndCensus(ctx, st, monthStart, nowUTC, sweep); err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}
	fleetMM, err := s.fleetMeters(ctx, st, monthStart, nowUTC)
	if err != nil {
		return fmt.Errorf("console: statements pass: %w", err)
	}
	for acct, mm := range fleetMM {
		dst := meters[acct]
		if dst == nil {
			dst = map[string]float64{}
			meters[acct] = dst
		}
		for meter, v := range mm {
			dst[meter] += v
		}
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
			jobFailed(ctx, fmt.Errorf("bill pass %s: %w", p.month, err))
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
// settle-and-stop rule for closedMonth, except that a stored bill whose
// basis differs from the one billBasisFor gives now is re-pulled once.
func (s *Server) pullBillMonth(ctx context.Context, month string, start, end, now time.Time, closedMonth bool) error {
	q, basis := s.billBasisFor(start, end)
	existing, err := s.getBill(ctx, month)
	if err != nil {
		return fmt.Errorf("read existing bill: %w", err)
	}
	if shouldSkipCEPull(existing, closedMonth, now, basis) {
		return nil
	}

	costs, err := s.resolveCECosts(ctx, q)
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
		Basis:    basis,
	}
	return s.upsertBill(ctx, bill, true)
}

// shouldSkipCEPull decides whether pullBillMonth should skip calling Cost
// Explorer THIS tick, given the bill currently stored for the month (nil if
// none) — see pullBillMonth's doc comment for why this exists at all. Only
// ever consults a SourceCostExplorer bill: a SourceManual bill is a
// different caller's business (upsertBill's manualWins check handles it at
// write time), not a reason to skip a pull here.
//
// basis is the basis a pull made now would be stamped with. A stored bill
// with a different basis was pulled under a different cost scope, so it is
// re-pulled whatever the settle and same-day rules say. The re-pull stamps
// the new basis, so this fires once per change, not every tick.
func shouldSkipCEPull(existing *economics.Bill, closedMonth bool, now time.Time, basis string) bool {
	if existing == nil || existing.Source != economics.SourceCostExplorer {
		return false
	}
	if existing.Basis != basis {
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

// sizeStore routes through the test seam or the real S3 sizer. A store
// whose record has a versioning block (store versioning spec §6.5) has
// noncurrent versions that are stored bytes too, so it is sized by every
// version rather than by the current objects alone. The record's region is
// checked first (objstore.CheckRecordedRegion): a record that fails is
// never sized, and the sweep reports the store unswept.
func (s *Server) sizeStore(ctx context.Context, rec *objstore.Record, acct, app, env string) (int64, error) {
	if _, err := objstore.CheckRecordedRegion(rec, acct, app, env); err != nil {
		return 0, err
	}
	p, versioned := rec.Provisioned, rec.Versioning != nil
	if s.storeSizer != nil {
		return s.storeSizer(ctx, p, versioned)
	}
	if versioned {
		return sizeVersionedStore(ctx, p, s.perf)
	}
	return sizeProvisionedStore(ctx, p, s.perf)
}

// sizeVersionedStore is sizeProvisionedStore for a versioned store: the sum
// of every version's size, current and noncurrent, from a paginated
// ListObjectVersions on the console's own credentials (s3:ListBucketVersions,
// in the switched host_store_versioning grant). Delete markers hold no
// bytes. Without that grant the listing is refused and the sweep marks the
// store unswept, which status says, rather than undercounting it.
func sizeVersionedStore(ctx context.Context, p *objstore.Provisioned, rec *perf.Recorder) (int64, error) {
	bare, err := objstore.S3ClientFor(ctx, p.Region, p.Endpoint)
	if err != nil {
		return 0, err
	}
	return sumVersionBytes(ctx, TimeS3Client(bare, rec), p.Bucket)
}

// sumVersionBytes sums every version's Size in bucket, following the key and
// version markers. A truncated page with no markers ends the walk, as
// sizeProvisionedStore's missing continuation token does.
//
// It lists through objstore.ListObjectVersionsPage, as every store version
// listing must: a key XML cannot carry must not break the sweep.
func sumVersionBytes(ctx context.Context, api objstore.VersionLister, bucket string) (int64, error) {
	var total int64
	var keyMarker, versionMarker *string
	for {
		out, err := objstore.ListObjectVersionsPage(ctx, api, &awss3.ListObjectVersionsInput{
			Bucket:          aws.String(bucket),
			KeyMarker:       keyMarker,
			VersionIdMarker: versionMarker,
		})
		if err != nil {
			return 0, err
		}
		for _, v := range out.Versions {
			total += aws.ToInt64(v.Size)
		}
		if !aws.ToBool(out.IsTruncated) || (out.NextKeyMarker == nil && out.NextVersionIdMarker == nil) {
			return total, nil
		}
		keyMarker, versionMarker = out.NextKeyMarker, out.NextVersionIdMarker
	}
}

// sizeProvisionedStore sums a tenant object store's live bytes with a
// paginated ListObjectsV2, using an S3 client built exactly the way
// objstore.NewAWSProvisioner builds its own (objstore.S3ClientFor: region +
// optional endpoint override for S3-compatible backends). The client is
// timed into rec (TimeS3Client), so each listing page counts on the
// economics run that made it.
func sizeProvisionedStore(ctx context.Context, p *objstore.Provisioned, rec *perf.Recorder) (int64, error) {
	bare, err := objstore.S3ClientFor(ctx, p.Region, p.Endpoint)
	if err != nil {
		return 0, err
	}
	client := TimeS3Client(bare, rec)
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
// regardless of who's asking. Past that, gate is operatorOnly's exact shape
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
	if !csrfFormOK(r, raw) {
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

// errManualBillBasis is both manual-bill doors' refusal of a basis other
// than account or whole. "tagged" is refused too: it is a value a later
// version may write, never one an operator types today.
var errManualBillBasis = errors.New("basis must be account or whole")

// manualBillBasis is the stored basis for a hand-entered bill. An explicit
// account or whole is stored as written, whatever the console's CostScope
// says. An absent basis (an older CLI, a form without the field) is
// account when the account is declared CARLOS-only and otherwise left
// unstated, the same stamp billBasisFor gives a pulled bill.
func (s *Server) manualBillBasis(raw string) (string, error) {
	switch raw {
	case "":
		if s.cfg.CostScope.AccountCarlosOnly {
			return economics.BasisAccount, nil
		}
		return economics.BasisUnstated, nil
	case economics.BasisAccount, economics.BasisWhole:
		return raw, nil
	default:
		return "", errManualBillBasis
	}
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
	if !csrfFormOK(r, raw) {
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
	basis, err := s.manualBillBasis(r.FormValue("basis"))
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
		Basis:    basis,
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

// handleEconomicsTierSave sets one account's fleet-pool tier (economics-v2,
// Task 4) — Task 5's placement pass reads it back via Store.AccountTiers.
// Registered without a method prefix (server.go), same reasoning as
// handleEconomicsScenarioSave: the method check comes FIRST, before the
// session/operator gate, so a wrong-method request is byte-identical to an
// unknown route. Resolves the target account by sqid via AccountBySqid, NOT
// AccountAnyBySqid: AccountBySqid is already viewer-independent — it
// filters deleted_at, not membership, so it satisfies "an operator can set
// the tier on ANY account, including one they don't belong to" just fine —
// and AccountAnyBySqid's doc comment (store.go) reserves it for
// materialization's one caller alone. Using AccountBySqid also means a
// tombstoned account's sqid correctly reports "No such account." instead of
// a false success that writes an inert tier onto a dead row (review, fix
// round 1).
func (s *Server) handleEconomicsTierSave(w http.ResponseWriter, r *http.Request) {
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
		log.Printf("console: economics tier save: is-operator: %v", err)
		http.NotFound(w, r)
		return
	}
	if !isOp {
		http.NotFound(w, r)
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}

	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		http.Redirect(w, r, "/fleet/economics/accounts", http.StatusSeeOther)
	}

	sqid := strings.TrimSpace(r.FormValue("account"))
	acct, err := s.store.AccountBySqid(sqid)
	if err != nil {
		log.Printf("console: economics tier save: lookup %s: %v", sqid, err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not look up the account. Please try again.")
		return
	}
	if acct == nil {
		back("err", "No such account.")
		return
	}

	tier := r.FormValue("tier")
	if err := s.store.SetAccountTier(acct.ID, tier); err != nil {
		// A fixed message, not err.Error(): sibling doors use human wording,
		// and echoing arbitrary form input into a Set-Cookie flash risks
		// exceeding the cookie's size limit and silently dropping the flash
		// (review, fix round 1). The rejected value still reaches the logs.
		log.Printf("console: economics tier save: rejected tier %q for %s: %v", tier, sqid, err)
		back("err", "Tier must be one of: try, pool, hosted, fleet, dedicated — or blank to unset.")
		return
	}

	back("ok", "Set "+sqid+"'s tier to "+tierLabel(tier)+".")
}

// tierLabel renders SetAccountTier's empty-string value as something a flash
// message can say, rather than a blank space between two words.
func tierLabel(tier string) string {
	if tier == "" {
		return "unassigned"
	}
	return tier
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
		Basis    string             `json:"basis,omitempty"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if _, err := time.Parse("2006-01", req.Month); err != nil {
		jsonError(w, http.StatusBadRequest, "month must be formatted YYYY-MM")
		return
	}
	basis, err := s.manualBillBasis(req.Basis)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}

	bill := economics.Bill{
		Schema:   1,
		Month:    req.Month,
		TotalUSD: req.TotalUSD,
		Services: req.Services,
		Source:   economics.SourceManual,
		Basis:    basis,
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

// backhaulReport is GET /api/economics/backhaul: what serving through region
// edges costs the platform this period (#288). The backhaul meters are the
// hop SUBSET of egress (usage.EdgeRow): bytes the HOME box sent to a region
// edge, which the edge then sent on to the client. The home box's metered
// bytes are already priced as egress; the extra leg is the inter-region
// transfer, priced here at RateCard.InterRegionGBUSD and stated as
// absorbed: a platform cost, in no account's cost or revenue (#284's
// ruling). Accounts with no backhaul are omitted. Operator only, the bill
// door's bare-404 posture for a token without the bit; the route itself is
// discoverable (an unauthenticated GET gets cliUser's 401), which is the
// same as every other /api door.
type backhaulReport struct {
	Period           string            `json:"period"`
	CoveredDays      int               `json:"covered_days"`
	PeriodDays       int               `json:"period_days"`
	EgressGB         float64           `json:"egress_gb"`
	BackhaulGB       float64           `json:"backhaul_gb"`
	BackhaulReq1k    float64           `json:"backhaul_requests_1k"`
	ShareOfEgress    float64           `json:"share_of_egress"`     // 0..1; 0 when no egress
	InterRegionGBUSD float64           `json:"inter_region_gb_usd"` // the rate the extra leg is priced at
	AbsorbedUSD      float64           `json:"absorbed_usd"`
	Accounts         []backhaulAccount `json:"accounts"` // backhaul desc, account asc on ties
}

type backhaulAccount struct {
	Account       string  `json:"account"`
	Name          string  `json:"name,omitempty"`
	EgressGB      float64 `json:"egress_gb"`
	BackhaulGB    float64 `json:"backhaul_gb"`
	BackhaulReq1k float64 `json:"backhaul_requests_1k"`
	ShareOfEgress float64 `json:"share_of_egress"`
	AbsorbedUSD   float64 `json:"absorbed_usd"`
}

func buildBackhaulReport(v *EconomicsView) backhaulReport {
	rep := backhaulReport{Period: v.Period, CoveredDays: v.CoveredDays, PeriodDays: v.PeriodDays,
		InterRegionGBUSD: v.Scenario.RateCard.InterRegionGBUSD, Accounts: []backhaulAccount{}}
	for acct, meters := range v.Meters {
		a := backhaulAccount{Account: acct, Name: v.Names[acct],
			EgressGB: meters[usage.MeterEgressGB], BackhaulGB: meters[usage.MeterBackhaulGB],
			BackhaulReq1k: meters[usage.MeterBackhaulRequests1k]}
		if a.EgressGB > 0 {
			a.ShareOfEgress = a.BackhaulGB / a.EgressGB
		}
		a.AbsorbedUSD = a.BackhaulGB * rep.InterRegionGBUSD
		rep.EgressGB += a.EgressGB
		rep.BackhaulGB += a.BackhaulGB
		rep.BackhaulReq1k += a.BackhaulReq1k
		if a.BackhaulGB == 0 && a.BackhaulReq1k == 0 {
			continue // egress counted, row omitted: no backhaul, nothing to say
		}
		rep.Accounts = append(rep.Accounts, a)
	}
	if rep.EgressGB > 0 {
		rep.ShareOfEgress = rep.BackhaulGB / rep.EgressGB
	}
	rep.AbsorbedUSD = rep.BackhaulGB * rep.InterRegionGBUSD
	sort.Slice(rep.Accounts, func(i, j int) bool {
		if rep.Accounts[i].BackhaulGB != rep.Accounts[j].BackhaulGB {
			return rep.Accounts[i].BackhaulGB > rep.Accounts[j].BackhaulGB
		}
		return rep.Accounts[i].Account < rep.Accounts[j].Account
	})
	return rep
}

func (s *Server) handleAPIEconomicsBackhaul(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: api economics backhaul: is-operator: %v", err)
		http.NotFound(w, r)
		return
	}
	if !isOp {
		http.NotFound(w, r)
		return
	}
	v, err := s.LoadEconomics(r.Context(), r.URL.Query().Get("period"))
	if err != nil {
		log.Printf("console: api economics backhaul: %v", err)
		jsonError(w, http.StatusServiceUnavailable, "economics unavailable")
		return
	}
	writeJSON(w, http.StatusOK, buildBackhaulReport(v))
}
