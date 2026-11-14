// The one-shot sweep that finishes the senders migration (design §5).
package mail

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

// SweepLegacyRecords deletes apps/<acct>/<app>/email.json for every app that
// already has a senders/app.json, and nothing else.
//
// It is guarded by a flag that defaults OFF, and it is written now rather
// than a release from now because the thing that makes it safe is knowing,
// while the migration is fresh in view, exactly which object it may remove.
// The rule is one sentence: a legacy record is deletable when, and only
// when, the sender object that replaced it exists. An unmigrated app's
// email.json is still the only copy of its email and is left alone, so a
// deployment that turns the flag on early loses nothing.
//
// A failure on one app is logged and the sweep continues: one unreadable
// object must not stop the other five hundred, and every deletion is
// independent.
//
// It walks with ListDirs, twice, and never with List. List(ctx, "apps/") on
// a production bucket returns every object under every app, every release
// artifact of every version of every app, to find the handful of keys
// ending in /email.json, and it would do it at console start. ListDirs is
// the delimiter-aware listing (release/store.go:50-58): one page of
// accounts, one page of apps per account, then two Gets per app.
func SweepLegacyRecords(ctx context.Context, s release.Store, enabled bool) (int, error) {
	if !enabled {
		return 0, nil
	}
	accts, err := s.ListDirs(ctx, "apps/")
	if err != nil {
		return 0, fmt.Errorf("mail: sweep legacy records: %w", err)
	}
	deleted := 0
	for _, acctPrefix := range accts {
		// ListDirs hands back a full prefix ending in "/", never a bare
		// name, so the account is the last segment of it.
		acct := path.Base(strings.TrimSuffix(acctPrefix, "/"))
		if !release.ValidAccount(acct) {
			continue
		}
		apps, err := s.ListDirs(ctx, acctPrefix)
		if err != nil {
			log.Printf("mail: sweep legacy records: listing %s -> %v", acctPrefix, err)
			continue
		}
		for _, appPrefix := range apps {
			app := path.Base(strings.TrimSuffix(appPrefix, "/"))
			if !release.ValidApp(app) {
				continue
			}
			if _, _, err := s.Get(ctx, SenderKey(acct, app, SenderAppID)); err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					log.Printf("mail: sweep legacy records: reading %s -> %v", SenderKey(acct, app, SenderAppID), err)
				}
				continue // not migrated: this object is still the only copy
			}
			legacy := LegacyKey(acct, app)
			if _, _, err := s.Get(ctx, legacy); err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					log.Printf("mail: sweep legacy records: reading %s -> %v", legacy, err)
				}
				continue // nothing to remove, which is the steady state
			}
			if err := s.Delete(ctx, legacy); err != nil {
				log.Printf("mail: sweep legacy records: deleting %s -> %v", legacy, err)
				continue
			}
			deleted++
		}
	}
	return deleted, nil
}

// SubmissionOverlap is how long a switched app keeps its app-level IAM user
// before ReapAppUserAfterSubmission may remove it (§7 item 4, G4).
const SubmissionOverlap = 7 * 24 * time.Hour

// utcDay is a time's UTC day, as the caller-class counts key it.
func utcDay(t time.Time) string { return t.UTC().Format("2006-01-02") }

