// Sync is the host-side convergence sweep: for every (app, environment) the
// box's registry runs, resolve the merged config manifest once and
// materialize the result into every route's EnvironmentFile. Shaped after
// release.Pass (resolve once per group, converge once per route) but with
// none of that function's staging/symlink/bake machinery — config isn't
// versioned. The group is (Account, App, Environment): a route's bound
// environment (environments.go, pipelines design §4a) is an overlay on the
// app's default bundle, so two routes of one app can resolve differently.
package appconfig

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// DefaultEnvDir is where carlos-app@.service's EnvironmentFile directive
// looks for a route's env file in production
// (EnvironmentFile=-/etc/carlos/apps/%i.env, %i = route Host).
const DefaultEnvDir = "/etc/carlos/apps"

// Sync resolves each route's merged config once per distinct
// (Account, App, Environment) among reg's routes, then for every route
// renders <envDir>/<route.Host>.env and, if it changed, writes it and
// restarts that route's unit via restart. Die-free by design, like
// release.Pass: a fetch or resolve failure for one app+environment logs and
// continues rather than aborting the whole sweep.
//
// The cache key carries Environment as well as (Account, App) because two
// routes of ONE app bound to different environments resolve to different
// manifests (pipelines design §4a): keying on (acct, app) alone would render
// whichever route was seen first into both files. Distinct environments cost
// one extra resolve each, still one pass over the routes.
func Sync(ctx context.Context, reg *registry.Registry, s release.Store, priv *ecdh.PrivateKey, envDir string, restart func(host string) error) error {
	routes, err := reg.List()
	if err != nil {
		return err
	}
	type groupKey struct{ acct, app, env string }
	// A resolution is one of three states, and they are NOT interchangeable:
	// a manifest to converge to; "this app was never configured" (nil, nil),
	// which leaves the file alone; and "resolution failed" (nil, err), which
	// also leaves the file alone but says so, loudly, per route. Never fold a
	// failure into an empty manifest: an empty render differs from whatever
	// is on disk, so it would truncate a live route's env file as root and
	// restart the unit on it.
	type resolution struct {
		m   *Manifest
		err error
	}
	resolved := map[groupKey]resolution{}
	for _, rt := range routes {
		if !syncable(rt) {
			continue
		}
		k := groupKey{release.RouteAccount(rt), rt.App, rt.Environment}
		if _, done := resolved[k]; done {
			continue
		}
		if k.env == "" {
			// getIfExists, not Get: an app with no manifest object in the
			// bucket at all is left entirely alone (nil manifest => skipped
			// below), so turning this feature on does not truncate env files
			// that are still hand-staged on the host. Get folds not-found
			// into an empty manifest, which would be indistinguishable from a
			// real, fully unset one — and those must converge. LoadMerged
			// makes the same fold for envName == "", which is why the
			// unbound case still goes through getIfExists here.
			m, found, err := getIfExists(ctx, s, k.acct, k.app)
			if err != nil {
				// Reported per route below rather than here (where PR #9
				// printed one line per app): the operator's question on a
				// fetch failure is which routes are now running on a stale
				// file, and the answer is per route either way.
				resolved[k] = resolution{err: fmt.Errorf("%s/%s: config fetch failed: %w", k.acct, k.app, err)}
				continue
			}
			if !found {
				resolved[k] = resolution{}
				continue
			}
			resolved[k] = resolution{m: m}
			continue
		}
		// A bound environment asserts the bundle exists, so LoadMerged treats
		// its absence as an error rather than an empty overlay — and that
		// error must stay contained to the routes bound to it. No
		// never-configured case here: an app can lack a default bundle and
		// still resolve (environment-only), and if the environment itself is
		// missing that is the error above, not silence.
		m, err := LoadMerged(ctx, s, k.acct, k.app, k.env)
		if err != nil || m == nil {
			if err == nil {
				err = fmt.Errorf("config: resolved a nil manifest for environment %q", k.env)
			}
			resolved[k] = resolution{err: err}
			continue
		}
		resolved[k] = resolution{m: m}
	}
	for _, rt := range routes {
		if !syncable(rt) {
			continue
		}
		r := resolved[groupKey{release.RouteAccount(rt), rt.App, rt.Environment}]
		if r.err != nil {
			// Loud, per route, every pass: this route is running on a stale
			// env file until an operator fixes it. Its file is left exactly
			// as it is — nothing below this line runs for it.
			env := rt.Environment
			if env == "" {
				env = "default"
			}
			fmt.Printf("  %s: config unresolved (environment %q), env file left as-is: %v\n", rt.Host, env, r.err)
			continue
		}
		m := r.m
		if m == nil {
			continue
		}
		// Only unit-backed routes read /etc/carlos/apps — an exec-backed
		// route's env comes from <DataDir>/<host>.env, which the activator
		// owns (it also carries CARLOS_ADMIN_TOKEN, so it can't be blindly
		// overwritten here). Materializing for one would write a file
		// nothing reads and log a restart that restarted nothing; say so
		// instead of succeeding silently. Spec §5 records this limitation.
		if rt.Backing != registry.BackingUnit {
			fmt.Printf("  %s: has bucket config but is exec-backed — config sync only reaches carlos-app@ unit routes, skipped\n", rt.Host)
			continue
		}
		syncHost(rt, m, priv, envDir, restart)
	}
	// An empty route list is never authority to delete anything:
	// registry.Open silently creates an empty database when handed a wrong
	// path or an unmounted /data, and reaping against that would wipe every
	// env file on the box — including hand-staged ones this feature
	// promises not to touch.
	if len(routes) == 0 {
		return nil
	}
	reap(routes, envDir)
	return nil
}

