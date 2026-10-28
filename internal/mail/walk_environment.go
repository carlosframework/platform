// Per-environment credentials (team-scoped credentials §3a, ruled by Paul
// 2026-10-27: "enforce in one place — mint per-team credentials"). An
// OWNED environment renders standalone, so nothing the app's default bundle
// holds reaches it; what it receives instead is its OWN SES SMTP credential:
// a distinct IAM user per (app, owned environment) under the same policy as
// the app's (the app's granted domains), its own access key, delivered into
// that environment's bundle alone. The invariant: a var rendered into a
// team-controlled process is either one the team placed there itself, or a
// platform value minted for that environment alone; never a value shared
// with the owner's instances.
//
// The app's Enable owns the policy and the domains; these walks run only
// once the app is provisioned, and they never write the default bundle.
package mail

import (
	"context"
	"crypto/ecdh"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// ErrEnvironmentNotOwned is EnableEnvironment against an environment that
// is not owned: an unowned environment inherits the app's own credential
// through the default bundle, and minting it a second one would be a
// second key with the app's reach for nothing.
var ErrEnvironmentNotOwned = errors.New("mail: environment is not owned by a team scope")

// EnableEnvironment mints env's own credential and delivers it into env's
// bundle. Idempotent the way Enable is: a healthy delivered environment
// (its record names a key and the five variables carry it) is a no-op,
// and anything less reaps and re-mints.
func claimUnserializedEnableEnvironment(ctx context.Context, s release.Store, p Provisioner, sealPub *ecdh.PublicKey,
	d Deployment, acct, app, env string, now time.Time) (*Record, error) {

	if !appconfig.ValidEnvironmentName(env) {
		return nil, fmt.Errorf("mail: invalid environment name %q", env)
	}
	rec, etag, err := Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Declared == nil {
		return nil, ErrNotDeclared
	}
	if rec.Provisioned == nil {
		return nil, ErrNotProvisioned
	}
	m, _, found, err := appconfig.GetEnvironment(ctx, s, acct, app, env)
	if err != nil {
		return nil, err
	}
	if !found || !m.Owned() {
		return nil, ErrEnvironmentNotOwned
	}
	domains, err := grantedDomains(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if len(domains) == 0 {
		return nil, ErrNoDomains
	}
	var arns, configSets, names []string
	for _, dom := range domains {
		arns = append(arns, dom.VerifiedARNs()...)
		configSets = append(configSets, dom.VerifiedConfigSetARNs()...)
		names = append(names, dom.Domain)
	}
	// The same policy as the app's, rewritten on every call (Enable's C2
	// rule), under the environment's own principal.
	user := EnvironmentUserName(acct, app, env)
	arn, err := p.EnsureUser(ctx, user, UserPath, arns, configSets, names)
	if err != nil {
		return nil, fmt.Errorf("mail: ensure user %s: %w", user, err)
	}
	if err := PutCallerIndex(ctx, s, user, acct, app, SenderAppID, now); err != nil {
		return nil, fmt.Errorf("mail: index caller %s: %w", user, err)
	}
	if rec.Environments == nil {
		rec.Environments = map[string]*Provisioned{}
	}
	cur := rec.Environments[env]
	if cur != nil {
		missing, err := EnvDeliveredIn(ctx, s, acct, app, env, rec.Declared.EnvPrefix, cur.KeyID, rec.Declared.From)
		if err != nil {
			return nil, err
		}
		if len(missing) == 0 && cur.IAMUser == user {
			return rec, nil
		}
	}
	// The pause state follows the app's: a paused app's environments are
	// paused with it (SetSenderPaused), so a fresh mint under a paused app
	// starts inactive.
	active, prev := rec.Provisioned.Active, ""
	if cur != nil {
		prev, active = cur.PrevKeyID, cur.Active
	}
	var keep []string
	if prev != "" {
		keep = append(keep, prev)
	}
	if err := p.ReapKeys(ctx, user, keep); err != nil {
		return nil, fmt.Errorf("mail: reap keys for %s: %w", user, err)
	}
	keyID, secret, err := p.MintKey(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("mail: mint key for %s: %w", user, err)
	}
	if err := enforceKeyActive(ctx, p, user, keyID, active); err != nil {
		return nil, err
	}
	if err := writeSMTPEnvIn(ctx, s, sealPub, acct, app, env, rec.Declared.EnvPrefix,
		d.Region, keyID, secret, rec.Declared.From); err != nil {
		return nil, err
	}
	rec.Environments[env] = &Provisioned{IAMUser: user, UserARN: arn, KeyID: keyID, PrevKeyID: prev, Active: active, At: now}
	if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
		return nil, err
	}
	return rec, nil
}

// ReapEnvironment revokes env's credential (team-scoped credentials §3a,
// revocation): every key of its user is deleted, then the user, the
// caller index entry goes, the five variables are taken out of env's
// bundle, and the record drops the entry. Idempotent: an environment the
// record does not name is nothing to reap, and a bundle that no longer
// exists or holds none of the five is left alone.
func claimUnserializedReapEnvironment(ctx context.Context, s release.Store, p Provisioner, acct, app, env string) (*Record, error) {
	if !appconfig.ValidEnvironmentName(env) {
		return nil, fmt.Errorf("mail: invalid environment name %q", env)
	}
	rec, etag, err := Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, nil
	}
	ep := rec.Environments[env]
	if ep == nil {
		return rec, nil
	}
	if err := p.ReapKeys(ctx, ep.IAMUser, nil); err != nil {
		return nil, fmt.Errorf("mail: reap keys for %s: %w", ep.IAMUser, err)
	}
	if err := p.DeleteUser(ctx, ep.IAMUser); err != nil {
		return nil, fmt.Errorf("mail: delete user %s: %w", ep.IAMUser, err)
	}
	if err := DeleteCallerIndex(ctx, s, ep.IAMUser, acct, app, SenderAppID); err != nil {
		return nil, err
	}
	if rec.Declared != nil {
		if err := unsetSMTPEnvIn(ctx, s, acct, app, env, rec.Declared.EnvPrefix); err != nil {
			return nil, err
		}
	}
	delete(rec.Environments, env)
	if len(rec.Environments) == 0 {
		rec.Environments = nil
	}
	if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
		return nil, err
	}
	return rec, nil
}

