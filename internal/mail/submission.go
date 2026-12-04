// The per-app switch to the submit transport (platform mail submission
// design, decisions 5 and 10; plan Task 6, gaps G3 and G4).
//
// While an app is switched, its instances send through the box-local
// mailer as the app sender, so no SMTP credential is delivered anywhere:
// the five <P>_SMTP_* variables leave the default bundle and every owned
// environment's bundle, each owned environment's IAM user is reaped, and
// the one non-secret variable the submit transport reads, the From address
// (<stem>_MAIL_FROM, G3), is delivered in their place. The app-level IAM
// user and key are kept for the overlap week, governed by pause, until
// ReapAppUserAfterSubmission (sweep.go) removes them on event evidence.
package mail

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

var (
	// ErrSubmissionOn refuses a walk that would mint or deliver an SMTP
	// credential (Rotate, EnableEnvironment) for a switched app.
	ErrSubmissionOn = errors.New("mail: submission is on for this app; switch it off first")
	// ErrPrefixNotSMTP refuses the switch for a declaration whose env prefix
	// cannot name the From variable rastrillo reads (G3 build note).
	ErrPrefixNotSMTP = errors.New("mail: the declared env prefix does not end in _SMTP, so the submit transport's From variable cannot be named; re-declare with a prefix ending in _SMTP")
	// ErrSubmissionOff is DeliverMailFromIn against an app that is not
	// switched: its owned environments get their own SMTP credential from
	// EnableEnvironment instead, and a From variable alone would leave them
	// with no transport.
	ErrSubmissionOff = errors.New("mail: submission is off for this app; its environments get their credential from EnableEnvironment")
)

// MailFromName is the From variable the submit transport reads for a
// declared env prefix. rastrillo reads <prefix>_MAIL_FROM where an app
// passes the prefix without its _SMTP (CARLOS for the default CARLOS_SMTP),
// so the name is the stem plus _MAIL_FROM: CARLOS_SMTP gives
// CARLOS_MAIL_FROM and DOCS_SMTP gives DOCS_MAIL_FROM, never
// CARLOS_SMTP_MAIL_FROM. A prefix that does not end in _SMTP, or is _SMTP
// alone, has no stem and is refused with ErrPrefixNotSMTP.
func MailFromName(prefix string) (string, error) {
	stem, ok := strings.CutSuffix(prefix, "_SMTP")
	if !ok || stem == "" {
		return "", ErrPrefixNotSMTP
	}
	return stem + "_MAIL_FROM", nil
}

// submission is the switch on the sender this record was read from. A
// record built from nothing has none.
func (r *Record) submission() *mailwire.Submission {
	if r == nil || r.from == nil {
		return nil
	}
	return r.from.Submission
}

// switched reports whether the record's app is switched to submission.
func (r *Record) switched() bool {
	sub := r.submission()
	return sub != nil && sub.On
}

// setSubmission writes the switch onto the sender the record carries, so
// the next Put writes it.
func (r *Record) setSubmission(sub *mailwire.Submission) {
	if r.from == nil {
		r.from = r.sender()
	}
	r.from.Submission = sub
}

// smtpEnvNames is the five delivered SMTP variable names, as a slice.
func smtpEnvNames(prefix string) []string {
	host, port, user, pass, from := EnvNames(prefix)
	return []string{host, port, user, pass, from}
}

// mailEnvNames is every variable mail delivers for a prefix: the five, and
// the From variable when the prefix can name one.
func mailEnvNames(prefix string) []string {
	names := smtpEnvNames(prefix)
	if mf, err := MailFromName(prefix); err == nil {
		names = append(names, mf)
	}
	return names
}

// bundleFor reads the default bundle (env == "") or an owned environment's.
// An environment's bundle that does not exist, or is not owned, is
// ErrEnvironmentNotOwned: this file writes only into owned environments,
// and a write into a missing one would mint a bundle.
func bundleFor(ctx context.Context, s release.Store, acct, app, env string) (*appconfig.Manifest, error) {
	if env == "" {
		return appconfig.Get(ctx, s, acct, app)
	}
	m, _, found, err := appconfig.GetEnvironment(ctx, s, acct, app, env)
	if err != nil {
		return nil, err
	}
	if !found || !m.Owned() {
		return nil, ErrEnvironmentNotOwned
	}
	return m, nil
}

// applyBundle writes sets and unsets into the default bundle (env == "")
// or an environment's.
func applyBundle(ctx context.Context, s release.Store, acct, app, env string, sets map[string]appconfig.Var, unsets []string) error {
	var err error
	if env == "" {
		_, err = appconfig.Apply(ctx, s, acct, app, sets, unsets)
	} else {
		_, err = appconfig.ApplyEnvironment(ctx, s, acct, app, env, sets, unsets)
	}
	return err
}

