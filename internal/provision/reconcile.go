package provision

// Reconcile turns bucket instance records into registry routes, for THIS
// agent's own region and pool set — plus, since the multi-region ingress
// design's Part 3, the serving classes every platform box materializes
// wherever they are homed (see "serving classes" below). Spec:
// docs/superpowers/specs/2026-08-04-instance-provisioning-design.md §4.
//
// DNS seam (spec §10): multi-region deployments write the per-slug CNAME at
// provision time in the console's create handler, not here — the reconcile
// pass stays DNS-free so a box never needs Route53 credentials.

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// ReconcileConfig is everything one pass reads its world through — the same
// injection-seam shape domains.Config uses (tests supply fixtures, the host
// agent supplies production values).
type ReconcileConfig struct {
	WithdrawPool      func(context.Context, registry.Route) error
	PoolWithdrawn     func()
	WithdrawalBackoff *PoolWithdrawalBackoff

	// HAIngress receives the complete pre-pool record scan; errors revoke its evidence.
	HAIngress func([]Record, error)

	Departures *DeparturePass
	// Walk is the pass's shared record listing (WalkShare): the instance
	// scan and then the sidecar scan list through it, so a pass lists the
	// records once. Used only over the live store, never over a record
	// view snapshot and never for the snapshot pass's live re-walk. Every
	// record body is still read by each scan. nil: each scan lists itself.
	Walk *WalkShare

	// GuardMint holds agent and controller admission closed through a
	// fresh claims-off insert on a box that runs instances (#1985).
	GuardMint func(context.Context, string, func() error) error

	ClaimEnabled bool
	ClaimInstall func(context.Context, ClaimRecord, func(registry.ClaimOwnership) error) error
	ClaimRetire  func(context.Context, registry.Route) error

	// Region is this agent's region code. "" is the unconstrained region —
	// a box that hasn't been told its place serves only region-less
	// records, never someone else's residency promise.
	Region string
	// FleetBox is this box's own label in its fleet (managed fleets 1b,
	// rule 2): the label resolveFleetIdentity names, set only on a box whose
	// Region is that fleet's placement. On a fleet, a record labelled for
	// another box is not this pass's (ownsRecord): it is not minted, and a
	// row of it is removed. "" on a fleet box is a box that does not know
	// its label: it admits only unlabelled records. Off a fleet it decides
	// nothing.
	FleetBox string
	// Joining is a managed box's live "root has not admitted me" (managed
	// fleets 2b-2). While it answers true this box owns no record of any
	// kind (ownsRecord) and Reconcile returns before it lists, mints or
	// removes anything. nil is never joining: every BYO box.
	Joining func() bool
	// Pools are the pools this box serves. Empty means the shared "" pool
	// only — NOT "every pool" (poolServed below).
	Pools []string
	// DataDir feeds DefaultDBPath ("/data" in production).
	DataDir string
	// Now is the clock seam; nil = time.Now.
	Now func() time.Time
	// Inbound is this box's inbound-work declaration (CARLOS_INBOUND, design
	// §8). "" and InboundAny are today's behaviour exactly — an inert
	// default, the apps-domain-style gate this repo already uses — and
	// InboundNone means the box serves sidecar work only: no certs, no
	// inbound ports, possibly a private subnet with egress-only networking.
	// Read by ReconcileSidecars' placement gate (matches a record's own
	// "no-inbound" placement request against this box) AND by Reconcile's
	// mint gate below (refuses ALL routed instance minting outright — an
	// ordinary instance record carries no placement vocabulary to match).
	//
	// Callers building this from a raw env reading MUST pass it through
	// NormalizeInbound first (host/agent.go's provisionTickConfig does) —
	// both gates below compare this field with exact string equality
	// against InboundNone, so an un-folded value would defeat them silently.
	Inbound string
	// Layout answers which layout this box's intent names, "" or
	// release.LayoutModeFlat for flat and release.LayoutModeNested for
	// nested, read from the deploy store the pass already has in hand
	// (isolated-exec design §8.6 step 5, brought forward in plan 5): a row
	// minted on a nested box is minted at the nested paths, never flat
	// and then migrated, so a new tenant never runs flat beside nested
	// siblings, not even for one pass. An error defers every mint on this
	// pass rather than guessing: a box that cannot tell its layout must
	// not mint a flat row the fleet may want nested. Nil is flat (tests,
	// and a caller with no intent to read).
	Layout func(ctx context.Context, s release.Store) (string, error)
	// DryRun reports what the pass would do and writes nothing — not to the
	// registry, not anywhere. The backfill mitigation (design §4.3): a
	// production route is adopted only after someone has read what adopting
	// it would mean, because adoption is what grants the removal phase
	// authority over that row.
	DryRun bool
	// ReleasePub verifies the production flag before a trash marker is
	// allowed to retire an app's routes (#340), the same guard and the same
	// key domains.Config carries for the same decision. nil leaves the
	// retirement UNGUARDED rather than disabling it — domains §1c's posture,
	// carried over deliberately so the two passes cannot reach opposite
	// conclusions about the same app: a keyless deployment has no way to
	// make the guard pass, and holding every trash forever there would break
	// hiding entirely. Nothing destructive to the bucket happens on this
	// path; the auto-purge that does still lives in domains, still refuses
	// without a key.
	ReleasePub ed25519.PublicKey
	// ConfigGate answers whether this box can provide the config of the
	// route a record would mint (amadan #213): nil error means yes, an error
	// means do not mint it this pass. It is handed the route the mint would
	// create (routeFor / sidecarRouteFor), so it reads App, Account,
	// Environment and the shape off the one renderer, and it decides for
	// itself which shapes need config at all. A refused record is retried
	// every pass, so a box that gains the key mints on its next tick. The
	// gate owns its own logging and operator-visible record; this pass only
	// honours the answer. Existing routes are not unminted by a refusal: the
	// wake-time gate (activator.ExecBackend.ConfigGate) is what stops one
	// starting. Nil: no gate, every record mints as before.
	ConfigGate func(ctx context.Context, rt registry.Route) error
	// Hold answers whether a record's row on this box belongs to a running
	// move (moves spec §5.2, §9.6, §19 K9) and, if so, the hold status and
	// the op holding it. When ok, a row minted for rec is minted held
	// (status, HoldOp op) at flat paths, never ready and never nested
	// (Phase 1 lands flat, G11); an unheld row of this pass's own is held
	// with SetHoldIf (Upsert never changes a hold on conflict, G10) once a
	// fresh read of the record, under the host's hold lock
	// (WithHostHoldLock), still asks for it, except under a recovery hold
	// (restoring, releasing), which only mints (holdExisting); a row
	// already held, by this op or another, is left as it is. Nil: no move
	// holds anything, main's pass exactly.
	Hold func(rec Record) (status, op string, ok bool)
	// HoldByRow is Hold for an answer that needs the row this box has for the
	// record, nil when it has none, or a read of the store. It is asked after
	// Hold, when Hold asks for nothing, and holdExisting asks it again before
	// it holds a row. A hold is written exactly as Hold's is: a missing row is
	// minted held, an unheld one held in place. An error changes nothing for
	// the record this pass, neither mints nor holds, and is logged. Nil: Hold
	// alone decides.
	HoldByRow func(ctx context.Context, rec Record, row *registry.Route) (status, op string, ok bool, err error)
	// KeepParticipant answers whether a host's claim names this box as a
	// participant of a running operation (claim spec §8, moves §9.6): the
	// removal phase never removes such a row, whatever the record's region
	// says. The operation removes it at its own finalization. Nil: none is.
	KeepParticipant func(host string) bool
	// HoldWritten is called after every hold this pass writes (a held mint
	// or a SetHoldIf that landed), so the caller can touch the
	// stage-requested marker: root re-judges what it staged under the new
	// hold (registry.SetHold's contract, G10). Nil: nobody is told.
	HoldWritten func(host string)
	// RunSeen is called with every in-scope record of an untrashed app that
	// carries a run, once per pass, before the pass acts on the record (run
	// spec §5.2: pickup rides reconcile's own record reads, so an idle box
	// pays nothing extra). It must not block: the box's runs worker only
	// notes the record and acts after the pass, by which time a row this
	// pass minted is in the registry. Nil: no one is told.
	RunSeen func(rec Record)
	// InteractiveSeen is called like RunSeen, with every in-scope record of
	// an untrashed app that carries an interactive-session marker (rootfs
	// apps spec §5.10). It must not block. Nil: no one is told.
	InteractiveSeen func(rec Record)
	// StatelessBinding consumes an applied instance record and its serving
	// projection. The host supplies the coordinator-gated existing-key writer.
	StatelessBinding func(context.Context, Record, registry.Route) error
	ReplicaObserved  func(Record)
	// Seeds is the seeded-instances wiring (seedreconcile.go). Nil: every
	// seeded record is left alone.
	Seeds *SeedHooks
	// Policies is the agent's cache of the apps' signed operator policies
	// (control/app-policy/, #328, #329; apppolicy_cache.go), which keeps the
	// policy reads inside spec §3a's budget: no read per pass when nothing
	// changed. Production builds one per process and hands the same pointer
	// to every pass (the host's BoxProvisionConfig). Nil (tests, tools)
	// never lists control/app-policy/: the backstop listing belongs to the
	// agent's one cache, so a pass with none reads each of its apps' policy
	// with one GET instead, every pass: correct, never cheap.
	// Each policy is verified with ReleasePub; a nil ReleasePub makes every
	// present policy unverifiable (no allow, sizes at the build's tier).
	Policies *PolicyCache
	// PolicyScope marks a scoped pass (S3 change-index design §4.5: the
	// index moved only some apps' scopes; the host's passLegs.scoped). Its
	// policy reads never run the backstop listing, which belongs to full
	// passes (spec §3a: at most 48 a day from those), and read only the
	// apps it answers true for, under the cache's rules 2 to 4: a GET only
	// for an app new to the cache, whose last read failed, or whose
	// generation moved. Any other app keeps its cached read, or is unknown
	// this pass when it has none (its rows keep their columns, forRow).
	// Nil: a full pass.
	PolicyScope func(acct, app string) bool
	// PolicyChanged is called with a host after this pass changed its row's
	// egress allow or size (never for an expiry-only change, which the
	// console's 12-hour re-sign causes). Nil: nobody is told.
	PolicyChanged func(host string)
	// Judge is the box's lifetime judge (self-serve moves plan 1, Task 6):
	// set on a claims-off box, nil on a claims-on one. With a judge every
	// listed record is observed, the record then its host incarnation
	// slot, and only a record the slot vouches for is acted on; the removal
	// phase observes a row's own record key when the pass holds no record
	// for the row under that key. Nil reads no slot: today's pass exactly.
	Judge *LifetimeJudge
	// DeleteIfHold deletes a row only while op holds it, with the move's
	// timers (registry.DeleteIfHoldWithTimers). The removal phase uses it,
	// under a judge, for a held row whose own record is established gone
	// or stale: the record carries no op, so the hold cannot be its own.
	// Nil: such a row is removed as any other (claimRetire). The existing-
	// row rules (Task 7, retireHeldPredecessor) use it for a predecessor's
	// row held by an op the current record does not carry; nil there logs
	// and leaves the row for a later pass.
	DeleteIfHold func(host, op string) (bool, error)
	// PairOf is the lifetime pair (registry.Pair) a hold for rec writes in
	// the same statement as its status and op (self-serve moves plan 1 Task
	// 7): holdExisting writes through SetHoldIfSeq and mintHeld mints the
	// row at it. The host sets it on a claims-off box's offline hooks, as
	// (rec.Incarnation, rec.Move.Seq). Nil: SetHoldIf, the pair untouched
	// (Phase 1 exactly).
	PairOf func(rec Record) registry.Pair
	// Report, when set, is filled before Reconcile returns with the apps
	// this pass read completely and applied (edge asset cache design §4.2,
	// ReconcileReport). Nil: nobody asks, and the pass is exactly as before.
	Report *ReconcileReport
	// Lifetimes is the box's lifetime index (region HA P1a), which the
	// activator reads before every wake of a provisioned instance. Each
	// pass hands it the in-scope records it scanned: Replace after a
	// complete scan, Merge after a partial one (a failed read or a partial
	// listing proves nothing about a host it did not see). A dry run
	// leaves it alone. Nil: no index is kept.
	Lifetimes *LifetimeIndex
	// FleetOwners makes this pass the hub's (fleet public routes spec §4.3):
	// it answers, once per pass, each fleet in the hub's fleets table with
	// its owning account, read from the box's own registry. The pass then
	// keeps the fleet-placed records its scan skips at the fleet boundary,
	// reads their apps' trash markers (the marker alone), and runs the
	// forward phase (forward.go) before it mints: a forward row for each
	// record of a fleet's owner, never over a row of another kind. An error
	// stops the forward phase for the pass: nothing minted, nothing
	// retired. Nil: not a hub, and the forward phase only retires, on a
	// whole pass, every forward row this box holds.
	FleetOwners func() (map[string]string, error)

	// JudgeSelected makes this pass judge only the records this box can act
	// on (S3 polling part 4, spec §3.1; reconcileSelector): the rest are
	// neither judged nor acted on, and the pass certifies nothing about the
	// whole record set (Coverage.Certifies). Set only by the agent's
	// reconcile (Task 3). False: every record is judged, exactly as before.
	// HA ingress from the scan (HAIngress set) forces a full pass whatever
	// this says (rule 8).
	JudgeSelected bool
	// ReplicaWatched answers whether a replica placement worker, deploy
	// worker or the rollout manager holds per-host state for host (rule 5):
	// such a host's records are judged on a filtered pass, so the record
	// observation that clears that state (ReplicaObserved) still reaches it.
	// Nil: none is.
	ReplicaWatched func(host string) bool

	// beforeHoldWrite is the tests' pause under the host's hold lock, just
	// before holdExisting's conditional write (TestReconcileHoldWrite...).
	// Nil in the agent.
	beforeHoldWrite func(host string)
}

// ReconcileReport is what one Reconcile pass says about each app's records
// (edge asset cache design §4.2): Complete holds "<acct>/<app>" for every
// app that has an in-scope record this pass and whose records the pass read
// completely and applied to the registry without error. The box takes the
// pass's start time as such an app's records confirmed time; an app left
// out keeps its previous one. A wrong "complete" lets a stale asset
// generation stay published, so every doubt leaves the app out: a partial
// listing, a record that would not read or could not be used, a record the
// pass skipped or did not converge in full, an unreadable account manifest,
// a retirement that did not happen. A pass that returns an error, and a dry
// run, leave Complete empty.
type ReconcileReport struct {
	Complete map[string]bool
	// Coverage is what the pass's instance scan judged (S3 polling part 4):
	// a filtered pass (ReconcileConfig.JudgeSelected) skipped some records
	// and certifies nothing about the whole set.
	Coverage Coverage
}

// Certifies reports whether a pass that says complete may stand for the
// whole record set: Coverage.Certifies, the one implementation. Admission's
// gate (Task 3) asks it.
func (r ReconcileReport) Certifies(complete bool) bool { return r.Coverage.Certifies(complete) }

// InboundAny and InboundNone are the closed vocabulary ReconcileConfig.Inbound
// is read against — the BOX's half of design §8's two independent halves (the
// record's half is PlacementAny/PlacementNoInbound). "" reads as InboundAny:
// a box that has not been told is a box that serves, which is every box that
// exists today.
const (
	InboundAny  = "any"
	InboundNone = "none"
)

// NormalizeInbound folds a raw CARLOS_INBOUND reading (whitespace and case)
// and maps it onto the closed vocabulary above. Review fix (Task 10
// finding): the box-side comparisons this feeds are exact string equality
// against InboundNone, so an un-folded "None"/"NONE"/"off" fell through as
// if the variable were unset — a box meant to be no-inbound would silently
// get handed traffic it structurally cannot serve, the same silent outage
// this task exists to prevent, just triggered from the other direction.
//
// An UNRECOGNISED value (anything other than "", "any" or "none" once
// folded) is treated as InboundNone — restrictive, not inert — and logged
// loudly, naming the offending value. The only way to produce an
// unrecognised value is to have typed one: CARLOS_INBOUND is never set by
// anything but an operator's own hand, and an operator only sets this
// variable at all when they mean to restrict. So the restrictive reading
// matches intent in the overwhelmingly likely case, and it is this repo's
// house style for an unparseable declaration already (a provision manifest
// with schema > 1 is refused outright, never guessed at). The failure mode
// of guessing wrong here is loud and bounded — new mints are refused with a
// log line naming host and reason, nothing already running is evacuated —
// where the opposite default's failure mode is a box quietly accepting
// traffic it cannot serve.
func NormalizeInbound(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", InboundAny, InboundNone:
		return v
	default:
		log.Printf("provision: CARLOS_INBOUND=%q is not a recognised value (want \"\", %q or %q); "+
			"treating this box as CARLOS_INBOUND=%s (no-inbound, restrictive) rather than guessing it means unrestricted",
			raw, InboundAny, InboundNone, InboundNone)
		return InboundNone
	}
}

// acctApp identifies one app within one account — the unit both the record
// scan and the manifest/seed cache below key on, since app names are unique
// only within an account, never globally.
type acctApp struct{ acct, app string }

// trashState is what one app's trash marker means to this pass. Two fields
// and not one bool, because the two questions have different safe answers:
// see the trash cache in Reconcile for which is which.
type trashState struct {
	declineMint bool
	removable   bool
}

// productionClear reports whether a trashed app's routes may be retired —
// i.e. whether we can positively see that it is NOT flagged production.
// Dropping every route of a production app is an outage, which is precisely
// what the flag exists to prevent, so an unreadable flag refuses in the same
// direction as an ON one: the state an attacker with delete-but-not-sign can
// manufacture is exactly the unreadable one.
//
// A nil key is the keyless box, which acts on the marker — domains §1c's
// posture, and the comment on ReconcileConfig.ReleasePub says why.
//
// Both refusals log EVERY pass, deliberately: an operator who wrote that
// marker on purpose has to be told why nothing happened, or they will assume
// deletion is broken.
func productionClear(ctx context.Context, s release.Store, pub ed25519.PublicKey, acct, app string) bool {
	ok, err := release.ProductionClear(ctx, s, pub, acct, app)
	switch {
	case err != nil:
		log.Printf("provision: cannot read the production flag for %s/%s — refusing to act on the trash marker: %v", acct, app, err)
		return false
	case !ok:
		log.Printf("provision: trash marker on production app %s/%s — refusing to act on it; turn production off first", acct, app)
		return false
	}
	return true
}

// ---- serving classes -------------------------------------------------------
//
// Which boxes materialize a record. The multi-region ingress design's Part 3
// table, verbatim, and the ONE place this pass states it:
//
//	Everywhere          static (bake-served): the edge resolves the app's
//	                    channel pointer and serves the shipped tar out of the
//	                    deployment store every box already reads, so no box
//	                    needs the home box to serve it.
//	Everywhere, probed  addr routes whose upstreams are ALL publicly dialable:
//	                    each edge runs its own prober and dials the backends
//	                    directly, so per-edge live sets are per-edge by design.
//	Home-boxed          exec, unit-owned, socket-activated, tunnel- and
//	                    fleet-backed: the process exists on exactly ONE box,
//	                    and a request that lands elsewhere backhauls to it
//	                    (internal/edge's hop). Unchanged invariant.
//
// Everything here decides SCOPE only. Nothing about the route a record mints
// changes with the box that mints it — routeFor stays the one renderer, so a
// far box's copy and the home box's copy are the same route, column for
// column, including the record's own Region.
//
// Single-box inertness: with one box there is no far box, every record is in
// scope for the same reason it was before, and the widened half of the gate
// never fires.

