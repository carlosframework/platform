// The console's calls into the ownership-aware delivery walks (team-scoped
// credentials §3a, ruled by Paul 2026-10-27: enforce in one place). An
// owned environment receives its own mail credential (mail.EnableEnvironment)
// and its own relay identity (relayenv.go), minted for it alone, and loses
// both when it is released (mail.ReapEnvironment, the relay's withdrawal).
// Two deliveries are deliberately NOT made for an owned environment: the
// scan callback secret (CallbackSigner.DerivedKey has no environment input,
// so any value would be the app's own — scanning is per app store, and
// scanOwnedEnvironmentRefusal keeps it there) and CARLOS_MAIL_EVENTS_KEY
// (the app's events hook is one path on the owner's instances; apimail.go
// writes the default bundle only). Revoking the team service credential
// reaps nothing: it does not release the environment.
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/objstore"
)

// mintOwnedEnvironmentCredentials mints env's own platform credentials:
// the mail walk's, when the app's mail is provisioned, and the relay's,
// when the app's relay is enabled. Best-effort for an app that is not
// switched to email submission: a walk that fails is logged, and the
// app-level enable or the relay reconcile repairs it, so the door that
// brought the environment into being still answers for the write it made.
//
// For a switched app the From delivery is not best-effort (ruled by Paul,
// 2026-11-14, P2-4): its failure is returned as an *envFromError, which
// the door answers, so it never reports an environment ready that no
// instance could send from. The relay half stays best-effort.
func (s *Server) mintOwnedEnvironmentCredentials(ctx context.Context, acct *Account, app, env string) error {
	var fromErr error
	if err := s.mintOwnedEnvironmentMail(ctx, acct, app, env); err != nil {
		log.Printf("console: team environment %s/%s (%s): mail credential: %v", acct.Sqid, app, env, err)
		var fe *envFromError
		if errors.As(err, &fe) {
			fromErr = fe
		}
	}
	if err := s.relayEnvironmentHook(ctx, acct.Sqid, app); err != nil {
		log.Printf("console: team environment %s/%s (%s): relay identity: %v", acct.Sqid, app, env, err)
	}
	return fromErr
}

// envFromError is a switched app's From delivery that failed for a new or
// adopted environment (P2-4): the door that made the environment answers it.
type envFromError struct {
	acct, app, env string
	err            error
}

func (e *envFromError) Error() string {
	return fmt.Sprintf("deliver the email From to environment %s of %s/%s: %v", e.env, e.acct, e.app, e.err)
}

func (e *envFromError) Unwrap() error { return e.err }

// msg is the door's answer for it.
func (e *envFromError) msg() string {
	return fmt.Sprintf(submissionCopy.EnvironmentFromFailed, e.env, e.app, e.app)
}

// mintOwnedEnvironmentMail is the mail half: nothing when the app has no
// provisioned mail (a later `carlos email enable` mints every owned
// environment's then), and the walk when it has.
//
// The password is sealed to the app's own key (sealKeyFor); an app on a
// keyless fleet gets no credential and the error says why. It takes no
// lock: its callers hold the account lock (the config PUT for a team
// write, the email enable door, the environment adopt and fork doors).
func (s *Server) mintOwnedEnvironmentMail(ctx context.Context, acct *Account, app, env string) error {
	if s.cfg.Releases == nil || s.cfg.MailProvisioner == nil {
		return nil
	}
	sn, _, err := mail.GetSender(ctx, s.claimMailStore(), acct.Sqid, app, mail.SenderAppID)
	if err != nil {
		// Unread, the app may be switched: the door cannot tell, so it
		// answers this as a From not delivered, never "ready" (Fable
		// P2-A, ruled 2026-11-14).
		return &envFromError{acct: acct.Sqid, app: app, env: env, err: err}
	}
	// A switched app (platform mail submission, decision 10) is checked
	// explicitly, before Provisioned, which a switched app may or may not
	// still have: its environments get no IAM user and no key, only the
	// non-secret From variable the submit transport reads (gap G3, plan
	// round 1 P1-1). A bundle does not inherit from the default, so without
	// this a team environment created after the flip boots with no From.
	if mail.Switched(sn) {
		if err := mail.DeliverMailFromIn(ctx, s.claimMailStore(), acct.Sqid, app, env); err != nil {
			return &envFromError{acct: acct.Sqid, app: app, env: env, err: err}
		}
		return nil
	}
	if sn == nil || sn.Provisioned == nil {
		return nil
	}
	sealer, err := s.sealKeyFor(ctx, acct.Sqid, app)
	if err != nil {
		return fmt.Errorf("no key to seal the credential to, so none was delivered: %w", err)
	}
	_, err = mail.EnableEnvironment(ctx, s.claimMailStore(), s.cfg.MailProvisioner, sealer, s.cfg.MailDeployment, acct.Sqid, app, env, time.Now())
	return err
}

