package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The purge with lifetimes (self-serve moves plan 1, Task 4). A claims-off
// box purges nothing from this release on: the console's purge door, the
// expiry pass's early purge and its hourly store sweep are the only purges,
// and with lifetimes on each retires every lifetime of the app before the
// app's name is released:
//
//  1. the guards (release.PurgeAppGuards): a refusal retires nothing;
//  2. per instance key under the app prefix, and per pending allocation of
//     the app, under the hostname lock: the allocation is cancelled (the
//     app is trashed, so its lifetime check fails); a present record is
//     retired bound to the observation made under the same lock (a valid
//     numbered record by its incarnation, anything else by its ETag); an
//     absent key beside a live slot of this app retires the slot as an
//     orphan; a foreign slot is never the purge's;
//  3. the sweep of every other key of the app, the trash marker last.
//
// Every caller holds s.lockApp(acct, app), the lock a create, a recovery and
// a restore of the app take first, so none of them runs while the purge does.

// purgeAppWithLifetimes is the purge of a trashed app with lifetimes on. want
// is the marker clock the decision was made about (zero checks none). The
// caller holds s.lockApp(sqid, app) and releases the apps row afterwards. Any
// error leaves the marker: errLifetimePending and errLifetimeSettling stop
// the purge for a later run, and every step is idempotent.
func (s *Server) purgeAppWithLifetimes(ctx context.Context, h signinHold, sqid, app string, want, now time.Time, keepMarker ...bool) error {
	// Every caller has asked already, before its own first step; asked again
	// here so that no later caller can purge a protected app (spec §4).
	if err := s.signinGuard(ctx, h, sqid, app); err != nil {
		return err
	}
	if err := s.demoClaimAppMutationError(ctx, sqid, app); err != nil {
		return err
	}
	if err := s.beginRecordDeletion(ctx, sqid, app); err != nil {
		return err
	}
	if err := release.PurgeAppGuards(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app, want, now); err != nil {
		return err
	}
	ctx = provision.WithLifetimes(ctx, s.judge)
	hosts, err := provision.ListRecordHosts(ctx, s.cfg.Releases, sqid, app)
	if err != nil {
		return fmt.Errorf("console: purge %s/%s: list the instance records: %w", sqid, app, err)
	}
	allocs, err := s.store.PendingLifetimesForApp(sqid, app)
	if err != nil {
		return fmt.Errorf("console: purge %s/%s: pending allocations: %w", sqid, app, err)
	}
	rets, err := s.store.PendingRetirementsCancellingFirst()
	if err != nil {
		return fmt.Errorf("console: purge %s/%s: pending retirements: %w", sqid, app, err)
	}
	byHost := map[string][]Allocation{}
	for _, a := range allocs {
		byHost[a.Host] = append(byHost[a.Host], a)
	}
	retsByHost := map[string][]Retirement{}
	for _, r := range rets {
		if r.Account == sqid && r.App == app {
			retsByHost[r.Host] = append(retsByHost[r.Host], r)
		}
	}
	seen := map[string]bool{}
	for _, h := range hosts {
		seen[h] = true
	}
	for h := range byHost {
		if !seen[h] {
			hosts, seen[h] = append(hosts, h), true
		}
	}
	for h := range retsByHost {
		if !seen[h] {
			hosts, seen[h] = append(hosts, h), true
		}
	}
	sort.Strings(hosts)
	for _, host := range hosts {
		err := s.withHostname(host, func() error {
			return s.purgeHostLocked(ctx, h, sqid, app, host, byHost[host], retsByHost[host])
		})
		if err != nil {
			return fmt.Errorf("console: purge %s/%s: %s: %w", sqid, app, host, err)
		}
	}
	return release.PurgeAppExcept(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app, want, now, func(key string) bool {
		return provision.IsInstanceRecordKeyOf(key, sqid, app) || len(keepMarker) > 0 && keepMarker[0] && key == release.AppTombstoneKey(sqid, app)
	})
}