// everywhereClass reports whether rec's serving CLASS is one every platform
// box materializes. It answers the class question only — the tenancy
// questions (pool, fleet placement) are inScope's, below.
//
// Conservative by construction: anything this function cannot positively
// classify as servable from a box that holds nothing but the bucket is
// home-boxed. That is the direction a wrong answer must fail in — a route that
// stays home-boxed is served exactly as it is today (and backhauled from
// elsewhere), while one wrongly promoted to everywhere is a box proxying to an
// upstream it cannot reach.
func everywhereClass(rec Record) bool {
	// A record with a runtime is home-boxed whatever else it says: its
	// process runs from an image on the box that holds its lease (a rootfs
	// instance), and an unknown runtime runs nowhere. First and absolute,
	// ahead of the replica check, and the same test as everywhereRoute's.
	if rec.Runtime != "" {
		return false
	}
	// A replica is the residence rule made structural (#162): it belongs to
	// the box its placement names and nowhere else, and this widening is the
	// mint gate for every non-fleet box. ValidateShape refuses a replica
	// with an upstream, so the addr arm below could never fire on one — but
	// "could never through THIS door" is not "cannot", and a replica of a
	// static kind would pass the kind arm above if the kind rail ever
	// moved. The role check is FIRST and absolute.
	if rec.Role == "replica" {
		return false
	}
	// Unit names the systemd unit that owns this route's process (issue
	// #110); adoption CYCLES it. That unit exists on the home box, so a far
	// box adopting the row would be stamping authority over a unit name that
	// means something else there, or nothing at all.
	if rec.Unit != "" {
		return false
	}
	// Belt and braces: ValidateShape already refuses hibernation on both
	// classes below (a static route has no process to wake, an addr-backed one
	// has no socket), and this pass validates every record before the gate. A
	// hibernating route needs the activator and the socket only its home box
	// has, so if that door ever moved, this must not be the hole it opens.
	if rec.HibernateOrDefault() {
		return false
	}
	if rec.KindOrDefault() == "static" {
		return true
	}
	ups := rec.AddrsOrDefault()
	if len(ups) == 0 {
		return false // socket-backed: the exec child lives on one box
	}
	for _, a := range ups {
		if !publiclyDialable(a) {
			return false
		}
	}
	return true
}

// everywhereRoute is everywhereClass read off a registry ROW instead of a
// record — the removal phase's half of the same question, asked when the
// record is gone and the row is all that is left to ask.
//
// The two must agree, or the widened mint gate leaves immortal routes: a far
// box that mints an everywhere-class route and then cannot see it as one is a
// box serving a retired site forever. They agree by construction today because
// routeFor is the one renderer between them, and
// TestEverywhereClassAgreesAcrossRecordAndRow locks that: a class rule added to
// one of these functions alone recreates exactly the immortality bug this pair
// was written to close, with every other test still green.
//
// They are separate functions rather than one over a shared shape because the
// row carries columns no record can state (Backing, Tunnel, Caps), and a row
// that has GROWN one of those since it was minted is deliberately read as
// home-boxed here. State that cost honestly, because it is bigger than a stale
// row: an operator who runs `carlos route -grant` (or -backing/-tunnel) against
// the FAR box's copy takes that copy out of removal scope permanently. Deleting
// the record then retires the route on its home box and leaves the far box
// still SERVING the retired site, grants intact, with no record left anywhere
// to explain it — so `carlos remove` stops being fleet-wide the moment anyone
// touches a far copy. The alternative (removing rows carrying operator columns)
// hands an unattended bucket-record deletion the grant purge registry.Delete
// documents as human-gated, which is worse. The conservative gate stands; the
// gap is tracked in the bookkeeping issue, not papered over here.
func everywhereRoute(rt registry.Route) bool {
	// everywhereClass's runtime check, read off the row: a row with any
	// runtime is home-boxed.
	if rt.Runtime != "" {
		return false
	}
	// The replica mark is everywhereClass's role check, read off the row
	// (the record whose class it was may be exactly what is gone) — the
	// same FIRST-and-absolute position, for the same reason.
	if rt.Replica {
		return false
	}
	if rt.Unit != "" || rt.Hibernate || rt.Backing != "" || rt.Tunnel != "" || rt.Caps != "" {
		return false
	}
	if rt.Kind == "static" {
		return true
	}
	ups := rt.AddrList()
	if len(ups) == 0 {
		return false
	}
	for _, a := range ups {
		if !publiclyDialable(a) {
			return false
		}
	}
	return true
}

// publiclyDialable reports whether one upstream is an address every edge in
// the deployment can reach — the "publicly-reachable upstreams" half of the
// spec's table.
//
// A NAME is not dialable for this purpose even if it resolves to a public
// address today: validAddrsElement's doc comment already records why a name
// cannot be judged at all here (it is free to move after the check), and the
// legacy Addr column is full of names pointing at box-local backends. It stays
// home-boxed, which is where those routes are serving from today.
//
// Loopback and link-local are the spec's own examples (another box's
// 127.0.0.1 is not this box's). RFC1918 and ULA are refused for exactly the
// same reason one layer out: a private address is private to ONE network, and
// two boxes in two regions are two networks. IsGlobalUnicast covers the rest
// (unspecified, multicast, loopback, link-local).
func publiclyDialable(addr string) bool {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// inScope answers "is this region/pool pair this pass's business" — the one
// gate the record scan and the removal phase both ask, so a record this box
// mints is a record this box can retire.
//
// Pool is compared FIRST and never widened. It is a TENANCY boundary, not a
// geography: a pool names the boxes a tenant's routes are allowed to land on
// (customer fleets, dedicated boxes), and "everywhere" in the spec's table
// means every box that already serves this tenant, not every box in the world.
//
// Region equality is the unchanged home-box test. It is widened for the
// everywhere classes, and only between PLATFORM regions: a fleet placement
// ("fleet/<name>", registry.FleetPlacement) is the other tenancy boundary and
// is refused from both sides — the platform's boxes do not pick up a
// customer fleet's routes, and a customer's box does not pick up the
// platform's.
func (cfg ReconcileConfig) inScope(region, pool string, everywhere bool) bool {
	if !poolServed(cfg.Pools, pool) {
		return false
	}
	if region == cfg.Region {
		return true
	}
	if !everywhere {
		return false
	}
	_, recordOnFleet := registry.FleetPlacement(region)
	_, boxOnFleet := registry.FleetPlacement(cfg.Region)
	return !recordOnFleet && !boxOnFleet
}

// ownsRecord answers managed fleets 1b's rule 2 for a record inScope has
// admitted: on a fleet box, a record labelled for a box is this box's only
// when the label is cfg.FleetBox. An unlabelled record is every box's, as
// on main, so a fleet the console never labels behaves exactly as before.
// Off a fleet (the box's Region is no fleet placement) the label decides
// nothing: a platform box's scope is its region and pool alone.
//
// The record scan and the removal phase both ask it after inScope, so a
// record this box no longer owns is never minted here and its row is
// removed, not kept on region alone (rule 9).
func (cfg ReconcileConfig) ownsRecord(rec Record) bool {
	if cfg.joining() {
		return false
	}
	if rec.ReplicaAssignment != nil {
		return rec.Region == cfg.Region && rec.ReplicaAssignment.Contains(cfg.FleetBox)
	}
	if _, onFleet := registry.FleetPlacement(cfg.Region); !onFleet {
		return true
	}
	return rec.FleetBox == "" || rec.FleetBox == cfg.FleetBox
}

// joining is cfg.Joining's answer; nil is never joining.
func (cfg ReconcileConfig) joining() bool { return cfg.Joining != nil && cfg.Joining() }

// BoxScope is the part of a box's ReconcileConfig that decides which
// instance records are its own: its region, its pools and, on a fleet, its
// label.
type BoxScope struct {
	Region   string
	Pools    []string
	FleetBox string
}

// BoxServesRecord reports whether rec is a route of the box b describes,
// by the reconciler's own predicates (inScope, everywhereClass, ownsRecord),
// unchanged: so "on this box" means what a reconcile pass means by it. A
// retired record is no box's. The box-local mailer asks it before it sends
// for a route (platform mail submission design, decision 4): exact where a
// fleet record names a box, region and pool otherwise.
func BoxServesRecord(b BoxScope, rec Record) bool {
	cfg := ReconcileConfig{Region: b.Region, Pools: b.Pools, FleetBox: b.FleetBox}
	return cfg.inScope(rec.Region, rec.Pool, everywhereClass(rec)) && cfg.ownsRecord(rec) && !rec.Retired
}

// RouteFor is the one answer to "what route does this record describe". The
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
// exclusion set from `r.ActivatorLeased() && r.DBPath != ""`, so a hibernating route
// whose row carried no path would be swept up by the dataDir glob and
// replicated box-wide as if it never slept.
//
// nested mints the derived paths at the nested layout's helpers instead
// (InstanceDir, NestedSocket): the shape the layout pass would otherwise
// move a flat row to. Only the mint branch passes true, from
// ReconcileConfig.Layout; the drift and adoption comparisons derive flat
// and judge a nested row by NestedPaths.
func RouteFor(rec Record, dataDir, seed string, nested bool, policy *UpdatePolicy) registry.Route {
	rt := registry.Route{
		Host: rec.Host, Slug: rec.Slug, Kind: rec.KindOrDefault(), Unit: rec.Unit,
		App: rec.App, Account: rec.Account, Pool: rec.Pool, Region: rec.Region,
		Channel: rec.Channel, Environment: rec.Environment,
		Hibernate: rec.HibernateOrDefault(), StatusNamed: rec.StatusNamedOrDefault(),
		Steering:    rec.Steering,
		AssetsOff:   !rec.AssetsOn(),
		AssetGen:    rec.AssetGen,
		PagesOff:    !rec.PagesOn(),
		ImageKeys:   routeImageKeys(rec),
		Replicas:    replicaSet(rec.Replicas),
		Replica:     rec.Role == "replica",
		Gate:        rec.Gate,
		SignIn:      rec.SignInColumn(),
		RateLimit:   rec.RateLimitColumn(),
		Provisioned: true, Seed: seed, Status: "ready",
		// The record's own settings over the app's policy (settings spec
		// §3.2); "" for default settings, so an untouched fleet mints the
		// row it always did.
		UpdateSettings: EffectiveUpdates(rec, policy).Column(),
		SeedSource:     SeedColumn(rec),
		// The lifetime pair (design §6.4, "rows minted outside a move"): a
		// row minted from the record takes its lifetime and its move_seq,
		// the last finished or aborted move's; (0, 0) for a fieldless
		// record with no move history. A held mint takes the hold's pair
		// instead (mintHeld, ReconcileConfig.PairOf).
		Incarnation: rec.Incarnation,
		ServingSeq:  rec.MoveSeq,
		Runtime:     rec.Runtime,
		// Born HA (region HA P1a): sticky on the row (registry.Route.HA).
		HA: rec.HA,
		// The fleet assignment (managed fleets 1b, rule 6), converged by
		// convergeOwned when either changes.
		Assigned: rec.FleetBoxAt,
		Moved:    rec.FleetBoxMoved,
	}
	projectReplicaAssignment(&rt, rec)
	stampDemoRoute(&rt, rec)
	if rec.Seed.DemoClaim() {
		rt.ImportGate = demoClaimSeedGate(rec)
		rt.Seed = ""
	}
	if rec.Demo != nil && rec.DemoClaim != nil {
		rt.Status, rt.HoldOp = "moving", "demo-claim/"+rec.DemoClaim.ID
	}
	if rec.DerivesPaths() {
		rt.Socket = DefaultSocket(rec.Host)
		rt.DBPath = DefaultDBPath(dataDir, rec.Host)
		// Only an activator-managed row has a nested shape: an unflagged
		// socket route is another supervisor's process, whose paths stay
		// flat in every release (design §8.2 step 1). A born-HA row is
		// nested whatever nested says (#446): it wakes only nested (region
		// HA P1a), and a fresh box mints before its first nested-default
		// decision, so a flat mint could never wake on it. A row the
		// replica assignment projects stateless (projectReplicaAssignment,
		// above) is a platform-managed resident the tick starts, not an
		// external process: it is nested on the same terms as a
		// hibernating row.
		if (nested || rec.HA || rec.Demo != nil) && (rt.Hibernate || rt.Stateless) {
			rt.Socket = NestedSocket(rec.Host)
			rt.DBPath = NestedDBPath(dataDir, rec.Host)
		}
	}
	// A rootfs row is never flat, whatever nested says (anti-goal §2): on a
	// box whose layout is not nested it is minted anyway, and Plan 2's start
	// refusal says why it does not run. It carries no seed (D5): the
	// manifest's seed is a binary's argv, and ValidateShape refuses a seed
	// on a rootfs record.
	if rt.Rootfs() {
		rt.Socket = NestedSocket(rec.Host)
		rt.DBPath = NestedDBPath(dataDir, rec.Host)
		rt.Seed, rt.SeedSource = "", ""
	}
	rt.Addr, rt.Addrs, rt.Health = upstreamCols(rec)
	return rt
}

// mintLayoutReader answers "mint nested?" for one pass, asking cfg.Layout
// at most once and only when a mint needs the answer. A nil Layout is
// flat. The answer is cached error and all: a store that failed once this
// pass is not asked again per record.
func mintLayoutReader(ctx context.Context, s release.Store, cfg ReconcileConfig) func() (bool, error) {
	var (
		asked  bool
		nested bool
		err    error
	)
	return func() (bool, error) {
		if cfg.Layout == nil {
			return false, nil
		}
		if !asked {
			asked = true
			var mode string
			mode, err = cfg.Layout(ctx, s)
			nested = err == nil && mode == release.LayoutModeNested
		}
		return nested, err
	}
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
// Channel, Environment, Hibernate and Steering are deliberately absent: those
// are the columns the record is taking ownership OF, and a hand-added route
// on the wrong channel is the whole reason to adopt one. Requiring them to
// agree would make adoption impossible in exactly the case it exists for —
// Steering named explicitly here because a record carrying
// steering:"latency" over an unprovisioned row is a real deployment shape
// (an operator hand-added the route before the console's steering PATCH
// door existed to touch it), and refusing that adoption forever would buy
// nothing: convergeOwned stamps Steering onto the row unconditionally the
// moment adoption succeeds (ruled 2026-08-23, plan amendment b485ec5,
// superseding this task's own first pass, which compared it here).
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
//
// `replication` is box-scoped and inexpressible in a record exactly like
// Backing/Tunnel/Caps, and is DELIBERATELY not listed here — see the
// asymmetry note above the removal loop below for why refusing adoption over
// it would cost the fleet the backfill and buy nothing.
func shapeMismatch(existing, want registry.Route) string {
	switch {
	case existing.DemoID != want.DemoID || existing.DemoHost != want.DemoHost || existing.DemoLifetime != want.DemoLifetime || existing.DemoExpiresAt != want.DemoExpiresAt:
		return "demo identity differs"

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
	// Replicas is deliberately absent, replication's twin: the column is
	// CONVERGED in the owned arm (SetReplicas — the record is authoritative
	// in both directions), so a divergence here is repaired, never a reason
	// to refuse adoption. Listing it would opt every route with a settled
	// replica set out of the backfill permanently and invisibly, the exact
	// trade the replication paragraph below refuses — and a replica set
	// grants no authority over the route's process; it names where the
	// account's mirrors live.
	case existing.App != want.App:
		return fmt.Sprintf("app %q/%q", existing.App, want.App)
	case existing.Account != want.Account:
		return fmt.Sprintf("account %q/%q", existing.Account, want.Account)
	case existing.Kind != want.Kind:
		return fmt.Sprintf("kind %q/%q", existing.Kind, want.Kind)
	// A hand-added row is never adopted across runtimes: at the same paths
	// a binary row and a rootfs record are different processes.
	case existing.Runtime != want.Runtime:
		return fmt.Sprintf("runtime %q/%q", existing.Runtime, want.Runtime)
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

// convergeOwned applies the record's Channel, Environment, StatusNamed,
// UPSTREAM SET and Steering onto a route it owns — the columns the record is
// authoritative for once it owns the row, whether ownership was just granted
// by adoption or was already held by an earlier pass. Both the owned-route
// converge branch and the adoption branch call this, so there is exactly one
// place these columns get written from a record, never two copies drifting
// apart.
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
// Steering converges the same way, for the same reason: it has no supported
// out-of-band writer either (Task 3's console door and CLI both write the
// RECORD, never the row directly), so "" is as much an answer as "latency" —
// a record that clears its steering opt-in must reach the row, or the
// console's PATCH door would move the bucket and nothing else, the exact
// silent-stomp shape the upstream-set paragraph above already documents.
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
//
// ap is the row's app policy columns (apppolicy_reconcile.go), converged in
// one SetPolicy when Known. policyMoved reports whether the egress allow,
// the size or the process sizes moved, so the caller can tell
// cfg.PolicyChanged.
//
// A failed write is logged where it happens and the remaining columns still
// converge; the failures come back joined (astra P7-1), so the caller can
// tell a row it applied from one it did not (ReconcileReport). Nil means
// every write it needed landed, including when none was needed; with
// policyKnown false the update settings were not judged at all, which the
// caller has to count for itself. A dry run writes nothing and returns nil.
func convergeOwned(reg *registry.Registry, existing registry.Route, rec Record, policy *UpdatePolicy, policyKnown bool, ap appPolicyCols, dryRun bool) (policyMoved bool, err error) {
	if existing.IsDemo() || rec.Demo != nil {
		if rec.ReplicaAssignment != nil || existing.FleetBoxes != "" || rec.Demo == nil || existing.DemoID != rec.Demo.ID || existing.DemoHost != rec.Demo.Host || existing.DemoLifetime != rec.Demo.Lifetime || existing.DemoExpiresAt != rec.Demo.ExpiresAt {
			return false, demo.ErrPolicy
		}
	}

	if rec.ReplicaAssignment == nil && existing.FleetBoxes != "" {
		if !existing.Provisioned || existing.Account != rec.Account || existing.App != rec.App || existing.Host != rec.Host || existing.Incarnation > rec.Incarnation || rec.FleetBox == "" {
			return false, registry.ErrReplicaAssignment
		}
		if !dryRun {
			if err := reg.ClearReplicaAssignment(existing, rec.FleetBox); err != nil {
				return false, err
			}
		}
	}

	if rec.ReplicaAssignment != nil {
		want := RouteFor(rec, "", "", false, nil)
		if existing.FleetBoxes != want.FleetBoxes || existing.Copies != want.Copies || existing.ReplicaRevision != want.ReplicaRevision || existing.ReplicaIncarnation != want.ReplicaIncarnation || !existing.Stateless {
			if !dryRun {
				var err error
				if existing.ReplicaIncarnation == "" {
					err = reg.SeedReplicaAssignment(existing, want.ReplicaIncarnation, *rec.ReplicaAssignment)
				} else {
					err = reg.SetReplicaAssignment(rec.Host, want.ReplicaIncarnation, *rec.ReplicaAssignment, true)
				}
				if err != nil {
					return false, err
				}
			}
		}
	}
	var errs []error
	if rec.Channel != "" && existing.Channel != rec.Channel {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s channel %s -> %s", rec.Host, existing.Channel, rec.Channel)
		} else if err := reg.SetChannel(rec.Host, rec.Channel); err != nil {
			log.Printf("provision: converge channel on %s: %v", rec.Host, err)
			errs = append(errs, fmt.Errorf("converge channel on %s: %w", rec.Host, err))
		} else {
			log.Printf("provision: converged %s channel %s -> %s", rec.Host, existing.Channel, rec.Channel)
		}
	}
	if existing.Environment != rec.Environment {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s environment %q -> %q", rec.Host, existing.Environment, rec.Environment)
		} else if err := reg.SetEnvironment(rec.Host, rec.Environment); err != nil {
			log.Printf("provision: converge environment on %s: %v", rec.Host, err)
			errs = append(errs, fmt.Errorf("converge environment on %s: %w", rec.Host, err))
		} else {
			log.Printf("provision: converged %s environment %q -> %q", rec.Host, existing.Environment, rec.Environment)
		}
	}
	if rec.StatusNamed != nil && existing.StatusNamed != *rec.StatusNamed {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s status-named %v -> %v", rec.Host, existing.StatusNamed, *rec.StatusNamed)
		} else if err := reg.SetStatusNamed(rec.Host, *rec.StatusNamed); err != nil {
			log.Printf("provision: converge status-named on %s: %v", rec.Host, err)
			errs = append(errs, fmt.Errorf("converge status-named on %s: %w", rec.Host, err))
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
			errs = append(errs, fmt.Errorf("converge upstreams on %s: %w", rec.Host, err))
		} else {
			log.Printf("provision: converged %s upstreams addr %q -> %q, addrs %q -> %q (probe %q -> %q)",
				rec.Host, existing.Addr, addr, existing.Addrs, addrs, existing.Health, health)
		}
	}
	if existing.Steering != rec.Steering {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s steering %q -> %q", rec.Host, existing.Steering, rec.Steering)
		} else if err := reg.SetSteering(rec.Host, rec.Steering); err != nil {
			log.Printf("provision: converge steering on %s: %v", rec.Host, err)
			errs = append(errs, fmt.Errorf("converge steering on %s: %w", rec.Host, err))
		} else {
			log.Printf("provision: converged %s steering %q -> %q", rec.Host, existing.Steering, rec.Steering)
		}
	}
	// The asset opt-out and generation converge as one pair, both ways,
	// from the record: SetAssets writes the two columns in one UPDATE, so
	// the row never carries a new generation under the old opt-out.
	if want := !rec.AssetsOn(); existing.AssetsOff != want || existing.AssetGen != rec.AssetGen {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s assets off %v -> %v, generation %q -> %q",
				rec.Host, existing.AssetsOff, want, existing.AssetGen, rec.AssetGen)
		} else if err := reg.SetAssets(rec.Host, want, rec.AssetGen); err != nil {
			log.Printf("provision: converge assets on %s: %v", rec.Host, err)
			errs = append(errs, fmt.Errorf("converge assets on %s: %w", rec.Host, err))
		} else {
			log.Printf("provision: converged %s assets off %v -> %v, generation %q -> %q",
				rec.Host, existing.AssetsOff, want, existing.AssetGen, rec.AssetGen)
		}
	}
	// The page-cache opt-out converges from the record, both ways.
	if want := !rec.PagesOn(); existing.PagesOff != want {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s pages off %v -> %v",
				rec.Host, existing.PagesOff, want)
		} else if err := reg.SetPages(rec.Host, want); err != nil {
			log.Printf("provision: converge pages on %s: %v", rec.Host, err)
			errs = append(errs, fmt.Errorf("converge pages on %s: %w", rec.Host, err))
		} else {
			log.Printf("provision: converged %s pages off %v -> %v", rec.Host, existing.PagesOff, want)
		}
	}
	if err := convergeImageKeys(reg, rec, existing, dryRun); err != nil {
		errs = append(errs, err)
	}
	// Replicas CONVERGES, where steering merely repoints: the bucket's value
	// is authoritative in BOTH directions, including down to none — a set
	// that shrank must actually shrink on the row, or the edges file goes on
	// publishing a replica placement the account no longer has. This is the
	// one deliberate widening the owned arm permits, and the reason is in
	// Record.Replicas' doc comment: replica placement is the bucket's
	// decision to own, not an operator column to preserve.
	if want := replicaSet(rec.Replicas); existing.Replicas != want {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s replicas %q -> %q", rec.Host, existing.Replicas, want)
		} else if err := reg.SetReplicas(rec.Host, want); err != nil {
			log.Printf("provision: converge replicas on %s: %v", rec.Host, err)
			errs = append(errs, fmt.Errorf("converge replicas on %s: %w", rec.Host, err))
		} else {
			log.Printf("provision: converged %s replicas %q -> %q", rec.Host, existing.Replicas, want)
		}
	}
	// The replica MARK converges the same both-ways way, from the same
	// record: it decides how the edges file publishes the row (replica
	// mark vs plain home), which is exactly the fact steering's fold sorts
	// hosts by. Upsert would preserve it wrong (a re-mint carrying no role
	// must DEMOTE a row that carried one), so the narrow setter owns it.
	if want := rec.Role == "replica"; existing.Replica != want {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s replica mark %v -> %v", rec.Host, existing.Replica, want)
		} else if err := reg.SetReplica(rec.Host, want); err != nil {
			log.Printf("provision: converge replica mark on %s: %v", rec.Host, err)
			errs = append(errs, fmt.Errorf("converge replica mark on %s: %w", rec.Host, err))
		} else {
			log.Printf("provision: converged %s replica mark %v -> %v", rec.Host, existing.Replica, want)
		}
	}
	// The born-HA mark (region HA P1a) converges one way only: a record
	// that says HA marks the row, and nothing clears a marked one.
	if rec.HA && !existing.HA {
		if dryRun {
			log.Printf("provision: dry-run: would mark %s high availability", rec.Host)
		} else if err := reg.SetHA(rec.Host); err != nil {
			log.Printf("provision: converge high availability on %s: %v", rec.Host, err)
			errs = append(errs, fmt.Errorf("converge high availability on %s: %w", rec.Host, err))
		} else {
			log.Printf("provision: marked %s high availability", rec.Host)
		}
	}
	// The fleet assignment (managed fleets 1b, rule 6) converges both ways,
	// both columns in one UPDATE, and only when either differs: the start
	// rule reads them, and an unchanged pass writes nothing.
	if existing.Assigned != rec.FleetBoxAt || existing.Moved != rec.FleetBoxMoved {
		if dryRun {
			log.Printf("provision: dry-run: would converge %s fleet assignment %q moved %v -> %q moved %v",
				rec.Host, existing.Assigned, existing.Moved, rec.FleetBoxAt, rec.FleetBoxMoved)
		} else if err := reg.SetFleetAssignment(rec.Host, rec.FleetBoxAt, rec.FleetBoxMoved); err != nil {
			log.Printf("provision: converge fleet assignment on %s: %v", rec.Host, err)
			errs = append(errs, fmt.Errorf("converge fleet assignment on %s: %w", rec.Host, err))
		} else {
			log.Printf("provision: converged %s fleet assignment %q moved %v -> %q moved %v",
				rec.Host, existing.Assigned, existing.Moved, rec.FleetBoxAt, rec.FleetBoxMoved)
		}
	}
	// Update settings (settings spec §4): the record over the app policy,
	// both directions, including back to "". Left alone when the policy
	// could not be read this pass.
	if policyKnown {
		if want := EffectiveUpdates(rec, policy).Column(); existing.UpdateSettings != want {
			if dryRun {
				log.Printf("provision: dry-run: would converge %s update settings %q -> %q", rec.Host, existing.UpdateSettings, want)
			} else if err := reg.SetUpdateSettings(rec.Host, want); err != nil {
				log.Printf("provision: converge update settings on %s: %v", rec.Host, err)
				errs = append(errs, fmt.Errorf("converge update settings on %s: %w", rec.Host, err))
			} else {
				log.Printf("provision: converged %s update settings %q -> %q", rec.Host, existing.UpdateSettings, want)
			}
		}
	}
	// The app's signed operator policy (#328, #329, #1743): all four columns
	// in one write, both directions, including down to "". Left alone when
	// the policy is unknown this pass (Known false, which Reconcile has
	// already turned into a clear for a row past its own expiry). An
	// expiry-only change, which every re-sign causes, writes silently. A
	// process_sizes change alone is a move: the agent's size pass records
	// it for an awake copy (spec §6.2).
	if ap.Known {
		exp := ap.expiresCol()
		moved := existing.EgressAllow != ap.EgressAllow || existing.Size != ap.Size || existing.ProcessSizes != ap.ProcessSizes
		if moved || existing.PolicyExpiresAt != exp {
			if dryRun {
				if moved {
					log.Printf("provision: dry-run: would converge %s policy egress %q -> %q, size %q -> %q%s",
						rec.Host, existing.EgressAllow, ap.EgressAllow, existing.Size, ap.Size, processSizesMove(existing.ProcessSizes, ap.ProcessSizes))
				}
			} else if err := reg.SetPolicy(rec.Host, ap.EgressAllow, ap.Size, ap.ProcessSizes, exp); err != nil {
				log.Printf("provision: converge policy on %s: %v", rec.Host, err)
				errs = append(errs, fmt.Errorf("converge policy on %s: %w", rec.Host, err))
			} else if moved {
				log.Printf("provision: converged %s policy egress %q -> %q, size %q -> %q%s",
					rec.Host, existing.EgressAllow, ap.EgressAllow, existing.Size, ap.Size, processSizesMove(existing.ProcessSizes, ap.ProcessSizes))
				policyMoved = true
			}
		}
	}
	return policyMoved, errors.Join(errs...)
}