// unsetSMTPEnvIn removes the five delivered variables from env's bundle.
// It reads first: an unset-only apply against a bundle that does not
// exist is refused by appconfig (it would mint an empty bundle), and a
// bundle that holds none of the five has nothing of ours to remove.
func unsetSMTPEnvIn(ctx context.Context, s release.Store, acct, app, env, prefix string) error {
	m, _, found, err := appconfig.GetEnvironment(ctx, s, acct, app, env)
	if err != nil || !found {
		return err
	}
	host, port, user, pass, from := EnvNames(prefix)
	var unsets []string
	for _, k := range []string{host, port, user, pass, from} {
		if _, ok := m.Vars[k]; ok {
			unsets = append(unsets, k)
		}
	}
	if len(unsets) == 0 {
		return nil
	}
	if _, err := appconfig.ApplyEnvironment(ctx, s, acct, app, env, nil, unsets); err != nil {
		return fmt.Errorf("mail: remove smtp config from %s/%s environment %s: %w", acct, app, env, err)
	}
	return nil
}

func EnableEnvironment(ctx context.Context, s release.Store, p Provisioner, sealPub *ecdh.PublicKey,
	d Deployment, acct, app, env string, now time.Time) (*Record, error) {
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedEnableEnvironment(ctx, s, p, sealPub, d, acct, app, env, now)
	}
	var claimResult0 *Record
	claimErr := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}, Refresh: true}, func(ctx context.Context) error {
			if p != nil {
				p = claimMarkedProvisioner{raw: p}
			}
			var err error
			claimResult0, err = claimUnserializedEnableEnvironment(ctx, s, p, sealPub, d, acct, app, env, now)
			return err
		})
	})
	return claimResult0, claimErr
}

func ReapEnvironment(ctx context.Context, s release.Store, p Provisioner, acct, app, env string) (*Record, error) {
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedReapEnvironment(ctx, s, p, acct, app, env)
	}
	var claimResult0 *Record
	claimErr := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}, Refresh: true}, func(ctx context.Context) error {
			if p != nil {
				p = claimMarkedProvisioner{raw: p}
			}
			var err error
			claimResult0, err = claimUnserializedReapEnvironment(ctx, s, p, acct, app, env)
			return err
		})
	})
	return claimResult0, claimErr
}
