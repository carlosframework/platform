package console

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

// The helpers in this file are the ordinary route writers' mutation guard.
// Each is called after the handler's own authentication, authorization and
// validation, and wraps exactly the write that follows them. With HostClaim
// off the raw deployment bucket implements no release.AppMutationRunner and
// the SQL store has no gate, so every helper runs its callback unchanged.

// appMutation runs one validated app write as an app mutation of acct/app on
// the installed deployment boundary. The callback must use the context it is
// handed: that context carries the permit every bucket, SQL and backend
// write below it is checked against. A caller that already holds a permitted
// context for the same app joins it rather than opening a second operation.
func (s *Server) appMutation(ctx context.Context, acct *Account, app, action string, fn func(context.Context) error) error {
	if ref := s.demoClaimMutationRefusal(ctx, acct.ID, app); ref != nil {
		return errors.New(ref.Msg)
	}
	return release.WithAppMutation(ctx, s.cfg.Releases, acct.Sqid, app, action, fn)
}

// updateAppTelemetry is telemetry.Update of the app's own settings object as
// one app mutation. The account-wide default (telemetry.AccountKey) names no
// app and stays a plain write.
func (s *Server) updateAppTelemetry(ctx context.Context, acct *Account, app, action string, fn func(*telemetry.Settings)) error {
	return s.updateAppTelemetryIf(ctx, acct, app, action, func(st *telemetry.Settings) error {
		fn(st)
		return nil
	})
}

// updateAppTelemetryIf is updateAppTelemetry with telemetry.UpdateIf: an
// error from fn writes nothing.
func (s *Server) updateAppTelemetryIf(ctx context.Context, acct *Account, app, action string, fn func(*telemetry.Settings) error) error {
	return s.appMutation(ctx, acct, app, action, func(ctx context.Context) error {
		return telemetry.UpdateIf(ctx, s.cfg.Releases, telemetry.AppKey(acct.Sqid, app), fn)
	})
}

// errSettingAppGone is appSettingWrite's refusal: the app the request was
// admitted for is gone, or its name now belongs to another app lifetime.
var errSettingAppGone = errors.New("console: the app is gone or replaced since this request was admitted")

// appSettingWrite is updateAppTelemetry for the protection and analytics
// switches (Astra final review, Important 4). It takes the app lock that
// unpublish, unlink and every lifecycle transition take, and writes only if
// the app is still the one the request was admitted for: the same lifetime
// and the same link. So a switch admitted just before an unpublish either
// lands before the removal (which then deletes its telemetry.json with the
// app's other objects) or finds the app gone and writes nothing: no setting
// outlives its app, strands the name (a republish refuses an occupied
// prefix) or lands on a replacement app of the same name. The caller has
// resolved the app (accountApp); a gone app is errSettingAppGone. It is
// appSettingMutation with telemetry.Update as the write.
func (s *Server) appSettingWrite(ctx context.Context, acct *Account, app, action string, fn func(*telemetry.Settings)) error {
	return s.appSettingMutation(ctx, acct, app, action, func(ctx context.Context) error {
		return telemetry.Update(ctx, s.cfg.Releases, telemetry.AppKey(acct.Sqid, app), fn)
	})
}

// appAdmission is the app's lifetime and link as a request found them when
// it was admitted (admitApp, or the gate's admitAppIdentity).
type appAdmission struct{ life, link string }

// appAdmissionKey carries the *appAdmission a request asks its gate to fill.
type appAdmissionKey struct{}

// withAppAdmission is r asking its gate (apiAccountAppSaying, or accountApp
// for a browser's) to admit the
// app by its identity and store it in dst, for appSettingMutationAs: the
// edge-rules PUT (#1689) takes it in the read that admits the app, before
// its body is read, so an app replaced after the gate, or while the body
// arrives, is not the one it writes to (Astra R2 P1-4, R3 P1-6).
func withAppAdmission(r *http.Request, dst *appAdmission) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), appAdmissionKey{}, dst))
}