// scan is the record-collection phase over st: the in-scope records by
// host, the hosts whose record is there but cannot be used (protect),
// and whether anything failed to read (readFailed, which disables
// removal for the whole pass). The pass scans s; a pass over a record
// view snapshot that has a removal to decide scans the bucket too
// (freshStore), so both judge every record by exactly these rules (S3
// change-index design §4.4).
//
// For the report (ReconcileReport) it also names what it could not
// vouch for: unread holds every "<acct>/<app>" with a record that would
// not read, could not be used, or collided with another's host;
// failedAccts the accounts whose manifest would not read; partial a
// listing that came back incomplete, which could hide any app's record.
type recordScan struct {
	ingress []Record

	observed         map[string]Record
	departureRecords []DepartureHost
	departureInvalid bool
	recs             map[string]Record
	protect          map[string]bool
	readFailed       bool
	unread           map[string]bool
	failedAccts      map[string]bool
	partial          bool
	// known is the scan's account set and stale the hosts whose listed
	// record the judge found its slot no longer vouches for; the
	// removal phase reads both for the scan it judges.
	known map[string]bool
	stale map[string]bool
	// fleet, hosts and unreadHosts are the forward phase's, kept only on
	// the hub (FleetOwners set): fleet the fleet-placed records the scan
	// skips only at the fleet boundary, by host; hosts the number of
	// usable records naming each host, in scope or not; unreadHosts the
	// hosts (from the key) of listed records whose GET failed. A host
	// two records name, or one an unreadable record names, is disputed
	// (forwardView).
	fleet       map[string]Record
	hosts       map[string]int
	unreadHosts map[string]bool
	// cov is what the scan judged (S3 polling part 4): with a selector
	// (ReconcileConfig.JudgeSelected) the keys it skipped and the hosts none
	// of whose keys it judged. A filtered scan certifies nothing about the
	// whole set (Coverage.Certifies).
	cov Coverage
}

// scanInstanceRecords is the instance pass's record scan. sel, when not nil,
// chooses the keys to judge (reconcileSelector): every body is read first,
// then only the chosen keys are observed and checked; a skipped key touches
// none of the scan's sets. Nil judges every key, a chunk at a time, exactly
// as before.
func scanInstanceRecords(ctx context.Context, st release.Store, cfg ReconcileConfig, walk *WalkShare, sel Selector) (recordScan, error) {
	var ingress []Record
	var departureRecords []DepartureHost
	departureInvalid := false
	known, failedAccts, err := walk.accounts(ctx, st)
	if err != nil {
		return recordScan{}, err
	}
	readFailed := len(failedAccts) > 0
	unread := map[string]bool{}

	// --- collect in-scope records --------------------------------------------
	keys, partial, err := walk.subtree(ctx, st, known, "instances/")
	if err != nil {
		return recordScan{}, fmt.Errorf("provision: list apps: %w", err)
	}
	if partial {
		readFailed = true // unseen records must not read as retired
	}
	recs := map[string]Record{} // host -> record, in-scope only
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
	observed := map[string]Record{}
	var recordKeys []string
	for _, key := range keys {
		if _, _, _, ok := ParseRecordKey(key, known); ok {
			recordKeys = append(recordKeys, key)
		}
	}
	// stale holds hosts whose listed record the judge found its slot no
	// longer vouches for (a fieldless record beside a slot, a lifetime
	// behind its slot, a tombstone). Such a record is not in recs and not
	// protected: to this pass it is gone. The removal phase observes a
	// row's own key afresh before it acts on that.
	stale := map[string]bool{}
	var fleet map[string]Record
	var hosts map[string]int
	var unreadHosts map[string]bool
	if cfg.FleetOwners != nil {
		fleet, hosts, unreadHosts = map[string]Record{}, map[string]int{}, map[string]bool{}
	}
	// With a selector, every body is read first (a chunk at a time) and the
	// selection is made from the listing before any slot is read; only the
	// chosen keys are observed below, from their prefetched bodies. Without
	// one, each chunk is read and judged in turn, as it always was.
	var prefetched map[string]fetched
	judgedKeys := recordKeys
	var cov Coverage
	if sel != nil {
		prefetched = make(map[string]fetched, len(recordKeys))
		listed := make([]ListedRecord, 0, len(recordKeys))
		for _, part := range chunks(recordKeys) {
			for key, b := range getEach(ctx, st, part) {
				prefetched[key] = b
			}
			for _, key := range part {
				acct, app, host, _ := ParseRecordKey(key, known)
				b := prefetched[key]
				lr := ListedRecord{Key: key, Account: acct, App: app, Host: host, Raw: b.body, ETag: b.etag, ReadErr: b.err}
				if b.err == nil {
					lr.Rec, _ = decodeRecordAt(b.body, acct, app, host)
				}
				listed = append(listed, lr)
			}
		}
		var judge map[string]bool
		judge, cov = selectJudged(listed, sel)
		judgedKeys = make([]string, 0, len(judge))
		for _, key := range recordKeys {
			if judge[key] {
				judgedKeys = append(judgedKeys, key)
			}
		}
	} else {
		cov = newCoverage(len(recordKeys))
		cov.Judged = len(recordKeys)
	}
	for _, part := range chunks(judgedKeys) {
		bodies := prefetched
		if bodies == nil {
			bodies = getEach(ctx, st, part)
		}
		// One sequence per key: the prefetched read, then the judge's
		// observation of it (the slot read after the record, in bounded
		// rounds), then the checks below on the observation's record. A nil
		// judge decodes and path-checks the prefetched body only. The slot
		// reads run as the prefetch does, a handful at a time.
		observations := make(map[string]Observation, len(part))
		var obsMu sync.Mutex
		observe := func(key string) {
			acct, app, host, _ := ParseRecordKey(key, known)
			b := bodies[key]
			obs := cfg.Judge.ObserveWith(ctx, st, acct, app, host, b.body, b.etag, b.err)
			obsMu.Lock()
			observations[key] = obs
			obsMu.Unlock()
		}
		if cfg.Judge == nil {
			for _, key := range part {
				observe(key)
			}
		} else {
			forEach(part, observe)
		}
		for _, key := range part {
			acct, app, host, _ := ParseRecordKey(key, known)
			obs := observations[key]
			if !obs.Present {
				err := bodies[key].err
				if err == nil {
					err = obs.Err
				}
				if err == nil {
					err = os.ErrNotExist
				}
				log.Printf("provision: skipping record %s: read failed: %v", key, err)
				// The record's absence from recs below must not read as "the
				// bucket retired it" — a transient Get failure disables removal
				// for the whole pass, same as an unreadable account manifest.
				// A listed key whose body is gone by the time it is read is
				// the same failure, judge or no judge: absence is not
				// staleness.
				readFailed = true
				unread[acct+"/"+app] = true
				// The record may name a host another account's readable
				// record names too: the forward phase gives that host
				// nothing this pass.
				if unreadHosts != nil {
					unreadHosts[host] = true
				}
				continue
			}
			if obs.Verdict == LifetimeCorrupt {
				log.Printf("provision: skipping record %s: malformed: %v", key, obs.Err)
				protect[host] = true
				unread[acct+"/"+app] = true
				continue
			}
			if obs.Verdict == LifetimeUnreadable {
				// The record read, but its lifetime could not be judged this
				// pass (the slot would not read or is malformed, the rounds
				// ran out, a counter is out of range): protected like a
				// corrupt body, never taken for retired.
				log.Printf("provision: skipping record %s: its lifetime could not be judged: %v", key, obs.Err)
				protect[host] = true
				unread[acct+"/"+app] = true
				continue
			}
			if obs.Verdict == LifetimeStale {
				if cfg.HAIngress != nil && obs.Rec != nil {
					retired := *obs.Rec
					retired.Retired = true
					ingress = append(ingress, retired)
				}
				log.Printf("provision: skipping record %s: its host incarnation slot no longer vouches for it", key)
				stale[host] = true
				// Over a record view snapshot the body may be older than
				// the bucket's slot (a record migrated after the snapshot
				// was taken), so the bucket's own observation decides the
				// report: a body still stale there, or gone, is a
				// confirmed retirement and leaves the app vouched for; a
				// valid, corrupt or unjudgeable one is a record this pass
				// did not apply, so the app is not.
				// The confirmation is cached per snapshot under an
				// unchanged retired slot (reportRetirementConfirmed).
				if onSnapshot(st) && !reportRetirementConfirmed(ctx, cfg.Judge, st, obs, acct, app, host) {
					unread[acct+"/"+app] = true
				}
				continue
			}
			rec := *obs.Rec
			if cfg.HAIngress != nil {
				ingress = append(ingress, rec)
			}
			observed[rec.Host] = rec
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
				unread[acct+"/"+app] = true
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
				unread[acct+"/"+app] = true
				continue
			}
			if rec.ReplicaAssignment != nil && !replicaAssignmentAdmitted(rec) {
				protect[host] = true
				unread[acct+"/"+app] = true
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
				unread[acct+"/"+app] = true
				continue
			}
			// Scope. For a home-boxed record this is the region/pool test it
			// always was; for a static or public-addr one the region half widens
			// to every platform box in the deployment (everywhereClass, above).
			// A replica record narrows it: it belongs ONLY to the box whose
			// placement is the record's own Region — the placement the create
			// door validated as armed — so a replica record minted on the wrong
			// region would mint a route with no mirror behind it and no lease
			// speaking to it, a process holding live order data nobody
			// authorized into that region (the residence rule, #162). Every
			// other box skips it exactly like any other out-of-scope record;
			// the replica's own box sees Region == cfg.Region through the
			// ordinary test above.
			if hosts != nil {
				hosts[rec.Host]++
			}
			if cfg.Departures != nil {
				h, ok := departureInstance(rec, bodies[key].body)
				departureRecords = append(departureRecords, h)
				departureInvalid = departureInvalid || !ok
			}
			if !cfg.inScope(rec.Region, rec.Pool, everywhereClass(rec)) {
				// On the hub, a fleet-placed record skipped only at the
				// fleet boundary is the forward phase's (spec §4.3 step
				// 1): judged and validated above exactly as an in-scope
				// record, kept here for its decision. Pool records are
				// kept too, so the phase refuses them out loud.
				if fleet != nil {
					if _, onFleet := registry.FleetPlacement(rec.Region); onFleet && rec.Region != cfg.Region {
						if _, dup := fleet[rec.Host]; !dup {
							fleet[rec.Host] = rec
						}
					}
				}
				continue // another agent's jurisdiction, not this pass's business
			}
			// On a fleet box, a record labelled for another box is that
			// box's alone (managed fleets 1b, rule 2): skipped exactly as an
			// out-of-scope record is, so it is never minted, staged or
			// started here, and the removal phase removes this box's row of
			// it as record gone. Not kept for the forward phase: the
			// record's region is this box's own.
			if !cfg.ownsRecord(rec) {
				continue
			}
			// Two accounts writing the same host is a collision this pass
			// cannot arbitrate silently: whichever record this listing reaches
			// FIRST wins the host, and the loser is skipped loudly rather than
			// overwriting the winner in the map with no trace of the conflict.
			if prev, dup := recs[rec.Host]; dup {
				log.Printf("provision: duplicate host %s: keeping %s, skipping %s", rec.Host,
					RecordKey(prev.Account, prev.App, prev.Host), RecordKey(rec.Account, rec.App, rec.Host))
				// The host's owner is in dispute: neither app vouches for it.
				unread[prev.Account+"/"+prev.App] = true
				unread[rec.Account+"/"+rec.App] = true
				continue
			}
			recs[rec.Host] = rec
		}
	}
	return recordScan{ingress: ingress, observed: observed, departureRecords: departureRecords, departureInvalid: departureInvalid, recs: recs, protect: protect, readFailed: readFailed, known: known, stale: stale,
		unread: unread, failedAccts: failedAccts, partial: partial, fleet: fleet, hosts: hosts, unreadHosts: unreadHosts, cov: cov}, nil
}

