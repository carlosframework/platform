// SyncExec is the exec-backend half of config delivery: for every
// activator-spawned route (socket-upstream, non-unit), materialize the
// route's merged manifest into <dataDir>/<host>.config.env — the file
// ExecBackend.Start layers UNDER the instance's own <host>.env at spawn.
// Sync owns this namespace outright (nothing else writes *.config.env),
// which is why an absent manifest REMOVES the file here, where the
// unit-path Sync leaves /etc/carlos/apps files alone: there is no
// hand-staged-file migration hazard by construction. See spec
// 2026-08-02-exec-config-delivery-design.md.
//
// A third eligibility case (issue #18): a TCP-addr exec route (Backing ==
// "", Socket == "", Addr != "") whose app has opted in via its default
// bundle's additive "exec_delivery": "file" manifest field
// (Manifest.ExecDelivery) gets the identical file, materialized with the
// same layering guarantees, environments-awareness, reap discipline, and
// mass-removal/path-traversal guards as a socket-exec route — but is
// NEVER bounced (see syncExecHost and execAddrCandidate): carlos routes
// to these processes without spawning or owning them, so the restart half
// belongs to the app's own supervisor. An un-opted TCP-addr route is
// skipped exactly as before this case existed — see execAddrCandidate and
// SyncExec's checkOptedIn closure.
//
// Resolution mirrors sync.go's exactly — the group is (Account, App,
// Environment) and a route's bound environment is an overlay on the app's
// default bundle (environments.go, pipelines design §4a). Only the file
// semantics differ, and only where sync's ownership of the namespace
// makes them differ: absence removes rather than skips, and there is no
// key-loss guard (see syncExecHost).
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