// reap deletes <envDir>/<host>.env for any host with no route row at all —
// a decommissioned route's env file holds decrypted secrets and nothing
// else on the box removes it. Keyed off the full route list, not the
// syncable subset, so a route that is merely mid-provisioning keeps its
// file. Routes are the source of truth for what runs here (the same
// assumption release adoption's symlink repointing already makes), so a
// host with zero rows is reaped immediately, with no grace period. A
// missing or unreadable env dir just means there is nothing to reap.
//
// Config state is deliberately not an input here: whether an app has a
// manifest, or whether a route's bound environment still exists in the
// bucket, has no bearing on whether its file is orphaned. Deleting an
// environment bundle must never delete a live route's env file — that route
// keeps its last-good file and Sync logs the unresolved binding instead.
func reap(routes []registry.Route, envDir string) {
	ents, err := os.ReadDir(envDir)
	if err != nil {
		return
	}
	live := make(map[string]bool, len(routes))
	for _, rt := range routes {
		live[rt.Host] = true
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		// A leftover atomic-write temp (crashed between write and rename)
		// holds decrypted secrets and is stale by construction once reap
		// runs — this pass's own writes all renamed or failed earlier,
		// sequentially.
		if strings.HasSuffix(e.Name(), ".env.tmp") {
			if err := os.Remove(filepath.Join(envDir, e.Name())); err != nil {
				fmt.Printf("  %s: remove stale env temp file: %v\n", e.Name(), err)
			}
			continue
		}
		if !strings.HasSuffix(e.Name(), ".env") {
			continue
		}
		host := strings.TrimSuffix(e.Name(), ".env")
		if live[host] {
			continue
		}
		if err := os.Remove(filepath.Join(envDir, e.Name())); err != nil {
			fmt.Printf("  %s: remove orphaned env file: %v\n", host, err)
			continue
		}
		fmt.Printf("  %s: no route on this box, removed its env file\n", host)
	}
}

// syncable mirrors release.adoptable: lifecycle-managed instances of a
// known app, excluding platform-minted alias routes (an alias shares its
// canonical route's process and therefore its canonical route's config —
// see release.adoptable's own doc comment for why aliases are excluded
// from adoption the same way).
func syncable(rt registry.Route) bool {
	return rt.Kind == "instance" && rt.App != "" && !rt.Platform &&
		(rt.Status == "" || rt.Status == "ready")
}

// syncHost converges one route's env file. It is called only with a manifest
// that really resolved — the object (default bundle, named environment, or
// both) exists in the bucket — so an empty manifest here means "every var
// was unset" and converges the file to empty. The "never configured at all"
// and "resolution failed" cases are both filtered out by Sync, before this:
// either one reaching here would truncate a live env file.
func syncHost(rt registry.Route, m *Manifest, priv *ecdh.PrivateKey, envDir string, restart func(host string) error) {
	// The host is joined into a root-written path; a registry row carrying
	// a separator must never place a file outside envDir. Same trust level
	// as release's live/<host> symlinks, but this one is one line to pin.
	if rt.Host == "" || rt.Host == "." || rt.Host == ".." || rt.Host != filepath.Base(rt.Host) {
		fmt.Printf("  %q: not a bare hostname, refusing to derive an env file path from it\n", rt.Host)
		return
	}
	path := filepath.Join(envDir, rt.Host+".env")
	cur, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !os.IsNotExist(err) {
		fmt.Printf("  %s: read %s: %v\n", rt.Host, path, err)
		return
	}
	rendered, err := RenderEnv(m, priv)
	if err != nil {
		fmt.Printf("  %s: render config: %v\n", rt.Host, err)
		return
	}
	if existed && bytes.Equal(cur, rendered) {
		return // up to date — stay quiet on the periodic tick
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, rendered, 0o600); err != nil {
		fmt.Printf("  %s: write %s: %v\n", rt.Host, path, err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp) // don't leave rendered secrets behind
		fmt.Printf("  %s: rename %s: %v\n", rt.Host, path, err)
		return
	}
	// No rt.Hibernate special case on purpose: try-restart is a no-op on an
	// inactive unit, so a hibernated route's file converges without waking it.
	if err := restart(rt.Host); err != nil {
		fmt.Printf("  %s: config updated but restart failed: %v\n", rt.Host, err)
		return
	}
	fmt.Printf("  %s: config updated, restarted\n", rt.Host)
}