// instanceScan is the start of a Reconcile pass after passStart, extracted
// from Reconcile for the code-health ratchet, order unchanged: the instance
// scan, its Coverage into the report, HA ingress and the departure family
// from it, then (when it read) the replica observations and the lifetime
// index. scan is the pass's re-walk for a store (the snapshot pass's live
// walks), selecting as the pass does.
func (cfg ReconcileConfig) instanceScan(ctx context.Context, s release.Store, reg *registry.Registry) (sc recordScan, scan func(release.Store) (recordScan, error), err error) {
	// The snapshot pass's live re-walks below list for themselves (nil);
	// only the pass's own scan lists through its shared walk (liveWalk).
	// On a filtered pass (JudgeSelected) each scan selects by the box's
	// local state read just before it (passSelector); a live re-walk also
	// judges every key the pass's own scan did not skip (rule 7'), so it
	// re-decides from the bucket what that scan decided.
	var scanned *Coverage
	scan = func(st release.Store) (recordScan, error) {
		return scanInstanceRecords(ctx, st, cfg, nil, cfg.passSelector(reg, scanned))
	}
	sc, err = scanInstanceRecords(ctx, s, cfg, cfg.liveWalk(s), cfg.passSelector(reg, nil))
	if cfg.Report != nil {
		cfg.Report.Coverage = sc.cov
	}
	if cfg.HAIngress != nil {
		cfg.HAIngress(sc.ingress, sc.ingressError(err))
	}

	// A filtered scan certifies no whole set (Coverage.Certifies): the
	// family is published incomplete.
	cfg.Departures.family("instance", sc.departureRecords, sc.cov.Certifies(err == nil && !sc.departureInvalid && !sc.readFailed && !sc.partial && len(sc.unread) == 0 && len(sc.protect) == 0))
	if err != nil {
		return sc, scan, err
	}
	scanned = &sc.cov
	if cfg.ReplicaObserved != nil && !cfg.DryRun && !sc.readFailed && !sc.partial {
		for host, rec := range sc.observed {
			if !sc.protect[host] && !sc.unread[rec.Account+"/"+rec.App] && replicaAssignmentAdmitted(rec) {
				if rec.ReplicaAssignment == nil || (rec.Region == cfg.Region && cfg.inScope(rec.Region, rec.Pool, everywhereClass(rec))) {
					cfg.ReplicaObserved(rec)
				}
			}
		}
	}
	if cfg.Lifetimes != nil && !cfg.DryRun {
		if sc.readFailed || sc.partial {
			cfg.Lifetimes.Merge(sc.recs)
		} else {
			cfg.Lifetimes.Replace(sc.recs)
		}
	}
	return sc, scan, nil
}

