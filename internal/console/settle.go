package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// evidenceFunc answers the empty-bucket tripwire (temporary static sites spec
// §2): does the apps/ listing hold at least one key that is not a trash
// marker? Every branch that reasons from absence to "the purge finished" asks
// it first, and an empty or failed listing is "no evidence".
type evidenceFunc func(ctx context.Context) bool

// bucketEvidence is the tripwire over a listing already taken. Markers do not
// count: they are the one thing this feature writes into a bucket that holds
// nothing else, so a wrong, empty bucket would otherwise vouch for itself
// with the pass's own markers (astra 5.2).
func bucketEvidence(keys []string) bool {
	for _, key := range keys {
		if !release.IsTrashMarkerKey(key) {
			return true
		}
	}
	return false
}

// evidence probes apps/ for the tripwire (release.ListEvidence): one page on
// a bucket with live apps, the whole walk on one of nothing but markers.
// listed is false when the listing failed; evidence is the tripwire's answer,
// false for a failed listing too.
func (s *Server) evidence(ctx context.Context) (listed, evidence bool) {
	if s.cfg.Releases == nil {
		return false, false
	}
	listed, evidence, err := release.ListEvidence(ctx, s.cfg.Releases, "apps/")
	if err != nil {
		log.Printf("console: list apps/ for the empty-bucket tripwire: %v", err)
		jobFailed(ctx, fmt.Errorf("list apps/ for the empty-bucket tripwire: %w", err))
		return false, false
	}
	return listed, evidence
}

// doorEvidence is the evidenceFunc a door passes to settleApp: it probes only
// if settleApp actually reaches an absence branch.
func (s *Server) doorEvidence(ctx context.Context) bool {
	_, ev := s.evidence(ctx)
	return ev
}

// settleApp brings one app's row into line with its trash marker before any
// transition acts (spec §2 "Every transition settles first", §6). It is
// MaterializeApps for one app, plus the restoring cases. The CALLER holds
// s.lockApp(sqid, app), and re-reads the row afterwards: what it listed
// before the lock is only a hint.
//
//	marker, row live            -> trashed with the marker's clock (and the
//	                               3-day window if temporary, TrashAppRow)
//	marker, row restoring       -> restore step 4 failed: restoring = 0, the
//	                               app stays trashed with its deadline
//	no marker, row trashed, keys -> restored elsewhere, or step 5 failed:
//	                               FinishRestoreRow
//	no marker, row trashed, none -> purged elsewhere: PurgeAppRow, only if
//	                               the tripwire finds evidence
//	no marker, row live         -> nothing
//
// An unreadable marker is an error and changes nothing.
//
// An app whose sign-in gate is protected is never trashed and its name never
// freed here (sign-in spec §4): the doors refuse both, so a marker on one, or
// the absence of everything, was made past them. Its row stays as it is and
// the log says so. h is the caller's shared hold, taken before lockApp; a
// gate that cannot be read is an error and changes nothing.
func (s *Server) settleApp(ctx context.Context, h signinHold, accountID int64, sqid, app string, now time.Time, evidence evidenceFunc) error {
	if ref := s.demoClaimMutationRefusal(ctx, accountID, app); ref != nil {
		if ref.Status == 409 {
			return nil // Claim recovery owns pending destinations.
		}
		return fmt.Errorf("%s", ref.Msg)
	}
	if s.cfg.Releases == nil {
		return nil
	}
	life, err := s.store.AppLife(accountID, app)
	if err != nil || life == nil {
		return err
	}
	if life.DemoID != "" {
		return nil
	} // Demo retirement never infers restoration from absence.
	if life.LinkID != "" {
		// A linked app (spec §6.0) has no bucket life to settle: it leaves
		// only by unpublish or unlink, whatever a marker says.
		return nil
	}
	tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, sqid, app)
	if err != nil {
		return err
	}
	if tomb != nil {
		if !life.Trashed() || life.Restoring {
			if kept, err := s.signinKeepsRow(ctx, h, sqid, app, signinMarkerKept); err != nil || kept {
				return err
			}
		}
		switch {
		case !life.Trashed():
			if err := s.store.TrashAppRowContext(ctx, accountID, app, tomb.DeletedAt); err != nil {
				return err
			}
			log.Printf("console: %s/%s is in the trash in the bucket; marking it trashed here", sqid, app)
		case life.Restoring:
			if _, err := s.store.SetRestoringContext(ctx, accountID, app, false); err != nil {
				return err
			}
			log.Printf("console: %s/%s: a restore did not remove the trash marker; it stays in the trash", sqid, app)
		}
		return nil
	}
	if !life.Trashed() {
		return nil
	}
	keys, err := s.cfg.Releases.List(ctx, release.AppPrefix(sqid, app))
	if err != nil {
		return err
	}
	// Admitted on, instance-record keys are judged three ways and every
	// other object keeps its value (lifetimes_purge.go restoreEvidence).
	lives, unknown, err := s.restoreEvidence(ctx, sqid, app, keys)
	if err != nil {
		return err
	}
	if unknown {
		s.lifetimeLogHourly("restore-evidence "+sqid+"/"+app, "console: %s/%s has no trash marker and an instance record that could not be judged; "+
			"leaving the row trashed until it can", sqid, app)
		return nil
	}
	if lives {
		if err := s.store.FinishRestoreRow(accountID, app, now); err != nil {
			return err
		}
		log.Printf("console: %s/%s has no trash marker and still has objects; restoring it here", sqid, app)
		return nil
	}
	if !evidence(ctx) {
		log.Printf("console: %s/%s has no trash marker and no objects, but the apps/ listing holds nothing else either; "+
			"leaving the row. Is CARLOS_DEPLOYMENT_BUCKET pointing at the right bucket?", sqid, app)
		return nil
	}
	if kept, err := s.signinKeepsRow(ctx, h, sqid, app, signinNameKept); err != nil || kept {
		return err
	}
	if err := s.store.PurgeAppRow(accountID, app); err != nil {
		return err
	}
	log.Printf("console: %s/%s is gone from the bucket; releasing the name here", sqid, app)
	return nil
}

