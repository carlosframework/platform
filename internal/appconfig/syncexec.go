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
// "", Socket == "", Addr != "") whose BOUND BUNDLE has opted in via the
// additive "exec_delivery": "file" manifest field (Manifest.ExecDelivery)
// gets the identical file, materialized with the same layering guarantees,
// environments-awareness, reap discipline, and mass-removal/path-traversal
// guards as a socket-exec route — but is NEVER bounced (see syncExecHost
// and execAddrCandidate): carlos routes to these processes without
// spawning or owning them, so the restart half belongs to the app's own
// supervisor. An un-opted TCP-addr route is skipped exactly as before this
// case existed — see execAddrCandidate and SyncExec's checkOptedIn closure.
//
// "Bound bundle" is issue #195: the flag is read from the route's named
// environment when that bundle STATES a value, and from the app's default
// bundle otherwise. Before that it was app-level only, so opting one
// relay route in wrote a file for every other TCP-addr route of the same
// app — a fleet-wide switch thrown to deliver one service's credential.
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
	"sort"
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
	// hostSet names every route on this box, in or out of scope, so the
	// namespace-collision guard below sees a route x.config even though
	// x.config itself may never reach syncExecHost. Built once: the guard
	// runs once per in-scope route in the materialization loop, and every
	// route's Host is fixed for the pass.
	hostSet := make(map[string]bool, len(routes))
	for _, rt := range routes {
		hostSet[rt.Host] = true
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
	// optedInRes is checkOptedIn's cached verdict. known is false ONLY for
	// a fetch error: v is a placeholder in that case, never a
	// determination — see checkOptedIn's def.err branch for why that
	// distinction matters to the stale-file notice below.
	type optedInRes struct {
		v     bool
		known bool
	}
	// optKey keys the opt-in decision on the BUNDLE a route's config
	// actually resolves through, not on the app alone (issue #195). Two
	// routes of one app bound to different environments can now differ, so
	// the cache — and the once-per-pass logs below — must too.
	type optKey struct{ acct, app, env string }
	// optedIn caches the exec_delivery decision so a box with many TCP-addr
	// routes on one bundle doesn't cost more than one manifest read for it
	// (loadDefault/loadEnvBundle already dedupe the fetches; this dedupes
	// the value-interpretation, including the logs below, which must fire
	// at most once per (acct, app, env) per pass, not once per route).
	optedIn := map[optKey]optedInRes{}
	// envBundles caches the named-bundle read the same way loadDefault
	// caches the default's, and for the same reason.
	type envRes struct {
		m     *Manifest
		found bool
		err   error
	}
	envBundles := map[optKey]envRes{}
	loadEnvBundle := func(acct, app, env string) envRes {
		k := optKey{acct, app, env}
		if e, done := envBundles[k]; done {
			return e
		}
		m, found, err := getIfExistsAt(ctx, s, EnvironmentKey(acct, app, env))
		if err != nil {
			err = fmt.Errorf("%s/%s (environment %q): config fetch failed: %w", acct, app, env, err)
		}
		e := envRes{m: m, found: found, err: err}
		envBundles[k] = e
		return e
	}
	checkOptedIn := func(acct, app, env string) optedInRes {
		k := optKey{acct, app, env}
		if c, done := optedIn[k]; done {
			return c
		}
		var c optedInRes
		// The route's OWN bundle first, and only when it STATES something:
		// a named bundle silent on the field inherits the app default,
		// exactly as a key it does not set inherits the default bundle's
		// value. Absence is inheritance, never "off" — an operator who has
		// never mentioned exec_delivery in a bundle has not asked for
		// delivery to stop.
		decided := false
		if env != "" {
			eb := loadEnvBundle(acct, app, env)
			switch {
			case eb.err != nil:
				// NOT a determination — the same contract the default
				// bundle's fetch-failure branch below gives: say so loudly,
				// leave every file alone, retry next pass.
				fmt.Printf("  %s/%s: exec_delivery unresolved for environment %q (config fetch failed), leaving this bundle's TCP-addr route file(s) as-is: %v\n", acct, app, env, eb.err)
				c, decided = optedInRes{v: false, known: false}, true
			case eb.found && eb.m.ExecDelivery == ExecDeliveryFile:
				c, decided = optedInRes{v: true, known: true}, true
			case eb.found && eb.m.ExecDelivery != "":
				// A value THIS binary doesn't understand, in a bundle that
				// does state one: a statement, so it decides — treated as
				// not opted in, loudly, once per bundle per pass, never a
				// hard failure (additive discipline, CLAUDE.md).
				fmt.Printf("  %s/%s: config: exec_delivery %q in environment %q is not a value this binary understands — ignoring it (not opted in); upgrade carlos if this is expected\n", acct, app, eb.m.ExecDelivery, env)
				c, decided = optedInRes{v: false, known: true}, true
			}
			// found-but-silent, and absent, both fall through to the app
			// default. A bundle bound but MISSING is a defect the route's
			// own resolution reports (LoadMerged refuses it) and its file is
			// left as-is there — the verdict reached here never gets to a
			// write in that case.
		}
		if decided {
			optedIn[k] = c
			return c
		}
		def := loadDefault(acct, app)
		switch {
		case def.err != nil:
			// NOT a determination: this app may well be opted in and this
			// box just failed to see it this pass — indistinguishable here
			// from any other route's ordinary fetch-failure blip. Silence
			// would mean an opted-in app's delivery can stall with zero
			// trace in the log, on the exact path this feature exists to
			// light up, so say so loudly — the same "unresolved, left
			// as-is" contract the resolution loop below already gives a
			// bound-group fetch failure.
			//
			// It is safe to leave any existing file exactly as it is
			// regardless of how long this persists: NOT because a fetch
			// failure and "never opted in" are indistinguishable (they
			// aren't, that's the whole point of this branch existing
			// separately from the ones below) but because reapConfigEnv
			// keys on ROUTE EXISTENCE, never on scope (its live map is
			// built from every route's Host, full stop — see its own doc
			// comment). A route that drops out of scope for one pass, for
			// ANY reason, is simply not visited by the resolution loop,
			// the materialization loop, or reap; its file is untouched by
			// construction, not because this function decided to spare
			// it. Next pass retries from scratch.
			fmt.Printf("  %s/%s: exec_delivery unresolved (config fetch failed), leaving this app's TCP-addr route file(s) as-is: %v\n", acct, app, def.err)
			c = optedInRes{v: false, known: false}
		case !def.found:
			c = optedInRes{v: false, known: true}
		case def.m.ExecDelivery == ExecDeliveryFile:
			c = optedInRes{v: true, known: true}
		case def.m.ExecDelivery == "":
			c = optedInRes{v: false, known: true}
		default:
			// A manifest a NEWER carlos wrote with a value THIS binary
			// doesn't understand must not brick this box's sync (additive
			// discipline, CLAUDE.md) — ignore it, loudly, once, and treat
			// the app as not opted in rather than refusing the whole pass.
			fmt.Printf("  %s/%s: config: exec_delivery %q in the default bundle is not a value this binary understands — ignoring it (not opted in); upgrade carlos if this is expected\n", acct, app, def.m.ExecDelivery)
			c = optedInRes{v: false, known: true}
		}
		optedIn[k] = c
		return c
	}
	// inScope is the single door both loops below use to decide whether a
	// route is in scope this pass, and — for the addr and sidecar shapes —
	// that it must never be bounced. One function so the two loops
	// structurally cannot diverge on either question (see the "if they
	// ever diverge" comment on the second loop's map lookup, which depends
	// on the same key having been computed the same way here).
	//
	// sidecarShape never bounces for a DIFFERENT reason than addrShape
	// does: carlos owns a sidecar's process (unlike the addr shape, whose
	// app-supervised process carlos never touches), but Bounce alone has
	// no way back for a worker — nothing dials one the way a request
	// dials an instance, so an automatic bounce here would either strand
	// an always-on sidecar until the agent restarts or leave a
	// hibernating one silent until its schedule next comes due, on every
	// ordinary config-sync pass. Restarting a sidecar on purpose is
	// `carlos restart -app X` (host/restart.go), which pairs the stop
	// with an explicit wake; this pass only ever writes the file.
	inScope := func(rt registry.Route) (ok, addrShape, sidecarShape bool) {
		if execSyncable(rt) {
			return true, false, false
		}
		if execSidecarCandidate(rt) {
			return true, false, true
		}
		if execAddrCandidate(rt) && checkOptedIn(release.RouteAccount(rt), rt.App, rt.Environment).v {
			return true, true, false
		}
		return false, false, false
	}
	for _, rt := range routes {
		if in, _, _ := inScope(rt); !in {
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
		in, addrShape, sidecarShape := inScope(rt)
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
		// Namespace-collision guard, checked before EITHER shape can reach
		// syncExecHost below (the single call site both shapes share): if a
		// route "<rt.Host>.config" also lives on this box, its hand-staged
		// instance env (<host>.env for THAT route) is named
		// "<rt.Host>.config.env" — byte-identical to what converging rt
		// would write here. Refuse loudly rather than clobber another
		// owner's file; see reapConfigEnv's twin guard for the
		// deletion-side half of the same hazard.
		if hostSet[rt.Host+".config"] {
			fmt.Printf("  %s: not converging — route %q exists on this box and %s%s is its instance-env file (<host>.env); refusing to write into another owner's namespace\n", rt.Host, rt.Host+".config", rt.Host, configEnvSuffix)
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
		// contract does the rest. Same shape for the header: addrShape
		// routes get execAddrConfigHeader, socket routes get "" (no
		// header at all) — see execAddrConfigHeader's doc comment for why
		// this must never apply to the socket shape.
		//
		// sidecarShape ALSO gets nil in bounce's place, but for the
		// opposite reason addrShape does: carlos owns this process, but
		// Bounce cannot safely stand in for a wake here — see inScope's
		// doc comment. No header either; a sidecar's file is read by
		// ExecBackend.instanceEnv, the same reader an instance's is.
		hostBounce := bounce
		header := ""
		switch {
		case addrShape:
			hostBounce = nil
			header = execAddrConfigHeader
		case sidecarShape:
			hostBounce = nil
		}
		syncExecHost(rt, r.m, Key(k.acct, k.app), priv, dataDir, hostBounce, header)
	}
	// Stale-secrets notice (issue #18 design ruling, ratified 2026-08-03
	// review): an addr-shaped route whose app is DEFINITIVELY not opted in
	// this pass (off, never configured, or an unrecognized exec_delivery
	// value — checkOptedIn's known == true, as opposed to a transient
	// fetch error) but still has a route row keeps any earlier
	// <host>.config.env EXACTLY as it is: it was never added to
	// inScope/resolved above, so neither the resolution loop nor the
	// materialization loop touched it, and reap (below) never removes a
	// file whose route still has a row.
	//
	// RULING: do not auto-delete it. Removing the file would change what
	// the app's OWN supervisor layers in on its next respawn — a live
	// environment change caused by a flag flip, taking effect at a moment
	// carlos does not control and cannot announce, with no bounce (there
	// never is one for this shape) to make it observable. That is worse
	// than a stale file. It is also consistent with every other
	// ineligibility transition in this file: a route losing
	// Status: "ready" or gaining Platform: true doesn't get its file
	// deleted either, only stops being written to.
	//
	// BUT staying silent about it is wrong, more than for those other
	// transitions, because this file holds DECRYPTED secrets, and once an
	// app opts out nothing will EVER update it again: rotate a secret in
	// the bucket afterward and this file keeps serving yesterday's
	// plaintext, indefinitely, with carlos reporting nothing. "Off" reads
	// to an operator as "stop delivering config"; what it actually does
	// is "freeze whatever was last delivered, forever". Name the file and
	// the manual remedy, once per pass, so an operator doesn't mistake
	// the one for the other — the remedy has to be manual (delete it once
	// the app's own supervisor has stopped reading it) because carlos has
	// no way to know when that is.
	for _, rt := range routes {
		if !execAddrCandidate(rt) {
			continue
		}
		c := checkOptedIn(release.RouteAccount(rt), rt.App, rt.Environment)
		if c.v || !c.known {
			continue
		}
		path := filepath.Join(dataDir, rt.Host+configEnvSuffix)
		if _, err := os.Stat(path); err != nil {
			continue // nothing was ever staged for this route: nothing to warn about
		}
		fmt.Printf("  %s: exec_delivery is off (or was never set) but %s still exists from an earlier opt-in — it holds DECRYPTED secrets and carlos will never update or remove it while this app stays un-opted-in; delete it by hand once the app's own supervisor has stopped reading it\n", rt.Host, path)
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

// execRouteBase is the lifecycle-managed-instance shape every exec route
// kind shares: the unit path's syncable() exclusions, narrowed to
// non-unit backing (unit routes belong to the root adopt path). Neither
// SyncExec eligibility case on its own — see execSyncable, execAddrCandidate
// and execSidecarCandidate, which each narrow it by upstream shape.
//
// Kind "sidecar" is included alongside "instance" (Task 11, design §9.1):
// this is the direct replacement for the hand-staged
// <host>-sidecar.env — `carlos env set` must reach a sidecar, secrets are
// sealed and delivered the same way an instance's are, and the file this
// predicate gates is exactly what ExecBackend.instanceEnv reads at
// StartWorker's spawn. Every other clause is untouched: a sidecar row is
// still excluded by Platform, a non-ready Status, or Backing ==
// BackingUnit, same as an instance would be.
func execRouteBase(rt registry.Route) bool {
	return (rt.Kind == "instance" || rt.IsSidecar()) && rt.App != "" && !rt.Platform &&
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

// execSidecarCandidate: the standalone-worker exec shape (Task 11, design
// §9.1) — a sidecar row carries neither Socket nor Addr by construction
// (sidecarRouteFor's contract: a sidecar binds nothing and nothing dials
// it), so it can never satisfy execSyncable or execAddrCandidate; this is
// its own narrowing of execRouteBase, keyed on Kind alone.
//
// Unconditionally in scope, like execSyncable and UNLIKE execAddrCandidate:
// a sidecar's process is spawned and owned by THIS box's activator
// (ExecBackend.StartWorker), the same as a socket-exec instance, so there
// is no "app-supervised, may not read the file" case here to opt into —
// carlos always owns delivery for a route it owns the process of.
func execSidecarCandidate(rt registry.Route) bool {
	return execRouteBase(rt) && rt.IsSidecar()
}

// ExecConfigApps is the distinct (account, app) set the agent's fast
// generation loop (host package) polls: every app with at least one route
// SyncExec could deliver config to. Accounts are resolved through
// release.RouteAccount, the same way every other read of a route's account
// resolves, so the key the loop watches is the key a write actually touches.
//
// The SHAPE half only — the TCP-addr case's opt-in (Manifest.ExecDelivery)
// is NOT consulted, because consulting it costs a bucket read per app,
// which is exactly what the fast loop exists to avoid. The cost of that
// choice is bounded: polling an un-opted app's generation is one wasted
// small read per tick, and the SyncExec pass a change triggers applies the
// opt-in properly before writing anything.
//
// execSidecarCandidate is included alongside execSyncable and
// execAddrCandidate (Task 11 fix round 1): left out, a sidecar-only app's
// config — delivered by a direct-bucket write that never bumps
// control/serial, exactly what the pinfra scripts do — would fall back to
// the hourly floor while an instance next to it converges on this loop's
// fast cadence. Not an error, just work happening late; the same
// half-migrated-consumer shape this branch has repeatedly found. Costs
// nothing extra to include unconditionally: a sidecar's process is spawned
// and owned by carlos exactly like a socket-exec instance's (see
// execSidecarCandidate's own doc comment), so there is no opt-in question
// to defer here the way there is for the addr shape.
//
// Exported from THIS file, beside the predicates it composes, so the loop's
// notion of eligibility can never drift from SyncExec's own — an app the
// loop watched but SyncExec skipped would burn reads forever, and an app it
// didn't watch would silently fall back to the hourly pass.
func ExecConfigApps(routes []registry.Route) [][2]string {
	seen := map[[2]string]bool{}
	var out [][2]string
	for _, rt := range routes {
		if !execSyncable(rt) && !execAddrCandidate(rt) && !execSidecarCandidate(rt) {
			continue
		}
		k := [2]string{release.RouteAccount(rt), rt.App}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	// Sorted so the loop's per-tick read order — and any log line built
	// from it — is stable across passes, where registry order is not.
	sort.Slice(out, func(i, j int) bool {
		if out[i][0] != out[j][0] {
			return out[i][0] < out[j][0]
		}
		return out[i][1] < out[j][1]
	})
	return out
}

// execAddrConfigHeader is prepended to a TCP-addr (issue #18) route's
// <host>.config.env — and ONLY that shape. RenderEnv itself stays
// header-free, deliberately: it is shared by sync.go's unit path AND this
// file's socket-exec path, and either one growing a header would change
// the byte content of every EXISTING file of that shape on upgrade —
// sync.go's own comment on lostKeys already weighs a "# managed by
// carlos" marker for the unit path and rejects it for exactly this
// churn. The socket-exec shape has the same installed-base problem: every
// currently-running instance's file would look "changed" on the pass
// after this ships, and — unlike the addr shape — a socket route DOES
// bounce on a content change, so that churn would restart every
// socket-exec instance on the fleet once, for a comment. The addr shape
// has no installed base at all (this is its first pass ever) and never
// bounces, so the header costs it nothing.
//
// Format: "#"-prefixed and blank lines are the universal EnvironmentFile
// comment convention — systemd's own EnvironmentFile= parser skips them,
// and this repo's own guard for the unit path, lostKeys (sync.go),
// already relies on exactly that tolerance when parsing a hand-staged
// file. The issue #18 design comment specifies titogo's controld layers
// this file the same way systemd's EnvironmentFile= does (default bundle
// under the app-supervisor's own env), so a plain KEY=value-plus-#-comments
// reader is the assumed parse contract on that side too; this repo has no
// titogo checkout to verify it against directly, so treat this as an
// assumption to confirm against titogo's actual parser before or during
// the app-half PR, not a verified fact.
const execAddrConfigHeader = `# Written by carlos (SyncExec, issue #18). Carlos may overwrite or remove
# this file on any future sync pass, but NEVER restarts this process because
# of it — carlos does not own it. This app's own supervisor owns restarts
# and must notice and act on changes here on its own schedule.
`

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
//
// header is prepended to the rendered content when non-empty
// (execAddrConfigHeader for the addr shape, "" for socket — see that
// constant's doc comment for why the two must never be swapped or
// unified) — folded into the SAME diff/write/rename path as the vars
// themselves, so a header-only change (e.g. its text edited in a future
// release) converges exactly like a var change would, once.
func syncExecHost(rt registry.Route, m *Manifest, key string, priv *ecdh.PrivateKey, dataDir string, bounce func(host string) error, header string) {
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
	// Deliberately NOT run through applyAgentVars (sync.go, spec §7.3):
	// this is <host>.config.env, one layer under the socket-exec
	// instance's own <host>.env, and the activator applies withVar/
	// withoutVars to CARLOS_PURGE at spawn time (backend_exec.go's
	// Start) — cache-CONDITIONAL, set only when b.Cache != nil. Baking
	// CARLOS_PURGE=header into this file unconditionally would make the
	// var dishonest on disk on a cacheless box, the exact failure mode
	// agent-ownership exists to prevent. The asymmetry with sync.go's
	// unit path (which does apply it, unconditionally, because cache
	// construction is unconditional there) is correct; do not "fix" it.
	rendered, err := RenderEnv(m, priv)
	if err != nil {
		fmt.Printf("  %s: render config: %v\n", rt.Host, err)
		return
	}
	if header != "" {
		rendered = append([]byte(header), rendered...)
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
		if asInstanceEnvHost := strings.TrimSuffix(e.Name(), ".env"); live[asInstanceEnvHost] {
			// The name is ambiguous: <x>.config.env is host x's sync-owned
			// config file AND host x.config's hand-staged instance env
			// (<host>.env). With no route x but a live route x.config, the
			// bytes on disk may be the latter — another owner's file, never
			// deleted here.
			fmt.Printf("  %s: not reaped — live route %q claims this name as its instance env\n", e.Name(), asInstanceEnvHost)
			continue
		}
		if err := os.Remove(filepath.Join(dataDir, e.Name())); err != nil {
			fmt.Printf("  %s: remove orphaned config file: %v\n", host, err)
			continue
		}
		fmt.Printf("  %s: no route on this box, removed its config file\n", host)
	}
}