// passStart is the start of a Reconcile pass, extracted from Reconcile for
// the code-health ratchet, order unchanged. On a joining managed box
// (cfg.Joining, managed fleets 2b-2) it does nothing and answers false:
// Reconcile then returns before it lists, mints or removes anything.
// Otherwise it withdraws pools this box no longer serves, adds the demo
// claim holds and defaults Now, and answers the pass's config and true.
func (cfg ReconcileConfig) passStart(ctx context.Context, s release.Store, reg *registry.Registry) (ReconcileConfig, bool) {
	if cfg.joining() {
		return cfg, false
	}
	cfg.withdrawPools(ctx, s, reg, false)
	cfg = withDemoClaimHolds(cfg)
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return cfg, true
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
func Reconcile(ctx context.Context, s release.Store, reg *registry.Registry, cfg ReconcileConfig) error {
	// A joining managed box returns before anything (passStart).
	cfg, admitted := cfg.passStart(ctx, s, reg)
	if !admitted {
		return nil
	}
	// A pass with a judge reads and writes records judged and sequenced,
	// whoever called it; a nil judge leaves ctx as it is.
	ctx = WithLifetimes(ctx, cfg.Judge)
	// Emptied first, so a pass that returns an error reports nothing.
	if cfg.Report != nil {
		cfg.Report.Complete = map[string]bool{}
	}

	sc, scan, err := cfg.instanceScan(ctx, s, reg)
	if err != nil {
		return err
	}
	recs, protect, readFailed := sc.recs, sc.protect, sc.readFailed
	// What the report will say (ReconcileReport): every app starts out
	// unvouched-for, and a host counts only once its record is positively
	// applied below. A dry run applies nothing.
	pr := &passReport{whole: sc.partial || cfg.DryRun, apps: sc.unread, accts: sc.failedAccts, applied: map[string]bool{}}

	// --- manifest seed cache, per (acct, app), lazily -------------------------
	// known=false (a genuine read failure, not "no manifest") means the seed
	// value returned is a mint-only fallback: safe to hand a BRAND NEW route
	// (nothing existing to protect; the next readable pass converges it),
	// never safe to feed the converge branch below — SetSeed-ing an existing
	// route to "" on a transient blip would erase a working seed for a
	// reason that has nothing to do with the manifest actually changing.
	// Each app with records costs two reads below (its manifest and its trash
	// marker), made lazily, one at a time, inside the record loop. Both are
	// read here first, eight at a time, for every app the records name; the
	// lookups below then judge exactly what they judged before, from these
	// results, and read for themselves only for an app not prefetched (a
	// route's app with no record, at removal time).
	// The manifest is kept only as the seed it renders to, never whole: the
	// lookup below has always reduced it to that at once.
	type manifestRead struct {
		seed   string
		policy *UpdatePolicy
		err    error
	}
	type tombRead struct {
		tomb *release.AppTombstone
		err  error
	}
	var recApps []string
	appOf := map[string]acctApp{}
	for _, rec := range recs {
		k := acctApp{rec.Account, rec.App}
		id := rec.Account + "/" + rec.App
		if _, seen := appOf[id]; !seen {
			appOf[id] = k
			recApps = append(recApps, id)
		}
	}
	slices.Sort(recApps)
	manifests := map[acctApp]manifestRead{}
	tombs := map[acctApp]tombRead{}
	var prefetchMu sync.Mutex
	forEach(recApps, func(id string) {
		k := appOf[id]
		// Trash first, as the record loop asks: an app in the trash, or one
		// whose marker will not read, is never minted for, so its manifest
		// was never read and is not read here either.
		tomb, terr := release.ReadAppTombstone(ctx, s, k.acct, k.app)
		prefetchMu.Lock()
		tombs[k] = tombRead{tomb, terr}
		prefetchMu.Unlock()
		if tomb != nil || terr != nil {
			return
		}
		m, merr := GetManifest(ctx, s, k.acct, k.app)
		r := manifestRead{err: merr}
		if merr == nil {
			r.seed = seedJSON(m)
			r.policy = m.Updates
		}
		prefetchMu.Lock()
		manifests[k] = r
		prefetchMu.Unlock()
	})
	// The forward phase's apps (fleet public routes spec §4.3 step 1, R2-4):
	// a second, trash-only prefetch over the kept records' apps not already
	// read above, into the same tombs map trashFor answers from. The marker
	// alone: a forward app's manifest, seed and policy are never read.
	var fleetApps []string
	for _, rec := range sc.fleet {
		id := rec.Account + "/" + rec.App
		if _, seen := appOf[id]; !seen {
			appOf[id] = acctApp{rec.Account, rec.App}
			fleetApps = append(fleetApps, id)
		}
	}
	slices.Sort(fleetApps)
	forEach(fleetApps, func(id string) {
		k := appOf[id]
		tomb, terr := release.ReadAppTombstone(ctx, s, k.acct, k.app)
		prefetchMu.Lock()
		tombs[k] = tombRead{tomb, terr}
		prefetchMu.Unlock()
	})
	// The apps' signed operator policies (#328, #329), for the apps this
	// pass mints or keeps rows for: those with an in-scope record and a
	// trash marker read and absent. Read through the cache, so a pass reads
	// the store only for what may have changed (spec §3a, ruling 11), eight
	// at a time, from the bucket itself, never a record view snapshot.
	var policyApps [][2]string
	for _, id := range recApps {
		k := appOf[id]
		if t := tombs[k]; t.tomb == nil && t.err == nil {
			policyApps = append(policyApps, [2]string{k.acct, k.app})
		}
	}
	policyCache := cfg.Policies
	policyScope := readScope{backstop: policyCache != nil && cfg.PolicyScope == nil}
	if policyCache == nil {
		// No agent cache: an empty one for this pass alone, which never
		// lists (backstop false), so each app is read with one GET.
		policyCache = NewPolicyCache(nil)
	}
	if in := cfg.PolicyScope; in != nil {
		policyScope.only = func(a [2]string) bool { return in(a[0], a[1]) }
	}
	policyNow := cfg.Now()
	policies := newPolicyPass(policyCache.read(ctx, freshStore(s), cfg.ReleasePub, policyApps, policyNow, policyScope), policyNow)

	seedCache := map[acctApp]string{}
	seedKnown := map[acctApp]bool{}
	seenManifest := map[acctApp]bool{}
	seedFor := func(acct, app string) (seed string, known bool) {
		k := acctApp{acct, app}
		if seenManifest[k] {
			return seedCache[k], seedKnown[k]
		}
		seenManifest[k] = true
		var rendered string
		var err error
		if r, ok := manifests[k]; ok {
			rendered, err = r.seed, r.err
		} else {
			var m *Manifest
			if m, err = GetManifest(ctx, s, acct, app); err == nil {
				rendered = seedJSON(m)
			}
		}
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
			pr.fail(acct, app)
			return "", false
		}
		seedCache[k], seedKnown[k] = rendered, true
		return seedCache[k], seedKnown[k]
	}

	// policyFor is the app's update policy for this pass (settings spec
	// §3.2). known is false when the manifest could not be read: the caller
	// then leaves every row's update_settings as it is, because a read
	// failure is not evidence the policy went away. An absent manifest is
	// known: no policy.
	policyFor := func(acct, app string) (*UpdatePolicy, bool) {
		k := acctApp{acct, app}
		if r, ok := manifests[k]; ok {
			if r.err != nil {
				return nil, errors.Is(r.err, os.ErrNotExist)
			}
			return r.policy, true
		}
		m, err := GetManifest(ctx, s, acct, app)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil, true
		case err != nil:
			return nil, false
		}
		return m.Updates, true
	}
	// strippedRootfs is the box's backstop against an older console
	// (whole-branch review P1-2): such a console decodes a rootfs record
	// without its runtime, so a typed rewrite drops it, and its create door
	// writes a record with none for a rootfs app. A row minted from that
	// record would be a binary row, its runtime fixed at mint (§5.0), so
	// before minting a row for a record with no runtime the pass reads the
	// app's kind marker (release.ReadAppKindMarker: one GET, once per app
	// per pass, only for a record with no row yet) and a rootfs app's
	// record is left unmaterialized and logged, an inert refusal. Every
	// rootfs app has a marker, written by its first ship and never
	// rewritten; an app with none (binary apps shipped before markers) is
	// not rootfs. A marker that cannot be read defers the mint this pass.
	// Only a socket-backed instance record (DerivesPaths) is a process a
	// runtime describes: a static or upstream-backed record of a rootfs app
	// carries none by design (the create door mints it plain) and is minted
	// as before, with no read (whole-branch review round 2, P1).
	kindReads := map[acctApp]struct {
		rootfs bool
		err    error
	}{}
	strippedRootfs := func(rec Record) bool {
		if rec.Runtime != "" || !rec.DerivesPaths() {
			return false
		}
		k := acctApp{rec.Account, rec.App}
		r, seen := kindReads[k]
		if !seen {
			mk, err := release.ReadAppKindMarker(ctx, freshStore(s), rec.Account, rec.App)
			r.rootfs, r.err = err == nil && mk != nil && mk.Kind == release.KindRootfs, err
			kindReads[k] = r
		}
		switch {
		case r.err != nil:
			log.Printf("provision: %s: not minted this pass: the app's kind could not be read: %v", rec.Host, r.err)
			return true
		case r.rootfs:
			log.Printf("provision: %s: not minting a binary row: app %q (acct %q) is a rootfs app and this record carries no runtime, so a console from before rootfs support wrote it; leaving it unmaterialized",
				rec.Host, rec.App, rec.Account)
			return true
		}
		return false
	}

	// policyUnread says a row was not minted because policyFor could not
	// read the app's policy. A read failure is not "no policy": minting now
	// would mint an instance that inherits manual as auto, and root would
	// adopt the head over its data's build. Absent is known.
	policyUnread := func(host string) {
		log.Printf("provision: %s: not minted this pass: the app's update policy could not be read", host)
	}

	// --- trash cache, per (acct, app), lazily ---------------------------------
	// An app in the trash provisions nothing, and its existing routes are
	// RETIRED — both halves are this pass's job (#340).
	//
	// Retirement used to be domains.Reconcile's alone, on the grounds that it
	// held the production-flag guard. That deferral was a live bug: the
	// domains pass runs only on the box holding the housekeeper lease
	// (agent.go's domainsLoop wraps it in runHousekeeperDuties), and its
	// registry write is local, so on a multi-box deployment every OTHER box
	// kept a trashed app's route forever and went on serving it from its own
	// edge. Single-box deployments were correct by accident. This pass runs
	// on every box and already reads the marker, so the trigger belongs here
	// — and the guard comes with it (cfg.ReleasePub). Both passes now remove
	// and neither mints, so they agree rather than fight.
	//
	// One marker, two DIFFERENT answers, and conflating them is the trap:
	//
	//   declineMint — true also when the marker is UNREADABLE. Not minting
	//     is the reversible direction, and a bucket writer who could plant
	//     garbage here to stall minting can already retire the instance
	//     outright by deleting its record.
	//   removable — true ONLY for a marker positively read and present,
	//     whose app is not flagged production. Removal is not reversible, so
	//     an unreadable marker (or an unreadable flag) must never reach it.
	//
	// trashOver is that lookup over st, answering from pre where pre holds
	// the app: the pass's own over s and its prefetch, and the removal
	// phase's over the bucket when this pass reads a snapshot (below).
	trashOver := func(st release.Store, pre map[acctApp]tombRead) func(acct, app string) trashState {
		trashCache := map[acctApp]trashState{}
		trashSeen := map[acctApp]bool{}
		return func(acct, app string) trashState {
			k := acctApp{acct, app}
			if trashSeen[k] {
				return trashCache[k]
			}
			trashSeen[k] = true
			var tomb *release.AppTombstone
			var err error
			if r, ok := pre[k]; ok {
				tomb, err = r.tomb, r.err
			} else {
				tomb, err = release.ReadAppTombstone(ctx, st, acct, app)
			}
			switch {
			case err != nil:
				log.Printf("provision: trash marker for %s/%s unreadable: %v — not minting for this app", acct, app, err)
				trashCache[k] = trashState{declineMint: true}
			case tomb != nil:
				log.Printf("provision: %s/%s is in the trash — not minting instance routes for it", acct, app)
				trashCache[k] = trashState{declineMint: true, removable: productionClear(ctx, st, cfg.ReleasePub, acct, app)}
			}
			return trashCache[k]
		}
	}
	trashFor := trashOver(s, tombs)
	trashedFor := func(acct, app string) bool { return trashFor(acct, app).declineMint }

	// --- the forward phase (fleet public routes spec §4.3) --------------------
	// Before the instance phase lists and mints, so a record that moved from
	// a fleet into this box's region finds its forward row gone (on a whole
	// pass) before the instance phase looks for a row at its host. It
	// retires only when the scan was whole and nothing failed to read, and
	// over a record view snapshot only what the bucket's own walk confirms.
	//
	// Armed (FleetOwners set), a host both an in-scope record and a kept
	// fleet record name is a collision (spec §4.3): given neither. The
	// forward phase mints no forward row there, and the instance loop below
	// mints and converges no instance row there; the in-scope record stays
	// in recs, so an instance row already at the host is not retired by the
	// removal phase (its record is present), only left as it is. Dormant,
	// fleet is nil and nothing collides: the instance pass is today's.
	collides := func(sc recordScan) map[string]bool {
		out := map[string]bool{}
		for h := range sc.fleet {
			if _, here := sc.recs[h]; here {
				out[h] = true
			}
		}
		return out
	}
	collide := collides(sc)
	fwdView := func(sc recordScan, trashFor func(acct, app string) trashState) forwardView {
		disputed := map[string]bool{}
		for h := range sc.protect {
			disputed[h] = true
		}
		for h := range sc.unreadHosts {
			disputed[h] = true
		}
		for h, n := range sc.hosts {
			if n > 1 {
				disputed[h] = true
			}
		}
		return forwardView{fleet: sc.fleet, disputed: disputed, collide: collides(sc), trashFor: trashFor, skipped: sc.cov.SkippedHosts}
	}
	fp := &forwardPhase{cfg: cfg, reg: reg, view: fwdView(sc, trashFor), whole: !sc.readFailed && !sc.partial}
	if onSnapshot(s) {
		fp.confirm = func() (forwardView, bool) {
			live := freshStore(s)
			lsc, err := scan(live)
			if err != nil || lsc.readFailed || lsc.partial {
				return forwardView{}, false
			}
			return fwdView(lsc, trashOver(live, nil)), true
		}
	}
	fp.run()

	// --- mint / converge / conflict -------------------------------------------
	routes, err := reg.List()
	if err != nil {
		return fmt.Errorf("provision: list routes: %w", err)
	}
	byHost := map[string]registry.Route{}
	for _, rt := range routes {
		byHost[rt.Host] = rt
	}
	mintLayout := mintLayoutReader(ctx, s, cfg)
	// The import journal is read before the records are acted on, every
	// pass (seeded-instances spec §5.7, seedreconcile.go). A host it handled
	// is skipped by the loop below, and every journaled host by the removal
	// phase: the journal owns the row until its row is gone. An unreadable
	// journal could hide any host, so the removal phase does not run.
	// A colliding host's journal waits too (given neither): its row is the
	// instance pass's to leave exactly as it is, the import's included.
	journalHandled, journaled, journalOK := journalPass(ctx, s, reg, cfg, recs, readFailed, protect, collide)
	if !journalOK {
		readFailed = true
		pr.whole = true // an unread journal could be holding any host's import gate
	}

	for _, rec := range recs {
		if journalHandled[rec.Host] {
			continue
		}
		if collide[rec.Host] {
			log.Printf("provision: %s: a fleet record names this host too; neither an instance row nor a forward row is minted on this hub", rec.Host)
			continue
		}
		if trashedFor(rec.Account, rec.App) {
			continue
		}
		if cfg.RunSeen != nil && rec.ActiveRun != nil {
			cfg.RunSeen(rec)
		}
		if cfg.InteractiveSeen != nil && rec.Interactive != nil {
			cfg.InteractiveSeen(rec)
		}
		existing, ok := byHost[rec.Host]
		var replacing *registry.Route
		// A forward row at the host is the forward phase's (fleet public
		// routes spec §4.3): the record moved here from a fleet, and the
		// phase retires the row on a whole pass, after which this loop
		// mints. Until then nothing here writes over it, and the record is
		// not applied. A link's forward row is never retired by any pass
		// here (only the link's own doors remove it), so the record waits
		// for the link to let the host go.
		if ok && existing.IsForward() {
			if linkID, link := registry.LinkPlacement(existing.Region); link {
				log.Printf("provision: %s: link %s's forward row holds the host; no pass here retires a link's row, so the record is not applied", rec.Host, linkID)
				continue
			}
			log.Printf("provision: %s: a forward row holds the host; the forward phase retires it on a whole pass", rec.Host)
			continue
		}
		if ok && rec.ReplicaAssignment != nil {
			if !replicaRowLifetimeAllowed(rec, existing) {
				continue
			}
			inc, _ := Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			if existing.ReplicaIncarnation != "" && existing.ReplicaIncarnation != inc {
				if !replicaRowOlder(rec, existing) || existing.HoldOp != "" {
					continue
				}
				if cfg.DryRun {
					log.Printf("provision: dry-run: would replace %s's replica row of lifetime %d with lifetime %d", rec.Host, existing.Incarnation, rec.Incarnation)
					continue
				}
				if cfg.ClaimEnabled {
					if err := cfg.claimRetire(ctx, reg, existing); err != nil {
						log.Printf("provision: remove retired %s route %s: %v", existing.Kind, existing.Host, err)
						continue
					}
					log.Printf("provision: removed retired %s route %s (older replica lifetime)", existing.Kind, existing.Host)
				} else {
					observed := existing
					replacing = &observed
				}
				ok, existing = false, registry.Route{}
			}
		}
		// A mint-only fallback ("", the record-already-written-is-truth
		// case) is fine here even when the manifest is unreadable this
		// pass — there is no existing seed value a brand new route could
		// clobber, and a later pass converges it once the manifest reads.
		seed, seedIsKnown := seedFor(rec.Account, rec.App)
		if !ok && strippedRootfs(rec) {
			continue
		}
		// A row with a runtime takes no seed (D5), so a seeded record over
		// one is refused before seed dispatch: an aborted replica seed would
		// otherwise retire the row (retireAbortedSeedRow), and a ready one
		// would converge SeedSource onto it, which a wake's seeded restore
		// reads. Only a record that lost its runtime (or a bucket write) can
		// get here, since ValidateShape refuses a seed on a rootfs record.
		// The row is left as it is and the record is not applied.
		if rec.Seed != nil && ok && existing.Runtime != "" {
			log.Printf("provision: %s: record carries seed %s but the row has runtime %q, which takes no seed; leaving the row alone",
				rec.Host, rec.Seed.ID, existing.Runtime)
			continue
		}
		// A seed is dispatched before anything else (seeded-instances spec
		// §3.2, codex 13): an aborted one is finished, an unready one is
		// skipped, and a seeded row never carries the manifest's seed
		// command.
		if rec.Seed != nil {
			var row *registry.Route
			if ok {
				row = &existing
			}
			switch seedAction(rec, row, cfg, mintLayout, journalOK) {
			case seedSkip:
				continue
			case seedSwap:
				// The swap mints the import's row, so it waits for the
				// app's update policy as a mint does (settings spec §3.2).
				p, pKnown := policyFor(rec.Account, rec.App)
				if !pKnown {
					policyUnread(rec.Host)
					continue
				}
				swapImport(ctx, s, reg, cfg, rec, row, mintLayout, p, policies.cols(rec))
				continue
			case seedFinishAbort:
				if rec.Seed.DemoClaim() {
					abortDemoClaimSeed(ctx, s, reg, cfg, rec, row)
					continue
				}
				// A --from seed this box minted is still running: its row
				// goes first, and a later pass that finds no row rolls the
				// seed back (seedreconcile.go).
				if ok && abortRetiresRow(rec) {
					retireAbortedSeedRow(ctx, reg, cfg, rec, existing)
					continue
				}
				finishAbortedSeed(ctx, s, reg, cfg, rec)
				continue
			}
			seed, seedIsKnown = "", true
		}
		// Existing rows across lifetimes (self-serve moves plan 1 Task 7),
		// rule (0): a predecessor's row held by an op this record does not
		// carry is retired by that op first, whatever the record asks; the
		// record is then minted on this pass as a missing row is.
		if ok && heldByVanishedPredecessor(cfg, rec, existing) {
			if !retireHeldPredecessor(cfg, rec, existing) {
				continue
			}
			ok, existing = false, registry.Route{}
			if strippedRootfs(rec) {
				continue
			}
		}
		// Nor does a row with a runtime take the manifest's seed (D5): it is
		// a binary's argv, and RouteFor mints a rootfs row without it, so
		// the owned arm's seed converge must not write it on a later pass.
		// The row decides when there is one (the runtime is fixed at mint),
		// so a record that lost its runtime does not seed the rootfs row it
		// still describes, and a binary row under a record claiming a
		// runtime keeps its seed. With no row, the record decides.
		if (!ok && rec.Runtime != "") || (ok && existing.Runtime != "") {
			seed, seedIsKnown = "", true
		}
		// A move's hold is judged first (moves spec §9.6). A missing row is
		// minted held by mintHeld, which has a ready mint's refusals and
		// the same claim hook (below) around its write, so the hold and the
		// claim both have to allow the mint. An existing row is held in
		// place with a narrow status write, outside the claim hook as the
		// other status writers are, and then converged as usual: the owned
		// branch's narrow setters never touch status or hold_op. With
		// cfg.PairOf the hold writes the lifetime pair in the same statement
		// (rule (i)).
		// held: a running move owns this row this pass, so the record is not
		// counted as applied even when every write below lands.
		held := false
		status, op, h, herr := cfg.heldFor(ctx, rec, existing, ok)
		if herr != nil {
			log.Printf("provision: %s: neither minted nor changed this pass: whether a move holds it could not be decided: %v", rec.Host, herr)
			continue
		}
		if h {
			held = true
			if !ok {
				p, known := policyFor(rec.Account, rec.App)
				mintHeld(ctx, reg, cfg, rec, seed, status, op, p, known, policies.cols(rec))
				continue
			}
			holdExisting(ctx, s, reg, cfg, rec, existing, status, op)
		}
		// Rules (ii) and (iii): an unheld row of an older lifetime that no
		// hold is asked of takes this record's lifetime.
		if ok && !held {
			installRowLifetime(reg, cfg, rec, existing)
		}

		// Refusals that need no claim are decided BEFORE cfg.claimInstall: the
		// hook activates the host guard and writes inventory, effects that a
		// record this pass will not act on must never cause. Only work that
		// is going to touch the registry reaches it.
		prior := replacing // an existing same-owner replica uses its own CAS
		nested := false
		if ok {
			prior = &existing
			nested = NestedPaths(cfg.DataDir, existing)
		} else {
			// A box that declared CARLOS_INBOUND=none (design §8) has told
			// this pass what work it will ACCEPT, not made a claim about its
			// network — fleet boxes are already outbound-only dial in this
			// estate. Ordinary instance records carry no placement
			// vocabulary of their own (that is ReconcileSidecars' gate,
			// Task 9, over SidecarRecord.Placement); every routed instance
			// this pass mints needs inbound service, so a no-inbound box
			// must refuse ALL of them outright, loudly, rather than mint
			// something it can never serve — a misfiled record becomes a
			// log line here, never a silent outage.
			if cfg.Inbound == InboundNone {
				log.Printf("provision: refusing to mint route %s (app %q acct %q): this box declares "+
					"CARLOS_INBOUND=none (no-inbound) and cannot serve routed instance traffic", rec.Host, rec.App, rec.Account)
				continue
			}
			// The box's layout decides the paths a fresh row is minted at.
			// Read once per pass, lazily, so a pass with nothing to mint
			// never reads it; a read that fails defers every mint on this
			// pass (ReconcileConfig.Layout).
			var lerr error
			if nested, lerr = mintLayout(); lerr != nil {
				log.Printf("provision: %s: not minting this pass: the box's layout could not be decided: %v", rec.Host, lerr)
				continue
			}
		}
		// The route's whole shape now comes from the record (routeFor):
		// Kind, Addr, Unit, Environment, StatusNamed, Hibernate and the
		// path derivation. A record carrying none of them still mints the
		// exact route this branch hardcoded before they existed — that is
		// the additivity rule, pinned by TestRecordWireShapeIsAdditive and
		// TestReconcileMints.
		p, pKnown := policyFor(rec.Account, rec.App)
		if !ok && !pKnown {
			policyUnread(rec.Host)
			continue
		}
		nr := RouteFor(rec, cfg.DataDir, seed, nested, p)
		// The app policy's columns (#328, #329): a fresh row carries the
		// verified policy from its first pass, or none while it cannot be
		// read (a mint never waits for it). An existing row's are converged
		// below; set here only so the claim hook sees the row it would mint.
		var ap appPolicyCols
		if ok {
			ap = policies.forRow(rec, existing)
		} else {
			ap = policies.cols(rec)
			ap.stamp(&nr)
		}
		// A box that cannot provide this instance's config must not
		// admit it: it would start without its secrets, and a keyed
		// sibling would be left with a route that lost the race to one
		// that was never going to work. Refused before the claim hook, the
		// write and the dry-run line, so a dry run reports what a real pass
		// would do.
		if !ok && cfg.ConfigGate != nil {
			if err := cfg.ConfigGate(ctx, nr); err != nil {
				continue
			}
		}
		// An existing row this record neither owns nor may adopt is known to be
		// left alone before any claim work: with claims on, the hook would
		// activate the guard and write inventory only to be refused after.
		// (Flag off, the same decision is made inside the write below.)
		if ok && cfg.ClaimEnabled && !(existing.Provisioned && existing.App == rec.App && existing.Account == rec.Account) {
			if reason := shapeMismatch(existing, nr); reason != "" {
				log.Printf("provision: %s exists but is not the route this record describes (%s) — leaving it alone",
					rec.Host, reason)
				continue
			}
		}
		selected := ClaimRecord{Host: rec.Host, Key: RecordKey(rec.Account, rec.App, rec.Host), Family: "instance", Account: rec.Account, App: rec.App, CreatedAt: rec.CreatedAt, Value: rec, Route: nr, DryRun: cfg.DryRun}
		if err := cfg.claimInstall(ctx, selected, prior, func(owner registry.ClaimOwnership) error {
			switch {
			case !ok:
				nr.ClaimOwnership = owner
				if cfg.DryRun {
					log.Printf("provision: dry-run: would mint %s route %s (app %q acct %q channel %q)",
						nr.Kind, rec.Host, rec.App, rec.Account, rec.Channel)
					return nil
				}
				if rec.Seed.DemoClaim() {
					if err := reg.CreateSeedRoute(nr); err != nil {
						return err
					}
				} else if replacing != nil {
					if !replaceOlderReplica(reg, *replacing, nr) {
						return nil
					}
				} else if err := cfg.mintRoute(reg, nr); err != nil {
					if !cfg.ClaimEnabled && cfg.GuardMint != nil {
						return err
					}
					log.Printf("provision: mint %s: %v", rec.Host, err)
					return nil
				}
				log.Printf("provision: minted %s route %s (app %q acct %q)", nr.Kind, rec.Host, rec.App, rec.Account)
				// Minted with a known seed: the row is the record's own. A
				// mint-only fallback seed is converged by a later pass.
				pr.applied[rec.Host] = seedIsKnown && !held
			case existing.Provisioned && existing.App == rec.App && existing.Account == rec.Account:
				// The columns this record owns (design §4.1, issue #130). Narrow
				// UPDATEs, never a re-Upsert: a read-modify-write racing a
				// deploy's SetVersions or the activator's SetNextDue would
				// clobber those, and Upsert cannot express "clear Environment"
				// at all (it preserves a non-empty value by design).
				//
				// applied counts this record toward its app's report: every
				// step below has to land, including those with nothing to
				// write, and an unread policy or seed is a step not taken.
				moved, convErr := convergeOwned(reg, existing, rec, p, pKnown, ap, cfg.DryRun)
				if moved && cfg.PolicyChanged != nil {
					cfg.PolicyChanged(rec.Host)
				}
				applied := convErr == nil && pKnown && seedIsKnown && !held
				// Absent means "this record does not speak to hibernation" —
				// never a derivation stamped over an operator's own setting.
				//
				// Converging hibernation OFF also drops the route's replication
				// rung, inside registry.SetHibernate — a rung is read only on
				// the activator's wake path, so on a route the record has just
				// stopped hibernating it would describe nothing that happens
				// while `carlos routes` went on printing it. A record cannot
				// express the rung (it is box-scoped, like caps and tunnel), so
				// this pass cannot restore one either; the drop is LOGGED with
				// the flip rather than left for an operator to notice, because
				// it is the one operator-typed value a converge tick can
				// silently spend.
				//
				// A nested row keeps its flag whatever the record says: only a
				// row the activator manages is one the layout revert can stop
				// and move back, so clearing the flag would strand its files
				// under the instance tree (design §8.2, downgrade rules). A row
				// with a layout journal is mid-move whatever its paths say, and
				// recovery needs it managed just the same.
				//
				// A row's runtime, and a rootfs row's hibernation, are fixed
				// at mint (spec §5.0): no record converges either, and the
				// skip keys on any runtime on either side, as
				// registry.SetHibernate's refusal does (an unknown runtime is
				// fixed and inert). An older console's rewrite that drops
				// "runtime" therefore never changes what the box runs. That
				// disagreement, and a rootfs hibernation one, is logged and
				// leaves applied alone: the box's answer is final, and a
				// record counted unapplied for it would keep the app's report
				// incomplete for good.
				if existing.Runtime != "" || rec.Runtime != "" {
					if existing.Runtime != rec.Runtime {
						log.Printf("provision: %s: record runtime %q, row %q: the runtime is fixed at mint; leaving the row's runtime and hibernation alone",
							rec.Host, rec.Runtime, existing.Runtime)
						// A record that claims a runtime its row does not
						// run is not applied: no writer of this series
						// produces it. The other direction, a record that
						// lost its runtime (an older console's rewrite),
						// stays applied, as above.
						if rec.Runtime != "" {
							applied = false
						}
					} else if rec.Hibernate != nil && existing.Hibernate != *rec.Hibernate {
						log.Printf("provision: %s: record hibernate %v, row %v: a rootfs row's hibernation is fixed at mint; leaving it alone",
							rec.Host, *rec.Hibernate, existing.Hibernate)
					}
				} else if rec.Hibernate != nil && existing.Hibernate != *rec.Hibernate && !*rec.Hibernate &&
					(NestedPaths(cfg.DataDir, existing) || LayoutJournalExists(cfg.DataDir, rec.Host)) {
					log.Printf("provision: %s: record asks to clear hibernate but the row's paths are nested; revert the layout first", rec.Host)
					applied = false
				} else if rec.Hibernate != nil && existing.Hibernate != *rec.Hibernate {
					dropped := ""
					if !*rec.Hibernate && existing.Replication != "" {
						dropped = fmt.Sprintf(" (replication %q cleared: only a hibernating route's rung is read)", existing.Replication)
					}
					if cfg.DryRun {
						log.Printf("provision: dry-run: would converge %s hibernate %v -> %v%s", rec.Host, existing.Hibernate, *rec.Hibernate, dropped)
					} else if err := reg.SetHibernate(rec.Host, *rec.Hibernate); err != nil {
						log.Printf("provision: converge hibernate on %s: %v", rec.Host, err)
						applied = false
					} else {
						log.Printf("provision: converged %s hibernate %v -> %v%s", rec.Host, existing.Hibernate, *rec.Hibernate, dropped)
					}
				}
				if signinPairDiffers(existing, rec) {
					if cfg.DryRun {
						log.Printf("provision: dry-run: would converge %s gate %s -> %s", rec.Host, gatePairWord(existing.Gate, existing.SignIn), gatePairWord(rec.Gate, rec.SignInColumn()))
					} else if err := reg.SetGate(rec.Host, rec.Gate, rec.SignInColumn()); err != nil {
						log.Printf("provision: converge gate on %s: %v", rec.Host, err)
						applied = false
					} else {
						log.Printf("provision: converged %s gate %s -> %s", rec.Host, gatePairWord(existing.Gate, existing.SignIn), gatePairWord(rec.Gate, rec.SignInColumn()))
					}
				}
				if col := rec.RateLimitColumn(); existing.RateLimit != col {
					if cfg.DryRun {
						log.Printf("provision: dry-run: would converge %s rate limit %s -> %s", rec.Host, rateLimitWord(existing.RateLimit), rateLimitWord(col))
					} else if err := reg.SetRateLimit(rec.Host, col); err != nil {
						log.Printf("provision: converge rate limit on %s: %v", rec.Host, err)
					} else {
						log.Printf("provision: converged %s rate limit %s -> %s", rec.Host, rateLimitWord(existing.RateLimit), rateLimitWord(col))
					}
				}
				// The seed source goes first, and the seed command follows only
				// once it has landed (seeded-instances preflight M10). A row
				// whose record has a seed gets its seed column before its seed
				// command is cleared, so between the two writes it is placeable
				// (seededRestore, never fresh). In the other order, or with the
				// source write failed and the command cleared anyway, the row
				// would hold neither, and a wake then could boot it empty.
				sourceConverged := true
				if rec.Seed.DemoClaim() && (existing.SeedSource != SeedColumn(rec) || existing.ImportGate != demoClaimSeedGate(rec)) {
					if !cfg.DryRun {
						if err := reg.CompareSeedGate(existing, SeedColumn(rec), demoClaimSeedGate(rec)); err != nil {
							log.Printf("provision: converge claim seed %s: %v", rec.Host, err)
							return err
						}
						existing.SeedSource, existing.ImportGate = SeedColumn(rec), demoClaimSeedGate(rec)
					}
				}
				if col := SeedColumn(rec); existing.SeedSource != col {
					if cfg.DryRun {
						log.Printf("provision: dry-run: would converge %s seed source", rec.Host)
					} else if err := reg.SetSeedSource(rec.Host, col); err != nil {
						log.Printf("provision: converge seed source on %s: %v", rec.Host, err)
						sourceConverged = false
						applied = false
					}
				}
				// seedIsKnown guards against stamping a transient manifest-read
				// failure's "" fallback over a working seed — see seedFor.
				if sourceConverged && seedIsKnown && existing.Seed != seed {
					if cfg.DryRun {
						log.Printf("provision: dry-run: would converge %s seed", rec.Host)
					} else if err := reg.SetSeed(rec.Host, seed); err != nil {
						log.Printf("provision: converge seed on %s: %v", rec.Host, err)
						applied = false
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
				// derived from it.
				//
				// A nested row's paths differ from the record's flat derivation
				// by design (the layout pass moved them), so when that is the
				// only difference the line says so, rather than pointing an
				// operator at `carlos remove`.
				want := RouteFor(rec, cfg.DataDir, seed, false, p)
				unitDrift := rec.Unit != "" && want.Unit != existing.Unit
				if want.Kind != existing.Kind || unitDrift ||
					want.Socket != existing.Socket || want.DBPath != existing.DBPath {
					if want.Kind == existing.Kind && !unitDrift && NestedPaths(cfg.DataDir, existing) {
						log.Printf("provision: %s: row is on the nested layout (db %q socket %q); the record's shared paths are not drift",
							rec.Host, existing.DBPath, existing.Socket)
					} else {
						applied = false // the row is not the route this record describes
						log.Printf("provision: %s: record describes a different route SHAPE than the row "+
							"(kind %q/%q unit %q/%q socket %q/%q db %q/%q) — not converged in place; "+
							"`carlos remove %s` purges this route's capability grants (registry.Delete's contract, "+
							"not a bug) before the next pass re-mints it, so treat that as a last resort, not a routine fix",
							rec.Host, want.Kind, existing.Kind, want.Unit, existing.Unit,
							want.Socket, existing.Socket, want.DBPath, existing.DBPath, rec.Host)
					}
				}
				if applied && existing.Stateless && !cfg.DryRun && cfg.StatelessBinding != nil {
					// convergeOwned may have just converted the row's copy
					// assignment (copies raised, #511 drill 1, F4): bind the
					// row as it is now, not as this pass first read it, or
					// the binding is refused as fenced. A row that cannot be
					// read again is bound on the next pass.
					bound := &existing
					if rec.ReplicaAssignment != nil || existing.FleetBoxes != "" {
						var err error
						if bound, err = reg.Get(rec.Host); err != nil {
							log.Printf("provision: stateless binding %s: read the converged row: %v (bound on the next pass)", rec.Host, err)
						}
					}
					if bound != nil {
						if err := cfg.StatelessBinding(ctx, rec, *bound); err != nil {
							log.Printf("provision: stateless binding %s: %v", rec.Host, err)
						}
					}
				}
				pr.applied[rec.Host] = applied
			default:
				// A route exists that this pass did not mint. If it is the same
				// route the record describes, adopt it — that is what makes
				// backfilling the fleet a bucket-side write rather than a box
				// session (design §4.2). If it is not, leave it exactly as alone
				// as before: adoption grants this pass's removal phase authority
				// over the row, so the match test is the only thing standing
				// between a backfill and a retired production route.
				// A hand-added row on a nested box (`carlos add` there mints
				// nested too) matches the record at the nested paths; the row's
				// own shape says which derivation to compare against.
				want := RouteFor(rec, cfg.DataDir, seed, NestedPaths(cfg.DataDir, existing), p)
				if reason := shapeMismatch(existing, want); reason != "" {
					log.Printf("provision: %s exists but is not the route this record describes (%s) — leaving it alone",
						rec.Host, reason)
					return nil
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
					_, _ = convergeOwned(reg, existing, rec, p, pKnown, ap, true)
					return nil
				}
				if err := reg.SetProvisioned(rec.Host, true); err != nil {
					log.Printf("provision: adopt %s: %v", rec.Host, err)
					return nil
				}
				log.Printf("provision: adopted existing route %s (app %q acct %q) — this record now owns its channel and environment",
					rec.Host, rec.App, rec.Account)
				// Hibernate is deliberately NOT converged here even when
				// explicit: this first pass over a hand-added route should
				// change what it serves and who owns the column, not whether a
				// live process is allowed to sleep. It converges on the next
				// pass through the owned branch above, by which point the
				// adoption is already visible in the log.
				//
				// Nor are the gate and the seed, so the record is not counted
				// as applied on the adopting pass whatever convergeOwned
				// returns; the next pass, through the owned branch, counts it.
				// convergeOwned has logged any failure itself.
				if moved, _ := convergeOwned(reg, existing, rec, p, pKnown, ap, cfg.DryRun); moved && cfg.PolicyChanged != nil {
					cfg.PolicyChanged(rec.Host)
				}
			}
			return nil
		}); err != nil {
			log.Printf("provision: claim install %s: %v", rec.Host, err)
			delete(pr.applied, rec.Host)
		}
	}
	policies.publish()

	// --- removal, only when nothing failed to read this pass ------------------
	// Three conditions, each load-bearing: Provisioned (the flag — not the
	// app, not the channel — grants removal authority; a hand-added route
	// never has it), scope (this box's own region/pool jurisdiction — a
	// foreign box's provisioned route is not this pass's business), and a
	// retirement the BUCKET decided rather than one this pass guessed —
	// either the record is gone, or the app carries a trash marker (#340,
	// and see the trash cache above for why the marker's two answers are
	// not the same answer).
	//
	// Scope is asked through the SAME inScope as the record scan above, with
	// the class read off the row (everywhereRoute) because the record whose
	// class it was may be exactly what is gone. Both halves must widen
	// together:
	// a far box that mints a static route under the widened mint gate and then
	// judges it out of scope here would serve a retired site forever.
	//
	// What reaches reg.Delete here may carry Backing, Tunnel or Caps even
	// though shapeMismatch refuses to ADOPT a row carrying any of them: those
	// refusals cover the adoption instant only. `carlos route -backing/-unit/
	// -tunnel/-grant` all still work on a Provisioned row, so a route can
	// acquire an operator column after it was minted or adopted and remain
	// one unattended record-deletion away from registry.Delete's grant purge.
	// That asymmetry predates this pass's adoption step; it is stated here so
	// the adoption guard is not mistaken for a standing guarantee.
	//
	// `replication` (discussion #10) is the same KIND of column — box-scoped,
	// operator-typed, inexpressible in a record — and is deliberately exempt
	// from shapeMismatch rather than added to it. The three that are listed
	// there are listed for a reason that does not hold for this one: each
	// grants or relocates AUTHORITY over a route's process (a capability, a
	// process owner, an ingress path), and adoption is itself an authority
	// transfer, so handing bucket control a row that already carries one is
	// the thing worth stopping to look at. A replication rung grants nothing.
	// It names how often a database is copied off the box, and it survives
	// adoption unchanged: adoption's own write is SetProvisioned, the owned
	// branch converges through narrow setters that never touch this column,
	// and the one path that DOES clear it — registry.SetHibernate, when a
	// record turns hibernation off — is the honest answer rather than a loss,
	// since a non-hibernating route's rung is read by nobody.
	//
	// Listing it would mean an operator who tuned a large sleeping tenant's
	// rung had, by that act, opted the route out of the backfill this pass
	// exists to perform — permanently and invisibly, until someone thought to
	// clear a column to let a record adopt a row. That is the exact opposite
	// trade from the other three: it would strand precisely the hibernating
	// tenants the ladder was built for, in exchange for guarding an authority
	// this column does not carry.
	//
	// retire runs that phase over one set of facts: the records, the
	// protected hosts and the trash lookup, and returns the hosts it
	// removed. With remove false it removes nothing and reports whether any
	// row would go, stopping at the first, so the probe reads exactly what
	// it always has. A record view
	// snapshot's absence is not the bucket's (a write that missed its bump
	// is missing from a Complete snapshot until the backstop rebuild), so a
	// pass over a snapshot that would remove anything decides every removal
	// again from the bucket's own walk, below (S3 change-index design §4.4).
	//
	// For the report, a retired row this pass keeps, for whatever reason,
	// leaves its app out (astra P3-3, P4-R3-3): a deleted hostname whose row
	// survives must not ride a sibling's healthy convergence into a fresh
	// records confirmed time. retire marks the rows it keeps itself; the
	// caller marks those a withheld removal keeps, from recordGone, which
	// asks no trash marker and so reads nothing: a row a trash marker would
	// retire belongs to an app whose records the loop above already skipped.
	// retirable is retiredWhy's guards: the rows this pass may retire at all.
	retirable := func(rt registry.Route) bool {
		// Removal authority is scoped to this pass's OWN kind. A sidecar
		// row is Provisioned too — that flag is what grants a pass removal
		// authority — and it can never appear in the INSTANCE record set,
		// so without this guard the two passes would delete each other's
		// rows on every tick, forever, with no error anywhere and nothing
		// in the logs that reads as a failure. ReconcileSidecars carries
		// the mirror of this guard; both directions are asserted
		// (TestInstanceReconcileNeverRemovesSidecarRows).
		// A forward row is the forward phase's alone, the same rule
		// (fleet public routes spec §4.3): it is Provisioned, and on a box
		// whose region is its fleet it is in scope.
		return rt.Kind != SidecarKind && !rt.IsForward() && rt.Provisioned && cfg.inScope(rt.Region, rt.Pool, everywhereRoute(rt))
	}
	retiredWhy := func(recs map[string]Record, trashFor func(acct, app string) trashState, rt registry.Route) (string, bool) {
		if !retirable(rt) {
			return "", false
		}
		// Two triggers, asked in this order because the first is the
		// cheap one: the bucket retired the instance (its record is
		// gone), or the bucket retired the whole APP (a trash marker,
		// while the record stays put). Both name the bucket's own
		// decision; neither is a guess this pass made.
		//
		// The trash lookup needs both halves of the app's identity off
		// the row. A Provisioned row always carries them — routeFor
		// copies them from the record — so a row missing either is a
		// shape this pass did not mint, and not one it will retire.
		if _, ok := recs[rt.Host]; ok {
			if rt.Account == "" || rt.App == "" || !trashFor(rt.Account, rt.App).removable {
				return "", false
			}
			return "app in the trash", true
		}
		return "record gone", true
	}
	retire := func(sc recordScan, trashFor func(acct, app string) trashState, remove bool) (wouldRemove bool, removed map[string]bool) {
		recs, protect, known, stale := sc.recs, sc.protect, sc.known, sc.stale
		neither := collides(sc)
		removed = map[string]bool{}
		for _, rt := range routes {
			if rt.FleetBoxes != "" && (rt.Platform || rt.Canary) {
				continue
			}
			// A filtered scan judged none of this host's listed keys: the
			// row was not here when the scan selected (rule 2 selects every
			// row's host), so another writer minted it since. This pass has
			// no verdict for it and leaves it; the next selects it.
			if sc.cov.SkippedHosts[rt.Host] && retirable(rt) {
				log.Printf("provision: not removing %s: its row is newer than this pass's record selection; the next pass judges it", rt.Host)
				pr.fail(rt.Account, rt.App)
				continue
			}
			if rec, ok := sc.observed[rt.Host]; ok && (rec.ReplicaAssignment != nil || rt.FleetBoxes != "") {
				if rec.ReplicaAssignment == nil {
					if rt.Incarnation > rec.Incarnation {
						continue
					}
				} else if !replicaAssignmentAdmitted(rec) || !replicaRowLifetimeAllowed(rec, rt) {
					continue
				}
				if rec.ReplicaAssignment != nil && cfg.inScope(rec.Region, rec.Pool, everywhereClass(rec)) && cfg.ownsRecord(rec) && !trashFor(rec.Account, rec.App).removable {
					continue
				}
			}
			// The demo worker retains the binding until signed retirement has
			// stopped and purged local state. A missing record alone cannot erase it.
			if cfg.FleetBox != "" && rt.IsDemo() {
				continue
			}
			// gone is the judge's evidence that the row's OWN record is
			// absent or stale (claims-off only, below): it also outranks a
			// keep view, which keys by hostname and cannot vouch for a row
			// whose own record is gone.
			gone := false
			var why string
			if cfg.Judge == nil {
				var ok bool
				if why, ok = retiredWhy(recs, trashFor, rt); !ok {
					continue
				}
				if journaled[rt.Host] {
					pr.fail(rt.Account, rt.App)
					continue // the import journal owns the row (seedreconcile.go)
				}
			} else {
				// Claims off (self-serve moves plan 1): the row's own record
				// key decides, not the hostname alone. retiredWhy's guards
				// first, then the journal, before any observation.
				if !retirable(rt) {
					continue
				}
				if journaled[rt.Host] {
					pr.fail(rt.Account, rt.App)
					continue // the import journal owns the row (seedreconcile.go)
				}
				why = "record gone"
				rec, have := recs[rt.Host]
				ownKey := have && RecordKey(rec.Account, rec.App, rec.Host) == RecordKey(rt.Account, rt.App, rt.Host)
				switch {
				case ownKey:
					if rt.Account == "" || rt.App == "" || !trashFor(rt.Account, rt.App).removable {
						continue
					}
					why = "app in the trash"
				case rt.Account != "" && rt.App != "" && known[rt.Account]:
					// The pass holds no record for this row under the row's own
					// key: none for the host, or another owner's (a legacy
					// collision, or a successor lifetime minted after this row's
					// owner retired). Validity and placement are separate
					// questions, so the row's own key is observed afresh. Only
					// under an account the listing trusts (known, this pass's
					// set): a retired or unmaterialised account owns no record
					// in scope, so its rows keep today's rules, record gone.
					// From the bucket, not a record view snapshot: the scan may be one.
					obs := cfg.Judge.Observe(ctx, freshStore(s), rt.Account, rt.App, rt.Host)
					switch {
					case obs.Verdict == LifetimeUnreadable || obs.Verdict == LifetimeCorrupt:
						log.Printf("provision: not removing %s: its record's lifetime could not be judged this pass: %v", rt.Host, obs.Err)
						pr.fail(rt.Account, rt.App)
						continue
					case obs.Present && obs.Verdict == LifetimeValid && !obs.Rec.Retired:
						// A record labelled for another fleet box is out of
						// this box's scope (managed fleets 1b, rule 9): its
						// region alone does not keep the row.
						if obs.Rec.ReplicaAssignment != nil {
							if !replicaAssignmentAdmitted(*obs.Rec) || !replicaRowLifetimeAllowed(*obs.Rec, rt) {
								continue
							}
						}
						if cfg.inScope(obs.Rec.Region, obs.Rec.Pool, everywhereClass(*obs.Rec)) && cfg.ownsRecord(*obs.Rec) {
							// A valid record in this pass's scope defeats the
							// record-gone reason only: the row still meets the
							// app-trash rule and every exemption below. A row
							// kept here was not converged from that record this
							// pass (the pass holds none under its key), so its
							// app is not fully applied.
							if !trashFor(rt.Account, rt.App).removable {
								pr.fail(rt.Account, rt.App)
								continue
							}
							why = "app in the trash"
						}
						// Out of scope (another region after a flip, another
						// pool, another fleet box's label): today's rules
						// exactly, the keep view included.
					default:
						gone = true
						if stale[rt.Host] || obs.Present {
							why = "record gone (its lifetime is retired)"
						}
					}
				case have:
					if rt.Account == "" || rt.App == "" || !trashFor(rt.Account, rt.App).removable {
						continue
					}
					why = "app in the trash"
				}
			}
			if protect[rt.Host] {
				log.Printf("provision: not removing %s: its record exists but could not be read cleanly this pass", rt.Host)
				pr.fail(rt.Account, rt.App)
				continue
			}
			// Armed, a host an in-scope record and a fleet record both name
			// is given neither (fleet public routes spec §4.3): the row
			// there stays exactly as it is, a trash marker or a gone own
			// record included, until the collision is gone.
			if neither[rt.Host] {
				log.Printf("provision: not removing %s (%s): a fleet record names this host too", rt.Host, why)
				pr.fail(rt.Account, rt.App)
				continue
			}
			// A participant of a running operation keeps its row whatever
			// the record's region says (moves spec §9.6, claim spec §8): a
			// move's source after the flip, its target during a rollback.
			// The operation deletes the row at its own finalization.
			if !gone && cfg.KeepParticipant != nil && cfg.KeepParticipant(rt.Host) {
				log.Printf("provision: not removing %s (%s): participant of a running operation", rt.Host, why)
				pr.fail(rt.Account, rt.App)
				continue
			}
			if !remove {
				return true, removed
			}
			if cfg.DryRun {
				log.Printf("provision: dry-run: would remove retired %s route %s (%s)", rt.Kind, rt.Host, why)
				continue
			}
			if handled, err := removeDemoClaimOrphan(ctx, s, reg, cfg, rt); handled || err != nil {
				if err != nil {
					pr.fail(rt.Account, rt.App)
				} else {
					removed[rt.Host] = true
				}
				continue
			}
			// A held row whose own record is gone is held by an op that
			// record does not carry: it is deleted only while that op still
			// holds it, with the move's timers, so a row a new hold took
			// since the listing is left to the next pass.
			if gone && rt.HoldOp != "" && cfg.DeleteIfHold != nil {
				deleted, err := cfg.DeleteIfHold(rt.Host, rt.HoldOp)
				switch {
				case err != nil:
					log.Printf("provision: remove retired %s route %s held by %s: %v", rt.Kind, rt.Host, rt.HoldOp, err)
					pr.fail(rt.Account, rt.App)
				case !deleted:
					log.Printf("provision: not removing %s (%s): its hold changed since this pass listed it; the next pass judges it afresh", rt.Host, why)
					pr.fail(rt.Account, rt.App)
				default:
					removed[rt.Host] = true
					log.Printf("provision: removed retired %s route %s held by %s (%s)", rt.Kind, rt.Host, rt.HoldOp, why)
				}
				continue
			}
			if rt.FleetBoxes != "" && !cfg.ClaimEnabled {
				deleted, err := reg.DeleteReplicaAssignment(rt)
				if err != nil {
					log.Printf("provision: remove retired %s route %s: %v", rt.Kind, rt.Host, err)
					pr.fail(rt.Account, rt.App)
					continue
				}
				if !deleted {
					log.Printf("provision: not removing %s (%s): its row changed since this pass listed it", rt.Host, why)
					pr.fail(rt.Account, rt.App)
					continue
				}
				removed[rt.Host] = true
				log.Printf("provision: removed retired %s route %s (%s)", rt.Kind, rt.Host, why)
				continue
			}

			if err := cfg.claimRetire(ctx, reg, rt); err != nil {
				log.Printf("provision: remove retired %s route %s: %v", rt.Kind, rt.Host, err)
				pr.fail(rt.Account, rt.App)
				continue
			}
			removed[rt.Host] = true
			log.Printf("provision: removed retired %s route %s (%s)", rt.Kind, rt.Host, why)
		}
		return false, removed
	}
	// keep marks the apps of every row whose record recs lacks and that
	// removed does not name: rows a withheld removal leaves standing.
	noTrash := func(string, string) trashState { return trashState{} }
	keep := func(recs map[string]Record, removed map[string]bool) {
		for _, rt := range routes {
			if _, ok := retiredWhy(recs, noTrash, rt); ok && !removed[rt.Host] {
				pr.fail(rt.Account, rt.App)
			}
		}
	}
	if readFailed {
		keep(recs, nil) // no removal this pass
		return pr.fill(cfg.Report, recs)
	}
	cur := recordScan{observed: sc.observed, recs: recs, protect: protect, known: sc.known, stale: sc.stale, fleet: sc.fleet, cov: sc.cov}
	if !onSnapshot(s) {
		retire(cur, trashFor, true)
		return pr.fill(cfg.Report, recs)
	}
	if would, _ := retire(cur, trashFor, false); !would {
		return pr.fill(cfg.Report, recs)
	}
	// A snapshot pass with a removal to make: the record walk again, over
	// the bucket, and the removal phase over what it read, by the walk's
	// own rules (invalid shapes and empty channels protected before scope,
	// hosts matched across every key, the bucket's trash marker). Anything
	// it cannot read keeps every row this pass, as in the walk.
	live := freshStore(s)
	lsc, err := scan(live)
	if err != nil || lsc.readFailed {
		log.Printf("provision: not removing any route this pass: the record view lacks a record or holds a trash marker, and the bucket's own walk could not be read cleanly%s", walkErrSuffix(err))
		keep(recs, nil)
		return pr.fill(cfg.Report, recs)
	}
	for id := range lsc.unread {
		pr.apps[id] = true
	}
	// A row the snapshot would retire and the bucket keeps is a record the
	// snapshot did not have: its app was not read completely either.
	_, removed := retire(lsc, trashOver(live, nil), true)
	keep(recs, removed)
	return pr.fill(cfg.Report, recs)
}

// passReport is Reconcile's bookkeeping for ReconcileReport. Nothing is
// complete by default: a host counts only once its record is positively
// applied, and an app only when every in-scope record of it was.
type passReport struct {
	whole   bool            // nothing is complete this pass
	apps    map[string]bool // "<acct>/<app>" that cannot be complete
	accts   map[string]bool // accounts whose manifest did not read cleanly
	applied map[string]bool // hosts whose record this pass applied in full
}

func (p *passReport) fail(acct, app string) { p.apps[acct+"/"+app] = true }

// fill writes the report for the in-scope records recs and returns nil, the
// pass's own result, so each successful return reads "return pr.fill(...)".
func (p *passReport) fill(rep *ReconcileReport, recs map[string]Record) error {
	if rep == nil {
		return nil
	}
	rep.Complete = map[string]bool{}
	if p.whole {
		return nil
	}
	ok := map[string]bool{}
	for _, rec := range recs {
		id := rec.Account + "/" + rec.App
		if _, seen := ok[id]; !seen {
			ok[id] = true
		}
		if !p.applied[rec.Host] || p.apps[id] || p.accts[rec.Account] {
			ok[id] = false
		}
	}
	for id, c := range ok {
		if c {
			rep.Complete[id] = true
		}
	}
	return nil
}

// heldFor is the hold a running move asks of rec's row: Hold's, or else
// HoldByRow's. existing is this box's row for it, when there is one.
func (cfg ReconcileConfig) heldFor(ctx context.Context, rec Record, existing registry.Route, there bool) (status, op string, held bool, err error) {
	if cfg.Hold != nil {
		if status, op, held = cfg.Hold(rec); held {
			return status, op, true, nil
		}
	}
	if cfg.HoldByRow == nil {
		return "", "", false, nil
	}
	if !there {
		return cfg.HoldByRow(ctx, rec, nil)
	}
	return cfg.HoldByRow(ctx, rec, &existing)
}

// mintHeld mints a move participant's row held (moves spec §9.6 "mint"): the
// record's own route at flat paths whatever the box's layout intent (Phase 1
// lands flat, G11), with status and hold_op set by the INSERT, so it is never
// ready for even one pass. The refusals a ready mint has (no-inbound box,
// the config gate, a dry run) apply unchanged, and so does its claim hook
// (claim Plan 6b, cfg.claimInstall): the write runs inside it, after every
// refusal that needs no claim, so with claims on the row carries the owner
// the hook grants and the hook's guard and inventory effects happen only for
// a mint that is going to land. With claims off the hook is a pass-through.
// A status that is not a hold, or an empty op, mints nothing: a
// participant's row is never minted ready.
//
// ap is the app policy's columns for the row (apppolicy_reconcile.go): the
// verified policy's, or none while it cannot be read.
func mintHeld(ctx context.Context, reg *registry.Registry, cfg ReconcileConfig, rec Record, seed, status, op string, policy *UpdatePolicy, policyKnown bool, ap appPolicyCols) {
	if !registry.IsHold(status) || op == "" {
		log.Printf("provision: %s: not minting: the move's hold %q by %q is not a hold", rec.Host, status, op)
		return
	}
	if cfg.Inbound == InboundNone {
		log.Printf("provision: refusing to mint held route %s (app %q acct %q): this box declares "+
			"CARLOS_INBOUND=none (no-inbound) and cannot serve routed instance traffic", rec.Host, rec.App, rec.Account)
		return
	}
	if !policyKnown {
		// The same wait as the ordinary mint: an instance that inherits
		// manual from its app must not land held as auto.
		log.Printf("provision: %s: not minted this pass: the app's update policy could not be read", rec.Host)
		return
	}
	nr := RouteFor(rec, cfg.DataDir, seed, false, policy)
	nr.Status, nr.HoldOp = status, op
	ap.stamp(&nr)
	// The hold's lifetime pair lands with the hold, in the INSERT.
	if cfg.PairOf != nil {
		pair := cfg.PairOf(rec)
		nr.Incarnation, nr.ServingSeq = pair.Incarnation, pair.ServingSeq
	}
	if cfg.ConfigGate != nil {
		if err := cfg.ConfigGate(ctx, nr); err != nil {
			return
		}
	}
	written := false
	selected := ClaimRecord{Host: rec.Host, Key: RecordKey(rec.Account, rec.App, rec.Host), Family: "instance", Account: rec.Account, App: rec.App, CreatedAt: rec.CreatedAt, Value: rec, Route: nr, DryRun: cfg.DryRun}
	if err := cfg.claimInstall(ctx, selected, nil, func(owner registry.ClaimOwnership) error {
		nr.ClaimOwnership = owner
		if cfg.DryRun {
			log.Printf("provision: dry-run: would mint %s route %s held %s by %s (app %q acct %q channel %q)",
				nr.Kind, rec.Host, status, op, rec.App, rec.Account, rec.Channel)
			return nil
		}
		if err := cfg.mintRoute(reg, nr); err != nil {
			if !cfg.ClaimEnabled && cfg.GuardMint != nil {
				return err
			}
			log.Printf("provision: mint held %s: %v", rec.Host, err)
			return nil
		}
		log.Printf("provision: minted %s route %s held %s by %s (app %q acct %q)", nr.Kind, rec.Host, status, op, rec.App, rec.Account)
		written = true
		return nil
	}); err != nil {
		log.Printf("provision: claim install held %s: %v", rec.Host, err)
	}
	if written && cfg.HoldWritten != nil {
		cfg.HoldWritten(rec.Host)
	}
}

// hostHoldLocks is one in-process mutex per host for the hold decision on
// an existing row: see WithHostHoldLock.
var hostHoldLocks struct {
	mu    sync.Mutex
	hosts map[string]*sync.Mutex
}

// WithHostHoldLock runs fn holding host's hold lock, exclusively within this
// process. Reconcile's hold decision for an existing row (holdExisting: the
// record re-read, the hold asked again of it, the conditional write) runs
// under it, so nothing that ends the hold can run between that read and
// that write. The landing's open and its finalisation (moves Task 10,
// movesland.go) MUST take this same lock around their record read and their
// ReleaseHold or DeleteIfHold, and so must any later writer that ends a hold
// reconcile could re-assert from the record: without it, an open that lands
// in the window is re-held on the next line. Writers in other processes
// (root) are met by SetHoldIf's own condition, not by this lock.
//
// A leaf: its holder reads one record and what the hold asks of the store
// (HoldByRow), writes one row and takes no other lock. Nothing takes it while holding the held-stage lock (G30), and
// nothing holds it across a wait on another host.
func WithHostHoldLock(host string, fn func()) {
	hostHoldLocks.mu.Lock()
	if hostHoldLocks.hosts == nil {
		hostHoldLocks.hosts = map[string]*sync.Mutex{}
	}
	l := hostHoldLocks.hosts[host]
	if l == nil {
		l = &sync.Mutex{}
		hostHoldLocks.hosts[host] = l
	}
	hostHoldLocks.mu.Unlock()
	l.Lock()
	defer l.Unlock()
	fn()
}

// holdExisting holds an existing row for a move (G10): Upsert never changes
// a hold on conflict, so an unheld row of this pass's own is held with
// SetHoldIf. A row already held by op is left as is; a row held by another
// op is that op's, and is left alone; a row this pass did not mint (not
// Provisioned, or another app's) is not taken into a move.
//
// Three rules keep a hold write from closing a row an operation has opened,
// or from landing over a hold written since the pass's listing (fix round 1):
//
//   - a recovery hold (restoring, releasing) is never written over an
//     unheld row. The recovering operation holds its own row as it enters
//     the recovery, and opens it while the record still names the
//     recovery (moves spec §7.4 reverting `probed`, §7.8 `opened`), so an
//     unheld row there is one it opened. Only a missing row is minted.
//   - the record is read again just before the write, and the hold is
//     asked again of the fresh record, all under the host's hold lock
//     (WithHostHoldLock), which the open and the finalisation take too:
//     this pass listed the records before the routes, and a target opens
//     its row only after its commit, so a fresh record still at landing
//     means the row has not been opened, and under the lock it cannot be
//     opened before the write lands.
//   - the write is SetHoldIf expecting the row unheld: a hold another op
//     wrote since the listing (or since this pass's own route read) is
//     never overwritten; the row is left to it and the next pass judges
//     it afresh.
//
// With cfg.PairOf (self-serve moves plan 1 Task 7, rule (i)) the write is
// SetHoldIfSeq with the fresh record's pair: a legacy row at 0, a row of the
// same lifetime and an unheld predecessor's row take the lifetime, the
// status, the op and the pair together, so no ready row ever carries a
// hold's pair, and a row of a newer lifetime is left alone.
//
// SetHoldIf can wait out root's activation guard and fail (G30): logged,
// and the next pass tries again.
func holdExisting(ctx context.Context, s release.Store, reg *registry.Registry, cfg ReconcileConfig, rec Record, existing registry.Route, status, op string) {
	switch {
	case !registry.IsHold(status) || op == "":
		log.Printf("provision: %s: not holding: the move's hold %q by %q is not a hold", rec.Host, status, op)
		return
	case existing.HoldOp == op:
		return
	case existing.HoldOp != "":
		log.Printf("provision: %s: held %s by %s, not by %s; leaving it", rec.Host, existing.Status, existing.HoldOp, op)
		return
	case status == "restoring" || status == "releasing":
		return
	case !existing.Provisioned || existing.App != rec.App || existing.Account != rec.Account:
		log.Printf("provision: %s: the row is not this pass's (app %q acct %q); not holding it for %s", rec.Host, existing.App, existing.Account, op)
		return
	case cfg.DryRun:
		log.Printf("provision: dry-run: would hold %s %s by %s", rec.Host, status, op)
		return
	}
	WithHostHoldLock(rec.Host, func() {
		// Observed, so under a judge a record its slot no longer vouches for
		// asks for no hold; a nil judge reads it as GetRecord does. From the
		// bucket, not a record view snapshot: the listing may be one.
		obs := cfg.Judge.Observe(ctx, freshStore(s), rec.Account, rec.App, rec.Host)
		fresh, err := obs.Rec, obs.Err
		switch {
		case err != nil:
		case !obs.Present:
			err = os.ErrNotExist
		case obs.Verdict == LifetimeStale || fresh.Retired:
			err = fmt.Errorf("provision: record %s/%s/%s: its lifetime is retired: %w", rec.Account, rec.App, rec.Host, os.ErrNotExist)
		}
		if err != nil {
			log.Printf("provision: %s: not holding this pass: re-read the record: %v", rec.Host, err)
			return
		}
		st, o, ok, err := cfg.heldFor(ctx, *fresh, existing, true)
		if err != nil {
			log.Printf("provision: %s: not holding this pass: whether a move holds it could not be decided: %v", rec.Host, err)
			return
		}
		if !ok || st != status || o != op {
			return // the move moved on since the listing; the next pass judges it afresh
		}
		if cfg.beforeHoldWrite != nil {
			cfg.beforeHoldWrite(rec.Host)
		}
		var held bool
		if cfg.PairOf != nil {
			held, err = reg.SetHoldIfSeq(rec.Host, status, op, "", cfg.PairOf(*fresh))
		} else {
			held, err = reg.SetHoldIf(rec.Host, status, op, "")
		}
		if err != nil {
			log.Printf("provision: hold %s %s by %s: %v", rec.Host, status, op, err)
			return
		}
		if !held {
			log.Printf("provision: %s: not held %s by %s: the row's hold changed under this pass, or the row belongs to a later lifetime; the next pass judges it afresh", rec.Host, status, op)
			return
		}
		log.Printf("provision: held %s %s by %s (was %s)", rec.Host, status, op, existing.Status)
		if cfg.HoldWritten != nil {
			cfg.HoldWritten(rec.Host)
		}
	})
}

// The existing-row rules across lifetimes (self-serve moves plan 1 Task 7).
// They apply under a judge (claims off) to a provisioned row of the record's
// own app and account, in this order, each a separate write under the
// host's hold lock:
//
//	(0)/(iv) a predecessor's row held by an op the record does not carry:
//	         DeleteIfHold under that op, then the record is minted on the
//	         same pass (held if it asks for a hold, ready otherwise);
//	(i)      the record asks for a hold: holdExisting, with the pair;
//	(ii)     migration, unheld, no hold asked: the row takes the record's
//	         lifetime and keeps its own sequence;
//	(iii)    recreation, unheld, no hold asked: the row takes the record's
//	         lifetime and move_seq;
//	(v)      the same lifetime: nothing. A row held by the record's own
//	         move is the move's.
//
// A row of another record key is not this pass's: the removal phase retires
// it before the successor is minted.

// ownsRowLifetime reports whether the existing-row rules apply to existing
// for rec: a judged pass, and a row this pass minted for the record's own
// app and account.
func ownsRowLifetime(cfg ReconcileConfig, rec Record, existing registry.Route) bool {
	return cfg.Judge != nil && existing.Provisioned && existing.App == rec.App && existing.Account == rec.Account
}

// heldByVanishedPredecessor is rule (iv)'s condition: the row belongs to an
// older lifetime and is held by an op the record does not carry.
func heldByVanishedPredecessor(cfg ReconcileConfig, rec Record, existing registry.Route) bool {
	return ownsRowLifetime(cfg, rec, existing) && existing.Incarnation < rec.Incarnation && existing.HoldOp != "" &&
		(rec.Move == nil || rec.Move.ID != existing.HoldOp)
}

// retireHeldPredecessor is rule (iv): the predecessor's row is deleted
// only while the vanished op still holds it, with the move's timers. true
// means the row is gone and the record is minted on this pass; anything
// else (no callback, a dry run, a refusal, an error) is logged and the
// record is skipped until a later pass.
func retireHeldPredecessor(cfg ReconcileConfig, rec Record, existing registry.Route) bool {
	switch {
	case cfg.DryRun:
		log.Printf("provision: dry-run: would remove %s's row of lifetime %d held by %s, then mint lifetime %d",
			rec.Host, existing.Incarnation, existing.HoldOp, rec.Incarnation)
		return false
	case cfg.DeleteIfHold == nil:
		log.Printf("provision: %s: the row of lifetime %d is held by %s, which lifetime %d does not carry; nothing here can remove it, leaving it",
			rec.Host, existing.Incarnation, existing.HoldOp, rec.Incarnation)
		return false
	}
	var deleted bool
	var err error
	WithHostHoldLock(rec.Host, func() {
		deleted, err = cfg.DeleteIfHold(rec.Host, existing.HoldOp)
	})
	switch {
	case err != nil:
		log.Printf("provision: remove %s's row of lifetime %d held by %s: %v", rec.Host, existing.Incarnation, existing.HoldOp, err)
		return false
	case !deleted:
		log.Printf("provision: %s: not removing the row of lifetime %d: its hold by %s changed since this pass listed it; the next pass judges it afresh",
			rec.Host, existing.Incarnation, existing.HoldOp)
		return false
	}
	log.Printf("provision: removed %s's row of lifetime %d held by %s (lifetime %d carries no such move)",
		rec.Host, existing.Incarnation, existing.HoldOp, rec.Incarnation)
	return true
}

// installRowLifetime is rules (ii) and (iii): an unheld row of an older
// lifetime takes the record's, by InstallLifetimeIf from the pair this pass
// listed, so a row a hold or another install changed since is left alone.
// A migrated legacy row (at 0) keeps its own sequence; a predecessor's row
// takes the record's move_seq.
func installRowLifetime(reg *registry.Registry, cfg ReconcileConfig, rec Record, existing registry.Route) {
	if !ownsRowLifetime(cfg, rec, existing) || existing.HoldOp != "" || existing.Incarnation >= rec.Incarnation {
		return
	}
	expect := registry.Pair{Incarnation: existing.Incarnation, ServingSeq: existing.ServingSeq}
	next := registry.Pair{Incarnation: rec.Incarnation, ServingSeq: rec.MoveSeq}
	why := "recreation"
	if existing.Incarnation == 0 {
		next.ServingSeq, why = existing.ServingSeq, "migration"
	}
	if cfg.DryRun {
		log.Printf("provision: dry-run: would install lifetime (%d, %d) on %s (%s, was (%d, %d))",
			next.Incarnation, next.ServingSeq, rec.Host, why, expect.Incarnation, expect.ServingSeq)
		return
	}
	WithHostHoldLock(rec.Host, func() {
		installed, err := reg.InstallLifetimeIf(rec.Host, expect, next)
		switch {
		case err != nil:
			log.Printf("provision: install lifetime %d on %s: %v", next.Incarnation, rec.Host, err)
		case !installed:
			log.Printf("provision: %s: lifetime %d not installed: the row changed since this pass listed it; the next pass judges it afresh", rec.Host, next.Incarnation)
		default:
			log.Printf("provision: installed lifetime (%d, %d) on %s (%s, was (%d, %d))",
				next.Incarnation, next.ServingSeq, rec.Host, why, expect.Incarnation, expect.ServingSeq)
		}
	})
}

// gateWord renders a gate column for a log line: "open" or "set", never the
// hash — it has no business in a journal.
func gateWord(hash string) string {
	if hash == "" {
		return "open"
	}
	return "set"
}

// rateLimitWord renders a rate_limit column for a log line: "default" or
// "custom", never the settings themselves.
func rateLimitWord(col string) string {
	if col == "" {
		return "default"
	}
	return "custom"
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
	known, failed, err := knownAccountsNaming(ctx, s)
	return known, len(failed) > 0, err
}

// knownAccountsNaming is knownAccounts naming the accounts whose manifest
// did not read cleanly, so Reconcile can leave every app of theirs out of
// its report (ReconcileReport). The ops account is known whatever its
// manifest says, so its failure has to be named to count at all.
func knownAccountsNaming(ctx context.Context, s release.Store) (known, failed map[string]bool, err error) {
	known = map[string]bool{domains.OpsSqid: true}
	failed = map[string]bool{}
	keys, err := s.List(ctx, "accounts/")
	if err != nil {
		return nil, nil, fmt.Errorf("provision: list accounts: %w", err)
	}
	var manifestKeys []string
	for _, key := range keys {
		if _, ok := domains.AccountManifestSqid(key); ok {
			manifestKeys = append(manifestKeys, key)
		}
	}
	for _, part := range chunks(manifestKeys) {
		bodies := getEach(ctx, s, part)
		for _, key := range part {
			sqid, _ := domains.AccountManifestSqid(key)
			body, err := bodies[key].body, bodies[key].err
			if err != nil {
				log.Printf("provision: skipping %s: read failed: %v", key, err)
				failed[sqid] = true
				continue
			}
			var m domains.AccountManifest
			if err := json.Unmarshal(body, &m); err != nil || m.ID <= 0 || m.Sqid == "" {
				log.Printf("provision: skipping %s: malformed account manifest: %v", key, err)
				failed[sqid] = true
				continue
			}
			if m.Sqid != sqid || domains.Sqid(m.ID) != sqid {
				log.Printf("provision: skipping %s: sqid %q/%q is not Sqid(%d)=%q", key, sqid, m.Sqid, m.ID, domains.Sqid(m.ID))
				failed[sqid] = true
				continue
			}
			if m.Deleted() {
				continue
			}
			known[sqid] = true
		}
	}
	return known, failed, nil
}

// trashGate builds the per-(acct, app) "is this app in the trash" predicate
// the SIDECAR pass gates MINTING on, caching each answer for the pass. what
// names the route family in the log line and is all that ever varied between
// callers.
//
// The instance pass had the same shape until #340 gave it a SECOND answer —
// whether a trashed app's routes may also be RETIRED, which needs the
// production-flag guard (trashFor/trashState above). Retirement is not a
// question this predicate can answer, so the sidecar pass keeps the
// mint-only one rather than inheriting an authority its own removal phase
// was never designed around. A trashed app's sidecar rows therefore linger
// until their records go, which is the same behaviour every pass had before
// #340 and the safe direction — but it is a gap, recorded here and in the
// design's follow-ups, not a decision this branch made.
//
// The predicate answers TRUE for an unreadable or malformed marker as well as
// a valid one: not minting is the reversible direction, and a bucket writer
// who could plant a marker to stall minting can already retire the record
// outright.
func trashGate(ctx context.Context, s release.Store, what string) func(acct, app string) bool {
	cache := map[acctApp]bool{}
	seen := map[acctApp]bool{}
	return func(acct, app string) bool {
		k := acctApp{acct, app}
		if seen[k] {
			return cache[k]
		}
		seen[k] = true
		tomb, err := release.ReadAppTombstone(ctx, s, acct, app)
		switch {
		case err != nil:
			log.Printf("provision: trash marker for %s/%s unreadable: %v — not minting for this app", acct, app, err)
			cache[k] = true
		case tomb != nil:
			log.Printf("provision: %s/%s is in the trash — not minting %s routes for it", acct, app, what)
			cache[k] = true
		}
		return cache[k]
	}
}

// ListAllRecords enumerates EVERY instance record in the deployment — the
// same account-qualified walk Reconcile does (list accounts/ for the trusted
// sqid set, list apps/, ParseRecordKey, Get, decode), exported for callers
// that need deployment-GLOBAL route facts rather than one app's.
//
// It exists because the registry is not deployment-global truth. Routes are
// provisioned per box: an everywhereClass record (exec/unit/socket kinds) is
// homed to ONE box, so that host is simply absent from every other box's
// registry. Any deployment-wide decision derived from one box's registry
// therefore changes meaning when the work moves to a different box — which,
// for DNS steering (internal/steering), meant a housekeeper lease migration
// could delete a live steered host's records and NXDOMAIN it until the lease
// came back. The records ARE the deployment's truth; this is how to read all
// of them.
//
// FAIL-CLOSED, and that is the deliberate difference from Reconcile's own
// walk. Reconcile tolerates a partial read (it logs, sets readFailed, and
// vetoes only its removal phase) because it must still MINT on a degraded
// pass. A caller deriving global state has no such split: a short list is
// indistinguishable from records having been deleted, so every read failure
// is an error and no records are returned —
//
//   - accounts/ listing fails, or ANY account manifest is unreadable,
//     malformed, or disagrees with its own sqid: that account's records all
//     fail ParseRecordKey's known-account guard and would vanish silently
//     from the result. Fatal.
//   - apps/ listing fails, or ANY record object will not Get. Fatal.
//
// A record that READS but does not decode — or whose body disagrees with its
// own path — is the other class: a content problem in one object, which is
// skipped and logged (Reconcile's `protect` treatment, minus the registry
// bookkeeping). One malformed record must not blind a caller to every other.
func ListAllRecords(ctx context.Context, s release.Store) ([]Record, error) {
	recs, _, _, _, err := readAllRecords(ctx, s, true, nil)
	return recs, err
}

// ListAllRecordsStrict is ListAllRecords with one more answer: the hosts it
// skipped. ListAllRecords is already fail-closed on every READ failure (a
// listing that fails, a manifest or a record that will not Get is an error
// and no records come back), but it logs and drops a record that reads and
// then does not decode, or whose body disagrees with its own path, so the
// set it returns is silently short of those records. A caller that draws a
// conclusion from a record's absence (the seeds sweep deciding no record
// names a snapshot) cannot tell that gap from a record that is not there.
// ListAllRecordsStrict names the gap: unreadable holds the host of each
// record key whose body did not decode or disagreed with its path (keyed by
// the host in the path, never the body's). unreadable is non-nil on
// success. The records returned are exactly ListAllRecords' set, and every
// error is ListAllRecords' error; a caller deleting on absence must keep
// everything that belongs to a host in unreadable.
//
// One more blind spot, shared with ListAllRecords and Reconcile: records
// under an account with no manifest, or whose manifest is soft-deleted, are
// not in recs and not in unreadable. They are invisible, not unreadable.
func ListAllRecordsStrict(ctx context.Context, s release.Store) (recs []Record, unreadable map[string]bool, err error) {
	recs, _, unreadable, _, err = readAllRecords(ctx, s, true, nil)
	if err != nil {
		return nil, nil, err
	}
	return recs, unreadable, nil
}

// ListAllRecordsTolerant is ListAllRecords for a caller that acts on each
// record it reads, one at a time, and draws nothing from a record's absence
// (the run sweep's expiry and lost-run phases). An account manifest that
// will not read cleanly, an app whose records will not list, or a record
// that will not Get is logged and skipped, and complete comes back false;
// every other record is returned. err is only the top-level listing failing,
// when nothing could be read. A caller that also draws conclusions from
// absence must act on that only when complete is true.
func ListAllRecordsTolerant(ctx context.Context, s release.Store) (recs []Record, complete bool, err error) {
	recs, complete, _, _, err = readAllRecords(ctx, s, false, nil)
	return recs, complete, err
}

// ListAllRecordsTolerantUnreadable is ListAllRecordsTolerant with the hosts
// it skipped because their record read but did not decode or disagreed
// with its own path (keyed by the host in the path), which leave complete
// true. A caller reporting counts over the records (the operator backups
// view) treats a nonempty unreadable as incomplete. unreadable is non-nil
// whenever err is nil.
func ListAllRecordsTolerantUnreadable(ctx context.Context, s release.Store) (recs []Record, complete bool, unreadable map[string]bool, err error) {
	recs, complete, unreadable, _, err = readAllRecords(ctx, s, false, nil)
	return recs, complete, unreadable, err
}

// readAllRecords is both: strict fails on any read failure, as
// ListAllRecords documents; tolerant logs it, skips what it could not read
// and reports complete false. In both modes unreadable holds the path host
// of every record that read but did not decode or disagreed with its path
// (skipped, logged); it is non-nil whenever err is nil. It lists through w
// (WalkShare; nil lists itself).
func readAllRecords(ctx context.Context, s release.Store, strict bool, w *WalkShare) (recs []Record, complete bool, unreadable map[string]bool, unread int, err error) {
	complete = true
	unreadable = map[string]bool{}
	known, failedAccts, err := w.accounts(ctx, s)
	if err != nil {
		return nil, false, nil, 0, err
	}
	if readFailed := len(failedAccts) > 0; readFailed {
		if strict {
			return nil, false, nil, 0, errors.New("provision: an account manifest could not be read cleanly — refusing to report a partial record set")
		}
		log.Printf("provision: an account manifest could not be read cleanly: that account's records are skipped")
		complete = false
	}
	// Sorted (listAppSubtree sorts) so the result — and anything folded
	// from it — is stable call to call, whatever order the store lists in.
	keys, partial, err := w.subtree(ctx, s, known, "instances/")
	if err != nil {
		return nil, false, nil, 0, fmt.Errorf("provision: list apps: %w", err)
	}
	if partial {
		if strict {
			return nil, false, nil, 0, errors.New("provision: an app's records could not be listed — refusing to report a partial record set")
		}
		log.Printf("provision: an app's records could not be listed: they are skipped")
		complete = false
	}
	var recordKeys []string
	for _, key := range keys {
		if _, _, _, ok := ParseRecordKey(key, known); ok {
			recordKeys = append(recordKeys, key)
		}
	}
	for _, part := range chunks(recordKeys) {
		bodies := getEach(ctx, s, part)
		for _, key := range part {
			acct, app, host, _ := ParseRecordKey(key, known)
			raw, err := bodies[key].body, bodies[key].err
			if err != nil {
				if strict {
					return nil, false, nil, 0, fmt.Errorf("provision: read record %s: %w", key, err)
				}
				log.Printf("provision: skipping record %s: unreadable: %v", key, err)
				complete = false
				unread++
				continue
			}
			rec, err := DecodeRecord(raw)
			if err != nil {
				log.Printf("provision: skipping record %s: malformed: %v", key, err)
				unreadable[host] = true
				continue
			}
			if rec.Host != host || rec.Account != acct || rec.App != app {
				log.Printf("provision: skipping record %s: disagrees with its own path (host=%q account=%q app=%q)",
					key, rec.Host, rec.Account, rec.App)
				unreadable[host] = true
				continue
			}
			recs = append(recs, rec)
		}
	}
	return recs, complete, unreadable, unread, nil
}

// listAppSubtree returns the keys a record reader needs to see: every key
// under apps/<acct>/<app>/<sub> for each known account and each of its apps,
// sorted — or, on a store that cannot be walked that way, every key under
// apps/, as the readers always listed. The callers parse every key exactly as
// before (ParseRecordKey, ParseSidecarKey); this changes only which keys they
// are shown.
//
// It exists because List(ctx, "apps/") returns every object under every app —
// every release artifact and every log chunk — to find the records among
// them. On the flagship on 2026-10-05 apps/ held 59,288 objects, 50,695 of
// them logs, for 152 instance records: sixty list pages per reader, three
// readers on every serial bump, and most of why a box took 16 to 43 seconds
// to notice a promote (#231). The walk is one ListDirs of apps/, one per
// known account, and one small List per app.
//
// It finds the same records the full listing did. A record's account is
// always one of known (the parsers refuse any other), and its app is a
// directory directly under the account, so no record lives anywhere the walk
// does not look — PROVIDED ListDirs answers in the shape the walk assumes.
// A store that promises the bucket's shape (release.HasBucketListDirs: the
// S3 store, and a prefix store over one) is walked by account and app. The
// fleet door, whose ListDirs("apps/") is its own account's app directories,
// promises that shape instead (release.HasAccountListDirs) and has a walk of
// its own (listDoorApps, #1682), which lists the old way when the answer is
// not in that shape. Walking the door as if it were a bucket found no records
// at all, and the reconcile pass would have read that as every route
// retired. Any other store (DirStore, which lists by walking its whole root)
// is listed the old way.
//
// Failure comes in two sizes. The top-level listing failing is an error, as
// the single List failing was. One account's or one app's listing failing is
// PARTIAL: the keys that were listed come back, and partial reports that some
// were not. The callers treat that as they treat a record they could not
// read — removal is vetoed for the whole pass, everything that was seen still
// converges — because a partial record set must never read as "the bucket
// retired the rest", and one app's bad minute must not stop every other app's
// routes from being minted.
func listAppSubtree(ctx context.Context, s release.Store, known map[string]bool, sub string) (keys []string, partial bool, err error) {
	if !release.HasBucketListDirs(s) && release.HasAccountListDirs(s) {
		if keys, partial, ok, err := listDoorApps(ctx, s, known, sub); ok {
			return keys, partial, err
		}
	}
	if !release.HasBucketListDirs(s) {
		keys, err := s.List(ctx, "apps/")
		slices.Sort(keys) // Store.List promises no order; the walk's is sorted
		return keys, false, err
	}
	accts, err := s.ListDirs(ctx, "apps/")
	if err != nil {
		return nil, false, err
	}
	var acctPrefixes []string
	for _, ap := range accts {
		if known[strings.TrimSuffix(strings.TrimPrefix(ap, "apps/"), "/")] {
			acctPrefixes = append(acctPrefixes, ap)
		}
	}

	var (
		mu       sync.Mutex
		prefixes []string
		out      []string
	)
	fail := func(what string, err error) {
		log.Printf("provision: listing %s: %v — its records are unseen this pass", what, err)
		partial = true
	}
	// A handful at a time, accounts and apps alike: each is one small round
	// trip, and a box walks a few dozen accounts and a few hundred apps.
	forEach(acctPrefixes, func(ap string) {
		apps, err := s.ListDirs(ctx, ap)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			fail(ap, err)
			return
		}
		for _, p := range apps {
			prefixes = append(prefixes, p+sub)
		}
	})
	forEach(prefixes, func(p string) {
		keys, err := s.List(ctx, p)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			fail(p, err)
			return
		}
		out = append(out, keys...)
	})
	slices.Sort(out)
	return out, partial, nil
}

