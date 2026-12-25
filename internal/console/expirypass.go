// The expiry pass (temporary static sites spec §5): the only actor that
// expires or early-purges anything. Its own ticker, beside economicspass.go
// and scanpass.go. Every step takes the per-app mutex keep, ttl, restore,
// trash and the purge door take, settles first, and re-reads the row: the
// candidate lists taken before the lock are only hints.
package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/release"
)

const (
	expiryPassInterval = 5 * time.Minute
	// expiryActor is who the pass's trash markers and audit rows name.
	expiryActor = "expiry"
)

// StartExpiryPass runs the pass now and then every five minutes until ctx is
// done, StartScanPass's shape. It runs whether or not CARLOS_TEMPORARY_APPS is
// set: apps created while it was on must still expire after it is turned off.
func (s *Server) StartExpiryPass(ctx context.Context) {
	if s.cfg.Releases == nil {
		return
	}
	// Each pass is a unit of record work (lifetimes_cutover.go): its purges
	// remove instance records, so it is admitted as a writer.
	lifetimesWorker(ctx, expiryPassInterval, func(ctx context.Context) {
		s.lifetimesIteration(ctx, "expiry pass", true, false, func(ctx context.Context) {
			_ = s.jobs.Run(ctx, "StartExpiryPass", func(ctx context.Context) error { s.expiryPass(ctx, time.Now()); return nil })
		})
	})
}

// expiryPass is one pass at the given clock.
//
// It probes apps/ once for the tripwire (Server.evidence). With no
// evidence (spec §2, a tripped pass) it expires nothing and finalises nothing
// from absence, but it still runs the sweep's presence branch and still
// retries early purges: PurgeAppIfTrashedAt acts only on a marker whose clock
// matches the row, and a wrong, empty bucket has no such marker.
func (s *Server) expiryPass(ctx context.Context, now time.Time) {
	// Abuse retention continues after admission is switched off and after the
	// app row is gone. This reuses the existing pass; it adds no worker.
	if err := s.store.WipeDemoAbuse(ctx, now); err != nil {
		log.Printf("console: demo abuse retention: %v", err)
		jobFailed(ctx, fmt.Errorf("demo abuse retention: %w", err))
	}

	// The hourly store sweep runs after the pass's own work, whether or not
	// the pass has rows: on a claims-off deployment it is the only purge of
	// an app past its trash cooloff, headless ones included, now that boxes
	// purge nothing (lifetimes_purge.go).
	defer s.trashSweep(ctx, now)
	rows, err := s.store.TemporaryAppRows()
	if err != nil {
		log.Printf("console: expiry pass: list temporary apps: %v", err)
		jobFailed(ctx, fmt.Errorf("expiry pass: list temporary apps: %w", err))
		return
	}
	due, err := s.store.PurgeDueApps(now)
	if err != nil {
		log.Printf("console: expiry pass: list purges due: %v", err)
		jobFailed(ctx, fmt.Errorf("expiry pass: list purges due: %w", err))
		return
	}
	if len(rows) == 0 && len(due) == 0 {
		return
	}
	listed, evidence := s.evidence(ctx)
	s.expireDemos(ctx, now, evidence)
	ev := func(context.Context) bool { return evidence }
	if !evidence {
		log.Printf("console: expiry pass: the apps/ listing holds nothing but trash markers, or could not be read; " +
			"expiring nothing and finalising nothing this pass. Is CARLOS_DEPLOYMENT_BUCKET pointing at the right bucket?")
	}
	if listed {
		s.settleSweep(ctx, rows, now, ev)
	}
	if evidence {
		for _, r := range rows {
			if !r.Deleted && r.ExpiresAt > 0 && r.ExpiresAt <= now.Unix() {
				s.expireOne(ctx, r, now, ev)
			}
		}
	}
	for _, r := range due {
		s.purgeOne(ctx, r, now, ev)
	}
}