// mintOwnedEnvironmentsMail is the app-level enable's half (§3a): once
// the app's own credential is delivered, every owned environment gets its
// own. The first failure is returned, naming the environment, so the
// owner knows which one to repair with another enable.
func (s *Server) mintOwnedEnvironmentsMail(ctx context.Context, acct *Account, app string) error {
	owned, err := s.ownedEnvironmentNames(ctx, acct.Sqid, app)
	if err != nil {
		return err
	}
	for _, env := range owned {
		if err := s.mintOwnedEnvironmentMail(ctx, acct, app, env); err != nil {
			return fmt.Errorf("environment %s: %w", env, err)
		}
	}
	return nil
}

// reapOwnedEnvironmentCredentials revokes env's minted credentials on
// release (§3a): the mail walk deletes its keys and user and takes the
// five variables out of the bundle; the relay withdraws its identity on
// the hook's converge, which runs after the bundle's owner mark is cleared
// — so the caller clears the mark and then calls relayEnvironmentHook
// through mintOwnedEnvironmentCredentials' twin below. An error refuses
// the release.
func (s *Server) reapOwnedEnvironmentCredentials(ctx context.Context, acct *Account, app, env string) error {
	if s.cfg.Releases == nil || s.cfg.MailProvisioner == nil {
		return nil
	}
	if _, err := mail.ReapEnvironment(ctx, s.claimMailStore(), s.cfg.MailProvisioner, acct.Sqid, app, env); err != nil {
		return fmt.Errorf("mail: %w", err)
	}
	return nil
}

// withdrawOwnedEnvironmentRelay is the relay half of a release, run once
// the bundle's owner mark is cleared: the converge sees the environment
// is no longer owned and withdraws its identity.
func (s *Server) withdrawOwnedEnvironmentRelay(ctx context.Context, acct *Account, app, env string) {
	if err := s.relayEnvironmentHook(ctx, acct.Sqid, app); err != nil {
		log.Printf("console: team environment %s/%s (%s): withdraw relay identity: %v (the reconcile withdraws it)", acct.Sqid, app, env, err)
	}
}

// scanOwnedEnvironmentRefusal is the scanning enable path's refusal for a
// store bound to an owned environment (§3a): the callback secret is
// derived per (account, app, generation) with no environment input, so
// delivering one would hand the team the app's own. Today every scan door
// reads the APP store (objstore.Get, environment ""), which no scope can
// own, so this is reached only by a record that names an environment.
func (s *Server) scanOwnedEnvironmentRefusal(ctx context.Context, acct, app string, rec *objstore.Record) *doorRefusal {
	if rec == nil || rec.Environment == "" {
		return nil
	}
	m, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, acct, app, rec.Environment)
	if err != nil {
		return &doorRefusal{Status: http.StatusBadGateway, Msg: "could not read the store's environment — try again"}
	}
	if found && m.Owned() {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(
			"environment %s is owned by team scope %s, and object scanning cannot be enabled for its store: the scan callback secret is derived per app, so it would be the app's own, not the environment's", rec.Environment, m.OwnerScope)}
	}
	return nil
}