// readChunk is how many keys a judging loop prefetches at once: enough to keep
// listWalkers busy, few enough that a large record set is never held in
// memory whole, and that a loop stopping at its first bad read has read only
// a chunk ahead of it.
const readChunk = 64

// chunks splits keys into runs of at most readChunk, in order.
func chunks(keys []string) [][]string {
	var out [][]string
	for len(keys) > readChunk {
		out = append(out, keys[:readChunk])
		keys = keys[readChunk:]
	}
	if len(keys) > 0 {
		out = append(out, keys)
	}
	return out
}

// fetched is one prefetched object: its body and version, or why it could
// not be read.
type fetched struct {
	body []byte
	etag string
	err  error
}

// getEach reads every key in keys, listWalkers at a time, and returns each
// one's body or error by key.
//
// The record readers used to Get each record in turn inside the loop that
// judged it. With 152 records on the flagship that was the bulk of a 12.5s
// reconcile and a 6.3s moves pass on every serial bump (#231, measured on the
// box with the fast loop's stage timing). The loops are unchanged: they still
// visit keys in the same order and judge each one exactly as before, only
// reading the body from here rather than from the store. A key's read error
// is that key's, as it was.
//
// Callers prefetch one chunk (chunks) at a time and judge it before the next.
// A context already cancelled reads nothing: every key reports ctx.Err(), so
// a judging loop sees a read failure for it, never a missing body.
func getEach(ctx context.Context, s release.Store, keys []string) map[string]fetched {
	out := make(map[string]fetched, len(keys))
	if err := ctx.Err(); err != nil {
		for _, k := range keys {
			out[k] = fetched{err: err}
		}
		return out
	}
	var mu sync.Mutex
	forEach(keys, func(k string) {
		body, etag, err := s.Get(ctx, k)
		mu.Lock()
		out[k] = fetched{body: body, etag: etag, err: err}
		mu.Unlock()
	})
	return out
}