// settleSweep (spec §5, astra 8.1) compares every temporary row with its
// trash marker: a row whose trash state disagrees with its marker, or that is
// mid-restore, is settled under its lock. This repairs a trash door that
// wrote the marker and failed its row update while the expiry is still far
// off.
//
// A restoring row settles whatever its marker says, so it is not read here.
// Every other row's marker is read for existence only, all before any row is
// settled and before each row's lock, as the apps/ listing this replaces was
// (S3 polling part 5 spec §3.1): one GET per row, where the listing cost a
// page per 1,000 keys of the whole bucket. What it reads is only a hint;
// settleApp re-reads under the lock. A read that fails skips that row this
// pass, as a failed listing skipped the sweep.
func (s *Server) settleSweep(ctx context.Context, rows []AppRow, now time.Time, ev evidenceFunc) {
	var settle []AppRow
	for _, r := range rows {
		if r.Restoring {
			settle = append(settle, r)
			continue
		}
		marked, err := release.AppTombstoneExists(ctx, s.cfg.Releases, r.Sqid, r.App)
		if err != nil {
			log.Printf("console: expiry pass: read the trash marker of %s/%s: %v; not settling it this pass", r.Sqid, r.App, err)
			jobFailed(ctx, fmt.Errorf("expiry pass: read the trash marker of %s/%s: %w", r.Sqid, r.App, err))
			continue
		}
		if marked != r.Deleted {
			settle = append(settle, r)
		}
	}
	for _, r := range settle {
		func() {
			h, unhold := s.holdSigninShape() // per row, before the app lock (spec §4.3)
			defer unhold()
			defer s.lockApp(r.Sqid, r.App)()
			s.settleAndReport(ctx, h, r, now, ev)
		}()
	}
}