// writeMailFromIn makes one bundle a switched app's: it holds the From
// variable with the declared From, and none of the five. Idempotent: a
// bundle already in that state is not written.
func writeMailFromIn(ctx context.Context, s release.Store, acct, app, env, prefix, from string) error {
	mf, err := MailFromName(prefix)
	if err != nil {
		return err
	}
	if err := appconfig.ValidVarValue(from); err != nil {
		return fmt.Errorf("mail: From for %s is not EnvironmentFile-safe: %w", mf, err)
	}
	m, err := bundleFor(ctx, s, acct, app, env)
	if err != nil {
		return err
	}
	var unsets []string
	for _, k := range smtpEnvNames(prefix) {
		if _, ok := m.Vars[k]; ok {
			unsets = append(unsets, k)
		}
	}
	cur, ok := m.Vars[mf]
	if ok && cur.Kind == "env" && cur.Value == from && len(unsets) == 0 {
		return nil
	}
	sets := map[string]appconfig.Var{mf: {Kind: "env", Value: from}}
	if err := applyBundle(ctx, s, acct, app, env, sets, unsets); err != nil {
		return fmt.Errorf("mail: deliver %s to %s/%s%s: %w", mf, acct, app, envLabel(env), err)
	}
	return nil
}

// addMailFromIn puts the From variable into one bundle beside whatever is
// there, the five included: SwitchOn's first step, so a bundle holds the
// From before the switch says to use it. Idempotent.
func addMailFromIn(ctx context.Context, s release.Store, acct, app, env, prefix, from string) error {
	mf, err := MailFromName(prefix)
	if err != nil {
		return err
	}
	if err := appconfig.ValidVarValue(from); err != nil {
		return fmt.Errorf("mail: From for %s is not EnvironmentFile-safe: %w", mf, err)
	}
	m, err := bundleFor(ctx, s, acct, app, env)
	if err != nil {
		return err
	}
	if cur, ok := m.Vars[mf]; ok && cur.Kind == "env" && cur.Value == from {
		return nil
	}
	if err := applyBundle(ctx, s, acct, app, env, map[string]appconfig.Var{mf: {Kind: "env", Value: from}}, nil); err != nil {
		return fmt.Errorf("mail: deliver %s to %s/%s%s: %w", mf, acct, app, envLabel(env), err)
	}
	return nil
}

