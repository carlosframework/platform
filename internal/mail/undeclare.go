// Undeclare: the way back out of email for an app that stays (#1895). The
// env prefix is locked while a credential is delivered under it, and until
// this walk the only way to choose another was to delete the app.
//
// It goes ONE WAY. It never carries a credential to new names, so there is
// no step at which a bundle could hold two transports or the wrong one: the
// variables come out, then the principals go, then the record stops naming
// them. A failure part-way leaves less email than before, never more, with
// the declaration still on the record, so the prefix stays locked and the
// same command finishes the job (or Enable repairs the app).
//
// It needs no other walk to stand still beyond the lock its door holds.
// Every walk that delivers a credential seals it first, and every door that
// seals holds the account lock from the key choice through the delivery
// (fleet secrets key spec §5.2.1), so the door takes the account lock and
// no mint can land between two steps here. The walks outside that lock (the
// limiter's pause, RotateFinish, CreateStandalone) deliver nothing, and
// meet the record's etag.
package mail

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// ErrUserUnderOldName refuses an undeclare when the record names a user that
// is not the one the app's name computes to: it was made before the app was
// renamed. Once the record stopped naming it nothing could find it again, so
// a failure to free that name would shut the next app called that out of
// email for good.
var ErrUserUnderOldName = errors.New("mail: the recorded user is under a name this app no longer has")

// StandaloneExistError refuses an undeclare while the app sender still has
// standalone credentials. Each is its own IAM user that would go on sending
// for an app that says it has no email.
type StandaloneExistError struct{ Names []string }

func (e *StandaloneExistError) Error() string {
	return "mail: standalone credentials still exist: " + strings.Join(e.Names, ", ")
}

// claimUnserializedUndeclare removes an app's email: every variable mail
// delivered, from the default bundle and every owned environment's (envs,
// with the record's environments); every IAM user those variables named;
// and the record's Declared, Provisioned and Environments blocks.
//
// Kept, on purpose: the sending domains, which RemoveDomain releases; the
// operator's grant; and the pause. A pause is a brake on the app, and one
// that undeclaring and enabling again would shake off is no brake, so it
// moves to the sender's own Pause field, where Enable reads it and mints
// the next key inactive.
//
// Refused before anything is written: an app with no declaration
// (ErrNotDeclared), one switched to submission (ErrSubmissionOn), one with
// instance senders or in per-instance mode, one with standalone credentials
// (StandaloneExistError), one whose recorded user is under an old name
// (ErrUserUnderOldName), and one whose recorded user is another app's
// (ErrCallerClaimed).
//
// It returns the variable names it removed.
func claimUnserializedUndeclare(ctx context.Context, s release.Store, p Provisioner, acct, app string, envs []string) ([]string, error) {
	// The console's own sender is the console's, not its app's (Teardown).
	if isConsoleMail(acct, app) {
		return nil, ErrConsoleMailReserved
	}
	rec, etag, err := Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Declared == nil {
		return nil, ErrNotDeclared
	}
	if rec.switched() {
		return nil, ErrSubmissionOn
	}
	if err := instanceSendersExist(ctx, s, acct, app); err != nil {
		return nil, err
	}
	if rec.from.PerInstance {
		return nil, ErrPerInstance
	}
	if len(rec.Standalone) > 0 {
		e := &StandaloneExistError{}
		for _, sa := range rec.Standalone {
			e.Names = append(e.Names, sa.Name)
		}
		return nil, e
	}
	owned, err := ownedEnvironments(rec, envs)
	if err != nil {
		return nil, err
	}
	users, err := undeclareUsers(ctx, s, acct, app, rec, owned)
	if err != nil {
		return nil, err
	}

	// 1. The variables, out of every bundle, before any key they name.
	var removed []string
	for _, env := range append([]string{""}, owned...) {
		names, err := unsetSMTPEnvIn(ctx, s, acct, app, env, rec.Declared.EnvPrefix, false)
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			if !slices.Contains(removed, n) {
				removed = append(removed, n)
			}
		}
	}

	// 2. The users, their caller index entries kept.
	for _, user := range users {
		if err := p.DeleteUser(ctx, user); err != nil {
			return nil, fmt.Errorf("mail: delete user %s: %w", user, err)
		}
	}

	// 3. The record, so everything above is found again by a re-run.
	rec.from.Pause = rec.EffectivePause()
	rec.Declared, rec.Provisioned, rec.Environments = nil, nil, nil
	if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
		return nil, err
	}

	// 4. The names, only now that no record of this app's would delete them
	// again: freed any earlier, another app could take one and a re-run
	// would delete that app's user. Every one is a name this app computes to
	// now, so an entry left behind says only that the app holds its own name,
	// and the next enable and undeclare free it: a failure here is logged,
	// not returned.
	for _, user := range users {
		if err := DeleteCallerIndex(ctx, s, user, acct, app, SenderAppID); err != nil {
			log.Printf("mail: %s/%s: undeclared, but the caller index of %s stays: %v", acct, app, user, err)
		}
	}
	return removed, nil
}