// settleAndReport runs settleApp for the pass, under the caller's lockApp,
// and says what it finished. A restore or purge that a door started and this
// pass finished is otherwise silent: a door retry that arrives afterwards
// answers "not in the trash" and records nothing (Task 7 review). There is
// no approved audit copy for a catch-up, so it is a log line; a finished
// restore also bumps the serial so hosts bring the routes back promptly.
func (s *Server) settleAndReport(ctx context.Context, h signinHold, r AppRow, now time.Time, ev evidenceFunc) {
	before, err := s.store.AppLife(r.AccountID, r.App)
	if err != nil {
		log.Printf("console: expiry pass: read %s/%s: %v", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: read %s/%s: %w", r.Sqid, r.App, err))
		return
	}
	if err := s.settleApp(ctx, h, r.AccountID, r.Sqid, r.App, now, ev); err != nil {
		log.Printf("console: expiry pass: settle %s/%s: %v", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: settle %s/%s: %w", r.Sqid, r.App, err))
		return
	}
	if before == nil || !before.Trashed() {
		return
	}
	after, err := s.store.AppLife(r.AccountID, r.App)
	switch {
	case err != nil:
		log.Printf("console: expiry pass: re-read %s/%s: %v", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: re-read %s/%s: %w", r.Sqid, r.App, err))
	case after == nil:
		log.Printf("console: expiry pass: finished a purge of %s/%s made elsewhere; the name is free", r.Sqid, r.App)
	case !after.Trashed():
		log.Printf("console: expiry pass: finished a restore of %s/%s made elsewhere; it is live again", r.Sqid, r.App)
		s.bumpSerial(ctx)
	}
}

// expirySkipsSignin is the expiry worker's sign-in backstop (spec §4.4),
// under the item's hold: a protected app is neither trashed nor purged. A
// gate that cannot be read skips the app this pass (fail closed).
func (s *Server) expirySkipsSignin(ctx context.Context, h signinHold, r AppRow) bool {
	err := s.signinGuard(ctx, h, r.Sqid, r.App)
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrSigninProtected):
		// Copy id ops.expiry_skip.
		log.Printf("console: expiry pass: %s/%s has a sign-in gate; not expiring it", r.Sqid, r.App)
	default:
		log.Printf("console: expiry pass: %s/%s: %v; not expiring it this pass", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: %s/%s: %w", r.Sqid, r.App, err))
	}
	return true
}

// The expiry job's notes for the two steps that can fail with no error.
var (
	errNoMarker     = errors.New("no trash marker")
	errRowUnchanged = errors.New("the row did not change")
)

// expireOne is spec §5 "Expire", steps 1-4, for one candidate.
func (s *Server) expireOne(ctx context.Context, r AppRow, now time.Time, ev evidenceFunc) {
	// The sign-in shape lock, shared, before lockApp, and a protected app
	// skipped (spec §4.4).
	h, unhold := s.holdSigninShape()
	defer unhold()
	if s.expirySkipsSignin(ctx, h, r) {
		return
	}
	defer s.lockApp(r.Sqid, r.App)()
	if err := s.settleApp(ctx, h, r.AccountID, r.Sqid, r.App, now, ev); err != nil {
		log.Printf("console: expiry pass: settle %s/%s: %v", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: settle %s/%s: %w", r.Sqid, r.App, err))
		return
	}
	life, err := s.store.AppLife(r.AccountID, r.App)
	if err != nil {
		log.Printf("console: expiry pass: read %s/%s: %v", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: read %s/%s: %w", r.Sqid, r.App, err))
		return
	}
	// A keep that ran after the listing set expires_at = 0, which fails > 0.
	// A linked app (spec §6.0) leaves only by unpublish or unlink.
	if life == nil || life.DemoID != "" || life.LinkID != "" || life.ExpiresAt <= 0 || life.ExpiresAt > now.Unix() || life.Trashed() || life.Restoring {
		return
	}
	acct := &Account{ID: r.AccountID, Sqid: r.Sqid}
	if life.ControlPlane {
		log.Printf("console: expiry pass: %s/%s is marked as the control plane; not expiring it", r.Sqid, r.App)
		s.audit(acct, r.App, expiryActor, "expire-refused", "did not move "+r.App+" to the trash: it is marked as the control plane")
		return
	}
	// A fleet file seed its box has not proved gone (fleetSeedTrashRefusal):
	// not trashed this pass; the next asks again.
	if msg, err := s.fleetSeedTrashRefusal(ctx, r.Sqid, r.App); err != nil || msg != "" {
		if err != nil {
			msg = err.Error()
			jobFailed(ctx, fmt.Errorf("expiry pass: %s/%s: fleet seeds: %w; not trashing", r.Sqid, r.App, err))
		}
		log.Printf("console: expiry pass: %s/%s: %s Not moving it to the trash this pass.", r.Sqid, r.App, msg)
		return
	}
	if err := release.TrashApp(ctx, s.cfg.Releases, r.Sqid, r.App, expiryActor, now); err != nil {
		log.Printf("console: expiry pass: trash %s/%s: %v", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: trash %s/%s: %w", r.Sqid, r.App, err))
		return // step 3 wrote nothing; the next pass tries again
	}
	// Create-only: a marker that already existed keeps its clock, the same
	// re-read handleAPITrashApp does.
	tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, r.Sqid, r.App)
	if err != nil || tomb == nil {
		log.Printf("console: expiry pass: re-read marker %s/%s: %v", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: re-read marker %s/%s: %w", r.Sqid, r.App, cmp.Or(err, errNoMarker)))
		return
	}
	if ok, err := s.store.ExpireAppRowContext(ctx, r.AccountID, r.App, tomb.DeletedAt); err != nil || !ok {
		// The marker stands and the row is live. The next door or pass to
		// touch the app settles it, with the temporary window (spec §5).
		log.Printf("console: expiry pass: mark %s/%s trashed: changed=%v err=%v", r.Sqid, r.App, ok, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: mark %s/%s trashed: %w", r.Sqid, r.App, cmp.Or(err, errRowUnchanged)))
		return
	}
	s.audit(acct, r.App, expiryActor, "expire", "moved "+r.App+" to the trash: it reached its expiry")
	s.bumpSerial(ctx)
}

// purgeOne is spec §5 "Early purge" for one candidate.
func (s *Server) purgeOne(ctx context.Context, r AppRow, now time.Time, ev evidenceFunc) {
	// The sign-in shape lock, shared, before lockApp, and a protected app
	// skipped (spec §4.4).
	h, unhold := s.holdSigninShape()
	defer unhold()
	if s.expirySkipsSignin(ctx, h, r) {
		return
	}
	defer s.lockApp(r.Sqid, r.App)()
	if err := s.settleApp(ctx, h, r.AccountID, r.Sqid, r.App, now, ev); err != nil {
		log.Printf("console: expiry pass: settle %s/%s: %v", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: settle %s/%s: %w", r.Sqid, r.App, err))
		return
	}
	life, err := s.store.AppLife(r.AccountID, r.App)
	if err != nil {
		log.Printf("console: expiry pass: read %s/%s: %v", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: read %s/%s: %w", r.Sqid, r.App, err))
		return
	}
	if life == nil || life.DemoID != "" || life.LinkID != "" || !life.Trashed() || life.PurgeAfter <= 0 || life.PurgeAfter > now.Unix() || life.PurgeFor <= 0 {
		return // restored, purged, or never due: settling answered it
	}
	if s.keepsStoppedApp(ctx, r.AccountID, r.Sqid, r.App, "expiry pass") {
		return
	}
	acct := &Account{ID: r.AccountID, Sqid: r.Sqid}
	// The backstops (spec §5). §4 makes both unreachable; if either is ever
	// reached, the app waits for a person at the console's purge door.
	if life.ControlPlane {
		log.Printf("console: expiry pass: %s/%s is marked as the control plane; not purging it", r.Sqid, r.App)
		s.audit(acct, r.App, expiryActor, "purge-refused", "did not delete "+r.App+": it is marked as the control plane")
		return
	}
	switch estate, err := s.mailEstate(ctx, acct, r.App); {
	case err != nil:
		log.Printf("console: expiry pass: read email estate %s/%s: %v; not purging", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: read email estate %s/%s: %w; not purging", r.Sqid, r.App, err))
		return
	case estate:
		log.Printf("console: expiry pass: %s/%s has email estate; not purging it", r.Sqid, r.App)
		s.audit(acct, r.App, expiryActor, "purge-refused", "did not delete "+r.App+": it has email set up. Delete it from the Trash page")
		return
	}
	// A fleet file seed still holding a hostname (plan R1-1): not purged
	// until its box has proved it clean. The next pass asks again.
	if msg, err := s.fleetSeedPurgeRefusal(ctx, r.Sqid, r.App); err != nil || msg != "" {
		if err != nil {
			msg = err.Error()
			jobFailed(ctx, fmt.Errorf("expiry pass: %s/%s: fleet seeds: %w; not purging", r.Sqid, r.App, err))
		}
		log.Printf("console: expiry pass: %s/%s: %s Not purging it this pass.", r.Sqid, r.App, msg)
		return
	}
	// The purge's own guards first, at the marker clock this decision was
	// made about: a purge they refuse (store estate, a production flag, a
	// restore since) retires no media job. Then the app's media jobs,
	// before any purge step: while a task is still stopping this pass
	// leaves the app and a later one purges it (media conversion spec
	// §5.3). Both purges below run the guards again.
	err = release.PurgeAppGuards(ctx, s.cfg.Releases, s.cfg.ReleasePub, r.Sqid, r.App, time.Unix(life.PurgeFor, 0), now)
	if err == nil {
		if refusal, err := s.mediaPurgeRetire(ctx, r.Sqid, r.App); err != nil {
			log.Printf("console: expiry pass: retire the media jobs of %s/%s: %v; not purging", r.Sqid, r.App, err)
			jobFailed(ctx, fmt.Errorf("expiry pass: retire the media jobs of %s/%s: %w", r.Sqid, r.App, err))
			return
		} else if refusal != "" {
			log.Printf("console: expiry pass: %s/%s: %s Not purging it this pass.", r.Sqid, r.App, refusal)
			return
		}
		if lifetimesUnit(ctx) {
			// Every lifetime of the app retired first, under the lock this
			// pass holds (lifetimes_purge.go).
			err = s.purgeAppWithLifetimes(ctx, h, r.Sqid, r.App, time.Unix(life.PurgeFor, 0), now)
		} else if err = s.beginRecordDeletion(ctx, r.Sqid, r.App); err == nil {
			err = release.PurgeAppIfTrashedAt(ctx, s.cfg.Releases, s.cfg.ReleasePub, r.Sqid, r.App, time.Unix(life.PurgeFor, 0), now)
		}
	}
	switch {
	case err == nil:
		if err := s.store.PurgeAppRow(r.AccountID, r.App); err != nil {
			log.Printf("console: expiry pass: release the name %s/%s: %v", r.Sqid, r.App, err)
			jobFailed(ctx, fmt.Errorf("expiry pass: release the name %s/%s: %w", r.Sqid, r.App, err))
			return
		}
		s.audit(acct, r.App, expiryActor, "purge", "deleted "+r.App+" permanently, 3 days after it went to the trash")
	case errors.Is(err, release.ErrNotTrashed):
		// Not "restored" (spec §5, astra 2.4): a finished purge whose row
		// write failed, a box purge, a headless restore and a crashed
		// restore all look the same at the marker. settleApp tells them
		// apart by listing the prefix, under the tripwire.
		log.Printf("console: expiry pass: %s/%s left the trash before its purge; settling it", r.Sqid, r.App)
		s.settleAndReport(ctx, h, r, now, ev)
	default:
		// Interrupted, a clock mismatch, a production flag, store estate:
		// purge_after stays, and the next pass resumes or refuses again.
		log.Printf("console: expiry pass: early purge %s/%s: %v", r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("expiry pass: early purge %s/%s: %w", r.Sqid, r.App, err))
	}
}

// mailEstate is the purge door's email test (ownership.go, handlePurgeApp):
// a provisioned sender, a standalone credential, or any domain claim. Unlike
// the door, an unreadable domain list is an error here: the pass acts on its
// own authority and fails toward keeping.
func (s *Server) mailEstate(ctx context.Context, acct *Account, app string) (bool, error) {
	rec, _, err := mail.Get(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		return false, err
	}
	if rec != nil && (rec.Provisioned != nil || len(rec.Standalone) > 0) {
		return true, nil
	}
	doms, err := s.mailAppDomains(ctx, acct, app)
	if err != nil {
		return false, err
	}
	return len(doms) > 0, nil
}
