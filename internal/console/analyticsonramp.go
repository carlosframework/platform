package console

// The analytics on-ramp's create-time half
// (docs/superpowers/plans/2026-10-26-analytics-onramp.md, items 2 and 3):
// a new app's analytics choice, made on either create door, and the account
// setting a new account starts with. Both reuse the telemetry objects the
// settings doors write (analyticsview.go); there is no new storage.

import (
	"context"
	"errors"
	"log"

	"github.com/carlosframework/platform/internal/telemetry"
)

// errAnalyticsNotOwner is a create that asked for analytics different from
// the account's default, from someone who is not an owner. Only an owner may
// change analytics (the settings doors' owner gate), so the create is refused
// before the name is claimed rather than the choice being quietly dropped.
var errAnalyticsNotOwner = errors.New("console: only an owner can choose analytics for a new app")

// Copy deck 2026-10-26-analytics-onramp-copy.md, AN-C17 (browser) and
// AN-C36 (the API, printed by the CLI).
const (
	newAppAnalyticsNotOwnerFlash = "Only an owner can change analytics for a new app. Nothing was created."
	newAppAnalyticsNotOwnerMsg   = "only an owner can choose analytics for a new app. Leave out --analytics and --no-analytics to follow the account"
)

// newAppAnalyticsSaveFailedFlash is AN-C18: the app exists, its analytics
// choice did not stick, and the owner is told where to set it.
func newAppAnalyticsSaveFailedFlash(app string) string {
	return "Created app " + app + ", but its analytics setting could not be saved. Set it in Settings, under Errors and analytics."
}

// accountAnalyticsDefault is what an app without its own setting resolves
// to in this account: the account object folded over the built-in default.
// Resolve with an EMPTY app name reads the account level alone (no app key
// is built, and no app ever writes one), which is the same single read the
// account settings page makes directly (handleAccountSettings, via
// telemetry.Read on AccountKey) so that page can tell an unread object from
// an absent one. No deployment bucket resolves to the built-in default.
func (s *Server) accountAnalyticsDefault(ctx context.Context, sqid string) (telemetry.Resolved, error) {
	return telemetry.Resolve(ctx, s.cfg.Releases, sqid, "")
}

// checkNewAppAnalytics runs before the claim. choice is "" (follow the
// account), telemetry.CountEdge or telemetry.CountOff, already validated. An
// owner may choose either. Anyone else may only name what the account
// already resolves to, which writes nothing; a default that cannot be read
// refuses rather than guessing.
func (s *Server) checkNewAppAnalytics(ctx context.Context, sqid, choice string, owner bool) error {
	if choice == "" || owner {
		return nil
	}
	def, err := s.accountAnalyticsDefault(ctx, sqid)
	if err != nil {
		return err
	}
	if def.Count != choice {
		return errAnalyticsNotOwner
	}
	return nil
}

// applyNewAppAnalytics runs after a successful claim. It gives the app its
// own setting only when the choice differs from what the app resolves to
// (the account's default, for a new name); a choice matching it writes
// nothing, so the app goes on following the account. The write is the app
// settings door's: the same mutation, audit row and serial bump.
//
// Only an owner's choice is written. checkNewAppAnalytics let a non-owner
// through only when the choice matched the account, so a difference seen
// here means the default moved in between; the app then follows the account,
// which is what the non-owner could have had anyway.
func (s *Server) applyNewAppAnalytics(ctx context.Context, acct *Account, app, addr, choice string, owner bool) error {
	if choice == "" || !owner || s.cfg.Releases == nil {
		return nil
	}
	res, err := telemetry.Resolve(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		return err
	}
	if res.Count == choice {
		return nil
	}
	if err := s.updateAppTelemetry(ctx, acct, app, "analytics-setting", func(st *telemetry.Settings) {
		mergeAnalytics(st, choice, "")
	}); err != nil {
		return err
	}
	s.audit(acct, app, addr, "analytics-setting", "set "+analyticsAudit(choice, "")+" for this app")
	s.bumpSerial(ctx)
	return nil
}

// newAppAnalyticsView is the Create an app form's analytics block: the
// account's default, which the checkbox starts from. nil hides the block
// (no bucket, or a default that could not be read), and the app then
// follows the account.
type newAppAnalyticsView struct {
	On bool
}

func (s *Server) newAppAnalytics(ctx context.Context, sqid string) *newAppAnalyticsView {
	if s.cfg.Releases == nil {
		return nil
	}
	def, err := s.accountAnalyticsDefault(ctx, sqid)
	if err != nil {
		log.Printf("console: new app form %s: read analytics default: %v", sqid, err)
		return nil
	}
	return &newAppAnalyticsView{On: def.Count == telemetry.CountEdge}
}

// startNewAccountAnalytics writes analytics on as a new account's own
// setting (plan item 3): new accounts count from the start, and an owner can
// turn it off in the account's Settings. Accounts that already exist have no
// such object written, so they keep the built-in default. A failure is
// returned: mintAccount runs this before the account's membership exists and
// fails the creation, so no account is left looking created with analytics
// silently off.
func (s *Server) startNewAccountAnalytics(ctx context.Context, sqid string) error {
	if s.cfg.Releases == nil {
		return nil
	}
	return telemetry.Update(ctx, s.cfg.Releases, telemetry.AccountKey(sqid), func(st *telemetry.Settings) {
		mergeAnalytics(st, telemetry.CountEdge, "")
	})
}