// ReapAppUserAfterSubmission is §7 item 4's reap of a switched app's
// app-level IAM user: its keys and the user are deleted (never the
// identity: senders spec #147), its caller index entry goes, Provisioned is
// cleared and Submission.AppUserReapedAt is set. reaped is true only when
// it did that.
//
// It runs only when all of these hold (G4, ruled by Paul 2026-11-13):
//   - the app is switched, and has been for at least SubmissionOverlap;
//   - at least one mailer Send for the app since the switch's UTC day;
//   - no app_user Send in the last SubmissionOverlap (from the UTC day
//     seven days before now);
//   - Provisioned names the user UserName(acct, app). A rename that left
//     the user under its old name would have its sends counted for the old
//     app, never as app_user here, so the reap refuses and logs: fail
//     closed, and the operator re-enables or reaps by hand.
//
// counts is the console's Store.MailCallerSends, a function so this
// package stays free of the console: the Send events since a UTC day, by
// caller class. A read error changes nothing and is returned; the next
// pass tries again. Sends of class other (standalone credentials) never
// block it. What this proves is that the app-level key stopped being used,
// not that every route can submit (G4).
func claimUnserializedReapAppUserAfterSubmission(ctx context.Context, s release.Store, p Provisioner, acct, app string,
	counts func(acct, app, sinceDay string) (map[string]int64, error), now time.Time) (bool, error) {

	rec, etag, err := Get(ctx, s, acct, app)
	if err != nil {
		return false, err
	}
	if rec == nil || !rec.switched() || rec.Provisioned == nil {
		return false, nil
	}
	// A reap mark does not stop a reap while an app-level user exists: a
	// switch-off that re-minted the user and failed before it turned the
	// switch off leaves a switched app with a user again, whose key no
	// instance uses (Fable P3). The mark is history; Provisioned is the
	// fact, checked above.
	sub := rec.submission()
	if now.Sub(sub.At) < SubmissionOverlap {
		return false, nil
	}
	user := UserName(acct, app)
	if rec.Provisioned.IAMUser != user {
		log.Printf("mail: %s/%s: not reaping the app-level user after submission: the record names %q, not %q; re-enable or reap it by hand",
			acct, app, rec.Provisioned.IAMUser, user)
		return false, nil
	}
	since, err := counts(acct, app, utcDay(sub.At))
	if err != nil {
		return false, fmt.Errorf("mail: %s/%s: read caller-class sends: %w", acct, app, err)
	}
	if since[CallerClassMailer] < 1 {
		return false, nil
	}
	recent, err := counts(acct, app, utcDay(now.Add(-SubmissionOverlap)))
	if err != nil {
		return false, fmt.Errorf("mail: %s/%s: read caller-class sends: %w", acct, app, err)
	}
	// A day whose send classes were not all recorded (review P3) might
	// hide an app-level send: wait until it leaves the window.
	if recent[CallerClassAppUser] != 0 || recent[CallerClassUnrecorded] != 0 {
		return false, nil
	}
	// The default bundle is made a switched app's (its From, none of the
	// five) before the user's keys go, the order Paul ruled for switch-on
	// (2026-11-14: SMTP settings out before the user is deleted). A
	// switch-on that failed after writing On:true can leave the five there
	// beside the From; deleting the user under them left a bundle naming a
	// dead key, which an instance started while the agent could not read
	// the switch would take.
	if rec.Declared != nil {
		if err := writeMailFromIn(ctx, s, acct, app, "", rec.Declared.EnvPrefix, rec.Declared.From); err != nil {
			return false, err
		}
	}
	if err := p.ReapKeys(ctx, user, nil); err != nil {
		return false, fmt.Errorf("mail: reap keys for %s: %w", user, err)
	}
	if err := p.DeleteUser(ctx, user); err != nil {
		return false, fmt.Errorf("mail: delete user %s: %w", user, err)
	}
	if err := DeleteCallerIndex(ctx, s, user, acct, app, SenderAppID); err != nil {
		return false, err
	}
	at := now
	rec.Provisioned = nil
	rec.setSubmission(&mailwire.Submission{On: true, At: sub.At, By: sub.By, AppUserReapedAt: &at})
	if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
		return false, err
	}
	return true, nil
}

func ReapAppUserAfterSubmission(ctx context.Context, s release.Store, p Provisioner, acct, app string,
	counts func(acct, app, sinceDay string) (map[string]int64, error), now time.Time) (reaped bool, err error) {
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedReapAppUserAfterSubmission(ctx, s, p, acct, app, counts, now)
	}
	claimErr := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}, Refresh: true}, func(ctx context.Context) error {
			if p != nil {
				p = claimMarkedProvisioner{raw: p}
			}
			var err error
			reaped, err = claimUnserializedReapAppUserAfterSubmission(ctx, s, p, acct, app, counts, now)
			return err
		})
	})
	return reaped, claimErr
}