// admitApp takes the app's identity for appSettingMutationAs, for a write
// whose gate did not (appSettingMutation). A gone app is errSettingAppGone.
func (s *Server) admitApp(acct *Account, app string) (appAdmission, error) {
	life, link, live, err := s.store.appIdentity(acct.ID, app)
	if err != nil {
		return appAdmission{}, err
	}
	if !live {
		return appAdmission{}, errSettingAppGone
	}
	return appAdmission{life: life, link: link}, nil
}

// appSettingMutation is appSettingWrite for any one write of an app's own
// setting object, admitting the app now (admitApp, then
// appSettingMutationAs).
func (s *Server) appSettingMutation(ctx context.Context, acct *Account, app, action string, fn func(context.Context) error) error {
	adm, err := s.admitApp(acct, app)
	if err != nil {
		return err
	}
	return s.appSettingMutationAs(ctx, acct, app, adm, action, fn)
}

// appSettingMutationAs runs fn as the app mutation (appMutation), under the
// app lock, only while the app is still the lifetime and link adm took at
// admission (the edge rules' compare-and-swap PUT, #1689, admits before it
// reads its body). A gone or replaced app is errSettingAppGone and fn does
// not run.
func (s *Server) appSettingMutationAs(ctx context.Context, acct *Account, app string, adm appAdmission, action string, fn func(context.Context) error) error {
	if s.appSettingHook != nil {
		s.appSettingHook(acct.Sqid, app)
	}
	// LOCK ORDER (applocks.go): the app lock, then the app mutation, as
	// unpublish takes them.
	defer s.lockApp(acct.Sqid, app)()
	nowLife, nowLink, live, err := s.store.appIdentity(acct.ID, app)
	if err != nil {
		return err
	}
	if !live || nowLife != adm.life || nowLink != adm.link {
		return errSettingAppGone
	}
	return s.appMutation(ctx, acct, app, action, fn)
}

// ConfirmChangeContext is ConfirmChange as a write of the change's own app.
// The caller has already proved the change belongs to accountID/app
// (pendingScoped); the armed gate refuses the write if it does not.
func (s *Store) ConfirmChangeContext(ctx context.Context, accountID int64, app, id, address string, now time.Time) (pc *PendingChange, met bool, err error) {
	err = s.withAutoAppSQL(ctx, accountID, app, "sql.ConfirmChange", func(v *Store) error {
		pc, met, err = v.ConfirmChange(id, address, now)
		return err
	})
	return pc, met, err
}

// MarkExecutedContext is MarkExecuted as a write of the change's own app.
func (s *Store) MarkExecutedContext(ctx context.Context, accountID int64, app, id string, now time.Time) error {
	return s.withAutoAppSQL(ctx, accountID, app, "sql.MarkExecuted", func(v *Store) error {
		return v.MarkExecuted(id, now)
	})
}

// DeleteChangeContext is DeleteChange as a write of the change's own app.
func (s *Store) DeleteChangeContext(ctx context.Context, accountID int64, app, id string) error {
	return s.withAutoAppSQL(ctx, accountID, app, "sql.DeleteChange", func(v *Store) error {
		return v.DeleteChange(id)
	})
}

// serviceCredentialWrite runs one rotate or revoke of the account's service
// credential h. A credential scoped to an app is a row of that app and is
// written as its app mutation; an account-wide credential (empty app) names
// no app and is written directly, as the gate allows for cli_tokens rows with
// an empty app column.
// The scope is read from the credential before the write. A stale or failed
// read can only pick the wrong scope, and the armed gate then refuses the
// write rather than letting it land. Ungated, fn runs on the store as before
// and nothing extra is read.
func (s *Server) serviceCredentialWrite(ctx context.Context, acct *Account, h serviceHandle, action string, fn func(*Store) error) error {
	if s.store.gate == nil {
		return fn(s.store)
	}
	rows, err := s.store.ServicePrincipals(acct.ID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if (h.name != "" && row.Name == h.name) || (h.id != "" && row.ID == h.id) {
			return s.store.withAutoAppSQL(ctx, acct.ID, row.App, action, fn)
		}
	}
	return fn(s.store)
}
