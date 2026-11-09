package appconfig

import (
	"context"
	"sort"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The shared delivery classifier (spec 2026-11-08-console-secrets-design.md,
// "How Save applies"): for one config write, where does each route it
// reaches stand? The CLI's restart notice (AwaitingRestart, a projection of
// this) and the console's Save outcome are the same computation, so the two
// cannot disagree about a route.

// ReachShape is the delivery shape of a route, one per row of the spec's
// table. Closed: "unit", "stamped", "socket", "sidecar", "addr".
type ReachShape string

const (
	ReachShapeUnit    ReachShape = "unit"    // carlos-app@ unit (Backing == BackingUnit)
	ReachShapeStamped ReachShape = "stamped" // stampedForDelivery
	ReachShapeSocket  ReachShape = "socket"  // execSyncable
	ReachShapeSidecar ReachShape = "sidecar" // execSidecarCandidate
	ReachShapeAddr    ReachShape = "addr"    // execAddrCandidate
)

// ReachBucket names the spec's five buckets.
type ReachBucket int

const (
	ReachSelf     ReachBucket = 1 // delivery restarts it
	ReachCarloku  ReachBucket = 2 // always empty in this slice
	ReachYours    ReachBucket = 3 // the file lands, nothing here restarts it
	ReachStarting ReachBucket = 4 // picks it up when it starts
	ReachUnseen   ReachBucket = 5 // a record with no route on this box
)

// ReachHow says how a ReachYours route gets restarted.
type ReachHow string

const (
	ReachHowAddr    ReachHow = "addr"    // restart it the way you started it
	ReachHowSidecar ReachHow = "sidecar" // check Running
)

// ReachWhy says why a ReachStarting route is waiting.
type ReachWhy string

const (
	ReachWhyAsleep     ReachWhy = "asleep"
	ReachWhyNotRunning ReachWhy = "not-running"
)

// ReachHost is one route the write reaches. Unit is carried for the
// AwaitingRestart projection (RestartHost.Unit decides the remedy).
type ReachHost struct {
	Host  string
	Unit  string
	Shape ReachShape
	How   ReachHow
	Why   ReachWhy
}

// ReachRecord is one provision record of the app: fleet-wide, no shape.
type ReachRecord struct{ Host, Environment string }

// HostFact holds only what a qualifying box report established for a host.
// The zero value is "unknown", never "awake and unmanaged" by assertion:
// unknown management sends a sidecar to ReachYours, unknown sleep leaves a
// route in its shape's bucket.
type HostFact struct{ Managed, Asleep bool }

// ReachFacts are the sources beyond this box's registry.
type ReachFacts struct {
	Records         []ReachRecord // every provision record of the app
	RecordsComplete bool          // false: the listing failed or was truncated
	Hosts           map[string]HostFact
}

// WriteReach is ClassifyWrite's answer. Every reached route is in exactly
// one of Self, Yours, Starting, Blocked, Unresolved or Undelivered; Unseen
// holds record hosts with no route in the registry it was shown. A route
// whose touched keys are all shadowed above the written bundle is in none.
type WriteReach struct {
	Self, Carloku, Yours, Starting []ReachHost // Carloku is always empty in this slice
	Unseen                         []string
	Blocked                        []BlockedHost
	Unresolved                     []ReachHost
	Undelivered                    []string
	RecordsComplete                bool

	// legacy is the restart notice as AwaitingRestart has always computed
	// it, decided in the same pass from the same reads. It is not read off
	// the buckets because the legacy predicates overlap the exclusive
	// shapes (a sidecar row with an Addr) and the buckets are stricter
	// (an owned environment's default read, a config name collision).
	legacy RestartPending
}

// reachShape is the one place a route's delivery shape is decided, in the
// order the passes themselves decide it: stamped before the carlos-app@
// unit (stampedForDelivery excludes a unit-backed stamp, which stays on the
// carlos-app@ path), and SyncExec's inScope order for the exec shapes
// (socket, then sidecar, then addr). ok is false for a route no pass
// delivers config to at all.
func reachShape(rt registry.Route) (ReachShape, bool) {
	switch {
	case stampedForDelivery(rt):
		return ReachShapeStamped, true
	case unitDelivered(rt) && rt.Backing == registry.BackingUnit:
		return ReachShapeUnit, true
	case execSyncable(rt):
		return ReachShapeSocket, true
	case execSidecarCandidate(rt):
		return ReachShapeSidecar, true
	case execAddrCandidate(rt):
		return ReachShapeAddr, true
	}
	return "", false
}

// ClassifyWrite sorts every route a config write to app's envName bundle
// ("" = the default) reaches into the spec's buckets. keys are the var
// names the write touched (set and unset together); an empty slice disables
// the shadowing test, as in AwaitingRestart.
//
// Sources, and their limits:
//   - routes: the registry of THIS box only. A route on another box is not
//     here, which is why Unseen exists and why callers say what they looked
//     at.
//   - facts.Records: the app's provision records, fleet-wide, with no route
//     shape. A record host with no route here goes to Unseen: unknown,
//     never unused. RecordsComplete false means the listing itself was
//     short, and is passed through for the caller to say so.
//   - facts.Hosts: box status reports, possibly incomplete or stale.
//     Incomplete means unknown: no fact is never "asleep" and never
//     "managed".
//
// Per route, in order: the (acct, app) and environment narrowing; an owned
// environment's standalone boundary; the door-side rails (Blocked, stamped
// only); the bound bundle's read (Unresolved when it fails or is missing);
// then per shape, the addr opt-in (Undelivered when off) or the layers the
// self-delivering passes need (Unresolved when one will not read); the
// shadowing test; SyncExec's config name collision guard for the exec
// shapes (Unresolved); the bucket. The legacy notice Pending projects is
// decided in the same pass from the same reads (WriteReach.legacy).
func ClassifyWrite(ctx context.Context, s release.Store, routes []registry.Route, facts ReachFacts, acct, app, envName string, keys []string) WriteReach {
	out := WriteReach{RecordsComplete: facts.RecordsComplete}
	// The door-side rails over the full box list; a blocked host is
	// reported only once the loop below has established that this write
	// reaches it (environment narrowing, and an owned environment's
	// standalone boundary).
	blocked := map[string]string{}
	for _, b := range BlockedStamps(routes, acct, app, envName) {
		blocked[b.Host] = b.Reason
	}
	// The instance layer, through the same loader the sweeps use, so this
	// classification and the passes that write the files agree about what
	// sits above a bundle. Lives for one call, like the caches below.
	overlayFor := instanceOverlayLoader(ctx, s)
	// Every host on the box, for SyncExec's config name collision guard.
	hostSet := routeHostSet(routes)
	// One read per bundle per call, however many routes share it.
	var (
		defM     *Manifest
		defFound bool
		defErr   error
		defDone  bool
	)
	loadDefault := func() (*Manifest, bool, error) {
		if !defDone {
			defM, defFound, defErr = getIfExists(ctx, s, acct, app)
			defDone = true
		}
		return defM, defFound, defErr
	}
	type envRes struct {
		m     *Manifest
		found bool
		err   error
	}
	envBundles := map[string]envRes{}
	loadEnv := func(env string) envRes {
		if e, done := envBundles[env]; done {
			return e
		}
		m, found, err := getIfExistsAt(ctx, s, EnvironmentKey(acct, app, env))
		e := envRes{m: m, found: found, err: err}
		envBundles[env] = e
		return e
	}
	// above lists the layers over the written bundle for a route bound to
	// env: a default-bundle write sits under the named bundle and the
	// instance overlay, a named-bundle write under the overlay alone.
	above := func(env string, eb envRes, inst *Manifest) []*Manifest {
		var l []*Manifest
		if envName == "" && env != "" {
			l = append(l, eb.m)
		}
		return append(l, inst)
	}

	for _, rt := range routes {
		// A route that is not ready is delivered by no pass now, and by its
		// shape's pass once it is: its shape is read off a ready copy, so the
		// predicates are not restated, and it lands in Starting/"not-running"
		// rather than in no list (no absence claims). Never addr: an addr
		// process is its supervisor's, and the notice has never named a
		// not-ready addr route.
		notReady := rt.Status != "" && rt.Status != "ready"
		probe := rt
		if notReady {
			probe.Status = "ready"
		}
		shape, ok := reachShape(probe)
		if !ok || rt.App != app || release.RouteAccount(rt) != acct || (notReady && shape == ReachShapeAddr) {
			continue
		}
		// Which routes a write REACHES. A named bundle is read by the
		// routes bound to it and by nothing else. The default bundle is
		// read by every route of the app, bound or not, because a named
		// bundle is an overlay ON it (environments.go, LoadMerged).
		if envName != "" && rt.Environment != envName {
			continue
		}
		h := ReachHost{Host: rt.Host, Unit: rt.Unit, Shape: shape}
		if notReady {
			// Carried on an Unresolved entry too: the route is waiting to
			// start as well as unreadable.
			h.Why = ReachWhyNotRunning
		}
		// The legacy notice's view of this route (AwaitingRestart before
		// this classifier): the addr predicate and the stamped one, on the
		// row as it is. Kept beside the exclusive shape because the two
		// predicates can overlap with others (a sidecar row carrying an
		// Addr is also an addr candidate), and Pending must say exactly
		// what the notice always said.
		legacyAddr := execAddrCandidate(rt)
		legacyStamped := stampedForDelivery(rt)
		notice := legacyAddr || legacyStamped
		eb := envRes{}
		def := loadDefault
		standalone := false
		if rt.Environment != "" {
			eb = loadEnv(rt.Environment)
			// An OWNED environment is standalone (team-scoped credentials
			// §3): a default-bundle write reaches none of its routes, and
			// its opt-in never inherits the default bundle's. A bundle that
			// cannot be read decides nothing here.
			if eb.err == nil && eb.found && eb.m.Owned() {
				if envName == "" {
					continue
				}
				def = standaloneDefault
				standalone = true
			}
		}
		// Blocked is decided before bundle resolution (spec §3.4 of the
		// named-unit design): a route the root pass will refuse is reported
		// as blocked, not as healthy and not as unresolved. Keyed by host,
		// which a registry holds once; only ready stamped routes are named.
		if reason, bad := blocked[rt.Host]; bad {
			out.Blocked = append(out.Blocked, BlockedHost{Host: rt.Host, Reason: reason})
			out.legacy.Blocked = append(out.legacy.Blocked, BlockedHost{Host: rt.Host, Reason: reason})
			continue
		}
		if rt.Environment != "" && (eb.err != nil || !eb.found) {
			// A bound bundle that will not read, or does not exist: LoadMerged
			// refuses the route and every pass leaves its file as it was.
			// Nothing was delivered, and the route is not fine either.
			out.Unresolved = append(out.Unresolved, h)
			if notice {
				out.legacy.Unresolved = append(out.legacy.Unresolved, rt.Host)
			}
			continue
		}
		// The layers every outcome below is decided from, each read at most
		// once per call (the loaders cache).
		var (
			v        execDeliveryVerdict
			vErr     error
			vDone    bool
			inst     *Manifest
			instErr  error
			instDone bool
		)
		verdict := func() (execDeliveryVerdict, error) {
			if !vDone {
				v, vErr = resolveExecDelivery(eb.m, eb.found, def)
				vDone = true
			}
			return v, vErr
		}
		overlay := func() (*Manifest, error) {
			if !instDone {
				inst, _, instErr = overlayFor(acct, app, rt.Host)
				instDone = true
			}
			return inst, instErr
		}
		shadowed := func() bool {
			m, _ := overlay()
			return len(keys) > 0 && allShadowed(keys, above(rt.Environment, eb, m)...)
		}

		// The legacy notice, decided exactly as AwaitingRestart always has.
		if notice {
			switch {
			case legacyStamped:
				// Delivered and restarted by the root pass; named only when a
				// layer it renders from will not resolve.
				if _, err := verdict(); err != nil {
					out.legacy.Unresolved = append(out.legacy.Unresolved, rt.Host)
				} else if _, _, err := loadDefault(); !standalone && err != nil {
					out.legacy.Unresolved = append(out.legacy.Unresolved, rt.Host)
				} else if _, err := overlay(); err != nil {
					out.legacy.Unresolved = append(out.legacy.Unresolved, rt.Host)
				}
			default:
				if v, err := verdict(); err != nil {
					out.legacy.Unresolved = append(out.legacy.Unresolved, rt.Host)
				} else if !v.On {
					out.legacy.Undelivered = append(out.legacy.Undelivered, rt.Host)
				} else if len(keys) == 0 {
					out.legacy.Hosts = append(out.legacy.Hosts, RestartHost{Host: rt.Host, Unit: rt.Unit})
				} else if _, err := overlay(); err != nil {
					out.legacy.Unresolved = append(out.legacy.Unresolved, rt.Host)
				} else if !shadowed() {
					out.legacy.Hosts = append(out.legacy.Hosts, RestartHost{Host: rt.Host, Unit: rt.Unit})
				}
			}
		}

		// SyncExec refuses to write a route's file when another route on
		// this box owns that name (configNameCollides): nothing is delivered
		// to an exec shape that collides, so it is not fine either.
		execShape := shape == ReachShapeSocket || shape == ReachShapeSidecar || shape == ReachShapeAddr
		collides := execShape && configNameCollides(hostSet, rt.Host)

		if shape == ReachShapeAddr {
			v, err := verdict()
			if err != nil {
				out.Unresolved = append(out.Unresolved, h)
				continue
			}
			// Not opted in, including the Unknown case, which decides
			// "off": no pass delivers a file to this route.
			if !v.On {
				out.Undelivered = append(out.Undelivered, rt.Host)
				continue
			}
			// The overlay is consulted only when the shadowing test could
			// change the verdict: an empty keys asks it nothing.
			if len(keys) > 0 {
				if _, err := overlay(); err != nil {
					out.Unresolved = append(out.Unresolved, h)
					continue
				}
				if shadowed() {
					continue
				}
			}
			if collides {
				out.Unresolved = append(out.Unresolved, h)
				continue
			}
			// An addr route's process is the app's own supervisor's; a
			// sleep fact does not change who restarts it.
			h.How = ReachHowAddr
			out.Yours = append(out.Yours, h)
			continue
		}

		// The self-delivering shapes (stamped, unit, socket, sidecar). Both
		// passes read the default bundle before any named one, an owned one
		// included (sync.go, SyncExec, loadMergedETags), and the instance
		// overlay; when either will not read they deliver nothing, so they
		// restart nothing.
		if _, _, err := loadDefault(); err != nil {
			out.Unresolved = append(out.Unresolved, h)
			continue
		}
		if _, err := overlay(); err != nil {
			out.Unresolved = append(out.Unresolved, h)
			continue
		}
		// Shadowed: the merged file is byte-identical, the pass writes
		// nothing and restarts nothing. Not reported at all.
		if shadowed() {
			continue
		}
		if collides {
			out.Unresolved = append(out.Unresolved, h)
			continue
		}
		fact := facts.Hosts[rt.Host] // a nil map reads as no fact
		bucket := ReachSelf
		if shape == ReachShapeSidecar && !fact.Managed {
			// Only a box whose rollout manager manages the sidecar restarts
			// it on delivery; unknown is not managed.
			bucket = ReachYours
			h.How = ReachHowSidecar
		}
		// Starting overrides Self and a sidecar's Yours; never addr (above).
		// A sleep fact never moves a ready stamped route (its unit is
		// restarted by the root pass whatever the activator thinks); a
		// not-ready one of any shape here is waiting to start.
		switch {
		case fact.Asleep && shape != ReachShapeStamped:
			bucket, h.How, h.Why = ReachStarting, "", ReachWhyAsleep
		case notReady:
			bucket, h.How, h.Why = ReachStarting, "", ReachWhyNotRunning
		}
		switch bucket {
		case ReachSelf:
			out.Self = append(out.Self, h)
		case ReachYours:
			out.Yours = append(out.Yours, h)
		case ReachStarting:
			out.Starting = append(out.Starting, h)
		}
	}

	// Unseen: record hosts with no route in what this call was shown, under
	// the same environment narrowing, owned-environment rule and shadowing
	// test as a route. A layer that will not read leaves the host in Unseen:
	// unknown, never dropped.
	local := map[string]bool{}
	for _, rt := range routes {
		local[rt.Host] = true
	}
	seen := map[string]bool{}
	for _, rec := range facts.Records {
		if rec.Host == "" || local[rec.Host] || seen[rec.Host] {
			continue
		}
		if envName != "" && rec.Environment != envName {
			continue
		}
		eb := envRes{}
		if rec.Environment != "" {
			eb = loadEnv(rec.Environment)
			if eb.err == nil && eb.found && eb.m.Owned() && envName == "" {
				continue
			}
		}
		if len(keys) > 0 && eb.err == nil {
			inst, _, instErr := overlayFor(acct, app, rec.Host)
			if instErr == nil && allShadowed(keys, above(rec.Environment, eb, inst)...) {
				continue
			}
		}
		seen[rec.Host] = true
		out.Unseen = append(out.Unseen, rec.Host)
	}

	// Sorted so a caller's output, and any test pinning it, is stable
	// across passes, where registry order is not.
	for _, l := range [][]ReachHost{out.Self, out.Yours, out.Starting, out.Unresolved} {
		sortReachHosts(l)
	}
	sort.Slice(out.Blocked, func(i, j int) bool { return out.Blocked[i].Host < out.Blocked[j].Host })
	sort.Strings(out.Unseen)
	sort.Strings(out.Undelivered)
	return out
}

func sortReachHosts(l []ReachHost) {
	sort.Slice(l, func(i, j int) bool { return l[i].Host < l[j].Host })
}

// Pending is the AwaitingRestart projection: what the CLI's restart notice
// has always said, decided in ClassifyWrite's pass (see WriteReach.legacy).
// Every list sorted.
func (w WriteReach) Pending() RestartPending {
	var p RestartPending
	p.Hosts = append(p.Hosts, w.legacy.Hosts...)
	p.Unresolved = append(p.Unresolved, w.legacy.Unresolved...)
	p.Blocked = append(p.Blocked, w.legacy.Blocked...)
	p.Undelivered = append(p.Undelivered, w.legacy.Undelivered...)
	sort.Slice(p.Hosts, func(i, j int) bool { return p.Hosts[i].Host < p.Hosts[j].Host })
	sort.Slice(p.Blocked, func(i, j int) bool { return p.Blocked[i].Host < p.Blocked[j].Host })
	sort.Strings(p.Unresolved)
	sort.Strings(p.Undelivered)
	return p
}