// purgeHostLocked is step 2 for one hostname, under its lock: this app's
// pending retirements and allocations settled first (recovery's own
// branches; the app is trashed, so an allocation is cancelled), then the key
// observed and retired in the same hold.
func (s *Server) purgeHostLocked(ctx context.Context, h signinHold, sqid, app, host string, allocs []Allocation, rets []Retirement) error {
	for _, r := range rets {
		if r.Kind == retireOrphan {
			s.recoverOrphanLocked(ctx, h, r)
		} else {
			s.recoverRetirementLocked(ctx, h, r)
		}
	}
	for _, a := range allocs {
		s.recoverAllocationLocked(ctx, h, a)
	}
	switch n, err := s.store.PendingForHost(host, ""); {
	case err != nil:
		return err
	case n > 0:
		return errLifetimePending
	}
	obs, err := s.classifyLocked(ctx, sqid, app, host)
	if err != nil {
		return err
	}
	switch slot := obs.Slot; {
	case obs.Present:
		expect := retireExpectETag(obs.ETag)
		if obs.Verdict == provision.LifetimeValid && obs.Rec != nil && obs.Rec.Incarnation != 0 {
			expect = retireExpectIncarnation(obs.Rec.Incarnation)
		}
		if err := s.retireRecordWithLifetimeLocked(ctx, h, sqid, app, host, expect); err != nil {
			return err
		}
	case slotOwnedBy(slot, sqid, app) && slot.State == provision.SlotLive:
		if err := s.retireSlotOrphanLocked(ctx, h, host, slot, obs.SlotETag, ""); err != nil && !errors.Is(err, errLifetimeSettling) {
			return err
		}
	}
	// What is left under the key may be a body no slot vouches for; a
	// record still valid here is a lifetime the purge did not retire.
	after, err := s.classifyLocked(ctx, sqid, app, host)
	if err != nil {
		return err
	}
	if validRecord(after) {
		return fmt.Errorf("a record of this app still stands under %s: %w", host, errLifetimePending)
	}
	return nil
}

// ---- the hourly store sweep ---------------------------------------------------

// trashSweepEvery is the store sweep's cadence inside the expiry pass.
const trashSweepEvery = time.Hour

// trashSweep is the store-driven half of the trash sweep on a claims-off
// console: every app whose marker is past release.TrashCooloff, whether or
// not this console has a row for it (a headless app is purged here once
// boxes stop). At most once per trashSweepEvery by now. Each app is purged
// under its lock with the marker re-read there, after purgeOne's own
// refusals (the control plane, email estate or an unreadable one); with
// lifetimes off it is the legacy purge the boxes ran.
func (s *Server) trashSweep(ctx context.Context, now time.Time) {
	if s.cfg.HostClaim || s.cfg.Releases == nil {
		return
	}
	s.trashSweepMu.Lock()
	due := s.trashSweptAt.IsZero() || now.Sub(s.trashSweptAt) >= trashSweepEvery
	if due {
		s.trashSweptAt = now
	}
	s.trashSweepMu.Unlock()
	if !due {
		return
	}
	if err := s.sweepDemoStrays(ctx); err != nil {
		jobFailed(ctx, err)
	}
	// With the record view armed and vouching, the apps are nominated from
	// its snapshot with no request (s3-polling-5 spec §3.4); otherwise from
	// the flat listing of apps/, as before. Either way only a nomination:
	// sweepTrashedApp re-reads each marker live under the app lock.
	var apps []release.TrashedApp
	var err error
	if st, ok := s.recordWalkStore(ctx, s.cfg.Releases); ok {
		apps, err = release.ExpiredTrashAppsByDirs(ctx, st, now)
	} else {
		apps, err = release.ExpiredTrashApps(ctx, s.cfg.Releases, now)
	}
	if err != nil {
		log.Printf("console: trash sweep: list the trash: %v", err)
		jobFailed(ctx, fmt.Errorf("trash sweep: list the trash: %w", err))
		return
	}
	for _, a := range apps {
		s.sweepTrashedApp(ctx, a, now)
	}
}

// trashSweepState is the sweep's clock, kept on the Server.
type trashSweepState struct {
	trashSweepMu sync.Mutex
	trashSweptAt time.Time
}

