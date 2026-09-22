// The instance config layer (tenant-email senders design §6.2): a third
// bundle, one object per route host, resolved after the named environment.
// Same Manifest shape, same sealed envelopes, same name and value rules as
// the other two — a per-instance bundle is not a new format, just a third
// bucket key the same shape is written to.
//
// Bucket layout addition:
//
//	apps/<acct>/<app>/instances-config/<host>.json   CAS-guarded, schema-1 manifest
//
// It exists so a credential can be scoped to ONE instance. #148's shape is
// one instance per customer under a single app, and everything the platform
// delivers today lands in a bundle every instance of the app renders, so a
// per-customer secret delivered through the default bundle reaches every
// other customer's process.
//
// Manifest.ExecDelivery is NOT read from this layer. That is the ruling at
// appconfig.go's ExecDelivery doc comment, unchanged: a per-route delivery
// flag would need a registry column, a record field and reconcile
// convergence, and two routes resolving through the same bundle could
// disagree about whether they are delivered. A per-host bundle is exactly
// the granularity that ruling refused, so resolveExecDelivery is never
// handed one of these manifests and a field that somehow appears in one is
// inert.
package appconfig

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// InstancesConfigPrefix is the list prefix behind "which instances of this
// app have an overlay" — every instances-config/<host>.json key shares it.
// Inside apps/<acct>/<app>/ on purpose: release.PurgeApp's prefix sweep
// reaches it, so a purged app cannot leave an object full of sealed
// secrets behind.
func InstancesConfigPrefix(acct, app string) string {
	return release.AppPrefix(acct, app) + "instances-config/"
}

// InstanceConfigKey is the bucket key of one instance's overlay. host is a
// route's Host column verbatim, which is what makes the key derivable from
// a registry row with nothing to look up.
func InstanceConfigKey(acct, app, host string) string {
	return InstancesConfigPrefix(acct, app) + host + ".json"
}

// instanceHostRe is a bare lowercase hostname: labels of letters, digits
// and hyphens, joined by dots, never starting or ending with a hyphen or a
// dot. Case-restricted like ValidEnvironmentName and for the same reason,
// with one more: this string is also the file name sync derives on the box
// (sync.go's filepath.Base guard), so one convention keeps a bucket key and
// a file name from disagreeing about which host they belong to.
var instanceHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

// ValidInstanceHost reports whether host is usable as an instance overlay
// key. A separator or a traversal is refused at the one gate every caller
// passes through, because this string is concatenated into a bucket key: a
// host of "../config" would otherwise name the app's default bundle.
func ValidInstanceHost(host string) bool {
	if host == "" || len(host) > 253 || strings.Contains(host, "..") {
		return false
	}
	// Per-label bound as well as the whole-name one, matching DNS and
	// launchctx/controlname's label rule. Without it a single 200-character
	// label passes here and is refused everywhere else that handles the same
	// host, which is a disagreement between two gates rather than one rule.
	for _, label := range strings.Split(host, ".") {
		if len(label) > 63 {
			return false
		}
	}
	return instanceHostRe.MatchString(host)
}

// LoadInstanceConfig reads one instance's overlay, returning the manifest,
// the etag it was read at, and whether the object exists at all.
//
// The etag is the point of this signature. The delivery ack (design §6.5)
// carries the etag the agent actually rendered, and the console compares it
// with the one its own Put returned: that comparison is decidable, where a
// map of delivered key names cannot tell an old agent apart from a new one
// rendering a route with no overlay vars.
//
// Not-found is (nil, "", false, nil): an instance with no overlay is the
// normal case and the state every instance is in until something writes one.
func LoadInstanceConfig(ctx context.Context, s release.Store, acct, app, host string) (*Manifest, string, bool, error) {
	if !release.ValidAccount(acct) {
		return nil, "", false, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return nil, "", false, fmt.Errorf("config: invalid app %q", app)
	}
	if !ValidInstanceHost(host) {
		return nil, "", false, fmt.Errorf("config: invalid instance host %q", host)
	}
	return getIfExistsAtETag(ctx, s, InstanceConfigKey(acct, app, host))
}

// ApplyInstance writes sets and removes unsets from ONE instance's overlay
// in one CAS write, returning how many of unsets were actually present and
// THE ETAG IT WROTE AT.
//
// That etag is the contract with the box. The console keeps it, the agent
// reports the etag it rendered in its config ack, and the two are compared
// (design §6.5, InstanceConfigDelivery). A map of delivered key names would
// not do: it cannot tell an agent too old to render this layer apart from a
// new agent rendering a route whose overlay sets nothing it recognises.
//
// There is no CLI verb and no console door onto this function, by design
// (§6.2, "only the platform writes this layer"). It exists so a credential
// can be scoped to one instance, and the only caller that scopes one is the
// email walk in step 5.
//
// Unset-only against an overlay that does not exist is refused, not turned
// into a create, for the reason applyAt's own doc comment gives: an empty
// manifest that EXISTS is a state the sweeps converge a file to, and
// minting one to hold nothing would deliver an empty file to a live
// instance.
func ApplyInstance(ctx context.Context, s release.Store, acct, app, host string, sets map[string]Var, unsets []string) (int, string, error) {
	if !release.ValidAccount(acct) {
		return 0, "", fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return 0, "", fmt.Errorf("config: invalid app %q", app)
	}
	if !ValidInstanceHost(host) {
		return 0, "", fmt.Errorf("config: invalid instance host %q", host)
	}
	removed, etag, err := applyAt(ctx, s, InstanceConfigKey(acct, app, host), app, "instance "+host, sets, unsets)
	if err != nil {
		return 0, "", err
	}
	// The generation object is the ONLY signal this layer has.
	// ConfigRouteFingerprints (routefingerprint.go) digests registry columns
	// and cannot see a bucket-side change, so an overlay written without
	// this touch would wait out configSyncLoop's hourly floor. Same
	// best-effort demotion every other write here makes: the manifest has
	// landed, so a failed touch is logged, never returned.
	touchLogged(ctx, s, acct, app)
	return removed, etag, nil
}

// DeleteInstanceConfig removes one instance's overlay outright, which
// converges that route back to its group's merge on the next pass. Absent
// is success: a retried teardown must converge rather than fail, and
// release.Store.Delete is already idempotent.
//
// The generation is touched even when nothing was removed. Branching on it
// would mean a Get before every delete to find out, and one redundant touch
// costs a tiny object write where a missed one costs an hour of a live
// instance holding config nothing meant it to have.
func DeleteInstanceConfig(ctx context.Context, s release.Store, acct, app, host string) error {
	if !release.ValidAccount(acct) {
		return fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return fmt.Errorf("config: invalid app %q", app)
	}
	if !ValidInstanceHost(host) {
		return fmt.Errorf("config: invalid instance host %q", host)
	}
	if err := s.Delete(ctx, InstanceConfigKey(acct, app, host)); err != nil {
		return err
	}
	touchLogged(ctx, s, acct, app)
	return nil
}
