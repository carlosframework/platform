package provision

// Reconcile turns bucket instance records into registry routes, for THIS
// agent's own region and pool set. Spec:
// docs/superpowers/specs/2026-08-04-instance-provisioning-design.md §4.
//
// DNS seam (spec §10): multi-region deployments write the per-slug CNAME at
// provision time in the console's create handler, not here — the reconcile
// pass stays DNS-free so a box never needs Route53 credentials.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// ReconcileConfig is everything one pass reads its world through — the same
// injection-seam shape domains.Config uses (tests supply fixtures, the host
// agent supplies production values).
type ReconcileConfig struct {
	// Region is this agent's region code. "" is the unconstrained region —
	// a box that hasn't been told its place serves only region-less
	// records, never someone else's residency promise.
	Region string
	// Pools are the pools this box serves. Empty means the shared "" pool
	// only — NOT "every pool" (poolServed below).
	Pools []string
	// DataDir feeds DefaultDBPath ("/data" in production).
	DataDir string
	// Now is the clock seam; nil = time.Now.
	Now func() time.Time
	// DryRun reports what the pass would do and writes nothing — not to the
	// registry, not anywhere. The backfill mitigation (design §4.3): a
	// production route is adopted only after someone has read what adopting
	// it would mean, because adoption is what grants the removal phase
	// authority over that row.
	DryRun bool
}

// acctApp identifies one app within one account — the unit both the record
// scan and the manifest/seed cache below key on, since app names are unique
// only within an account, never globally.
type acctApp struct{ acct, app string }

// routeFor is the one answer to "what route does this record describe". The
// mint path builds from it and the adoption match test (design §4.2)
// compares against it — one function, so a shape the reconciler would mint
// and a shape it will adopt can never drift apart.
//
// Socket and DBPath are DERIVED, never declared: DefaultSocket and
// DefaultDBPath exist so a hand-added route and a provisioned one land on
// identical path shapes, and their doc comment records what two names for
// one database cost. Deriving DBPath EXPLICITLY here — rather than leaving it
// empty on a route that has one — is also what keeps ops.FleetDBs'
// hibernating-exclusion correct: internal/ops/litestream.go builds that
// exclusion set from `r.Hibernate && r.DBPath != ""`, so a hibernating route
// whose row carried no path would be swept up by the dataDir glob and
// replicated box-wide as if it never slept.
func routeFor(rec Record, dataDir, seed string) registry.Route {
	rt := registry.Route{
		Host: rec.Host, Slug: rec.Slug, Kind: rec.KindOrDefault(), Unit: rec.Unit,
		App: rec.App, Account: rec.Account, Pool: rec.Pool, Region: rec.Region,
		Channel: rec.Channel, Environment: rec.Environment,
		Hibernate: rec.HibernateOrDefault(), StatusNamed: rec.StatusNamedOrDefault(),
		Provisioned: true, Seed: seed, Status: "ready",
	}
	if rec.DerivesPaths() {
		rt.Socket = DefaultSocket(rec.Host)
		rt.DBPath = DefaultDBPath(dataDir, rec.Host)
	}
	rt.Addr, rt.Addrs, rt.Health = upstreamCols(rec)
	return rt
}

// wantRoute is routeFor plus the fleet-dispatch shape a platform box mints
// for a record it does not itself serve (Reconcile's jurisdiction switch):
// dispatchOnly blanks Socket and DBPath after derivation, the same shape
// domains.mintedRoute already uses for a fleet-placed platform apex
// (internal/domains/reconcile.go) — the record's backing process lives on
// the fleet box, not this one, so a local socket/db path here would name a
// file nothing ever creates rather than a route to anything. Every caller
// that used to call routeFor directly to learn "what should this row look
// like" goes through this instead, so the dispatch shape can never drift
// between the mint, converge-shape-check and adopt call sites.
func wantRoute(rec Record, dataDir, seed string, dispatchOnly bool) registry.Route {
	rt := routeFor(rec, dataDir, seed)
	if dispatchOnly {
		rt.Socket, rt.DBPath = "", ""
	}
	return rt
}

// upstreamCols renders a record's THREE upstream columns exactly as a minted
// route carries them: the legacy single addr, the comma-joined addr set, and
// the probe-config JSON.
//
// It exists as its own function because TWO paths now write these columns —
// the mint (routeFor, above) and the owned-row converge (convergeOwned, which
// calls registry.SetUpstreams) — and a second, independent derivation is how
// a route that was minted correctly comes to be "converged" onto a different
// value every pass, forever. One derivation, two callers.
//
// All three move together because they are one fact seen three ways: addr and
// addrs are two spellings of "where this route proxies" (registry's AddrList
// folds addr in whenever addrs is empty), and health decides which of those
// upstreams the edge will use. A record that migrates from the legacy addr to
// an addrs set — which is exactly what the console's PATCH door does to a
// pre-existing single-upstream tenant — must clear the row's addr in the same
// write, or the row keeps a decommissioned upstream that resurfaces through
// the fold the moment the set is cleared again.
//
// Addrs is read from the record's EXPLICIT field only, never
// AddrsOrDefault's Addr-folding — a legacy Addr-only record must mint (and
// converge to) a byte-identical route to before these fields existed
// (registry.Route.Addrs documents the fold-back that keeps single-upstream
// callers working off Addr alone). Health, by contrast, goes through
// HealthOrDefault: a multi-upstream route with no stated probe MUST be
// probed, or the edge has no way to tell which of its upstreams is dark.
func upstreamCols(rec Record) (addr, addrs, health string) {
	addr = rec.Addr
	if len(rec.Addrs) > 0 {
		addrs = strings.Join(rec.Addrs, ",")
	}
	// WithDefaults, not the raw pointer: a record with explicit-but-partial
	// probe config (e.g. only Path set) must still mint a route whose
	// Health JSON carries the platform's fully-materialized defaults for
	// every field it left at zero. An un-defaulted interval_ms of 0
	// reaching the edge would mean a tight-loop probe against a customer
	// upstream.
	if h := rec.HealthOrDefault(); h != nil {
		withDefaults := h.WithDefaults()
		// Health is a struct of strings and ints — json.Marshal cannot fail
		// on it (no channels, funcs, cyclic pointers, unsupported types).
		// The err == nil guard exists to fail CLOSED on the impossible case
		// rather than panic: leaving health == "" would mean the route
		// mints unprobed, not that a bad value reaches the edge.
		if b, err := json.Marshal(withDefaults); err == nil {
			health = string(b)
		}
	}
	return addr, addrs, health
}

