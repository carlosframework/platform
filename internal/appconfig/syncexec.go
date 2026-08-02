// SyncExec is the exec-backend half of config delivery: for every
// activator-spawned route (socket-upstream, non-unit), materialize the
// app's manifest into <dataDir>/<host>.config.env — the file
// ExecBackend.Start layers UNDER the instance's own <host>.env at spawn.
// Sync owns this namespace outright (nothing else writes *.config.env),
// which is why an absent manifest REMOVES the file here, where the
// unit-path Sync leaves /etc/carlos/apps files alone: there is no
// hand-staged-file migration hazard by construction. See spec
// 2026-08-02-exec-config-delivery-design.md.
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

// configEnvSuffix names sync's file namespace under dataDir. Everything
// with this suffix belongs to sync; nothing else in dataDir does.
const configEnvSuffix = ".config.env"

// SyncExec fetches config once per distinct (Account, App) among the
// box's exec-syncable routes and converges every such route's
// <dataDir>/<host>.config.env, calling bounce(host) whenever a file's
// content changed (including removal) so a running instance respawns
// with fresh env on its next wake. Die-free per app, like Sync.
func SyncExec(ctx context.Context, reg *registry.Registry, s release.Store, priv *ecdh.PrivateKey, dataDir string, bounce func(host string) error) error {
	routes, err := reg.List()
	if err != nil {
		return err
	}
	type groupKey struct{ acct, app string }
	manifests := map[groupKey]*Manifest{}
	found := map[groupKey]bool{}
	for _, rt := range routes {
		if !execSyncable(rt) {
			continue
		}
		k := groupKey{release.RouteAccount(rt), rt.App}
		if _, done := found[k]; done {
			continue
		}
		m, ok, err := getIfExists(ctx, s, k.acct, k.app)
		if err != nil {
			fmt.Printf("  %s/%s: config fetch failed: %v\n", k.acct, k.app, err)
			// A fetch failure is NOT "absent": leave this app's files alone
			// this pass rather than removing config on a bucket blip.
			continue
		}
		found[k] = true
		if ok {
			manifests[k] = m
		}
	}

	// Mass-removal misconfiguration guard. A registry rebuild that mangles
	// the account column makes release.RouteAccount fall back to "ops" for
	// every app at once, so every group's bucket key 404s and every group
	// in this pass looks "absent" — indistinguishable, from here, from
	// every manifest object having genuinely been deleted. An unguarded
	// pass would then remove every config file on the box in one sweep.
	// Require MORE THAN ONE group before refusing: a single-app box (a
	// self-hoster who really did delete their one manifest) must still
	// converge normally, and a lone group can't produce a false "mass"
	// signal — only a registry-wide fault spanning multiple apps can look
	// like this.
	absent := 0
	for k := range found {
		if manifests[k] == nil {
			absent++
		}
	}
	skipRemovals := len(found) > 1 && absent == len(found)
	if skipRemovals {
		fmt.Printf("  config sync: every app on this box resolved to an absent manifest — refusing to remove any config files this pass; check the registry's account column and the deployment bucket\n")
	}

	for _, rt := range routes {
		if !execSyncable(rt) {
			continue
		}
		k := groupKey{release.RouteAccount(rt), rt.App}
		if !found[k] {
			continue // fetch failed this pass; converge next time
		}
		m := manifests[k] // nil = manifest object absent -> remove
		if m == nil && skipRemovals {
			continue
		}
		syncExecHost(rt, m, Key(k.acct, k.app), priv, dataDir, bounce)
	}
	// An empty route list is never authority to delete anything —
	// registry.Open silently creates an empty database on a wrong path or
	// an unmounted /data (same guard, same reason, as the unit-path Sync).
	if len(routes) == 0 {
		return nil
	}
	reapConfigEnv(routes, dataDir)
	return nil
}

// execSyncable: lifecycle-managed instances the ACTIVATOR spawns — and
// therefore whose environment this sweep can actually deliver. Mirrors
// the unit path's syncable() exclusions, then narrows to exec routes
// with a socket upstream: addr-upstream routes are proxy-only (the
// process behind them is externally managed) and unit routes belong to
// the root adopt path.
func execSyncable(rt registry.Route) bool {
	return rt.Kind == "instance" && rt.App != "" && !rt.Platform &&
		(rt.Status == "" || rt.Status == "ready") &&
		rt.Backing != registry.BackingUnit && rt.Socket != ""
}

// syncExecHost converges one route's config file. m == nil means the
// manifest object is absent from the bucket: remove the file (sync owns
// the namespace; a file with no manifest is a leftover, and leaving it
// would keep dead config flowing into spawns). key is the bucket key
// (Key(acct, app)) this route's group resolved against — included in the
// removal log line so cause (which bucket key came back absent) and
// effect (which file got removed) land together on one line, instead of
// requiring a reader to cross-reference the fetch-side log.
func syncExecHost(rt registry.Route, m *Manifest, key string, priv *ecdh.PrivateKey, dataDir string, bounce func(host string) error) {
	if rt.Host == "" || rt.Host == "." || rt.Host == ".." || rt.Host != filepath.Base(rt.Host) {
		fmt.Printf("  %q: not a bare hostname, refusing to derive a config file path from it\n", rt.Host)
		return
	}
	path := filepath.Join(dataDir, rt.Host+configEnvSuffix)
	if m == nil {
		if err := os.Remove(path); err != nil {
			if !os.IsNotExist(err) {
				fmt.Printf("  %s: remove config for %s (manifest absent): %v\n", rt.Host, key, err)
			}
			return
		}
		fmt.Printf("  %s: manifest %s absent, removed its config file\n", rt.Host, key)
		bounceLogged(rt.Host, bounce)
		return
	}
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
	fmt.Printf("  %s: config updated\n", rt.Host)
	bounceLogged(rt.Host, bounce)
}

// bounceLogged: bounce is best-effort — a failure is logged, never
// propagated; the file on disk is already correct and the next natural
// wake picks it up.
func bounceLogged(host string, bounce func(host string) error) {
	if bounce == nil {
		return
	}
	if err := bounce(host); err != nil {
		fmt.Printf("  %s: bounce after config change: %v\n", host, err)
	}
}

// reapConfigEnv deletes *.config.env (and stale *.config.env.tmp) for
// hosts with no route row at all. It matches ONLY sync's own suffix:
// <host>.env and <host>-sidecar.env are other owners' files and are
// never candidates, whatever their host's route state.
func reapConfigEnv(routes []registry.Route, dataDir string) {
	ents, err := os.ReadDir(dataDir)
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
		if strings.HasSuffix(e.Name(), configEnvSuffix+".tmp") {
			// A crashed pass's leftover holds decrypted secrets and is
			// stale by construction once reap runs.
			if err := os.Remove(filepath.Join(dataDir, e.Name())); err != nil {
				fmt.Printf("  %s: remove stale config temp file: %v\n", e.Name(), err)
			}
			continue
		}
		if !strings.HasSuffix(e.Name(), configEnvSuffix) {
			continue
		}
		host := strings.TrimSuffix(e.Name(), configEnvSuffix)
		if live[host] {
			continue
		}
		if err := os.Remove(filepath.Join(dataDir, e.Name())); err != nil {
			fmt.Printf("  %s: remove orphaned config file: %v\n", host, err)
			continue
		}
		fmt.Printf("  %s: no route on this box, removed its config file\n", host)
	}
}
