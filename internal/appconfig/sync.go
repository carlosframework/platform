// Sync is the host-side convergence sweep: for every app the box's
// registry runs, fetch its config manifest once and materialize the
// result into every route's EnvironmentFile. Shaped after release.Pass
// (resolve once per group, converge once per route) but with none of that
// function's staging/symlink/bake machinery — config isn't versioned.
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

// Sync fetches apps/<acct>/<app>/config.json once per distinct
// (Account, App) among reg's routes, then for every route running that
// app renders <envDir>/<route.Host>.env and, if it changed, writes it and
// restarts that route's unit via restart. Die-free by design, like
// release.Pass: a fetch or render failure for one app logs and continues
// rather than aborting the whole sweep.
func Sync(ctx context.Context, reg *registry.Registry, s release.Store, priv *ecdh.PrivateKey, envDir string, restart func(host string) error) error {
	routes, err := reg.List()
	if err != nil {
		return err
	}
	type groupKey struct{ acct, app string }
	manifests := map[groupKey]*Manifest{}
	for _, rt := range routes {
		if !syncable(rt) {
			continue
		}
		k := groupKey{release.RouteAccount(rt), rt.App}
		if _, done := manifests[k]; done {
			continue
		}
		// getIfExists, not Get: an app with no manifest object in the bucket
		// at all is left entirely alone (nil manifest => skipped below), so
		// turning this feature on does not truncate env files that are still
		// hand-staged on the host. Get folds not-found into an empty
		// manifest, which would be indistinguishable from a real, fully
		// unset one — and those must converge.
		m, found, err := getIfExists(ctx, s, k.acct, k.app)
		if err != nil {
			fmt.Printf("  %s/%s: config fetch failed: %v\n", k.acct, k.app, err)
			manifests[k] = nil
			continue
		}
		if !found {
			manifests[k] = nil
			continue
		}
		manifests[k] = m
	}
	for _, rt := range routes {
		if !syncable(rt) {
			continue
		}
		m := manifests[groupKey{release.RouteAccount(rt), rt.App}]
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

// syncHost converges one route's env file. It is called only for apps whose
// manifest object really exists in the bucket, so an empty manifest here
// means "every var was unset" and converges the file to empty — the
// "never configured at all" case is filtered out by Sync, before this.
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
