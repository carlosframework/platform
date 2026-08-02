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
		m, err := Get(ctx, s, k.acct, k.app)
		if err != nil {
			fmt.Printf("  %s/%s: config fetch failed: %v\n", k.acct, k.app, err)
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
		syncHost(rt, m, priv, envDir, restart)
	}
	return nil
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

// syncHost converges one route's env file. len(m.Vars)==0 with no existing
// file means the app has never had config set — nothing to converge, and
// writing an empty file would trigger a pointless first restart for every
// app that never touches carlos env/secrets at all.
func syncHost(rt registry.Route, m *Manifest, priv *ecdh.PrivateKey, envDir string, restart func(host string) error) {
	path := filepath.Join(envDir, rt.Host+".env")
	cur, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !os.IsNotExist(err) {
		fmt.Printf("  %s: read %s: %v\n", rt.Host, path, err)
		return
	}
	if len(m.Vars) == 0 && !existed {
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
		fmt.Printf("  %s: rename %s: %v\n", rt.Host, path, err)
		return
	}
	if err := restart(rt.Host); err != nil {
		fmt.Printf("  %s: config updated but restart failed: %v\n", rt.Host, err)
		return
	}
	fmt.Printf("  %s: config updated, restarted\n", rt.Host)
}
