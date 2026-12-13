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
//
// delivering is SwitchOff's "deliver although switched" path (P2-3, ruled
// 2026-11-14), as for claimUnserializedEnable: the environment gets its own
// credential while the switch is still on. Every other caller passes false.
func claimUnserializedEnableEnvironment(ctx context.Context, s release.Store, p Provisioner, seal appconfig.Sealer,
	d Deployment, acct, app, env string, now time.Time, delivering bool) (*Record, error) {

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
	// A switched app's environments get no credential (decision 10); an
	// owned environment receives the From variable through
	// DeliverMailFromIn instead.
	if rec.switched() && !delivering {
		return nil, ErrSubmissionOn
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
			// The bundle holds the recorded key: skip the mint only if IAM
			// still holds that key, in the state the record says (ruled by
			// Paul, 2026-11-14: switch-off checks keys).
			live, err := deliveredKeyLive(ctx, p, user, cur.KeyID, !cur.Active)
			if err != nil {
				return nil, err
			}
			if live {
				return rec, nil
			}
		}
	}
	// The pause state follows the app's: a paused app's environments are
	// paused with it (SetSenderPaused), so a fresh mint under a paused app
	// starts inactive. The app's pause is read through EffectivePause
	// (decision 8), never Provisioned.Active directly.
	active, prev := rec.EffectivePause() == nil, ""
	if cur != nil {
		prev, active = cur.PrevKeyID, cur.Active
	}
	// Replace first (ruled by Paul, 2026-11-14), as Enable: the key the
	// environment's bundle still names is kept until its replacement is
	// delivered and recorded, then deleted.
	named, err := deliveredKeyIn(ctx, s, acct, app, env, rec.Declared.EnvPrefix)
	if err != nil {
		return nil, err
	}
	if err := p.ReapKeys(ctx, user, keepBeforeMint(prev, named)); err != nil {
		return nil, fmt.Errorf("mail: reap keys for %s: %w", user, err)
	}
	keyID, secret, err := p.MintKey(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("mail: mint key for %s: %w", user, err)
	}
	if err := enforceKeyActive(ctx, p, user, keyID, active); err != nil {
		return nil, err
	}
	if err := writeSMTPEnvIn(ctx, s, seal, acct, app, env, rec.Declared.EnvPrefix,
		d.Region, keyID, secret, rec.Declared.From); err != nil {
		return nil, err
	}
	rec.Environments[env] = &Provisioned{IAMUser: user, UserARN: arn, KeyID: keyID, PrevKeyID: prev, Active: active, At: now}
	if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
		return nil, err
	}
	if err := retireReplacedKey(ctx, p, user, named, prev, keyID); err != nil {
		return nil, err
	}
	return rec, nil
}