// shapeMatches reports whether an existing route is the same ROUTE the
// record describes — the gate on adoption (design §4.2), and so the gate on
// this pass acquiring removal authority over a row it did not mint.
//
// Channel, Environment and Hibernate are deliberately absent: those are the
// columns the record is taking ownership OF, and a hand-added route on the
// wrong channel is the whole reason to adopt one. Requiring them to agree
// would make adoption impossible in exactly the case it exists for.
//
// Backing, Tunnel and Caps are deliberately required to be empty (unset) on
// the existing row — registry.Route's own doc comments name these three as
// the box-scoped operator columns, and a record has a field for none of
// them, so a record can never fully describe a row that carries one:
//   - Backing "unit" names a carlos-app@<host> systemd tenant; adopting
//     across it would claim a process shape the record says nothing about.
//   - Tunnel is routing-decisive and OUTRANKS the Socket/Addr a record can
//     state: internal/edge picks the tunnel proxy before it ever looks at
//     Socket, so a tunnel-backed route can agree with a record on every
//     other compared column while every byte it actually serves goes down
//     a channel the record cannot see or reclaim.
//   - Caps is the operator-granted, box-local capability grant column
//     (port:25, host-role, ...). registry.Delete's purge of a route's
//     grants is already treated as a human-gated, last-resort action
//     elsewhere in this file (the shape-drift log below); adoption must not
//     hand that purge to an unattended bucket-record deletion.
//
// A row this pass cannot state the shape of is a row this pass must not
// claim to describe, no matter how well everything else lines up.
//
// These three refusals guard the adoption INSTANT, not the row forever after:
// `carlos route -backing/-unit/-tunnel/-grant` still work on a Provisioned
// row, so an already-owned route can acquire one of them later. See the
// removal phase's comment in Reconcile for what that costs.
//
// Platform and Canary are likewise required false: those flags mark a row
// domains.Reconcile minted and re-mints/removes on its own authority
// (mintedRoute leaves Slug/Pool/Region/DBPath at their zero values, so a
// platform apex on an unconstrained-region box can otherwise agree with a
// record on every other compared column). Adoption must not hand this
// pass's removal authority to a row another pass already owns and
// periodically rebuilds — nor let it write Channel/Environment onto a row
// the CLI itself refuses (platformCanaryOwnedRow, cli.go) for the same
// reason.
//
// Everything else that identifies the route is compared, including the
// derived Socket and DBPath — two rows agreeing on kind and app but not on
// where the database lives are not the same route, and adopting across that
// difference would point a running process at a second copy of its own data.
func shapeMatches(existing, want registry.Route) bool {
	return shapeMismatch(existing, want) == ""
}

// shapeMismatch names the first column on which existing disagrees with
// want — including the box-scoped and pass-ownership guards shapeMatches
// documents — or "" when every compared column agrees. It backs both
// shapeMatches and the adoption refusal log: printing only a couple of
// columns there (the original message did app/kind/addr) leaves every
// refusal over any OTHER column looking identical and undiagnosable to the
// operator the refusal message exists for.
func shapeMismatch(existing, want registry.Route) string {
	switch {
	case existing.Backing != "":
		return fmt.Sprintf("backing %q (box-scoped, not expressible in a record)", existing.Backing)
	case existing.Tunnel != "":
		return fmt.Sprintf("tunnel %q (box-scoped, not expressible in a record)", existing.Tunnel)
	case existing.Caps != "":
		return fmt.Sprintf("caps %q (box-scoped, not expressible in a record)", existing.Caps)
	case existing.Platform:
		return "platform (owned by the domains reconcile pass)"
	case existing.Canary:
		return "canary (owned by the domains reconcile pass)"
	case existing.App != want.App:
		return fmt.Sprintf("app %q/%q", existing.App, want.App)
	case existing.Account != want.Account:
		return fmt.Sprintf("account %q/%q", existing.Account, want.Account)
	case existing.Kind != want.Kind:
		return fmt.Sprintf("kind %q/%q", existing.Kind, want.Kind)
	case existing.Addr != want.Addr:
		return fmt.Sprintf("addr %q/%q", existing.Addr, want.Addr)
	case existing.Addrs != want.Addrs:
		return fmt.Sprintf("addrs %q/%q", existing.Addrs, want.Addrs)
	case existing.Health != want.Health:
		return fmt.Sprintf("health %q/%q", existing.Health, want.Health)
	case existing.Unit != want.Unit:
		return fmt.Sprintf("unit %q/%q", existing.Unit, want.Unit)
	case existing.Slug != want.Slug:
		return fmt.Sprintf("slug %q/%q", existing.Slug, want.Slug)
	case existing.Pool != want.Pool:
		return fmt.Sprintf("pool %q/%q", existing.Pool, want.Pool)
	case existing.Region != want.Region:
		return fmt.Sprintf("region %q/%q", existing.Region, want.Region)
	case existing.Socket != want.Socket:
		return fmt.Sprintf("socket %q/%q", existing.Socket, want.Socket)
	case existing.DBPath != want.DBPath:
		return fmt.Sprintf("db %q/%q", existing.DBPath, want.DBPath)
	default:
		return ""
	}
}

