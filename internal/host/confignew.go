package host

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// New routes' config first (#1653). On annie, about 270 routes, a new
// instance's config was written 3.9 s after its route was minted: the
// serial pass set (passLegs.run) mints in its reconcile leg, then runs the
// build-state, telemetry, plans, moves, runs, interactive, alias and adopt
// legs, and only then its config leg, a SyncExec over every route on the
// box. That pass reads each app's bundles and instance overlays before it
// writes anything, and a nested row minted a moment ago has no instance
// directory, so it is the one route that pass cannot write: it is named and
// left. The instance's first wake asks for its config (configBeforeWake),
// finds the config lock held by that box-wide pass, waits for it, and then
// writes the file itself. Its install and its first process waited behind
// all of it.
//
// So the pass set delivers the config of the routes its own reconcile
// minted straight after that reconcile, before any other leg: a SyncExec
// narrowed to them, which makes a nested row's instance directory as the
// wake's pass does (appconfig.MakeInstanceDir), with the config loops'
// restart legs, acks and options. The config leg then runs over every route
// as before and finds those files up to date. Root's stage pass does the
// same for new instances (stageNewFirst, #1582).
//
// "Minted by this reconcile" is the registry's own rows, listed before and
// after it: a host that was not there before, which config sync delivers a
// file to (appconfig.ExecSpawned) and whose file is not there (one Lstat,
// as configBeforeWake makes; nothing is opened or followed). An old row
// whose directory was never made is not new, so it keeps today's path: the
// activator makes its directory at its first wake. Nothing from the bucket
// or the network chooses the rows, and every check of SyncExec applies to
// them as to any other: bundle signatures and seals, revisions, the fence,
// the guards and every refusal.

// configNewFirstWait bounds how long the pass set waits for the config lock
// before it delivers its new routes' config. Another config pass (the
// hourly one, the generation loop's, a wake's) may hold it. Past the wait
// the step is skipped and the pass goes on: the new routes are then
// delivered as before this step, by the config leg or their wake's pass.
const configNewFirstWait = 2 * time.Second

// hostsBefore names every host in the registry before a reconcile, for
// newConfigFirst. Nil (the step is off for the pass) when the box has no
// config key or the registry cannot be listed.
func (l *passLegs) hostsBefore() map[string]bool {
	if l.keys.P256() == nil {
		return nil
	}
	routes, err := l.reg.List()
	if err != nil {
		log.Printf("agent: new routes' config first: list routes: %v", err)
		return nil
	}
	hosts := make(map[string]bool, len(routes))
	for _, rt := range routes {
		hosts[rt.Host] = true
	}
	return hosts
}

// configNew reports whether rt is a route a reconcile minted after before
// was listed, which config sync delivers a file to, and whose file is not
// there yet.
func configNew(dd string, before map[string]bool, rt registry.Route) bool {
	if before[rt.Host] || !appconfig.ExecSpawned(rt) {
		return false
	}
	_, err := os.Lstat(appconfig.ConfigEnvPath(dd, rt))
	return errors.Is(err, fs.ErrNotExist)
}

// newConfigFirst delivers the config of the routes minted since before was
// listed, and reports whether it ran a pass. Every failure is a line: the
// pass set's config leg delivers whatever this leaves.
func (l *passLegs) newConfigFirst(ctx context.Context, store release.Store, before map[string]bool) bool {
	if l.keys.P256() == nil || before == nil {
		return false
	}
	routes, err := l.reg.List()
	if err != nil {
		log.Printf("agent: new routes' config first: list routes: %v", err)
		return false
	}
	fresh := map[string]bool{}
	for _, rt := range routes {
		if configNew(l.dd, before, rt) {
			fresh[rt.Host] = true
		}
	}
	if len(fresh) == 0 {
		return false
	}
	wait, cancel := context.WithTimeout(ctx, configNewFirstWait)
	err = configSyncMu.lockContext(wait)
	cancel()
	if err != nil {
		log.Printf("agent: new routes' config first: a config pass held the lock past %s; %d new route(s) wait for this pass's config leg", configNewFirstWait, len(fresh))
		return false
	}
	defer configSyncMu.Unlock()
	keep := func(rt registry.Route) bool { return fresh[rt.Host] }
	legs := configLegs{awake: managedAwake(l.svc, l.reg), restart: managedGateStart(bounce(l.svc))}
	if err := syncExecLocked(ctx, ctx, keep, l.reg, store, l.keys, l.dd, legs, []appconfig.SyncOption{appconfig.MakeInstanceDir()}, l.writes); err != nil {
		log.Printf("agent: new routes' config first: %v; this pass's config leg delivers it", err)
	}
	return true
}