// removeMailFromIn takes the From variable out of one bundle. A bundle that
// does not exist, or does not hold it, is left alone.
func removeMailFromIn(ctx context.Context, s release.Store, acct, app, env, prefix string) error {
	mf, err := MailFromName(prefix)
	if err != nil {
		return nil // a prefix that names no From variable never had one delivered
	}
	var m *appconfig.Manifest
	if env == "" {
		m, err = appconfig.Get(ctx, s, acct, app)
	} else {
		var found bool
		m, _, found, err = appconfig.GetEnvironment(ctx, s, acct, app, env)
		if err == nil && !found {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if _, ok := m.Vars[mf]; !ok {
		return nil
	}
	if err := applyBundle(ctx, s, acct, app, env, nil, []string{mf}); err != nil {
		return fmt.Errorf("mail: remove %s from %s/%s%s: %w", mf, acct, app, envLabel(env), err)
	}
	return nil
}

func envLabel(env string) string {
	if env == "" {
		return ""
	}
	return " environment " + env
}

// ownedEnvironments is the sorted union of the caller's environment names
// and the record's per-environment credentials.
func ownedEnvironments(rec *Record, envs []string) ([]string, error) {
	set := map[string]bool{}
	for _, env := range envs {
		if !appconfig.ValidEnvironmentName(env) {
			return nil, fmt.Errorf("mail: invalid environment name %q", env)
		}
		set[env] = true
	}
	for _, env := range sortedEnvironments(rec) {
		set[env] = true
	}
	out := make([]string, 0, len(set))
	for env := range set {
		out = append(out, env)
	}
	sort.Strings(out)
	return out, nil
}

// SwitchOn switches an app to the submit transport (decision 10).
//
// It refuses an undeclared app (ErrNotDeclared), an app that was never
// enabled (ErrNotProvisioned), and a prefix that cannot name the From
// variable (ErrPrefixNotSMTP), all before writing anything.
//
// The order keeps a working channel in every bundle at every step (ruled
// by Paul, 2026-11-14, the one-working-channel family): first every bundle
// (the default and each owned environment's, envs with the record's
// environments) gets <stem>_MAIL_FROM beside the five, which a switch that
// is still off ignores; then the switch is recorded on the app sender,
// keeping the original At and By on a re-run; then each owned environment
// that has a mail user is reaped (its keys, user, caller index entry and
// the five, its From kept); and last the five leave every bundle. A
// failure part-way leaves either an app still off with SMTP, or a switched
// app with its From, and a re-run finishes the job. An environment in envs
// whose bundle is missing or not owned has nothing to deliver into and is
// skipped.
//
// The app-level user and key are kept (Provisioned is untouched): the
// overlap week, governed by pause, until ReapAppUserAfterSubmission.
func claimUnserializedSwitchOn(ctx context.Context, s release.Store, p Provisioner, acct, app string,
	envs []string, actor string, now time.Time) (*Record, error) {

	rec, etag, err := Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Declared == nil {
		return nil, ErrNotDeclared
	}
	if rec.Provisioned == nil && !rec.switched() {
		return nil, fmt.Errorf("mail: %s/%s: email is not enabled, so there is nothing to switch; enable it first: %w", acct, app, ErrNotProvisioned)
	}
	prefix, from := rec.Declared.EnvPrefix, rec.Declared.From
	if _, err := MailFromName(prefix); err != nil {
		return nil, err
	}
	owned, err := ownedEnvironments(rec, envs)
	if err != nil {
		return nil, err
	}
	// 1. The From into every bundle, the five left where they are.
	if err := addMailFromIn(ctx, s, acct, app, "", prefix, from); err != nil {
		return nil, err
	}
	for _, env := range owned {
		err := addMailFromIn(ctx, s, acct, app, env, prefix, from)
		if errors.Is(err, ErrEnvironmentNotOwned) {
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	// 2. The switch.
	if !rec.switched() {
		// The reap mark is history only while the user it records is still
		// gone. A switch-off re-mints the app-level user, so a new switch-on
		// that finds one starts a new overlap week, and that user must be
		// reaped in its turn (review P2-5): carrying the old mark would
		// make the reap skip it for ever.
		var reapedAt *time.Time
		if sub := rec.submission(); sub != nil && rec.Provisioned == nil {
			reapedAt = sub.AppUserReapedAt
		}
		rec.setSubmission(&mailwire.Submission{On: true, At: now, By: actor, AppUserReapedAt: reapedAt})
		if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
			return nil, err
		}
	}
	// 3. The environments' users, their From kept.
	for _, env := range sortedEnvironments(rec) {
		if _, err := claimUnserializedReapEnvironment(ctx, s, p, acct, app, env, true); err != nil {
			return nil, fmt.Errorf("mail: reap environment %s: %w", env, err)
		}
	}
	// 4. The five out of every bundle.
	if err := writeMailFromIn(ctx, s, acct, app, "", prefix, from); err != nil {
		return nil, err
	}
	for _, env := range owned {
		err := writeMailFromIn(ctx, s, acct, app, env, prefix, from)
		if errors.Is(err, ErrEnvironmentNotOwned) {
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	rec, _, err = Get(ctx, s, acct, app)
	return rec, err
}

// SwitchOff switches an app back to SMTP (decision 10, §7 item 6).
//
// The order keeps a working channel in every bundle at every step (ruled
// by Paul, 2026-11-14, P2-3): first the Enable walk delivers, although the
// switch is still on (re-creating the app-level user if it was reaped,
// minting, and putting the five into the default bundle), and
// EnableEnvironment does the same for each environment in envs (SwitchOn's
// reaps emptied the record's environments, so envs is the list of owned
// environments the caller knows). Only then is the switch recorded as off
// (At and By of this change; AppUserReapedAt is kept as history), and only
// after that does each bundle lose <stem>_MAIL_FROM. A walk that fails
// before the switch leaves the app on submission, still working, with
// some bundles holding the five as well, which a switched app's instances
// ignore. Environments the record still names but envs does not lose the
// From variable too.
//
// The switch reaches an instance when it restarts: until then one started
// with CARLOS_MAIL=submit keeps it, and the mailer refuses it with
// SUBMISSION_OFF, so the door asks every instance to restart.
//
// Idempotent: a re-run on an app already off re-runs the delivery, which
// is what finishes a switch-off that failed part-way.
func claimUnserializedSwitchOff(ctx context.Context, s release.Store, p Provisioner, seal appconfig.Sealer,
	d Deployment, acct, app string, envs []string, actor string, now time.Time) (*Record, error) {

	rec, _, err := Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Declared == nil {
		return nil, ErrNotDeclared
	}
	// Instance senders need the submit transport (instance senders decision
	// 1): switching off would strand them with no channel. Read-only, before
	// any write.
	if err := instanceSendersExist(ctx, s, acct, app); err != nil {
		return nil, err
	}
	prefix := rec.Declared.EnvPrefix
	owned, err := ownedEnvironments(rec, envs)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, env := range envs {
		want[env] = true
	}
	// 1. SMTP into every bundle, although the switch may still be on.
	if _, err := claimUnserializedEnable(ctx, s, p, seal, d, acct, app, now, true); err != nil {
		return nil, err
	}
	for _, env := range owned {
		if !want[env] {
			continue
		}
		if _, err := claimUnserializedEnableEnvironment(ctx, s, p, seal, d, acct, app, env, now, true); err != nil {
			return nil, fmt.Errorf("mail: environment %s: %w", env, err)
		}
	}
	// 2. The switch, last of the writes a working channel depends on.
	rec, etag, err := Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if rec.switched() {
		rec.setSubmission(&mailwire.Submission{On: false, At: now, By: actor, AppUserReapedAt: rec.submission().AppUserReapedAt})
		if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
			return nil, err
		}
	}
	// 3. The From out of every bundle.
	if err := removeMailFromIn(ctx, s, acct, app, "", prefix); err != nil {
		return nil, err
	}
	for _, env := range owned {
		if err := removeMailFromIn(ctx, s, acct, app, env, prefix); err != nil {
			return nil, err
		}
	}
	rec, _, err = Get(ctx, s, acct, app)
	return rec, err
}

// DeliverMailFromIn writes a switched app's From variable,
// <stem>_MAIL_FROM = the declared From, into one owned environment's
// bundle, and takes any of the five out of it. It is what an owned
// environment created while the switch is on receives in place of a
// credential (G3, plan round 1 P1-1): no IAM call and no caller index
// entry. Idempotent.
//
// An app that is not switched is refused with ErrSubmissionOff and nothing
// is written: its environments get their credential from EnableEnvironment,
// and a caller that reached here for one has raced a switch-off and should
// say so rather than leave the environment with a From and no transport.
// A missing or unowned environment is ErrEnvironmentNotOwned.
func claimUnserializedDeliverMailFromIn(ctx context.Context, s release.Store, acct, app, env string) error {
	if !appconfig.ValidEnvironmentName(env) {
		return fmt.Errorf("mail: invalid environment name %q", env)
	}
	rec, _, err := Get(ctx, s, acct, app)
	if err != nil {
		return err
	}
	if rec == nil || rec.Declared == nil {
		return ErrNotDeclared
	}
	if !rec.switched() {
		return ErrSubmissionOff
	}
	return writeMailFromIn(ctx, s, acct, app, env, rec.Declared.EnvPrefix, rec.Declared.From)
}

func SwitchOn(ctx context.Context, s release.Store, p Provisioner, acct, app string,
	envs []string, actor string, now time.Time) (*Record, error) {
	defer lockMailApp(acct, app)() // against instance sender creates (applock.go)
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedSwitchOn(ctx, s, p, acct, app, envs, actor, now)
	}
	var claimResult0 *Record
	claimErr := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}, Refresh: true}, func(ctx context.Context) error {
			if p != nil {
				p = claimMarkedProvisioner{raw: p}
			}
			var err error
			claimResult0, err = claimUnserializedSwitchOn(ctx, s, p, acct, app, envs, actor, now)
			return err
		})
	})
	return claimResult0, claimErr
}