// convergeOwned applies the record's Channel, Environment, StatusNamed and
// UPSTREAM SET onto a route it owns — the columns the record is authoritative
// for once it owns the row, whether ownership was just granted by adoption or
// was already held by an earlier pass. Both the owned-route converge branch and
// the adoption branch call this, so there is exactly one place these columns get
// written from a record, never two copies drifting apart.
//
// Addrs/Health converge UNCONDITIONALLY on divergence — no "only when the
// record states one" guard of the kind Unit carries — and that difference is
// deliberate. Unit has a supported out-of-band writer (`carlos route -unit`,
// issue #110) whose stamp a record that never mentioned the field must not
// treat as drift. The upstream set has no such writer: the record IS the
// desired state, the console's PATCH door is how it changes, and clearing the
// set (PATCH with an empty addrs) has to reach the row or that door would move
// the bucket and nothing else. Both values come from upstreamCols, the same
// derivation the mint uses, so a route minted from a record cannot be
// "converged" onto anything but what it already carries.
//
// StatusNamed converges only when the record STATES it (design §3, the same
// tri-state Hibernate carries): absent means "this record does not speak to
// the status page", and stamping a derived false over an operator's `carlos
// add -status-named` would be the silent stomp this design exists to end.
// Unlike Hibernate it is converged at the adoption instant too — it decides
// what a public page prints, not whether a live process is allowed to sleep.
//
// Every write logs on success as well as on failure. These are the writes
// that REVERT an operator's own `carlos route -environment` or `-hibernate`;
// a row that moved with nothing saying so is the exact failure class of the
// production incident behind #130, seen from the outside.
//
// dryRun is a parameter here, not left to callers, deliberately: this
// function is reached from two branches, and a dry-run guard living in only
// one of the two callers is exactly the single-unguarded-write failure mode
// the pass exists to prevent (design §4.3). Guarding here means both call
// sites are safe by construction, not by each one remembering to check.
func convergeOwned(reg *registry.Registry, existing registry.Route, rec Record, dryRun bool) {
	if rec.Channel != "" && existing.Channel != rec.Channel {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s channel %s -> %s", rec.Host, existing.Channel, rec.Channel)
		} else if err := reg.SetChannel(rec.Host, rec.Channel); err != nil {
			log.Printf("provision: converge channel on %s: %v", rec.Host, err)
		} else {
			log.Printf("provision: converged %s channel %s -> %s", rec.Host, existing.Channel, rec.Channel)
		}
	}
	if existing.Environment != rec.Environment {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s environment %q -> %q", rec.Host, existing.Environment, rec.Environment)
		} else if err := reg.SetEnvironment(rec.Host, rec.Environment); err != nil {
			log.Printf("provision: converge environment on %s: %v", rec.Host, err)
		} else {
			log.Printf("provision: converged %s environment %q -> %q", rec.Host, existing.Environment, rec.Environment)
		}
	}
	if rec.StatusNamed != nil && existing.StatusNamed != *rec.StatusNamed {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s status-named %v -> %v", rec.Host, existing.StatusNamed, *rec.StatusNamed)
		} else if err := reg.SetStatusNamed(rec.Host, *rec.StatusNamed); err != nil {
			log.Printf("provision: converge status-named on %s: %v", rec.Host, err)
		} else {
			log.Printf("provision: converged %s status-named %v -> %v", rec.Host, existing.StatusNamed, *rec.StatusNamed)
		}
	}
	// One UPDATE for all three columns, because they are one fact: where the
	// route proxies (addr, addrs — two spellings of the same thing, which
	// registry.AddrList folds together) and the probe that decides which of
	// those upstreams the edge will send traffic to. Writing them separately
	// would leave a window in which a route's new upstreams are live under the
	// OLD probe's path/expected-status — a probe that can mark every new
	// upstream dark — and leaving addr out entirely would leave the row saying
	// two contradictory things forever (see upstreamCols).
	if addr, addrs, health := upstreamCols(rec); existing.Addr != addr ||
		existing.Addrs != addrs || existing.Health != health {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s upstreams addr %q -> %q, addrs %q -> %q (probe %q -> %q)",
				rec.Host, existing.Addr, addr, existing.Addrs, addrs, existing.Health, health)
		} else if err := reg.SetUpstreams(rec.Host, addr, addrs, health); err != nil {
			log.Printf("provision: converge upstreams on %s: %v", rec.Host, err)
		} else {
			log.Printf("provision: converged %s upstreams addr %q -> %q, addrs %q -> %q (probe %q -> %q)",
				rec.Host, existing.Addr, addr, existing.Addrs, addrs, existing.Health, health)
		}
	}
}