// ReapEnvironment revokes env's credential (team-scoped credentials §3a,
// revocation): every key of its user is deleted, then the user, the
// caller index entry goes, the five variables and the submit transport's
// From variable (<stem>_MAIL_FROM, platform mail submission G3) are taken
// out of env's bundle, and the record drops the entry. The variables are
// taken out even when the record names no user for env, because a
// switched app's environments hold the From variable and no user.
// Idempotent: an environment the record does not name is reaped by the user
// the caller index says is this app's, if any, and a bundle that no longer exists or holds none of the six is
// left alone.
//
// keepFrom is SwitchOn's: the environment's From variable stays, so the
// bundle of a switched app never goes without one (P2-3, ruled 2026-11-14).
// Every other caller passes false and the From goes with the five.
func claimUnserializedReapEnvironment(ctx context.Context, s release.Store, p Provisioner, acct, app, env string, keepFrom bool) (*Record, error) {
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
		if rec.Declared != nil {
			if _, err := unsetSMTPEnvIn(ctx, s, acct, app, env, rec.Declared.EnvPrefix, keepFrom); err != nil {
				return nil, err
			}
		}
		// EnableEnvironment delivers before it records, so a failure between
		// the two leaves a live user this record does not name. The caller
		// index does, and after the release nothing would look for it.
		user := EnvironmentUserName(acct, app, env)
		ours, err := callerIsApp(ctx, s, user, acct, app)
		if err != nil || !ours {
			return rec, err
		}
		if err := p.DeleteUser(ctx, user); err != nil {
			return nil, fmt.Errorf("mail: delete user %s: %w", user, err)
		}
		return rec, DeleteCallerIndex(ctx, s, user, acct, app, SenderAppID)
	}
	// The variables come out of the bundle first, and only then do the
	// keys and the user go (ruled by Paul, 2026-11-14: switch-on removes
	// SMTP settings before deleting the user). A failure part-way then
	// leaves either a bundle still naming a live key, or one naming none
	// beside a user the record still holds, which a re-run deletes; never
	// a bundle naming a dead key. The other order left a switched app's
	// environment holding its From beside the five of a deleted user, and
	// an instance started while the agent could not read the switch took
	// SMTP from them and had no working channel (Astra, census review of
	// 76f4f582c).
	if rec.Declared != nil {
		if _, err := unsetSMTPEnvIn(ctx, s, acct, app, env, rec.Declared.EnvPrefix, keepFrom); err != nil {
			return nil, err
		}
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
	delete(rec.Environments, env)
	if len(rec.Environments) == 0 {
		rec.Environments = nil
	}
	if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
		return nil, err
	}
	return rec, nil
}

// unsetSMTPEnvIn removes every variable mail delivers from env's bundle:
// the five, and the From variable when the prefix names one, unless
// keepFrom. It reads
// first: an unset-only apply against a bundle that does not exist is
// refused by appconfig (it would mint an empty bundle), and a bundle that
// holds none of them has nothing of ours to remove. It returns the names the
// write removed. env "" is the default bundle.
func unsetSMTPEnvIn(ctx context.Context, s release.Store, acct, app, env, prefix string, keepFrom bool) ([]string, error) {
	var (
		m     *appconfig.Manifest
		found = true
		err   error
	)
	if env == "" {
		m, err = appconfig.Get(ctx, s, acct, app)
	} else {
		m, _, found, err = appconfig.GetEnvironment(ctx, s, acct, app, env)
	}
	if err != nil || !found {
		return nil, err
	}
	var unsets []string
	names := mailEnvNames(prefix)
	if keepFrom {
		names = smtpEnvNames(prefix)
	}
	for _, k := range names {
		if _, ok := m.Vars[k]; ok {
			unsets = append(unsets, k)
		}
	}
	if len(unsets) == 0 {
		return nil, nil
	}
	removed, err := applyBundle(ctx, s, acct, app, env, nil, unsets)
	if err != nil {
		return nil, fmt.Errorf("mail: remove smtp config from %s/%s%s: %w", acct, app, envLabel(env), err)
	}
	return removed, nil
}

func EnableEnvironment(ctx context.Context, s release.Store, p Provisioner, seal appconfig.Sealer,
	d Deployment, acct, app, env string, now time.Time) (*Record, error) {
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedEnableEnvironment(ctx, s, p, seal, d, acct, app, env, now, false)
	}
	var claimResult0 *Record
	claimErr := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}, Refresh: true}, func(ctx context.Context) error {
			if p != nil {
				p = claimMarkedProvisioner{raw: p}
			}
			var err error
			claimResult0, err = claimUnserializedEnableEnvironment(ctx, s, p, seal, d, acct, app, env, now, false)
			return err
		})
	})
	return claimResult0, claimErr
}

func ReapEnvironment(ctx context.Context, s release.Store, p Provisioner, acct, app, env string) (*Record, error) {
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedReapEnvironment(ctx, s, p, acct, app, env, false)
	}
	var claimResult0 *Record
	claimErr := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}, Refresh: true}, func(ctx context.Context) error {
			if p != nil {
				p = claimMarkedProvisioner{raw: p}
			}
			var err error
			claimResult0, err = claimUnserializedReapEnvironment(ctx, s, p, acct, app, env, false)
			return err
		})
	})
	return claimResult0, claimErr
}