func (s *Server) sweepTrashedApp(ctx context.Context, a release.TrashedApp, now time.Time) {
	// The sign-in shape lock, shared, before lockApp (spec §4.3), held to
	// the end of the purge. A protected app is left as it is, marker and
	// all, in every record mode: the console's own doors never trash one,
	// but a marker can be written straight to the bucket (headless `carlos
	// apps delete`), and nothing below may retire a job, a lifetime or an
	// object of it. The next sweep asks again.
	h, unhold := s.holdSigninShape()
	defer unhold()
	switch err := s.signinGuard(ctx, h, a.Account, a.App); {
	case errors.Is(err, ErrSigninProtected):
		s.lifetimeLogHourly("trash-sweep "+a.Account+"/"+a.App, "console: trash sweep: %s/%s has a sign-in gate; not purging it", a.Account, a.App) // copy: NEW
		return
	case err != nil:
		log.Printf("console: trash sweep: %s/%s: %v; not purging it this run", a.Account, a.App, err) // copy: NEW
		jobFailed(ctx, fmt.Errorf("trash sweep: %s/%s: %w", a.Account, a.App, err))
		return
	}
	defer s.lockApp(a.Account, a.App)()
	if err := s.demoClaimAppMutationError(ctx, a.Account, a.App); err != nil {
		return
	}
	tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, a.Account, a.App)
	if err != nil || tomb == nil || now.Sub(tomb.DeletedAt) < release.TrashCooloff {
		if err != nil {
			log.Printf("console: trash sweep: %s/%s: %v", a.Account, a.App, err)
			jobFailed(ctx, fmt.Errorf("trash sweep: %s/%s: %w", a.Account, a.App, err))
		}
		return // restored, purged or re-trashed since the listing
	}
	acct, err := s.store.AccountBySqid(a.Account)
	if err != nil {
		log.Printf("console: trash sweep: %s/%s: %v", a.Account, a.App, err)
		jobFailed(ctx, fmt.Errorf("trash sweep: %s/%s: %w", a.Account, a.App, err))
		return
	}
	var life *AppLife
	if acct != nil {
		if life, err = s.store.AppLife(acct.ID, a.App); err != nil {
			log.Printf("console: trash sweep: %s/%s: %v", a.Account, a.App, err)
			jobFailed(ctx, fmt.Errorf("trash sweep: %s/%s: %w", a.Account, a.App, err))
			return
		}
		if life != nil && (life.DemoID != "" || life.LinkID != "") {
			return // a linked app leaves only by unpublish or unlink
		}
		if s.keepsStoppedApp(ctx, acct.ID, a.Account, a.App, "trash sweep") {
			return
		}
		if life != nil && life.ControlPlane {
			s.lifetimeLogHourly("trash-sweep "+a.Account+"/"+a.App, "console: trash sweep: %s/%s is marked as the control plane; not purging it", a.Account, a.App)
			return
		}
	}
	// purgeOne's email refusal, before any purge step: one purge rule, and
	// never a second deleter with weaker guards. A headless app has no row,
	// so its account is the sqid alone (mailEstate reads by sqid).
	owner := &Account{Sqid: a.Account}
	if acct != nil {
		owner = &Account{ID: acct.ID, Sqid: acct.Sqid}
	}
	switch estate, err := s.mailEstate(ctx, owner, a.App); {
	case err != nil:
		s.lifetimeLogHourly("trash-sweep "+a.Account+"/"+a.App, "console: trash sweep: read email estate %s/%s: %v; not purging", a.Account, a.App, err)
		return
	case estate:
		s.lifetimeLogHourly("trash-sweep "+a.Account+"/"+a.App, "console: trash sweep: %s/%s has email estate; not purging it. Delete it from the Trash page", a.Account, a.App)
		return
	}
	// A fleet file seed still holding a hostname (plan R1-1): not purged
	// until its box has proved it clean (FS-35 in the log).
	if msg, err := s.fleetSeedPurgeRefusal(ctx, a.Account, a.App); err != nil {
		s.lifetimeLogHourly("trash-sweep "+a.Account+"/"+a.App, "console: trash sweep: %s/%s: fleet seeds: %v; not purging", a.Account, a.App, err)
		return
	} else if msg != "" {
		s.lifetimeLogHourly("trash-sweep "+a.Account+"/"+a.App, "console: trash sweep: %s/%s: %s", a.Account, a.App, msg)
		return
	}
	// The purge's own guards first, at the marker's clock: a purge they
	// refuse (store estate, a production flag) retires no media job. Then
	// the app's media jobs, before any purge step: while a task is still
	// stopping the sweep leaves the app for a later run (media conversion
	// spec §5.3). Both purges below run the guards again.
	err = release.PurgeAppGuards(ctx, s.cfg.Releases, s.cfg.ReleasePub, a.Account, a.App, tomb.DeletedAt, now)
	if err == nil {
		if refusal, err := s.mediaPurgeRetire(ctx, a.Account, a.App); err != nil {
			log.Printf("console: trash sweep: retire the media jobs of %s/%s: %v; not purging", a.Account, a.App, err)
			jobFailed(ctx, fmt.Errorf("trash sweep: retire the media jobs of %s/%s: %w", a.Account, a.App, err))
			return
		} else if refusal != "" {
			s.lifetimeLogHourly("trash-sweep "+a.Account+"/"+a.App, "console: trash sweep: %s/%s: %s Not purging it this run.", a.Account, a.App, refusal)
			return
		}
		if lifetimesUnit(ctx) {
			err = s.purgeAppWithLifetimes(ctx, h, a.Account, a.App, tomb.DeletedAt, now)
		} else {
			if err = s.beginRecordDeletion(ctx, a.Account, a.App); err == nil {
				err = release.PurgeAppIfTrashedAt(ctx, s.cfg.Releases, s.cfg.ReleasePub, a.Account, a.App, tomb.DeletedAt, now)
			}
		}
	}
	if err != nil {
		log.Printf("console: trash sweep: purge %s/%s: %v", a.Account, a.App, err)
		jobFailed(ctx, fmt.Errorf("trash sweep: purge %s/%s: %w", a.Account, a.App, err))
		return
	}
	log.Printf("console: trash sweep: purged %s/%s, trashed %s, past the %s cooloff",
		a.Account, a.App, tomb.DeletedAt.UTC().Format(time.RFC3339), release.TrashCooloff)
	if life != nil && life.Trashed() {
		if err := s.store.PurgeAppRow(acct.ID, a.App); err != nil {
			log.Printf("console: trash sweep: release the name %s/%s: %v", a.Account, a.App, err)
			jobFailed(ctx, fmt.Errorf("trash sweep: release the name %s/%s: %w", a.Account, a.App, err))
		}
	}
}