// forEach runs f over items, listWalkers at a time, and returns when all
// have finished. A panic in f is caught on its worker and raised again on
// the caller's goroutine once every worker has finished (a forEachPanic
// carrying the worker's stack), so a caller can recover it as it would a
// panic in sequential code. Left on the worker, it would end the process
// before any caller could: the 2026-12-02 record-view walk panic took
// carlos-edge down that way.
func forEach(items []string, f func(string)) {
	const listWalkers = 8
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		panicky *forEachPanic
	)
	sem := make(chan struct{}, listWalkers)
	for _, it := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func(it string) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					mu.Lock()
					if panicky == nil {
						panicky = &forEachPanic{Item: it, Value: r, Stack: debug.Stack()}
					}
					mu.Unlock()
				}
			}()
			f(it)
		}(it)
	}
	wg.Wait()
	if panicky != nil {
		panic(panicky)
	}
}

// forEachPanic is a forEach worker's panic, raised again on the caller's
// goroutine: the item it was working on, the value it panicked with and the
// worker's stack.
type forEachPanic struct {
	Item  string
	Value any
	Stack []byte
}

// Error is one line; the stack is logged once, by whoever recovers it
// (panicStack).
func (p *forEachPanic) Error() string { return fmt.Sprintf("panic over %q: %v", p.Item, p.Value) }