// Reconcile materializes bucket instance records into registry routes for
// THIS agent's region and pools: mint on appearance, converge seed, remove
// on record deletion — removal only for routes this pass (or an earlier one
// running the same scope) minted, marked by Provisioned, the same authority
// discipline as domains.Reconcile's canary removal. Per-item failures log
// and skip; a failed account-manifest or record read additionally disables
// the removal phase for the whole pass — a transient read failure must
// never mass-retire a fleet. Minting is additive and always safe, so it
// proceeds regardless.
//
// A record placed on a fleet (Region a registry.FleetPlacement value) is
// also minted by every other NON-FLEET box that serves the record's pool,
// not only the fleet's own — as a socketless, dbless DISPATCH row
// (wantRoute), so that box's own edge can forward the host to the fleet
// through fleetProxy instead of having no route at all for it. See the
// jurisdiction switch below.
func Reconcile(ctx context.Context, s release.Store, reg *registry.Registry, cfg ReconcileConfig) error {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	known, readFailed, err := knownAccounts(ctx, s)
	if err != nil {
		return err
	}
	// selfIsFleet is this box's OWN placement, computed once: it separates a
	// fleet box serving its own fleet's records (full-fat, unchanged) from a
	// platform box that can only reach a fleet-placed record's real backing
	// process through the edge's fleetProxy — see the jurisdiction switch
	// below and the removal-phase scope check it mirrors.
	_, selfIsFleet := registry.FleetPlacement(cfg.Region)

	// --- collect in-scope records --------------------------------------------
	keys, err := s.List(ctx, "apps/")
	if err != nil {
		return fmt.Errorf("provision: list apps: %w", err)
	}
	recs := map[string]Record{} // host -> record, in-scope only
	// dispatchOnly marks the hosts (by rec.Host) this pass owns as a fleet
	// DISPATCH row rather than the record's full-fat local route — set by the
	// jurisdiction switch below, read by wantRoute at every mint/converge/
	// adopt call site so the blanked-Socket/DBPath shape can never drift
	// between them.
	dispatchOnly := map[string]bool{}
	// protect holds hosts whose record KEY parsed (ParseRecordKey succeeded)
	// but whose body could not be trusted — unparseable JSON, or a body that
	// disagrees with its own path. Such a host must NEVER be treated as "the
	// bucket retired it": a non-additive Record encoding change reaching an
	// older binary would make EVERY existing record fail exactly this way,
	// and without this guard one tick would delete every provisioned route
	// in scope. This is narrower than readFailed (which vetoes removal for
	// the WHOLE pass): only the specific host with the unusable body is held
	// back — every other record still converges/removes normally the same
	// pass.
	protect := map[string]bool{}
	for _, key := range keys {
		acct, app, host, ok := ParseRecordKey(key, known)
		if !ok {
			continue
		}
		raw, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("provision: skipping record %s: read failed: %v", key, err)
			// The record's absence from recs below must not read as "the
			// bucket retired it" — a transient Get failure disables removal
			// for the whole pass, same as an unreadable account manifest.
			readFailed = true
			continue
		}
		var rec Record
		if err := json.Unmarshal(raw, &rec); err != nil {
			log.Printf("provision: skipping record %s: malformed: %v", key, err)
			protect[host] = true
			continue
		}
		if rec.Host != host || rec.Account != acct || rec.App != app {
			log.Printf("provision: skipping record %s: disagrees with its own path (host=%q account=%q app=%q)",
				key, rec.Host, rec.Account, rec.App)
			protect[host] = true
			continue
		}
		// The record IS the authorization, and this pass turns its host into
		// a socket path and a database path (DefaultSocket/DefaultDBPath)
		// and a registry primary key. The console's create door enforces
		// this same shape — but a door is not a guarantee about what is
		// already in the bucket: anything with bucket write access, and any
		// record written by a different (older, or future) writer, arrives
		// here unexamined. Both doors hold the invariant, neither trusts
		// the other. Protected like a corrupted body, and for the same
		// reason: a record that cannot be used is not a record that was
		// retired.
		if !ValidHostShape(rec.Host) {
			log.Printf("provision: skipping record %s: host %q is not a hostname", key, rec.Host)
			protect[host] = true
			continue
		}
		// ValidateShape is the console create door's policy check — but a
		// door is not a guarantee about what is already in the bucket (the
		// same reasoning as the host-shape check just above). This pass
		// materializes whatever it finds, so a record whose Kind/Addr/Unit/
		// Environment combination is malformed must be caught here too, or
		// a bad value becomes a live route. Protected like a corrupted
		// body: the record is there, it just cannot be used.
		if err := ValidateShape(rec); err != nil {
			log.Printf("provision: skipping record %s: invalid shape: %v", key, err)
			protect[host] = true
			continue
		}
		// ValidateShape deliberately does not inspect Channel (it validates
		// shape fields, and Channel is not one), but a channel-less record
		// must not become — or converge — a route pinned to no channel:
		// that is issue #130's failure mode arriving through a different
		// door than the one Task 3 closed. Protected like a corrupted body:
		// the record is there, it just cannot be used.
		if rec.Channel == "" {
			log.Printf("provision: skipping record %s: empty channel", key)
			protect[host] = true
			continue
		}
		_, recIsFleet := registry.FleetPlacement(rec.Region)
		// dispatch is a LOCAL verdict for this one record — not yet written
		// to dispatchOnly. Two records can name the same host (a real
		// collision the dup check below exists to arbitrate), and if this
		// record turns out to be the LOSER, its dispatch-or-not verdict must
		// never reach dispatchOnly at all: writing it here, before the dup
		// check, let a fleet-placed loser mark the WINNER's host
		// dispatch-only — the winner then minted socketless despite being
		// this box's own full-fat record, with nothing in the log but an
		// ordinary duplicate-host line to explain why.
		dispatch := false
		switch {
		case rec.Region == cfg.Region && poolServed(cfg.Pools, rec.Pool):
			// This box's own scope, including a fleet box serving its own
			// fleet's records (rec.Region == cfg.Region == "fleet/<name>").
		case recIsFleet && !selfIsFleet && poolServed(cfg.Pools, rec.Pool):
			// A platform box holding a fleet-placed record it does not
			// itself serve: mint/converge the DISPATCH shape only (wantRoute
			// blanks Socket/DBPath) so this box's own edge can find the
			// fleet through registry.FleetPlacement + fleetProxy instead of
			// 404ing every request that lands here for the host.
			//
			// A dispatch row is deliberately left release.Adoptable (Kind
			// instance, App set, not Platform, Status ready) rather than
			// filtered out of the three passes that key on it —
			// host/agent.go's fastMembers 2s canary sweep stages releases
			// for it, appconfig/sync.go decrypts and syncs its app config,
			// and caps_pass.go advisory-lists it as an exec candidate — on
			// PURPOSE: this box's own adopt pass is what stamps t.Version on
			// the row, and edge.go's versionHeader (what `carlos deploy`
			// polls) reads that stamp. Excluding dispatch rows from adoption
			// would leave every platform box's edge answering with a blank
			// or stale X-Carlos-Version for a fleet-placed host forever. The
			// staging and decrypted-config cost this buys on a box the app
			// never runs on is accepted: config exposure adds nothing while
			// a deployment shares one secrets key across every box (#179).
			dispatch = true
		default:
			continue // another agent's jurisdiction, not this pass's business
		}
		// Two accounts writing the same host is a collision this pass
		// cannot arbitrate silently: whichever record this listing reaches
		// FIRST wins the host, and the loser is skipped loudly rather than
		// overwriting the winner in the map with no trace of the conflict.
		if prev, dup := recs[rec.Host]; dup {
			log.Printf("provision: duplicate host %s: keeping %s, skipping %s", rec.Host,
				RecordKey(prev.Account, prev.App, prev.Host), RecordKey(rec.Account, rec.App, rec.Host))
			continue
		}
		recs[rec.Host] = rec
		dispatchOnly[rec.Host] = dispatch
	}

	// --- manifest seed cache, per (acct, app), lazily -------------------------
	// known=false (a genuine read failure, not "no manifest") means the seed
	// value returned is a mint-only fallback: safe to hand a BRAND NEW route
	// (nothing existing to protect; the next readable pass converges it),
	// never safe to feed the converge branch below — SetSeed-ing an existing
	// route to "" on a transient blip would erase a working seed for a
	// reason that has nothing to do with the manifest actually changing.
	seedCache := map[acctApp]string{}
	seedKnown := map[acctApp]bool{}
	seenManifest := map[acctApp]bool{}
	seedFor := func(acct, app string) (seed string, known bool) {
		k := acctApp{acct, app}
		if seenManifest[k] {
			return seedCache[k], seedKnown[k]
		}
		seenManifest[k] = true
		m, err := GetManifest(ctx, s, acct, app)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				seedCache[k], seedKnown[k] = "", true // absent manifest: confirmed no seed
				return seedCache[k], seedKnown[k]
			}
			// A record already written is truth regardless — the manifest
			// only governs the API door — but a genuine read failure must
			// still hold back removal: this pass cannot tell a disabled
			// feature from a transient blip, so it treats it as the latter.
			log.Printf("provision: manifest %s/%s: read failed: %v", acct, app, err)
			readFailed = true
			return "", false
		}
		seedCache[k], seedKnown[k] = seedJSON(m), true
		return seedCache[k], seedKnown[k]
	}

	// --- trash cache, per (acct, app), lazily ---------------------------------
	// An app in the trash provisions nothing. domains.Reconcile drops a
	// trashed app's routes every pass, so minting (or seed-converging) here
	// would re-raise them next tick and the two loops would fight forever.
	// The record stays in recs, so the removal phase below never retires the
	// route either — dropping a trashed app's routes is domains.Reconcile's
	// call alone, with its production-flag guard; this pass only declines to
	// create. An unreadable or malformed marker declines minting too: not
	// minting is the reversible direction, and a bucket writer who could
	// plant a marker to stall minting can already retire the instance
	// outright by deleting its record.
	trashCache := map[acctApp]bool{}
	trashSeen := map[acctApp]bool{}
	trashedFor := func(acct, app string) bool {
		k := acctApp{acct, app}
		if trashSeen[k] {
			return trashCache[k]
		}
		trashSeen[k] = true
		tomb, err := release.ReadAppTombstone(ctx, s, acct, app)
		switch {
		case err != nil:
			log.Printf("provision: trash marker for %s/%s unreadable: %v — not minting for this app", acct, app, err)
			trashCache[k] = true
		case tomb != nil:
			log.Printf("provision: %s/%s is in the trash — not minting instance routes for it", acct, app)
			trashCache[k] = true
		}
		return trashCache[k]
	}

	// --- mint / converge / conflict -------------------------------------------
	routes, err := reg.List()
	if err != nil {
		return fmt.Errorf("provision: list routes: %w", err)
	}
	byHost := map[string]registry.Route{}
	for _, rt := range routes {
		byHost[rt.Host] = rt
	}

	for _, rec := range recs {
		if trashedFor(rec.Account, rec.App) {
			continue
		}
		// A mint-only fallback ("", the record-already-written-is-truth
		// case) is fine here even when the manifest is unreadable this
		// pass — there is no existing seed value a brand new route could
		// clobber, and a later pass converges it once the manifest reads.
		seed, seedIsKnown := seedFor(rec.Account, rec.App)
		existing, ok := byHost[rec.Host]
		switch {
		case !ok:
			// The route's whole shape now comes from the record (routeFor):
			// Kind, Addr, Unit, Environment, StatusNamed, Hibernate and the
			// path derivation. A record carrying none of them still mints the
			// exact route this branch hardcoded before they existed — that is
			// the additivity rule, pinned by TestRecordWireShapeIsAdditive and
			// TestReconcileMints.
			nr := wantRoute(rec, cfg.DataDir, seed, dispatchOnly[rec.Host])
			kindLabel := nr.Kind
			if dispatchOnly[rec.Host] {
				kindLabel += " dispatch" // operator-visible: this row has no local socket/db by design
			}
			if cfg.DryRun {
				log.Printf("provision: dry-run: would mint %s route %s (app %q acct %q channel %q)",
					kindLabel, rec.Host, rec.App, rec.Account, rec.Channel)
				continue
			}
			if err := reg.Upsert(nr); err != nil {
				log.Printf("provision: mint %s: %v", rec.Host, err)
				continue
			}
			log.Printf("provision: minted %s route %s (app %q acct %q)", kindLabel, rec.Host, rec.App, rec.Account)
		case existing.Provisioned && existing.App == rec.App && existing.Account == rec.Account:
			// The columns this record owns (design §4.1, issue #130). Narrow
			// UPDATEs, never a re-Upsert: a read-modify-write racing a
			// deploy's SetVersions or the activator's SetNextDue would
			// clobber those, and Upsert cannot express "clear Environment"
			// at all (it preserves a non-empty value by design).
			convergeOwned(reg, existing, rec, cfg.DryRun)
			// Absent means "this record does not speak to hibernation" —
			// never a derivation stamped over an operator's own setting.
			if rec.Hibernate != nil && existing.Hibernate != *rec.Hibernate {
				if cfg.DryRun {
					log.Printf("provision: dry-run: would converge %s hibernate %v -> %v", rec.Host, existing.Hibernate, *rec.Hibernate)
				} else if err := reg.SetHibernate(rec.Host, *rec.Hibernate); err != nil {
					log.Printf("provision: converge hibernate on %s: %v", rec.Host, err)
				} else {
					log.Printf("provision: converged %s hibernate %v -> %v", rec.Host, existing.Hibernate, *rec.Hibernate)
				}
			}
			// seedIsKnown guards against stamping a transient manifest-read
			// failure's "" fallback over a working seed — see seedFor.
			if seedIsKnown && existing.Seed != seed {
				if cfg.DryRun {
					log.Printf("provision: dry-run: would converge %s seed", rec.Host)
				} else if err := reg.SetSeed(rec.Host, seed); err != nil {
					log.Printf("provision: converge seed on %s: %v", rec.Host, err)
				}
			}
			// Unit is compared only when the RECORD states one: `carlos
			// route -unit` (issue #110) is the supported way to stamp the
			// unit owning a route's process out of band, and a record that
			// never spoke to Unit must not treat that stamp as drift — or
			// this would fire on a healthy, correctly-stamped route every
			// pass, forever.
			// Addr is deliberately NOT compared here any more: it is a
			// CONVERGED column now (convergeOwned writes it beside Addrs and
			// Health through SetUpstreams), and a drift log that kept naming a
			// column the same pass had just fixed would fire forever on a
			// healthy row — the exact "undiagnosable refusal" this message was
			// widened to prevent. What remains are the columns nothing
			// converges in place: the route CLASS and the two filesystem paths
			// derived from it — except for the one path-only transition the
			// switch below converges (fleet placement clearing them), because
			// dispatchOnly proves the record's desired value for both is "".
			//
			// Region is part of classDiffers, not a fourth "converges in
			// place" column: the dispatch-clearing arm below is safe ONLY
			// because a Region-converged row (existing.Region already
			// "fleet/<name>") is what the edge's FleetPlacement dispatch
			// case actually matches on. A row this pass has not (yet) seen
			// Region converge on — existing.Region still "ie" while the
			// record has moved to "fleet/pi", the state before
			// console.SetPlacement or an earlier pass has reached this
			// registry — must NOT have its Socket/DBPath blanked here: with
			// Region still local, blanking them would leave a route neither
			// the local Socket path nor the fleet dispatch path can serve,
			// silently turning "warns, keeps serving the old socket" into
			// "serves nothing." Falling through to the loud default arm
			// below is correct in that state — it warns AND leaves the row
			// exactly as it was, still serving locally until Region itself
			// converges (by whatever process converges it: SetPlacement, or
			// a fresh mint after removal) and this arm can safely run.
			want := wantRoute(rec, cfg.DataDir, seed, dispatchOnly[rec.Host])
			classDiffers := want.Kind != existing.Kind || want.Region != existing.Region ||
				(rec.Unit != "" && want.Unit != existing.Unit)
			pathsDiffer := want.Socket != existing.Socket || want.DBPath != existing.DBPath
			switch {
			case !classDiffers && !pathsDiffer:
				// Already converged; nothing to log or write.
			case !classDiffers && dispatchOnly[rec.Host]:
				// `carlos apps place` moving an already-provisioned LOCAL
				// instance onto a fleet mid-lifecycle is this feature's most
				// likely path, and it leaves exactly this row: the class and
				// unit agree, only the two process-location columns differ,
				// because the record now wants the dispatch shape (blank
				// Socket/DBPath — wantRoute derives that from dispatchOnly)
				// and the row still carries the local instance's real ones.
				// That is convergeable, not a shape mismatch: dispatchOnly
				// being true is what proves `want`'s Socket/DBPath are both
				// "", so clearing the row's Socket/DBPath can never write a
				// stray path somewhere this pass doesn't fully own the shape
				// of.
				//
				// Narrow CAS setters, never Upsert — this branch's whole
				// discipline (see convergeOwned's doc comment: a read-modify-
				// write racing SetVersions/SetNextDue must not clobber them).
				// Nothing here TOUCHES the parked database file on disk —
				// only the row's pointer to it.
				//
				// classDiffers above already guarantees existing.Region is
				// the fleet placement (a Region-diverged row takes the
				// default arm instead, never this one) — dropping the
				// pointer here does not change what a HUB edge serves: it
				// dispatches through fleetProxy on Region alone
				// (registry.FleetPlacement + e.tunnels != nil), checked
				// before Socket, so the stale local Socket was already dead
				// weight on that edge. A HUB-LESS edge (e.tunnels == nil)
				// has no fleet case to fall into at all and degrades straight
				// to Socket/Addr (internal/edge/edge.go) — for THAT edge,
				// clearing Socket here removes its only remaining fallback
				// and the host goes unserved. That is the accepted dark-fleet
				// contract for a box with no hub, not a bug this convergence
				// introduces: a hub-less edge was never going to reach the
				// fleet-placed backend either way, tunnel or no tunnel.
				if cfg.DryRun {
					log.Printf("provision: dry-run: would converge %s onto the fleet dispatch shape (socket %q -> %q, db %q -> %q)",
						rec.Host, existing.Socket, want.Socket, existing.DBPath, want.DBPath)
					continue
				}
				// The combined "converged" line below is the record of what
				// actually landed — it must not print over a setter that
				// refused, or the log would claim a shape the row does not
				// carry. Each setter logs its own failure; the success line
				// only follows when everything it claims is true.
				ok := true
				if existing.Socket != want.Socket {
					if err := reg.SetSocket(rec.Host, existing.Socket, want.Socket); err != nil {
						log.Printf("provision: converge socket on %s: %v", rec.Host, err)
						ok = false
					}
				}
				if existing.DBPath != want.DBPath {
					if err := reg.SetDBPath(rec.Host, existing.DBPath, want.DBPath); err != nil {
						log.Printf("provision: converge db path on %s: %v", rec.Host, err)
						ok = false
					}
				}
				if ok {
					log.Printf("provision: converged %s onto the fleet dispatch shape (socket %q -> %q, db %q -> %q)",
						rec.Host, existing.Socket, want.Socket, existing.DBPath, want.DBPath)
				}
			default:
				// Every OTHER shape disagreement — including the reverse
				// migration (a dispatch row whose record has moved back to
				// this box) — is left exactly as before: not converged in
				// place, logged loudly, `carlos remove` the last resort.
				log.Printf("provision: %s: record describes a different route SHAPE than the row "+
					"(kind %q/%q unit %q/%q region %q/%q socket %q/%q db %q/%q) — not converged in place; "+
					"`carlos remove %s` purges this route's capability grants (registry.Delete's contract, "+
					"not a bug) before the next pass re-mints it, so treat that as a last resort, not a routine fix",
					rec.Host, want.Kind, existing.Kind, want.Unit, existing.Unit, want.Region, existing.Region,
					want.Socket, existing.Socket, want.DBPath, existing.DBPath, rec.Host)
			}
		default:
			// A route exists that this pass did not mint. If it is the same
			// route the record describes, adopt it — that is what makes
			// backfilling the fleet a bucket-side write rather than a box
			// session (design §4.2). If it is not, leave it exactly as alone
			// as before: adoption grants this pass's removal phase authority
			// over the row, so the match test is the only thing standing
			// between a backfill and a retired production route.
			want := wantRoute(rec, cfg.DataDir, seed, dispatchOnly[rec.Host])
			if reason := shapeMismatch(existing, want); reason != "" {
				log.Printf("provision: %s exists but is not the route this record describes (%s) — leaving it alone",
					rec.Host, reason)
				continue
			}
			if cfg.DryRun {
				log.Printf("provision: dry-run: would adopt existing route %s (app %q acct %q) — this record would own its channel and environment",
					rec.Host, rec.App, rec.Account)
				// convergeOwned reports channel and environment together,
				// and only the columns that actually differ (design §4.1) —
				// a fixed "converging channel X -> Y" line here would both
				// omit environment (the defect this fixes) and claim a
				// convergence that would not happen when the route is
				// already on the record's channel. Every write inside
				// convergeOwned is dry-run guarded there, so this call
				// writes nothing.
				convergeOwned(reg, existing, rec, true)
				continue
			}
			if err := reg.SetProvisioned(rec.Host, true); err != nil {
				log.Printf("provision: adopt %s: %v", rec.Host, err)
				continue
			}
			log.Printf("provision: adopted existing route %s (app %q acct %q) — this record now owns its channel and environment",
				rec.Host, rec.App, rec.Account)
			// Hibernate is deliberately NOT converged here even when
			// explicit: this first pass over a hand-added route should
			// change what it serves and who owns the column, not whether a
			// live process is allowed to sleep. It converges on the next
			// pass through the owned branch above, by which point the
			// adoption is already visible in the log.
			convergeOwned(reg, existing, rec, cfg.DryRun)
		}
	}

	// --- removal, only when nothing failed to read this pass ------------------
	// Three conditions, each load-bearing: Provisioned (the flag — not the
	// app, not the channel — grants removal authority; a hand-added route
	// never has it), scope (this box's own region/pool jurisdiction — a
	// foreign box's provisioned route is not this pass's business), and
	// absence from the record set this pass just read (the bucket's own
	// decision to retire the instance, not a guess this pass made).
	//
	// Scope mirrors the jurisdiction switch above exactly, including its
	// dispatch arm: a platform box that minted a fleet-placed record's
	// DISPATCH row (Region a fleet placement, this box's own Region not) has
	// the same standing to remove that row once the record disappears as it
	// had to mint it — rt.Provisioned is what makes that safe, since a
	// hand-added route with a fleet-shaped Region never carries it. A route
	// this box neither owns outright NOR minted as a dispatch row is left
	// alone, same as any other out-of-jurisdiction row.
	//
	// What reaches reg.Delete here may carry Backing, Tunnel or Caps even
	// though shapeMismatch refuses to ADOPT a row carrying any of them: those
	// refusals cover the adoption instant only. `carlos route -backing/-unit/
	// -tunnel/-grant` all still work on a Provisioned row, so a route can
	// acquire an operator column after it was minted or adopted and remain
	// one unattended record-deletion away from registry.Delete's grant purge.
	// That asymmetry predates this pass's adoption step; it is stated here so
	// the adoption guard is not mistaken for a standing guarantee.
	if !readFailed {
		for _, rt := range routes {
			_, rtIsFleet := registry.FleetPlacement(rt.Region)
			inScope := rt.Region == cfg.Region || (rtIsFleet && !selfIsFleet)
			if !rt.Provisioned || !inScope || !poolServed(cfg.Pools, rt.Pool) {
				continue
			}
			if _, ok := recs[rt.Host]; ok {
				continue
			}
			if protect[rt.Host] {
				log.Printf("provision: not removing %s: its record exists but could not be read cleanly this pass", rt.Host)
				continue
			}
			if cfg.DryRun {
				log.Printf("provision: dry-run: would remove retired %s route %s (record gone)", rt.Kind, rt.Host)
				continue
			}
			if err := reg.Delete(rt.Host); err != nil {
				log.Printf("provision: remove retired %s route %s: %v", rt.Kind, rt.Host, err)
				continue
			}
			log.Printf("provision: removed retired %s route %s (record gone)", rt.Kind, rt.Host)
		}
	}
	return nil
}

