package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/appconfig"
)

// Core helpers for a first deploy (#493). They hold the safety rules; the
// caller in deploy.go decides when to use them. User-facing text lives in
// deploy_first_copy.go.

// Typed refusals, so callers and tests match on the kind of refusal and not
// on text that is still pending review.
var (
	errDeployAppExists        = errors.New("deploy: app exists")
	errDeployAppListFailed    = errors.New("deploy: app list failed")
	errDeployChannelRequired  = errors.New("deploy: channel required")
	errDeployDomainMissing    = errors.New("deploy: no instance domain")
	errDeployEnvHostMissing   = errors.New("deploy: watched host has no record")
	errDeployEnvMixed         = errors.New("deploy: mixed environments")
	errDeployEnvNoWatchedHost = errors.New("deploy: no watched hosts")
)

// deployRefusal carries a kind and the (reviewed) text. Error() returns the
// text; Is matches the kind.
type deployRefusal struct {
	kind  error
	text  string
	cause error
}

func (r *deployRefusal) Error() string        { return r.text }
func (r *deployRefusal) Unwrap() error        { return r.cause }
func (r *deployRefusal) Is(target error) bool { return target == r.kind }

func refuseDeploy(kind error, tmpl string, kv ...string) error {
	return &deployRefusal{kind: kind, text: fillDeployCopy(tmpl, kv...)}
}

// fillDeployCopy replaces {name} placeholders. kv is name, value pairs. It is
// deliberately not a printf wrapper: the templates are empty until reviewed.
func fillDeployCopy(tmpl string, kv ...string) string {
	args := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		args = append(args, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(args...).Replace(tmpl)
}

// acctMatches reports whether the membership entry is the account a names.
func acctMatches(e apiAccountEntry, a apiAcct) bool {
	if a.Exact {
		return e.Sqid == a.Seg
	}
	return e.Sqid == a.Seg || strings.EqualFold(e.Name, a.Seg)
}

// ensureDeployApp creates app when, and only when, the account's own listings
// prove the name is free. A console that cannot list memberships, or an
// account that is not one of them, returns (false, nil) so the next call
// meets the ordinary API refusal. A name that is listed, live or in the
// Trash, is never recreated or restored. Absence is never read from a 404.
func ensureDeployApp(ctx context.Context, sess *apiSession, acct apiAcct, app, region string) (created bool, err error) {
	accts, supported, err := sess.listAccounts(ctx)
	if err != nil {
		return false, err
	}
	if !supported {
		return false, nil
	}
	var member *apiAccountEntry
	for i := range accts {
		if acctMatches(accts[i], acct) {
			if member != nil {
				return false, nil
			}
			member = &accts[i]
		}
	}
	if member == nil {
		return false, nil
	}
	for _, a := range member.Apps {
		if a == app {
			return false, nil
		}
	}
	// Not in the live membership list. The Trash lives only in appList.
	rows, err := sess.appList(ctx, acct)
	if err != nil {
		return false, &deployRefusal{kind: errDeployAppListFailed, text: fillDeployCopy(deployFirstAppListFailed, "app", app, "error", err.Error()), cause: err}
	}
	for _, r := range rows {
		if r.App == app {
			return false, refuseDeploy(errDeployAppExists, deployFirstAppExists, "app", app)
		}
	}
	res, err := sess.createApp(ctx, acct, app, "", false, "", region, detectTimezone())
	if err != nil {
		return false, err
	}
	fmt.Fprintln(stdout, fillDeployCopy(deployFirstAppCreated, "app", app, "account", res.Account))
	printAppRegion(stdout, res, region, false)
	return true, nil
}

// createDeployInstance enables instances for the app (preserving any existing
// manifest: every option is nil) and creates the first instance. The caller
// has already resolved channel; host "" means app + "." + the manifest's
// domain. The host, region (inherited from the app) and kind (instance) go to
// the create door, which validates them; nothing here bypasses it.
func createDeployInstance(ctx context.Context, sess *apiSession, acct apiAcct, app, channel, host, message string) (apiInstanceRecord, error) {
	if channel == "" {
		return apiInstanceRecord{}, refuseDeploy(errDeployChannelRequired, deployFirstChannelRequired)
	}
	m, err := sess.instancesEnable(ctx, acct, app, nil, nil, nil, nil)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	if host == "" {
		if m.Domain == "" {
			return apiInstanceRecord{}, refuseDeploy(errDeployDomainMissing, deployFirstDomainMissing, "app", app)
		}
		host = app + "." + m.Domain
	}
	rec, err := sess.instanceCreate(ctx, acct, app, host, "", channel, "instance", "", nil, nil, nil, message)
	if err != nil {
		return apiInstanceRecord{}, err
	}
	fmt.Fprintln(stdout, fillDeployCopy(deployFirstInstanceCreated, "host", rec.Host, "channel", rec.Channel))
	return rec, nil
}

// parseDeployEnv turns --env KEY=value arguments into config vars. Errors name
// the argument's position, never its text: a mistyped argument may be a secret.
func parseDeployEnv(args []string) (map[string]appconfig.Var, error) {
	if len(args) == 0 {
		return nil, nil
	}
	if _, err := parseKV(args); err != nil {
		// parseKV reports the position of the first bad pair.
		for i, a := range args {
			if k, _, ok := strings.Cut(a, "="); !ok || k == "" {
				return nil, errors.New(fillDeployCopy(deployFirstEnvBadPair, "n", strconv.Itoa(i+1)))
			}
		}
		return nil, errors.New(fillDeployCopy(deployFirstEnvBadPair, "n", "0"))
	}
	out := make(map[string]appconfig.Var, len(args))
	for i, a := range args {
		k, v, _ := strings.Cut(a, "=")
		n := strconv.Itoa(i + 1)
		if !appconfig.ValidVarName(k) {
			return nil, errors.New(fillDeployCopy(deployFirstEnvBadName, "n", n))
		}
		if err := appconfig.ValidVarValue(v); err != nil {
			return nil, errors.New(fillDeployCopy(deployFirstEnvBadValue, "n", n))
		}
		out[k] = appconfig.Var{Kind: "env", Value: v} // a repeated key: the last wins, as parseKV
	}
	return out, nil
}

// deployEnvBundle names the one config bundle the watched hosts share ("" is
// the default bundle). No records and no hosts is a first deploy: the default.
// Records with no watched host, a watched host with no record, or hosts bound
// to different bundles are refused, so config is never written to a bundle
// nothing watched is served from.
func deployEnvBundle(recs []apiInstanceRecord, hosts []string) (string, error) {
	if len(recs) == 0 && len(hosts) == 0 {
		return "", nil
	}
	if len(hosts) == 0 {
		return "", refuseDeploy(errDeployEnvNoWatchedHost, deployFirstEnvNoHosts)
	}
	byHost := make(map[string]string, len(recs))
	for _, r := range recs {
		byHost[strings.ToLower(r.Host)] = r.Environment
	}
	bundle, first := "", true
	for _, h := range hosts {
		env, ok := byHost[strings.ToLower(h)]
		if !ok {
			return "", refuseDeploy(errDeployEnvHostMissing, deployFirstEnvHostMissing, "host", h)
		}
		if first {
			bundle, first = env, false
		} else if env != bundle {
			return "", refuseDeploy(errDeployEnvMixed, deployFirstEnvMixed)
		}
	}
	return bundle, nil
}