func SwitchOff(ctx context.Context, s release.Store, p Provisioner, seal appconfig.Sealer,
	d Deployment, acct, app string, envs []string, actor string, now time.Time) (*Record, error) {
	defer lockMailApp(acct, app)() // against instance sender creates (applock.go)
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedSwitchOff(ctx, s, p, seal, d, acct, app, envs, actor, now)
	}
	var claimResult0 *Record
	claimErr := WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}, Refresh: true}, func(ctx context.Context) error {
			if p != nil {
				p = claimMarkedProvisioner{raw: p}
			}
			var err error
			claimResult0, err = claimUnserializedSwitchOff(ctx, s, p, seal, d, acct, app, envs, actor, now)
			return err
		})
	})
	return claimResult0, claimErr
}

func DeliverMailFromIn(ctx context.Context, s release.Store, acct, app, env string) error {
	if _, enabled := s.(ClaimMailStore); !enabled {
		return claimUnserializedDeliverMailFromIn(ctx, s, acct, app, env)
	}
	return WithClaimMailResource(ctx, s, func(ctx context.Context) error {
		return claimMailAdmitted(ctx, s, acct, claimMailPlan{Apps: []string{app}}, func(ctx context.Context) error {
			return claimUnserializedDeliverMailFromIn(ctx, s, acct, app, env)
		})
	})
}