// What settling logs when it leaves a protected app's row alone; each takes
// the account and the app.
const (
	signinMarkerKept = "console: %s/%s has a trash marker in the bucket and a sign-in gate; not trashing it here"             // copy: NEW
	signinNameKept   = "console: %s/%s is gone from the bucket but has a sign-in gate; not releasing the name"                // copy: NEW
	signinKeptUnread = "console: %s/%s: the bucket says it was trashed or purged, but its sign-in gate could not be read: %v" // copy: NEW
)

// signinKeepsRow reports whether sqid/app's gate is protected, under the
// caller's hold, and logs why its row is left alone, once an hour.
func (s *Server) signinKeepsRow(ctx context.Context, h signinHold, sqid, app, why string) (bool, error) {
	err := s.signinGuard(ctx, h, sqid, app)
	if errors.Is(err, ErrSigninProtected) {
		s.lifetimeLogHourly("signin settle "+sqid+"/"+app, why, sqid, app)
		return true, nil
	}
	return false, err
}

// signinRowKept is the same for MaterializeApps, which has a Store and no
// Server. It runs before a console serves, in a verb's own process, or on a
// console in the legacy record mode, where set refuses: no gate turns on
// beside it in this process. A gate that cannot be read keeps the row too.
func (s *Store) signinRowKept(ctx context.Context, r AppRow, why string) bool {
	p, err := s.signinProtectedByID(ctx, r.AccountID, r.App)
	switch {
	case err != nil:
		log.Printf(signinKeptUnread, r.Sqid, r.App, err)
		jobFailed(ctx, fmt.Errorf("read the sign-in gate of %s/%s: %w", r.Sqid, r.App, err))
	case p:
		log.Printf(why, r.Sqid, r.App)
	}
	return p || err != nil
}