// undeclareUsers is every IAM user that can hold a credential Enable or
// EnableEnvironment delivered for this app, read before anything is
// written: the ones the record names, and the ones the app's own name and
// its environments' compute to when the caller index says they are this
// app's. The second kind is what a walk leaves when it fails between
// delivering and recording. Every environment is asked about, not only the
// owned ones: one released before ReapEnvironment looked for such a user
// may have left it behind.
//
// A name proves nothing on its own (an app that changed its name keeps its
// user under the old one, which a new app then computes to), so the index
// decides. A recorded user under such an old name is refused
// (ErrUserUnderOldName). So is one the index gives to another app
// (ErrCallerClaimed): deleting it would stop that app's mail, and skipping
// it would leave a key this app was delivered. One with no entry predates
// the index, and nobody can have taken the name without making one.
func undeclareUsers(ctx context.Context, s release.Store, acct, app string, rec *Record, owned []string) ([]string, error) {
	var users []string
	add := func(user string) {
		if user != "" && !slices.Contains(users, user) {
			users = append(users, user)
		}
	}
	var recorded [][2]string // the user, and the name it computes to now
	if rec.Provisioned != nil {
		recorded = append(recorded, [2]string{rec.Provisioned.IAMUser, UserName(acct, app)})
	}
	for _, env := range sortedEnvironments(rec) {
		recorded = append(recorded, [2]string{rec.Environments[env].IAMUser, EnvironmentUserName(acct, app, env)})
	}
	for _, r := range recorded {
		user := r[0]
		if user == "" {
			continue
		}
		if user != r[1] {
			return nil, fmt.Errorf("mail: %s/%s: user %s: %w", acct, app, user, ErrUserUnderOldName)
		}
		idx, err := GetCallerIndex(ctx, s, user)
		if err != nil {
			return nil, err
		}
		if idx != nil && (idx.Account != acct || idx.App != app || idx.Sender != SenderAppID) {
			return nil, fmt.Errorf("mail: %s/%s: user %s: %w", acct, app, user, ErrCallerClaimed)
		}
		add(user)
	}
	all, err := appconfig.ListEnvironments(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	computed := []string{UserName(acct, app)}
	for _, env := range append(all, owned...) {
		computed = append(computed, EnvironmentUserName(acct, app, env))
	}
	for _, user := range computed {
		ours, err := callerIsApp(ctx, s, user, acct, app)
		if err != nil {
			return nil, err
		}
		if ours {
			add(user)
		}
	}
	return users, nil
}

// callerIsApp reports whether the caller index gives user to this app's app
// sender.
func callerIsApp(ctx context.Context, s release.Store, user, acct, app string) (bool, error) {
	idx, err := GetCallerIndex(ctx, s, user)
	if err != nil || idx == nil {
		return false, err
	}
	return idx.Account == acct && idx.App == app && idx.Sender == SenderAppID, nil
}

// Undeclare is claimUnserializedUndeclare under the app's mail lock and the
// claim gate. The caller holds the account lock (the file comment says why).
func Undeclare(ctx context.Context, s release.Store, p Provisioner, acct, app string, envs []string) ([]string, error) {
	defer lockMailApp(acct, app)() // against instance sender creates (applock.go)
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedUndeclare(ctx, s, p, acct, app, envs)
	}
	var claimResult0 []string
	claimErr := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}, Refresh: true}, func(ctx context.Context) error {
			if p != nil {
				p = claimMarkedProvisioner{raw: p}
			}
			var err error
			claimResult0, err = claimUnserializedUndeclare(ctx, s, p, acct, app, envs)
			return err
		})
	})
	return claimResult0, claimErr
}