// panicStack is the stack to log for a recovered value: a forEach worker's
// own, or the recovering goroutine's.
func panicStack(r any) []byte {
	if p, ok := r.(*forEachPanic); ok {
		return p.Stack
	}
	return debug.Stack()
}

// SharedPoolToken is the CARLOS_POOLS token for the shared "" pool, so a
// box can serve it beside a named pool ("@shared,hapair"). A pool name is
// [a-z0-9-]{0,16} (ValidPool), so no pool can be called this.
const SharedPoolToken = "@shared"

// ParseBoxPools parses CARLOS_POOLS, the pools this box serves, into
// ReconcileConfig.Pools. It is the one parser: the provision tick, the
// edges file's serves_shared_pool (through the same config) and the rootfs
// placement refusal all read the variable through it.
//
// Elements are comma-separated and trimmed; an empty one is dropped, never
// read as the shared pool (",tito" serves tito alone). SharedPoolToken is
// the shared pool, "" in the result. Every other token is taken literally,
// as before this token existed: one that is not a pool name (another "@"
// word, "@Shared", upper case) matches no record a door mints and never
// the shared pool, and is logged once. A repeat is dropped. No element at
// all is nil, which poolServed reads as the shared pool alone.
func ParseBoxPools(raw string) []string {
	var pools []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		switch {
		case p == "":
			continue
		case p == SharedPoolToken:
			p = ""
		case !ValidPool(p):
			if _, seen := oddBoxPools.LoadOrStore(p, true); !seen {
				log.Printf("provision: CARLOS_POOLS names %q, which is not a pool name (want [a-z0-9-]{0,16}, or %s for the shared pool); it serves no pool a door creates", p, SharedPoolToken)
			}
		}
		if !slices.Contains(pools, p) {
			pools = append(pools, p)
		}
	}
	return pools
}

// oddBoxPools is the CARLOS_POOLS tokens ParseBoxPools has logged.
var oddBoxPools sync.Map

// poolServed reports whether pool is one this box serves. An empty
// cfg.Pools means the shared "" pool ONLY, never "every pool" — the same
// convention domains.Config's AppsDomain=="" carries: unconfigured means the
// default, not "all".
func poolServed(pools []string, pool string) bool {
	return (ReconcileConfig{Pools: pools}).ServedPools().Serves(pool)
}

// ServedPools normalizes local configuration for publication and admission.
// Unconfigured boxes serve the shared pool; invalid-only configuration serves none.
func (cfg ReconcileConfig) ServedPools() edgesfile.PoolEvidence {
	pools := make([]string, 0, len(cfg.Pools))
	if len(cfg.Pools) == 0 {
		pools = append(pools, "")
	}
	for _, p := range cfg.Pools {
		if p == "" || ValidPool(p) {
			pools = append(pools, p)
		}
	}
	slices.Sort(pools)
	body, _ := json.Marshal(slices.Compact(pools))
	return edgesfile.PoolEvidence(body)
}

// SharedInstanceEligibility answers, from this box's own reconcile config,
// whether it mints an ORDINARY instance record: one in the shared ""
// pool, needing inbound service. The edges file publishes both answers
// (serves_shared_pool, accepts_inbound) so the console never offers an
// automatic choice of a region whose boxes would refuse the record
// (nearest-region spec §6.1). It is the reconciler's own predicates —
// poolServed and the CARLOS_INBOUND=none refusal in the reconcile pass — so
// publication and minting cannot disagree.
func (cfg ReconcileConfig) SharedInstanceEligibility() (sharedPool, inbound bool) {
	return poolServed(cfg.Pools, ""), cfg.Inbound != InboundNone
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

// replaceOlderReplica uses the existing same-owner lifetime comparison.
// It never goes through the vacant-host insert path.
func replaceOlderReplica(reg *registry.Registry, replacing, nr registry.Route) bool {
	changed, err := reg.ReplaceReplicaAssignment(replacing, nr)
	if err != nil {
		log.Printf("provision: replace retired %s route %s: %v", replacing.Kind, nr.Host, err)
		return false
	}
	if !changed {
		log.Printf("provision: not replacing %s: its row changed since this pass listed it", nr.Host)
		return false
	}
	log.Printf("provision: removed retired %s route %s (older replica lifetime)", replacing.Kind, nr.Host)
	return true
}