// knownAccounts lists accounts/ and materializes the sqid set this pass
// trusts for ParseRecordKey's "known account" guard — the same three-way
// sqid agreement domains.Reconcile enforces (reconcile.go:106): the key
// path's sqid, the manifest body's own sqid, and the frozen encoding of the
// body's id must all agree, or the manifest is a lie about identity and is
// skipped, loudly. A tombstoned manifest (m.Deleted()) is skipped too —
// retired accounts own no in-scope records.
//
// Listing failure returns an error (nothing here can proceed without it); a
// per-manifest read or parse failure instead sets readFailed and is
// otherwise skipped — never fatal to the pass, but disabling enough that the
// removal phase in Reconcile refuses to run on it.
func knownAccounts(ctx context.Context, s release.Store) (known map[string]bool, readFailed bool, err error) {
	known = map[string]bool{domains.OpsSqid: true}
	keys, err := s.List(ctx, "accounts/")
	if err != nil {
		return nil, false, fmt.Errorf("provision: list accounts: %w", err)
	}
	for _, key := range keys {
		sqid, ok := domains.AccountManifestSqid(key)
		if !ok {
			continue
		}
		body, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("provision: skipping %s: read failed: %v", key, err)
			readFailed = true
			continue
		}
		var m domains.AccountManifest
		if err := json.Unmarshal(body, &m); err != nil || m.ID <= 0 || m.Sqid == "" {
			log.Printf("provision: skipping %s: malformed account manifest: %v", key, err)
			readFailed = true
			continue
		}
		if m.Sqid != sqid || domains.Sqid(m.ID) != sqid {
			log.Printf("provision: skipping %s: sqid %q/%q is not Sqid(%d)=%q", key, sqid, m.Sqid, m.ID, domains.Sqid(m.ID))
			readFailed = true
			continue
		}
		if m.Deleted() {
			continue
		}
		known[sqid] = true
	}
	return known, readFailed, nil
}

// poolServed reports whether pool is one this box serves. An empty
// cfg.Pools means the shared "" pool ONLY, never "every pool" — the same
// convention domains.Config's AppsDomain=="" carries: unconfigured means the
// default, not "all".
func poolServed(pools []string, pool string) bool {
	if len(pools) == 0 {
		return pool == ""
	}
	return slices.Contains(pools, pool)
}

// seedJSON renders a manifest's seed argv as the wire text SetSeed and a
// minted route's Seed field carry: "" for nil/empty (no seed), else the
// JSON array of the argv strings.
func seedJSON(m *Manifest) string {
	if m == nil || len(m.Seed) == 0 {
		return ""
	}
	b, err := json.Marshal(m.Seed) // []string always marshals; err is unreachable
	if err != nil {
		return ""
	}
	return string(b)
}