// ---- restore evidence ----------------------------------------------------------

// recordEvidenceMax bounds how many instance keys restore evidence judges;
// more is unknown.
const recordEvidenceMax = 5000

// restoreEvidence answers settlement's "does the app still live?" from the
// keys under its prefix. Before the cutover any key counts, as it always
// has. With lifetimes on, an ordinary object (releases, channels,
// configuration, ledgers, promotion records) keeps that value; instance
// record keys alone are judged, three-valued: a valid record lives, a stale
// or absent body counts for nothing, and an unreadable or corrupt one, or
// too many, is unknown.
func (s *Server) restoreEvidence(ctx context.Context, sqid, app string, keys []string) (lives, unknown bool, err error) {
	if !lifetimesUnit(ctx) || s.judge == nil {
		return len(keys) > 0, false, nil
	}
	ordinary, instance := false, false
	for _, k := range keys {
		if provision.IsInstanceRecordKeyOf(k, sqid, app) {
			instance = true
		} else {
			ordinary = true
		}
	}
	if ordinary {
		return true, false, nil
	}
	if !instance {
		return false, false, nil
	}
	recs, unknown, err := provision.RecordEvidenceJudged(ctx, s.cfg.Releases, s.judge, sqid, app, recordEvidenceMax)
	if err != nil {
		return false, false, err
	}
	if len(recs) > 0 {
		return true, false, nil
	}
	return false, unknown, nil
}

// materializeAppsJudged is the claims-off app materialisation admitted on:
// every row settled under its own s.lockApp, the row and the marker re-read
// there (settleApp), with the judged restore evidence. The listing taken
// first is a hint and the empty-bucket tripwire, as in MaterializeApps.
func (s *Server) materializeAppsJudged(ctx context.Context) error {
	if s.cfg.Releases == nil {
		return nil
	}
	rows, err := s.store.AppRows()
	if err != nil || len(rows) == 0 {
		return err
	}
	keys, err := s.cfg.Releases.List(ctx, "apps/")
	if err != nil {
		return err
	}
	evidence := bucketEvidence(keys)
	for _, r := range rows {
		func() {
			h, unhold := s.holdSigninShape() // per row, before the app lock (spec §4.3)
			defer unhold()
			defer s.lockApp(r.Sqid, r.App)()
			if err := s.settleApp(ctx, h, r.AccountID, r.Sqid, r.App, time.Now(), func(context.Context) bool { return evidence }); err != nil {
				log.Printf("console: materialise %s/%s: %v", r.Sqid, r.App, err)
				jobFailed(ctx, fmt.Errorf("materialise %s/%s: %w", r.Sqid, r.App, err))
			}
		}()
	}
	return nil
}