// SyncExec resolves config once per distinct (Account, App, Environment)
// among the box's exec-syncable routes and converges every such route's
// <dataDir>/<host>.config.env, calling bounce(host) whenever a file's
// content changed (including removal) so a running instance respawns
// with fresh env on its next wake. Die-free per group, like Sync.
//
// The group carries Environment for the same reason Sync's does
// (pipelines design §4a): two routes of ONE app bound to different
// environments resolve to different manifests, and keying on (acct, app)
// alone would render whichever route was seen first into both files.
func SyncExec(ctx context.Context, reg *registry.Registry, s release.Store, priv *ecdh.PrivateKey, dataDir string, bounce func(host string) error) error {
	routes, err := reg.List()
	if err != nil {
		return err
	}
	type groupKey struct{ acct, app, env string }
	// The same three states Sync resolves to, with this path's own file
	// semantics for the middle one: a manifest to converge to; "never
	// configured at all" (m == nil, err == nil), which REMOVES the file
	// here because sync owns the *.config.env namespace outright (nothing
	// hand-staged can live in it); and "resolution failed" (err != nil),
	// which leaves the file exactly as it is and says so, loudly, per
	// route. An error is never absence — folding the two together would
	// delete a live route's config on a bucket blip or a deleted bundle.
	type resolution struct {
		m   *Manifest
		err error
	}
	resolved := map[groupKey]resolution{}
	// The default bundle is read once per (acct, app) and reused across
	// that app's environments — same cache, same reason, as Sync's.
	type appKey struct{ acct, app string }
	type defaultRes struct {
		m     *Manifest
		found bool
		err   error
	}
	defaults := map[appKey]defaultRes{}
	// getIfExists, not Get: an app with no manifest object in the bucket
	// at all must be distinguishable from one whose every var was unset.
	// Get folds those together into an empty manifest; here the first
	// removes the route's config file and the second converges it to an
	// empty one.
	loadDefault := func(acct, app string) defaultRes {
		ak := appKey{acct, app}
		if d, done := defaults[ak]; done {
			return d
		}
		m, found, err := getIfExists(ctx, s, acct, app)
		if err != nil {
			err = fmt.Errorf("%s/%s: config fetch failed: %w", acct, app, err)
		}
		d := defaultRes{m: m, found: found, err: err}
		defaults[ak] = d
		return d
	}
	// optedIn caches the app-level exec_delivery decision so a box with
	// many TCP-addr routes on one app doesn't cost more than one manifest
	// read for it (loadDefault's own cache already dedupes the fetch; this
	// dedupes the value-interpretation, including the unknown-value log,
	// which must fire at most once per (acct, app) per pass, not once per
	// route).
	optedIn := map[appKey]bool{}
	checkOptedIn := func(acct, app string) bool {
		ak := appKey{acct, app}
		if v, done := optedIn[ak]; done {
			return v
		}
		def := loadDefault(acct, app)
		v := false
		switch {
		case def.err != nil, !def.found:
			// A fetch failure or a genuinely never-configured app both read
			// as "not opted in" — the difference between them (retry next
			// pass vs. steady state) doesn't matter here: neither is
			// consulted below except as a false return, so nothing this
			// pass does can distinguish them, and nothing needs to.
			v = false
		case def.m.ExecDelivery == ExecDeliveryFile:
			v = true
		case def.m.ExecDelivery == "":
			v = false
		default:
			// A manifest a NEWER carlos wrote with a value THIS binary
			// doesn't understand must not brick this box's sync (additive
			// discipline, CLAUDE.md) — ignore it, loudly, once, and treat
			// the app as not opted in rather than refusing the whole pass.
			fmt.Printf("  %s/%s: config: exec_delivery %q in the default bundle is not a value this binary understands — ignoring it (not opted in); upgrade carlos if this is expected\n", acct, app, def.m.ExecDelivery)
			v = false
		}
		optedIn[ak] = v
		return v
	}
	// inScope is the single door both loops below use to decide whether a
	// route is in scope this pass, and — for the addr shape — that it must
	// never be bounced. One function so the two loops structurally cannot
	// diverge on either question (see the "if they ever diverge" comment
	// on the second loop's map lookup, which depends on the same key
	// having been computed the same way here).
	inScope := func(rt registry.Route) (ok, addrShape bool) {
		if execSyncable(rt) {
			return true, false
		}
		if execAddrCandidate(rt) && checkOptedIn(release.RouteAccount(rt), rt.App) {
			return true, true
		}
		return false, false
	}
	for _, rt := range routes {
		if in, _ := inScope(rt); !in {
			continue
		}
		k := groupKey{release.RouteAccount(rt), rt.App, rt.Environment}
		if _, done := resolved[k]; done {
			continue
		}
		def := loadDefault(k.acct, k.app)
		if def.err != nil {
			// A fetch failure is NOT "absent": leave this app's files
			// alone this pass rather than removing config on a blip.
			resolved[k] = resolution{err: def.err}
			continue
		}
		if k.env == "" {
			if !def.found {
				resolved[k] = resolution{} // absent -> remove
				continue
			}
			resolved[k] = resolution{m: def.m}
			continue
		}
		// A bound environment asserts the bundle exists, so LoadMerged
		// treats its absence as an error rather than an empty overlay —
		// and that error stays contained to the routes bound to it. There
		// is no never-configured case here: an app can lack a default
		// bundle and still resolve (environment-only), and a missing
		// environment is the error above, not silence. Critically for
		// THIS path, that error must not read as absence: removing the
		// file would strip a live instance's config because someone
		// deleted a bundle.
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
	//
	// Groups in the ERROR state are counted on neither side: they are
	// neither absent nor present, they never remove anything anyway, and
	// letting one sit in the denominator would silently disarm the guard
	// on a box where one app's bundle happens to be broken. That choice
	// has a direction: a PARTIALLY errored mangled box can still remove
	// the remaining absent groups' files, which counting errors as absent
	// would have prevented — but counting them as absent would also freeze
	// legitimate removals for as long as any one app's bundle stays
	// broken, indefinitely and silently. Bounded, recoverable over-removal
	// beats an unbounded silent freeze; routes bound to an environment are
	// protected by the error path regardless, since an unresolved group
	// never reaches a removal at all.
	eligible, absent := 0, 0
	for _, r := range resolved {
		if r.err != nil {
			continue
		}
		eligible++
		if r.m == nil {
			absent++
		}
	}
	skipRemovals := eligible > 1 && absent == eligible
	if skipRemovals {
		// Name what was actually checked — "every app" would overclaim,
		// since errored groups were never in this count.
		fmt.Printf("  config sync: all %d resolvable (non-errored) config groups on this box resolved absent — refusing to remove any config files this pass; check the registry's account column and the deployment bucket\n", eligible)
	}

	for _, rt := range routes {
		in, addrShape := inScope(rt)
		if !in {
			continue
		}
		k := groupKey{release.RouteAccount(rt), rt.App, rt.Environment}
		// Insist the group was really resolved rather than taking the map's
		// zero value: a zero resolution reads as "absent", which on this
		// path REMOVES the file. The two loops filter through the same
		// inScope today, so this cannot fire — but if they ever diverge,
		// this turns a silent config deletion into a skip.
		r, ok := resolved[k]
		if !ok {
			continue
		}
		if r.err != nil {
			// Loud, per route, every pass: this route is running on a
			// stale config file until an operator fixes it. Its file is
			// left exactly as it is — nothing below this line runs for it.
			env := k.env
			if env == "" {
				env = "default"
			}
			fmt.Printf("  %s: config unresolved (environment %q), config file left as-is: %v\n", rt.Host, env, r.err)
			continue
		}
		if r.m == nil && skipRemovals {
			continue
		}
		// The bucket key whose absence would drive a removal, named in the
		// removal log so cause and effect land on one line. Always the
		// DEFAULT bundle's key: removal is reachable only from the absent
		// state, and only an unbound group can resolve absent (a bound one
		// resolves through LoadMerged, which errors on a missing bundle
		// rather than returning nothing). A bound group's key would be
		// dead in every branch that reads this.
		//
		// addrShape routes get nil in bounce's place, not the real
		// closure with a runtime check skipping the call: carlos does not
		// own an app-supervised process, so there is structurally nothing
		// to hand syncExecHost that COULD invoke it for this route (issue
		// #18 design comment) — bounceLogged's existing nil-is-a-no-op
		// contract does the rest.
		hostBounce := bounce
		if addrShape {
			hostBounce = nil
		}
		syncExecHost(rt, r.m, Key(k.acct, k.app), priv, dataDir, hostBounce)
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

// execRouteBase is the lifecycle-managed-instance shape both exec route
// kinds share: the unit path's syncable() exclusions, narrowed to
// non-unit backing (unit routes belong to the root adopt path). Neither
// SyncExec eligibility case on its own — see execSyncable and
// execAddrCandidate, which each narrow it by upstream shape.
func execRouteBase(rt registry.Route) bool {
	return rt.Kind == "instance" && rt.App != "" && !rt.Platform &&
		(rt.Status == "" || rt.Status == "ready") &&
		rt.Backing != registry.BackingUnit
}

// execSyncable: lifecycle-managed instances the ACTIVATOR spawns — and
// therefore whose environment this sweep can actually deliver and whose
// process it can bounce. Narrows execRouteBase to a socket upstream;
// unconditionally in scope, opt-in or not (this is the original, PR #16
// shape).
func execSyncable(rt registry.Route) bool {
	return execRouteBase(rt) && rt.Socket != ""
}

// execAddrCandidate: the TCP-addr exec shape (issue #18) — an
// app-supervised instance family carlos routes to but neither spawns nor
// owns the process of (titogo's router fleet is the motivating case:
// titogo-router + controld own the instance processes, carlos just
// proxies to 127.0.0.1:<port>). Narrows execRouteBase to an addr upstream
// with no socket.
//
// This predicate is the ROUTE-SHAPE half only — it says nothing about
// whether the route is actually in scope this pass. Unlike execSyncable,
// that also requires the app's default bundle to carry "exec_delivery":
// "file" (Manifest.ExecDelivery): the reader of the file this shape
// produces is the app's OWN supervisor, not carlos, so writing it for an
// app that never reads it would be dead weight at best and, if the app's
// supervisor treats the file's mere presence or mtime as a restart
// signal, an unwanted bounce at worst. See SyncExec's checkOptedIn/
// inScope closures, which gate this predicate on that opt-in.
func execAddrCandidate(rt registry.Route) bool {
	return execRouteBase(rt) && rt.Socket == "" && rt.Addr != ""
}

// syncExecHost converges one route's config file. m == nil means the
// manifest object is absent from the bucket: remove the file (sync owns
// the namespace; a file with no manifest is a leftover, and leaving it
// would keep dead config flowing into spawns). key is the default
// bundle's key, Key(acct, app) — the only key whose absence can reach
// this branch — included in the removal log line so cause (which bucket
// key came back absent) and effect (which file got removed) land
// together on one line, instead of requiring a reader to cross-reference
// the fetch-side log.
//
// bounce may be nil: bounceLogged treats that as "nothing to call", which
// is how a TCP-addr (issue #18) route's file gets converged or removed
// exactly like a socket-exec route's — same write/rename/remove path,
// same logging — while never restarting anything, because carlos does
// not own that process. The caller (SyncExec) passes nil for those routes
// structurally, not a flag this function branches on.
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
	// Where sync.go has its defaultMissing/lostKeys guard, this path has
	// nothing — deliberately. That guard exists because /etc/carlos/apps
	// files may be HAND-STAGED, so a bound-environment-only merged view
	// dropping keys could delete config no one put in the bucket. This
	// file is sync-owned by construction: every byte in it was rendered by
	// a previous pass of this function from a manifest. A merged view that
	// drops keys is therefore correct convergence, not truncation — and
	// the instance's own <host>.env, the one file here that IS
	// hand-staged, is a separate file layered on top at spawn and never
	// read or written by this sweep.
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
