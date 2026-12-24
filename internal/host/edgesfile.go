package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// The multi-region ingress spec (2026-08-20, Part 3, closes the design half
// of #238): every platform box publishes what it homes so any edge can fold
// the fleet's per-box files into a deployment-wide host→home map. v1 writes
// only `role: "home"` — the anticipated read-local role values are Task 3's
// concern, not this file's.
//
// edgesFilePrefix is the flat prefix those files live under. It is named
// rather than spelled twice because there is now a READER on this side too —
// steering_loop.go lists it to fold the fleet's files (internal/edge's
// homeMap has its own copy, on the far side of an import boundary this
// package does not cross).
const edgesFilePrefix = "control/edges/"

func edgesFileKey(box string) string { return edgesFilePrefix + box + ".json" }

// edgeHost is the per-host entry in edgesFile.Hosts. An object, not a bare
// string, is deliberately load-bearing: it is read-local anticipation —
// Task 3's mirror and later roles (e.g. a "read" role) need somewhere to
// grow into without a wire-shape break.
type edgeHost struct {
	Role string `json:"role"`
	// Platform marks a row the platform minted (registry Platform or
	// Provisioned) — the class edge.currentHosts admits to wildcard-parent
	// derivation. Additive; always emitted (never omitempty), so a file with
	// no "platform" key at all is definitely a pre-mark publisher, not a box
	// homing nothing platform-class. A reader seeing no flag treats the host
	// as unclassed and derives no parent from it (#300).
	Platform bool `json:"platform"`
	// Alias marks an attached custom domain (route_aliases, #287) as opposed
	// to a registry route. Additive (omitempty). The reader's fold lets a
	// route beat an alias on a name collision across boxes: a tenant
	// attaching an operator's hostname must never capture it fleet-wide.
	Alias bool `json:"alias,omitempty"`
	// Replica marks the account's checkout replica for this host (#162):
	// this box serves the account from a one-way mirror of it — same app,
	// same account, role=replica record — instead of holding the
	// authoritative data. Additive (omitempty), so every file written
	// before the field existed parses byte-identically, and a reader that
	// has never heard of it ignores it. Published from the HOME route's
	// Replicas column (registry.Route.Replicas): a replica placement is
	// where the account is SERVED, and the home's row is the one that
	// knows. Read by the steering converger (a replica placement earns a
	// latency record) and available to every edges-file reader; the edge's
	// own dispatch never acts on it — a replica box serves its row exactly
	// as any home serves its own, and a replica never hairpins.
	Replica bool `json:"replica,omitempty"`
	// Fleet marks a name this box serves through a fleet's or a link's
	// channel (hub HA spec §3.3): the row's dispatch arm (edge.DispatchArm)
	// is one edge.FleetServedArm names, the set the hub's edge exempts from
	// its own tenant admission; an alias, a platform alias and a served
	// catch-all take their primary's mark. Written only beside the file's
	// FleetServing, so a reader's fleet rule (fleet_serving and an address)
	// keeps it eligible while the hub boots. Additive (omitempty): an
	// unmarked entry is judged by the box's admission, as before.
	Fleet bool `json:"fleet,omitempty"`
	// Wildcard marks a delegated customer wildcard parent (wildcard_domains,
	// #305): the key is "*.<parent>" and every edge should load the parent's
	// mirrored wildcard PEM. With role "home" the box also serves the
	// catch-all (dial target); with role "wildcard" it is the cert half
	// alone. Additive (omitempty); never platform.
	Wildcard bool `json:"wildcard,omitempty"`
	// Account and App name the one app that owns everything this box serves
	// under the hostname (#175 P7). The edge-local door on another box checks
	// a door key against them before it backhauls here. Published only when
	// every route behind the name agrees: the row itself, every path-prefix
	// row sharing it, and for an alias or a served catch-all, its primary's.
	// A hostname split between apps publishes neither, and the door refuses
	// it remotely. Additive (omitempty).
	Account string `json:"account,omitempty"`
	App     string `json:"app,omitempty"`
	// Stamp is the claim's holder.stamp for the installation this box is
	// serving (region HA spec 1 HA4). 0 = unstamped: no claim, or a writer
	// that predates it. Two files claiming one host are settled by the
	// higher stamp on the edge (homemap.go foldHomes).
	Stamp int64 `json:"stamp,omitempty"`
	// Incarnation and ServingSeq are the serving row's lifetime pair
	// (registry.Route.Incarnation and ServingSeq; self-serve moves plan 1,
	// design §6.4), published only by a box with lifetimes on (host claims
	// off): an alias and a served catch-all carry their primary's. The
	// edge orders two unstamped entries by the pair, an entry without it
	// counting as (0, 0) (homemap.go dialBeats). Additive (omitempty).
	Incarnation uint64 `json:"incarnation,omitempty"`
	ServingSeq  uint64 `json:"serving_seq,omitempty"`
	// TargetHost is the primary an alias or a served catch-all is served
	// by, published whatever the lifetimes switch: the edge compares two
	// aliases' pairs only when they name one target. A route and a
	// certificate-only entry publish none. Additive (omitempty).
	TargetHost string `json:"target_host,omitempty"`
	// Assets is the host's asset-cache block (edge asset cache design §4.1):
	// the path prefixes its serving builds declare, the instance's asset
	// generation and the host's authority time. Published only by an armed
	// box (CARLOS_ASSET_CACHE=1) for a host assetPolicy says catches.
	// Additive (omitempty): a file without it parses byte-identically.
	Assets *edgeAssets `json:"assets,omitempty"`
	// DNSPointing is this box's own DNS verdict for a custom name, one
	// outside the apps domain (#724): true once the box's DNS sweep has
	// stamped the name "pointing", false until then. The issuer's cert warm
	// leaves a false name out of its set, so its caching resolver is first
	// asked about the name after the record exists. Set by dnsPointingMark:
	// nil, and so absent, on every name with no verdict to wait for. A
	// reader takes absent as pointing (edgesfile.DNSPointing). Additive
	// (omitempty on the pointer, so false is written and nil is not).
	DNSPointing *bool `json:"dns_pointing,omitempty"`
	// RouteAccount and RouteApp are this exact route row's own account
	// (release.RouteAccount) and app, and PathFront and PathTarget the
	// shared predicates' answers for it (registry.PathFront, PathTarget):
	// whose route the name is, and whether it may front or be the target
	// of a path route across boxes (#186, spec §5.1). Unlike Account/App
	// (the door's owner, folded over every route under the name) they
	// describe the row alone. Published only on a real route row, never on
	// an alias, platform alias or "*." row. Additive (omitempty): absent
	// reads as empty and false.
	RouteAccount string `json:"route_account,omitempty"`
	RouteApp     string `json:"route_app,omitempty"`
	PathFront    bool   `json:"path_front,omitempty"`
	PathTarget   bool   `json:"path_target,omitempty"`
}

// dnsPointingMark is a published name's dns_pointing mark. A name under the
// apps domain, a "*." row, and every name on a box with no apps domain (its
// DNS sweep never runs, so nothing would ever stamp "pointing") get no mark:
// their publication is exactly what it was. A custom name gets pointing as
// given: an alias is published only once it is pointing, and a route says
// whether its dns_status is "pointing".
func dnsPointingMark(appsDomain, host string, pointing bool) *bool {
	host = strings.ToLower(host)
	if appsDomain == "" || strings.HasPrefix(host, "*.") || host == appsDomain || strings.HasSuffix(host, "."+appsDomain) {
		return nil
	}
	return &pointing
}

// hostOwner folds the owners of every route served under one hostname. Any
// disagreement, or any route with no account or app, leaves no owner.
type hostOwner struct {
	account, app string
	set, mixed   bool
}

func (o *hostOwner) add(account, app string) {
	switch {
	case account == "" || app == "":
		o.mixed = true
	case !o.set:
		o.account, o.app, o.set = account, app, true
	case o.account != account || o.app != app:
		o.mixed = true
	}
}

func (o hostOwner) owner() (account, app string) {
	if !o.set || o.mixed {
		return "", ""
	}
	return o.account, o.app
}

// servedOwners answers, for each served row's hostname, the owner the edge's
// own dispatch would reach under it: the row's route, and the route each
// path-prefix row on it targets. A target that names a route in the registry
// counts whatever that route's status. When it is not ready the edge falls
// back to the host's own route today, but it counts anyway, so the owner never
// outlives the target turning ready. A target naming no route here can only
// fall back to the host's own route, which is already counted.
func servedOwners(routes []registry.Route, served map[string]edgeHost, paths []registry.RoutePath) map[string]*hostOwner {
	byHost := make(map[string]registry.Route, len(routes))
	for _, r := range routes {
		byHost[r.Host] = r
	}
	owners := make(map[string]*hostOwner, len(served))
	for host := range served {
		r := byHost[host]
		o := &hostOwner{}
		o.add(release.RouteAccount(r), r.App)
		owners[host] = o
	}
	for _, p := range paths {
		o, ok := owners[p.Host]
		if !ok {
			continue
		}
		if t, ok := byHost[p.Target]; ok {
			o.add(release.RouteAccount(t), t.App)
		}
	}
	return owners
}

// edgeHeadroom is this box's spare capacity at the time the file was
// written. Zero values mean "could not read", never "none left": a chooser
// ranks an unreadable box last, it does not exclude it.
type edgeHeadroom struct {
	MemFreeMiB  int64 `json:"mem_free_mib"`
	DiskFreeMiB int64 `json:"disk_free_mib"`
	Awake       int   `json:"awake"`
	// MemTotalMiB and DiskTotalMiB are what the free figures are shares
	// of (region HA spec 2 §7). Additive and omitted when 0, a reading
	// that failed: a reader takes absent and 0 alike, as unknown.
	MemTotalMiB  int64          `json:"mem_total_mib,omitempty"`
	DiskTotalMiB int64          `json:"disk_total_mib,omitempty"`
	Apps         map[string]int `json:"apps,omitempty"`
}

const capRegionHA1 = "region-ha-1"

// capLifetimes1 is the box floor of the console's lifetimes cutover
// (self-serve moves plan 1, Task 4): a box running this release purges
// nothing on a claims-off deployment and leaves every instance lifetime to
// the console. Always published from this release on; the cutover door
// refuses while any edges file lacks it.
const capLifetimes1 = "lifetimes-1"

// capReplicaGenerations1 is the floor of region HA storage generations
// (spec 2026-11-12 §9): a box at this release reads and writes head.json
// generations and runs the take on every wake of a generations lock. It is
// published always, whatever CARLOS_HA_GENERATIONS says: the gate turns
// generations on for a pool only when every box serving it publishes it.
const capReplicaGenerations1 = "replica-generations-1"

// takesGenerationsLocks is activator.generationsEligible's answer for the
// edges file (Option A, #1767): a group member (CARLOS_BOX_REFERENCE=group)
// whose CARLOS_HA_GENERATIONS is on or fast. host.env is read once at
// start, as the activator reads it.
func takesGenerationsLocks(getenv func(string) string) bool {
	switch getenv(generationsSwitchKey) {
	case "on", "fast":
		return strings.TrimSpace(getenv(hostenv.BoxReference)) == hostenv.GroupReference
	}
	return false
}

// edgesFileCapabilities publishes lifetimes-1 and replica-generations-1
// always, and region-ha-1 only when CARLOS_REGION_HA is set to something
// other than "" or "0", and refuses-generations-lock-1 on a box that takes
// no storage-generations lock. Worker capabilities are added per pass after their
// readers arm.
func edgesFileCapabilities(getenv func(string) string) []string {
	caps := []string{capLifetimes1, capReplicaGenerations1}
	if regionHAEnabled(getenv) {
		caps = append(caps, capRegionHA1)
	}
	if !takesGenerationsLocks(getenv) {
		caps = append(caps, boxchoice.RefusesGenerationsLockCapability)
	}
	caps = append(caps, edgesfile.NamesCapability)
	if getenv("CARLOS_DEMO_CLAIM") == "1" {
		caps = append(caps, seeds.DemoClaimCapability)
	}
	return caps
}

// withDemoMovedCapability observes readers that may arm after the edges loop starts.
// caps is not modified.
func withDemoMovedCapability(caps []string, getenv func(string) string) []string {
	if demo.ValidDomain(getenv("CARLOS_DEMO_DOMAIN")) && changeIndexArmed(getenv) && armedChangeWatch.Load() != nil && armedDemoMovedReader.Load() {
		return append(slices.Clone(caps), democlaim.MovedCapability)
	}
	return caps
}

// withOfflineCapability is caps with offline-move-2 and offline-stage-2 when
// capable (a box that can take part in an offline move can stage one). The loop
// passes armedOfflineCapable(): the armed moves worker's own answer, the one
// the reconcile hooks act on, so a box never publishes the capability
// without the hold that makes it safe (a target that published it with no
// armed worker would mint a landing row ready). caps is not modified.
func withOfflineCapability(caps []string, capable bool) []string {
	if !capable {
		return caps
	}
	return append(slices.Clone(caps), capOfflineMove2, capOfflineStage2)
}

// headroomCapabilities is what headroomFor is asked about: region HA's
// capability alone. offline-move-2 publishes no headroom, so a box that
// gains only it publishes the file it always has, plus the one string.
func headroomCapabilities(caps []string) []string {
	if slices.Contains(caps, capRegionHA1) {
		return caps
	}
	return nil
}

// awakeCount is how many routes this box has running now. An error reads
// as zero: headroom is advisory.
func awakeCount(reg *registry.Registry) int {
	routes, err := reg.List()
	if err != nil {
		return 0
	}
	n := 0
	for _, r := range routes {
		if r.Status == "ready" && !r.Hibernate {
			n++
		}
	}
	return n
}

// edgesFile is the wire shape at edgesFileKey(box), schema v1 (spec Part 3):
//
//	{"v":1,"box":"quiet-harbour","eip":"203.0.113.10","region":"eu-west-1","generation":"2026-08-22T09:00:00Z","hosts":{"app.example.com":{"role":"home"}}}
//
// Region is additive (Part 3, Task 4's steering converger needs it for
// latency records): omitempty, absent entirely when it could not be
// resolved (see edgesFileRegion) — a pre-region body written by an older
// build still parses, and this build's own body for an unresolved-region
// box is byte-identical to what it always published.
//
// The value is the AWS region (e.g. "eu-west-1"), NOT CARLOS_REGION — that
// env var is the CARLOS placement code ("ie", "fleet/<name>"), a DIFFERENT
// vocabulary that Task 5's ChangeResourceRecordSets calls would reject
// batch-wide if it ever reached here (plan review catch, 2026-08-23).
// edgesFileRegion resolves the real thing.
type edgesFile struct {
	// AcmeDir is the edge's certificate cache (edgeAcmeDir), where the
	// writer checks a pre-issued alias's certificate (#1293). Not published.
	// Empty: no alias is published before it points.
	AcmeDir             string          `json:"-"`
	RoleSource          edgesRoleSource `json:"-"`
	RolePublishRequired bool            `json:"-"`
	BoxRole             boxroles.Role   `json:"box_role,omitempty"`
	Admitted            *bool           `json:"admitted,omitempty"`
	Drained             *bool           `json:"drained,omitempty"`
	V                   int             `json:"v"`
	Box                 string          `json:"box"`
	EIP                 string          `json:"eip"`
	Region              string          `json:"region,omitempty"`

	// FleetServing is true on the hub (fleetArmInputs: edge.HubArmed, its
	// fleets and links read) when it is not a group member, on every
	// write, the booting one included; absent everywhere else (hub HA spec
	// §3.3). A reader keeps this file's fleet entries eligible by it alone,
	// whatever BoxRole and Admitted say.
	FleetServing *bool `json:"fleet_serving,omitempty"`

	// DrainSource receives each written file's drain state and generation
	// (hadrainstate.go); DrainPublishRequired writes the file even when its
	// body did not change, until the wanted drain state is reported.
	DrainSource          haDrainSource `json:"-"`
	DrainPublishRequired bool          `json:"-"`

	// PrivateIP is the address an edge in this box's region dials (region
	// HA spec 2 §6), and PrivateCIDR the region network that holds it,
	// both validated by edgesfile.PrivateAddress before they are written.
	// Routing data only. Additive and omitempty: a reader that does not know
	// them, or finds them absent, dials EIP, as before.
	PrivateIP   string `json:"private_ip,omitempty"`
	PrivateCIDR string `json:"private_cidr,omitempty"`
	// Placement is this box's CARLOS placement code — CARLOS_REGION verbatim
	// ("ie", "uk"), the OTHER region vocabulary (see Region above, issue
	// #329). Additive and omitempty like Region: a pre-placement body parses
	// unchanged, and a box with no CARLOS_REGION set (single-box
	// deployments, the legal unset state) publishes no key at all. The
	// console's create door folds every file's Placement into the armed set
	// a requested instance region is validated against — dormant until at
	// least one box publishes the field, so roll order does not matter.
	Placement string `json:"placement,omitempty"`
	// DataBucket/DataBucketRegion are this box's hibernate/data bucket
	// coordinates (CARLOS_HIBERNATE_BUCKET/_REGION verbatim) — published so
	// a move SOURCE can aim its staging mirror at the target box's bucket
	// from the same file set everything else reads (instance-move spec).
	// Additive + omitempty like Placement; a box with no hibernate bucket
	// (activator disabled) publishes neither key.
	DataBucket       string `json:"data_bucket,omitempty"`
	DataBucketRegion string `json:"data_bucket_region,omitempty"`
	// HibernationConfigured is this box's own answer to "is my hibernation
	// activator wired" — true exactly when CARLOS_HIBERNATE_BUCKET is set,
	// which is the same env, read in the same process, that decides whether
	// activator.ConfigFromEnv builds a Config at all (internal/host/agent.go
	// arms the activator iff that Config is non-nil, and log.Fatalfs rather
	// than continuing if the env is set but malformed — so a live agent
	// process cannot publish this field disagreeing with its own activator).
	//
	// Deliberately NOT omitempty, and this is the whole point of the field.
	// A reader needs to tell three states apart, and only an explicitly
	// published `false` can carry the third:
	//
	//	absent → the writer predates this field; its capability is UNKNOWN
	//	true   → the activator is configured
	//	false  → the activator is not configured
	//
	// Before it, the only signal was data_bucket, and its absence was
	// ambiguous in exactly the way that matters: an old writer and a
	// bucket-less new box produce byte-identical files. A console reading
	// that had to guess, and the guess it made was to infer one box's
	// silence from ANOTHER box's speech — so the first box in a fleet to
	// publish a bucket withdrew every region that had not yet rolled, all
	// of them healthy. One writer's upgrade cannot establish another
	// writer's capabilities; this field is how each box answers for itself.
	//
	// It reports CONFIGURATION, not verified hosting readiness: a box whose
	// IAM role cannot reach the bucket it names, or whose
	// CARLOS_HIBERNATE_REGION is wrong, publishes true here and still fails
	// every wake. Naming it for what it actually knows is the point.
	HibernationConfigured bool `json:"hibernation_configured"`

	// ServesSharedPool and AcceptsInbound are this box's own answers to
	// "would my reconcile pass mint an ORDINARY instance record" — one in
	// the shared "" pool, needing inbound service (nearest-region spec
	// §6.1). Deliberately NOT omitempty, HibernationConfigured's precedent:
	// absent is a writer that predates the field (unknown), false is a box
	// that said no. The console needs both positively true before it makes
	// an AUTOMATIC choice of this box's region; explicit requests ignore
	// them. Computed from the same ReconcileConfig the reconcile pass uses
	// (edgesFileEligibility), never a second reading of the environment.
	ServesSharedPool bool                   `json:"serves_shared_pool"`
	AcceptsInbound   bool                   `json:"accepts_inbound"`
	NamedPools       []string               `json:"named_pools"`
	ServedPools      edgesfile.PoolEvidence `json:"served_pools,omitempty"`
	// BurstNotices says this box's edge answers probe-burst notices itself
	// (internal/edge burst_notice.go), so the other edges may send them
	// here. Set by every pass of this build (edgesFileWriteClaims), never
	// from config: the edge that answers them is in the same binary.
	// Absent is an older build, which would hand the notice path to a
	// tenant's app, so senders skip it.
	BurstNotices bool `json:"burst_notices,omitempty"`
	// HATake is 1 on an HA box (capability region-ha-1): its edge answers
	// take requests itself (region HA §25.7, internal/edge hatake.go), so a
	// draining box may ask it to take a host. Additive (omitempty): every
	// other box's file is unchanged, and a reader that does not know it
	// ignores it. Absent is an older build or a box that is not HA, which a
	// draining box never asks.
	HATake int `json:"ha_take,omitempty"`
	// HAHandover is 1 on every box this build writes, HA or not, set by the
	// pass itself and never from config: the binary understands the held
	// requests headers (X-Carlos-Handover, the replay mark) and the drain
	// acknowledgement it may be asked for (region HA §25.4-§25.9). The
	// group roll's floor (internal/grouproll Engine.Floor) counts every
	// edges file by it. It says nothing about takes: ha_take alone does.
	// Additive (omitempty): absent is an older build.
	HAHandover int `json:"ha_handover,omitempty"`

	// SecretsKeyFP is the fingerprint of this box's CARLOS_SECRETS_KEY's
	// public half (appconfig.KeyFingerprint), NEVER the key. Additive and
	// omitempty, the move-any-app spec's shape: absent means this box holds
	// no key, or one that does not parse — so it renders no exec config,
	// and an instance placed here would run with none (nearest-region spec
	// R9). The console requires it to equal the fingerprint of its own
	// CARLOS_SECRETS_PUBKEY before it places anything here automatically.
	SecretsKeyFP string `json:"secrets_key_fp,omitempty"`
	// BoxID is the name claims use for this box (region HA spec 1 §2).
	// Today it is the box's label: every box predates region HA and keeps
	// it. Plan 1b adds instance ids for Auto Scaling boxes, from a positive
	// signal rather than from being on EC2. It is NOT evidence of identity:
	// that is the box record (internal/boxid). A reader compares the two and
	// treats a mismatch as an ineligible box.
	BoxID string `json:"box_id,omitempty"`
	// Capabilities gates multi-box regions (spec §8): "region-ha-1" once
	// CARLOS_REGION_HA is on.
	Capabilities []string `json:"capabilities,omitempty"`
	// Draining is set while the placer empties this box (spec 4): a
	// planned handover's drain state (region HA §25.4 step 1,
	// hadrainstate.go). Every reader treats it as withdrawn from placement
	// only; it is not admission's Drained above.
	Draining bool `json:"draining,omitempty"`
	// HADrained is the drain's last step (§25.4 step 4): no lease names this
	// box. Published only while Draining. Additive: peers drop holder-cache
	// entries naming the box when they fold it, and placement reads it as
	// local-denied.
	HADrained bool `json:"ha_drained,omitempty"`
	// HADrain names the drain transaction and the identity of this
	// drain-state publication (hadrainstate.go), which acknowledgements
	// name. Present exactly while Draining.
	HADrain *haDrainMark `json:"ha_drain,omitempty"`
	// Headroom is what placement chooses by (spec 2). It is refreshed when
	// the file is written for another reason and on the loop's own tick; a
	// headroom change alone never forces a write (see edgesFileWrite).
	Headroom *edgeHeadroom `json:"headroom,omitempty"`

	// The moves protocol floor (moves spec §11; withMovesFields). The move
	// door admits a move only when every file of both regions shows the
	// published floor armed here and carlos.prev judged against it.
	//
	// MovesProtocol is the protocol this build speaks. NOT omitempty: absent
	// is a writer that predates moves, which the door reads as below any
	// floor.
	MovesProtocol int `json:"moves_protocol"`
	// MovesFloorMinRelease is the min_release of the floor root enforces on
	// this box: the one effective bound (floorbound.go), the higher of root's
	// retained copy and, outside a census, <DataDir>/.moves/floor.json, or,
	// on a census box, the validated census projection. Absent: none armed.
	MovesFloorMinRelease string `json:"moves_floor_min_release,omitempty"`
	MovesFloorState      string `json:"moves_floor_state,omitempty"`
	// MovesFloorRootCopy is root's own copy of the moves floor
	// (/opt/carlos/moves-floor.min-release), when there is one: root
	// enforces the higher of it and the mode's source (the data dir's floor,
	// or the census projection), and MovesFloorMinRelease reports that
	// higher one. Absent: no root copy.
	MovesFloorRootCopy   string `json:"moves_floor_root_copy,omitempty"`
	MovesFloorGeneration uint64 `json:"moves_floor_generation,omitempty"`
	// PrevRelease is carlos.prev's release (carlos.prev.version); "none"
	// when there is no carlos.prev; absent when it is unknown.
	PrevRelease string `json:"prev_release,omitempty"`
	// PrevAllowedFor is the verdict (carlos.prev.allowed): the min_release
	// carlos.prev was judged at or above. Absent: no verdict.
	PrevAllowedFor string `json:"prev_allowed_for,omitempty"`

	// The seeds protocol (seeded-instances spec §3.3), read by the console's
	// seedRegionReady. SeedsProtocol is not omitempty: 0 is a real answer
	// (a build that cannot place a seed). SeedsFloorMinRelease is the
	// effective seeds floor's min_release (seedsFloorBound, as for the moves
	// floor; absent: not armed), and PrevSeedsAllowedFor the floor
	// carlos.prev was judged at or above.
	SeedsFloorState      string `json:"seeds_floor_state,omitempty"`
	SeedsFloorGeneration uint64 `json:"seeds_floor_generation,omitempty"`
	SeedsProtocol        int    `json:"seeds_protocol"`
	SeedsFloorMinRelease string `json:"seeds_floor_min_release,omitempty"`
	// SeedsFloorRootCopy is root's own copy of the seeds floor
	// (/opt/carlos/seeds-floor.min-release), as MovesFloorRootCopy.
	SeedsFloorRootCopy  string `json:"seeds_floor_root_copy,omitempty"`
	PrevSeedsAllowedFor string `json:"prev_seeds_allowed_for,omitempty"`

	// Facts this box reads about itself on every pass, inside the change
	// gate: a change rewrites the file on the next pass, an unchanged
	// reading writes nothing (spec §3a), with region HA on or off.
	//
	// Addrs is every non-loopback address this box holds (boxAddrs), read
	// by the console's egress grant check and report (#328, spec §4.2): an
	// allow must not open a fleet box. NOT omitempty, and the two empty
	// forms differ: [] is a box with nothing to publish, null a box whose
	// read failed, which the console treats as lacking, like a file
	// written before the field existed.
	Addrs []string `json:"addrs"`
	// BoxMemTotalMiB is this box's MemTotal in MiB, read once at loop arm
	// (capacityMiB's memory half), for the console's size door and its
	// committed figure (instance sizes spec §5.3, #329). Published with
	// region HA on or off; Headroom's nested mem_total_mib is a different
	// field that rides headroom only (ruling C3). Inside the change gate,
	// so a changed total writes once and an unchanged one never does (spec
	// §3a). Omitempty: 0 is a failed read, which a reader takes as missing.
	BoxMemTotalMiB int64 `json:"box_mem_total_mib,omitempty"`

	Generation string              `json:"generation"`
	Hosts      map[string]edgeHost `json:"hosts"`
}

// edgesFilePass builds this box's edges file from the routes currently in
// reg (every SERVED row on this box, every SERVING kind — the split between
// those belongs to the reader, Task 3, not to this writer; the split between
// serving and NOT, which no reader of this file can make, belongs here — see
// the sidecar guard in the loop) and publishes it at edgesFileKey(box) when
// it changed.
//
// The change gate is the marshaled body WITH Generation cleared: Generation
// is a fresh RFC3339 stamp every pass, so comparing the full body would
// write on every tick even when the box's homed hosts and EIP are
// identical — a timestamp-only refresh is not a change worth a bucket
// write. *last holds the previous pass's gate body (also Generation-
// cleared) and is updated only after a successful write, mirroring
// registrySnapshotPass's *lastFP contract.
//
// eip may be "" (readPublicIP's "unknown" case, e.g. not on EC2, IMDS
// disabled, or a transient metadata-endpoint failure). A blank reading is
// NOT taken at face value: this box's public IP does not change tick to
// tick, so "" almost always means the probe hiccuped, not that the address
// vanished — publishing it verbatim would blank a known-good EIP for
// every remote edge's dial address for up to one loop cadence. When eip is
// "" and *last already holds a published file, this pass reuses that
// file's EIP instead. "" only ever reaches the wire for a box that has
// NEVER had a discoverable IP — the DR runbook's hosts list still gets
// published in that case, just without a dial address.
//
// region is the AWS region resolved once at loop arm by edgesFileRegion
// (the domains loop's read-once precedent — see edgesFileLoop) and is part
// of the change gate like every other field except Generation: a region
// relabel is a real change and must write, not be swallowed as a
// timestamp-only refresh would be.
// withheldAliasSaid throttles the not-published line in edgesFilePass to
// once per alias per process (cleared when the alias publishes).
var withheldAliasSaid sync.Map

// edgesFilePass publishes one file. ident is this box's IDENTITY half of
// the file — Box, Region, Placement, DataBucket, DataBucketRegion — built
// once by the loop; eip is passed per pass because it is re-probed every
// tick and held across blanks (below). Hosts are derived here.
func edgesFilePass(ctx context.Context, s release.Store, reg *registry.Registry, ident edgesFile, eip string, last *[]byte) error {
	return edgesFileWrite(ctx, s, reg, ident, eip, last, false)
}

// edgesFileWrite is edgesFilePass with one more input. refresh is true on
// the loop's own timed pass: the file is then written even if nothing but
// its headroom reading changed, so headroom is never more than one timer
// period stale. On every other pass a headroom change alone is not a
// reason to write.
//
// It reads no box addresses, so it publishes "addrs":null; the loop passes
// its reader to edgesFileWriteClaims.
func edgesFileWrite(ctx context.Context, s release.Store, reg *registry.Registry, ident edgesFile, eip string, last *[]byte, refresh bool) error {
	return edgesFileWriteClaims(ctx, s, reg, ident, eip, last, refresh, nil, false, nil, nil)
}

// boxAddrs is what Addrs publishes from read (instancectl.LocalAddresses
// in production): every non-loopback LOCAL entry, a /32 or /128 as the
// bare address and a wider range as its prefix, once each, ordered by
// address (IPv4 first). Nothing left is an empty list; a failed read, or
// no reader, is nil, which marshals as null.
func boxAddrs(read func() ([]netip.Prefix, error)) []string {
	if read == nil {
		return nil
	}
	local, err := read()
	if err != nil {
		return nil
	}
	var keep []netip.Prefix
	for _, p := range local {
		p = p.Masked()
		if !p.IsValid() || p.Addr().IsLoopback() || slices.Contains(keep, p) {
			continue
		}
		keep = append(keep, p)
	}
	slices.SortFunc(keep, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	out := make([]string, 0, len(keep))
	for _, p := range keep {
		if p.IsSingleIP() {
			out = append(out, p.Addr().String())
		} else {
			out = append(out, p.String())
		}
	}
	return out
}

// errBoxAddressesUnknown fails an edges file pass whose address source could
// not tell what this box holds (region HA on). Nothing has been written.
var errBoxAddressesUnknown = errors.New("edges file: the box's addresses could not be read")

// edgesFileWriteClaims is edgesFileWrite with the box's address source
// region HA adds, the lifetimes switch, the asset-cache policy and the
// local-address reader. addrs is nil unless CARLOS_REGION_HA is on, and nil
// publishes exactly what edgesFileWrite always has. No host claim is read:
// every served row publishes as it would with region HA off. lifetimes is the
// box's own lifetimes switch (host claims off, the same reading that builds
// the box judge, newBoxJudge): on, every served row publishes its lifetime
// pair and every alias and served catch-all its primary's; off, no entry
// carries a pair. target_host is published either way.
//
// assets is the box's asset-cache policy, nil unless CARLOS_ASSET_CACHE=1;
// nil, or a policy whose store has not opened (assetPolicy.active),
// publishes no assets blocks and reads no manifests (edge asset cache design
// §4.1).
//
// localAddrs is read on every pass for Addrs (boxAddrs); the loop passes
// instancectl.LocalAddresses, and tests their own.
//
// Fleet public routes (spec §4.4): a row edge.FleetServeEligible refuses, as
// Reload asks it, is not published, nor is any alias or instance catch-all
// served with it, nor its name under another row's alias, nor either half of
// a wildcard entry its claims derive (directly or through a platform alias
// dropped with it). Aliases resolve as Reload's alias fold does. The
// hub test and the tunnels switch are read from the environment inside each
// write (edge.HubArmed, edge.TunnelsArmed), and the fleet owners from this
// box's fleets table. A forward row and every name served with it publish no
// assets block.
func edgesFileWriteClaims(ctx context.Context, s release.Store, reg *registry.Registry, ident edgesFile, eip string, last *[]byte, refresh bool, addrs AddressSource, lifetimes bool, assets *assetPolicy, localAddrs func() ([]netip.Prefix, error)) error {
	// A policy whose box has not opened its asset store publishes nothing.
	assets = assets.active()
	box := ident.Box
	// The authority clocks are copied before any registry read (see
	// assetClocks): the rows read below are then at least as new as the
	// times published with them.
	var clocks assetClocks
	if assets != nil {
		clocks = assets.auth.snapshot()
	}
	routes, err := reg.List()
	if err != nil {
		return fmt.Errorf("edges: list: %w", err)
	}
	hosts := make(map[string]edgeHost, len(routes))
	// A platform alias the edge refuses to serve (edge.PlatformAliasFold:
	// another tenant's socket, or an owner that is not ready) is not
	// advertised either, nor anything attached to it (#338 follow-up).
	platformSources, refusedAliases := edge.PlatformAliasFold(routes)
	// Fleet public routes (spec §4.4): the file names exactly what the edge
	// serves, so the refusals are edge.FleetArmVerdict's over this listing,
	// the decision Reload serves by. Its inputs besides the listing are read
	// inside each write (fleetArmInputs: the environment the edge reads, no
	// parameter, since the writer has some thirty callers; this box's fleets
	// table where Reload reads it). withheld is the refused set: none of it
	// is published, and after every fold below each name is taken out
	// again, so no alias, instance catch-all or catch-all of another row
	// names it, and no claim on it publishes a certificate entry.
	armOwners, hub, tunnels, err := fleetArmInputs(reg, os.Getenv)
	if err != nil {
		return fmt.Errorf("edges: %w", err)
	}
	verdict := edge.FleetArmVerdict(routes, armOwners, hub, tunnels)
	// fleetServing (hub HA spec §3.3): the hub, its fleet state read, says
	// so and marks every name it serves through a fleet's or a link's
	// channel. A group member's edge never exempts those names from its
	// admission (edge.fleetArmAdmitted), so it publishes neither, and no
	// other box marks a name a reader would then hold to a rule its file
	// cannot meet.
	fleetServing := hub && !roleSourceGroupMember(ident.RoleSource)
	withheld := make(map[string]bool, len(verdict.Refused))
	for host := range verdict.Refused {
		withheld[host] = true
	}
	forwards := map[string]bool{}
	pools := provisionTickConfig(os.Getenv).ServedPools()
	// The apps domain as the DNS sweep reads it (domainsLoop): a name outside
	// it is a custom name and carries a dns_pointing mark (#724).
	appsDomain := strings.ToLower(strings.TrimSpace(os.Getenv("PLATFORM_APPS_DOMAIN")))
	// A route's own verdict needs a stamper, and none runs on a region HA
	// group member (#1091: domainsLoopArms). Its route rows never read
	// "pointing", so marking them would hold every custom name it homes to
	// false for good; it leaves them unmarked, as it did before it carried
	// the apps domain (custom names on members: #1894).
	routeMarkDomain := appsDomain
	if roleSourceGroupMember(ident.RoleSource) {
		routeMarkDomain = ""
	}
	for _, r := range routes {
		// edge.Reload (internal/edge/edge.go) is the deployment's own
		// definition of "serves": it skips any row whose Status != "ready"
		// because a pending/creating/failed row has no working backend and
		// is never dialed by any edge, home or remote. Mirroring that gate
		// here means this file never claims role:"home" for a host nothing
		// actually serves. Hibernating routes stay Status "ready" (that is
		// what makes wake-on-request possible), so nothing reachable is
		// excluded by this filter. (A forward row that is not ready is in
		// withheld as well, so its name stays out under every alias.)
		if r.Status != "ready" {
			continue
		}
		// A sidecar is NEVER advertised as served — by this box or any
		// other. This is publishResidentFleetBindings' guard on the file
		// that superseded it, and it is load-bearing rather than tidy,
		// because the edge's own Kind refusal cannot reach this path: that
		// refusal lives in Reload, which builds THIS box's routing map from
		// rows it holds. A remote edge never sees the row at all. It sees
		// this file, misses on its own upstream lookup, and takes the
		// backhaul arm (edge.go's e.backhaul → homeMap) — dialing the home
		// box with the sidecar's name as SNI, which is a live proxy to the
		// one member the platform guarantees nothing can dial. The same
		// entry also passes deploymentHost, so the name becomes orderable
		// by the cert machinery deployment-wide.
		//
		// So the writer's "ALL kinds, the serving-class split belongs to
		// the reader" rule above holds only while every kind is servable.
		// It stops holding at the first row that is unroutable BY DESIGN,
		// and a reader that cannot tell (a remote edge, reading JSON) is
		// not a reader that can make the split.
		if r.IsSidecar() {
			continue
		}
		_, platformAlias := platformSources[r.Host]
		if !platformAlias && !r.IsForward() && !pools.Serves(r.Pool) {
			continue
		}
		if withheld[r.Host] {
			continue
		}
		if refusedAliases[r.Host] {
			continue
		}
		if r.IsForward() {
			forwards[r.Host] = true
		}
		// Keys are registry row Host values verbatim, INCLUDING *.parent
		// catch-all wildcard rows (Task 3's reconcile pass derives these
		// from a claim's catch-all row, same as edge.go's upstream map) —
		// this writer performs no expansion. A reader that needs exact-host
		// answers must apply edge.go's lookupUpstream one-label wildcard
		// rule itself: an exact match wins, and on a miss "*.<parent>"
		// (the leading dot of the first label only) is tried next.
		//
		// The replica mark rides the ROW (#162): a route minted from a
		// role=replica record publishes with replica:true wherever its own
		// host appears, so every reader of the file can tell the account's
		// homes from its checkout replicas. See the replica loop below for
		// the account apex that rides along.
		h := edgeHost{Role: "home", Platform: r.Platform || r.Provisioned, Replica: r.Replica}
		// The arm Reload serves the row on, asked as Reload asks it.
		_, viaFleet := verdict.Arm[r.Host]
		h.Fleet = fleetServing && edge.FleetServedArm(edge.DispatchArm(r, viaFleet, tunnels))
		// A route with a custom hostname (a first-route claim) is published
		// whatever its DNS, as it always was, and now says whether this box
		// has seen it pointing. dns_status is outside the registry
		// fingerprint, so the flip to "pointing" reaches the file on the
		// timer's pass, as an alias's does: the body differs from the last
		// one written, and the gate below writes it.
		h.DNSPointing = dnsPointingMark(routeMarkDomain, r.Host, r.DNSStatus == "pointing")
		if lifetimes {
			// The row's lifetime pair (self-serve moves plan 1, design
			// §6.4): the edge orders two unstamped entries by it.
			h.Incarnation, h.ServingSeq = r.Incarnation, r.ServingSeq
		}
		// The route's own owner and path marks (#186), on an exact route row
		// only: an alias is never a path front or target across boxes.
		if !platformAlias && !strings.HasPrefix(r.Host, "*.") {
			h.RouteAccount, h.RouteApp = release.RouteAccount(r), r.App
			h.PathFront, h.PathTarget = registry.PathFront(r), registry.PathTarget(r)
		}
		hosts[r.Host] = h
	}
	// A platform alias is served with its source's own entry, so one whose
	// source is not served is not served either (Reload drops it when the
	// source has no entry; one of a refused source is in withheld already).
	// It is served on its source's arm too, so it takes the source's fleet
	// mark.
	for host, src := range platformSources {
		source, served := hosts[src]
		if !served {
			delete(hosts, host)
			continue
		}
		if h, ok := hosts[host]; ok {
			h.Fleet = source.Fleet
			hosts[host] = h
		}
	}
	// Owners (#175 P7): computed over the served rows alone, before any alias
	// or catch-all joins the map, so an alias can only ever inherit a route's.
	paths, err := reg.ListPaths()
	if err != nil {
		return fmt.Errorf("edges: list paths: %w", err)
	}
	if assets != nil && assets.betweenReads != nil {
		assets.betweenReads()
	}
	// A forward host has no path map at the edge (spec §4.4): its paths are
	// the fleet edge's business, so none of them counts toward its owner.
	ownerPaths := paths
	if len(forwards) > 0 {
		ownerPaths = make([]registry.RoutePath, 0, len(paths))
		for _, p := range paths {
			if !forwards[p.Host] {
				ownerPaths = append(ownerPaths, p)
			}
		}
	}
	owners := servedOwners(routes, hosts, ownerPaths)
	for host, h := range hosts {
		h.Account, h.App = owners[host].owner()
		hosts[host] = h
	}
	// Attached custom domains (#151) live in route_aliases, not routes, and
	// were absent from this file (#287): a non-home edge neither backhauled
	// them (Home missed) nor answered their validations or let the issuer
	// order for them (KnownHost missed). Publish each alias whose primary is
	// a served row above, under the alias's own name — the reader wants
	// exact names, and every reader already does the right thing with one:
	// Home dials the home box with the alias as SNI, and the home box's own
	// upstream map serves it. Bounds, each doing work:
	//
	//   - only an alias whose DNS the sweep has stamped "pointing" (at one of
	//     PLATFORM_EDGE_IPS). Attach needs no DNS proof, so the alias set is
	//     tenant-chosen and unbounded; publishing every one would hand a
	//     tenant an unbounded set of names the shared issuer will order for
	//     (#277's amplification envelope covers routes, which the platform
	//     provisions). A name that actually resolves to this deployment is
	//     the name whose validations must be answerable everywhere.
	//     One exception (#1293): an alias the operator has authorized for
	//     DNS-01 (edge.DNS01Scope: CARLOS_DNS01_ZONES for claims of
	//     CARLOS_DNS01_ACCOUNTS) whose per-host certificate on this box's
	//     disk would serve right now (domains.UsablePerHostCert: key, name
	//     and validity checked, not the cert_expires_at stamp) is published
	//     before it points, marked dns_pointing false. Every edge then
	//     relays it to this box the moment DNS switches, instead of
	//     answering "Almost ready" until the next sweep. The false mark
	//     keeps it out of the issuer's HTTP-01 warm set, and the issuer's
	//     HostPolicy refuses to order for a name published only this way
	//     (edge homeMap.AliasNotPointing), so it adds nothing to the
	//     envelope above; the name is the operator's, not a tenant's.
	//     The same early publication, with the same false mark, holds for
	//     an alias whose imported certificate (#1429) sits in this box's
	//     cache (importBoundTo: a regular <alias>+import file whose key
	//     matches, which names the alias, is in date, and whose binding
	//     Account and App are the alias row's). An import is an
	//     operator's act on a claim they belong to, and the issuer's
	//     HostPolicy refuses to order for an imported name until a box
	//     publishes it pointing, so it adds nothing to the envelope either;
	//   - never platform-class: a customer's name derives no wildcard parent;
	//   - marked alias: the reader lets a real route on another box beat it;
	//   - no "*.parent" catch-all alias: a remote edge could dial it but has
	//     no cert for it (delegated wildcard parents are box-local), so it
	//     stays exactly as before — served on its home box only;
	//   - an alias shadowed by a real route here is the route's, as
	//     edge.Reload rules.
	aliases, err := reg.ListAliases()
	if err != nil {
		return fmt.Errorf("edges: list aliases: %w", err)
	}
	// resolve is Reload's alias fold, replayed: each name maps to the served
	// row the edge serves it with. Seeded with the served rows, then every
	// alias in the same order Reload reads them (by name), each resolving
	// through the map as it grows, so an alias of an alias the edge serves
	// is resolved as the edge resolves it. As in Reload, a name already
	// held is not replaced, and an alias of a refused row is not folded
	// (it would serve the refused row's attached names through an alias
	// carrying the refused name). Every value is a served row, so owners
	// holds it.
	resolve := make(map[string]string, len(hosts)+len(aliases))
	for host := range hosts {
		resolve[host] = host
	}
	for _, a := range aliases {
		if _, taken := resolve[a.Alias]; taken || a.Alias == "" || withheld[a.Host] {
			continue
		}
		if p, ok := resolve[a.Host]; ok {
			resolve[a.Alias] = p
		}
	}
	dns01 := edge.DNS01ScopeFromEnv(os.Getenv)
	// The edge's certificate cache, from the one derivation the domains
	// sweep also uses (edgeAcmeDir); empty publishes nothing early.
	acmeDir := ident.AcmeDir
	now := time.Now()
	for _, a := range aliases {
		if a.Alias == "" || strings.HasPrefix(a.Alias, "*.") {
			continue
		}
		primary, served := resolve[a.Alias]
		if !served {
			continue
		}
		pointing := a.DNSStatus == "pointing"
		preIssued := !pointing && ((dns01.Allows(a.Alias, a.Account) && domains.UsablePerHostCert(acmeDir, a.Alias, now)) ||
			importBoundTo(acmeDir, a.Alias, a.Account, a.App, now))
		if !pointing && !preIssued {
			// Withheld, and said so ONCE per name per process: an alias
			// whose DNS resolves to an address outside PLATFORM_EDGE_IPS
			// (a region EIP missing from that list is the usual cause) is
			// otherwise served on its home box only, silently.
			if _, said := withheldAliasSaid.LoadOrStore(a.Alias, true); !said {
				log.Printf("edges: alias %s not published — dns_status %q, want \"pointing\" (does PLATFORM_EDGE_IPS list every armed edge?)", a.Alias, a.DNSStatus)
			}
			continue
		}
		withheldAliasSaid.Delete(a.Alias)
		if _, taken := hosts[a.Alias]; taken {
			continue
		}
		// The edge serves an alias with its primary's own entry, prefix map
		// included, so the alias's owner is the primary's, never the alias
		// row's own columns.
		acct, app := owners[primary].owner()
		// The alias is served by its primary's installation, so it carries
		// the primary's stamp (region HA HA4): an unstamped alias would tie
		// with a dead predecessor's and the edge would keep the first box
		// by name.
		// So it carries the primary's lifetime pair too (none with lifetimes
		// off), and names the primary as its target: the edge compares two
		// aliases' pairs only for one target.
		p := hosts[primary]
		// A pointing alias takes the ordinary mark. A pre-issued one is
		// always an explicit false, even where dnsPointingMark would leave
		// the mark off (no apps domain): absent reads as pointing.
		mark := dnsPointingMark(appsDomain, a.Alias, true)
		if preIssued {
			notPointing := false
			mark = &notPointing
		}
		hosts[a.Alias] = edgeHost{Role: "home", Alias: true, Account: acct, App: app, Stamp: p.Stamp,
			Incarnation: p.Incarnation, ServingSeq: p.ServingSeq, TargetHost: primary,
			DNSPointing: mark, Fleet: p.Fleet}
	}

	// Replica placements (#162): a row minted from a role=replica record —
	// this box holds it BECAUSE its placement is this box's (the reconciler's
	// scope test is the only mint gate) — publishes with the replica mark
	// set, which the main loop above already stamps onto its own host (the
	// mark rides the ROW). Nothing beyond that host is claimed: the home's
	// hostname and the platform apex live on the home box's rows, and a name
	// this box cannot serve from a local row must not be claimed (a
	// replica-claimed apex would let foldHomes' first-sorted-box rule hand
	// the apex DIAL target to a replica box fleet-wide). Custom domains
	// reach the edges by their owner's CNAME to edge.<apps-domain> anyway
	// (the steering fold's own documented path).

	// Delegated customer wildcards (#305): the wildcard_domains rows are the
	// parents this box obtains "*.<parent>" for (a claim with the Wildcard
	// capability, primary homed here). Published as the catch-all key with
	// its own class so a remote edge both dials one-label hosts under it
	// (Home's rule) and loads the parent's mirrored wildcard PEM — the two
	// halves #302 could not deliver from an alias row alone. Never platform.
	wds, err := reg.ListWildcardDomains()
	if err != nil {
		return fmt.Errorf("edges: list wildcard domains: %w", err)
	}
	// Two halves, published separately: the CERT half (every edge loads the
	// parent's PEM) always; the DIAL half (role home — remote edges backhaul
	// one-label hosts under the parent) only when this box actually serves
	// the catch-all, i.e. the claim has Catchall and its "*.<parent>" alias
	// row points at a served primary. A Wildcard claim without Catchall
	// serves only its exact aliases (published above, each on its own
	// terms); advertising a dial target for it would have region edges
	// terminate and backhaul any invented name under the parent to a box
	// that answers 503.
	// catchallServed maps each served parent to the primary its "*.<parent>"
	// alias row points at, the route the edge serves the catch-all with.
	catchallServed := map[string]string{}
	// parentRefused names each parent whose claim's primary is refused
	// (withheld): the primary its "*.<parent>" catch-all alias names, the
	// one its plain alias (the parent itself, for a claim with a Route)
	// names, or the parent's own row (a claim that is its own primary).
	// Neither half of its wildcard entry is published, so no reader loads or
	// orders a certificate for a claim the edge refuses; a parent with none
	// of these refused (a certificate-only or regional parent) is unchanged.
	parentRefused := map[string]bool{}
	for _, wd := range wds {
		parentRefused[wd.Host] = withheld[wd.Host]
	}
	for _, a := range aliases {
		parent, star := strings.CutPrefix(a.Alias, "*.")
		if star {
			if p, ok := resolve[a.Alias]; ok && !strings.HasPrefix(p, "*.") {
				catchallServed[parent] = p
			}
		}
		if _, ok := parentRefused[parent]; ok && withheld[a.Host] {
			parentRefused[parent] = true
		}
	}
	for _, wd := range wds {
		if wd.Host == "" || strings.HasPrefix(wd.Host, "*.") {
			continue
		}
		key := "*." + wd.Host
		if prev, taken := hosts[key]; taken {
			// A real route owns the key (its catch-all row, published above):
			// the route keeps its role and class, and the parent's class is
			// ADDED — the reader's fold merges classes the same way, and a
			// parent whose PEM must load everywhere is a fact about the name,
			// not about which row got there first.
			prev.Wildcard = true
			hosts[key] = prev
			continue
		}
		if _, served := catchallServed[wd.Host]; !served && parentRefused[wd.Host] {
			continue
		}
		// Marked alias whenever the DIAL half is on, and the mark is
		// load-bearing rather than cosmetic. The catch-all key never reaches
		// the alias loop above (it skips "*." rows on purpose), so this is
		// the only place its class can be set — and edgesfile.DeploymentRoutes
		// reads exactly `Role == RoleHome && !Alias` as "some live box serves
		// this hostname as a real route". Published unmarked, a served
		// catch-all is therefore evidence against itself: the next
		// domains.ReconcileAliases pass reads our own file back, refuses the
		// claim that produced the row, and drops the alias — which turns the
		// dial half off, unmarks nothing, and lets the pass after that
		// recreate it. That loop is not theoretical; it ran on *.woodstar.app
		// every 5-6 minutes, taking the name down about half of every hour.
		// A catch-all we serve IS a materialized claim, which is what the
		// mark means, so say so.
		role, alias, fleet := "wildcard", false, false
		var acct, app, target string
		var stamp int64
		var inc, seq uint64
		if primary, served := catchallServed[wd.Host]; served {
			// The dial half dials the primary's backend: its fleet mark.
			role, alias, fleet = "home", true, hosts[primary].Fleet
			stamp = hosts[primary].Stamp // the dial half is the primary's installation
			// and the primary's lifetime: its pair, and the primary as the
			// target. The cert half dials nothing and carries neither.
			inc, seq, target = hosts[primary].Incarnation, hosts[primary].ServingSeq, primary
			// The owner is the wildcard claim's, and only when the primary
			// the catch-all is served by (with its prefixes) agrees with it:
			// every route behind the name has to have one owner.
			o := *owners[primary]
			o.add(wd.Account, wd.App)
			acct, app = o.owner()
		}
		hosts[key] = edgeHost{Role: role, Wildcard: true, Alias: alias, Account: acct, App: app, Stamp: stamp,
			Incarnation: inc, ServingSeq: seq, TargetHost: target, Fleet: fleet}
	}
	// Refusals hold through every fold above (Reload's refusedHosts): a
	// withheld name is published under no alias of another row, and a remote
	// reader dialing it through another row's "*.<parent>" reaches this box,
	// whose edge refuses it under that catch-all; KnownHost is exact, so no
	// issuer orders for it.
	for host := range withheld {
		delete(hosts, host)
	}

	// Asset-cache blocks (edge asset cache design §3.3, §4.1), last, over the
	// finished map: an alias not yet pointing and
	// a catch-all key are not in it, or are refused by the rule. An alias
	// takes its primary's block and at. The manifest cache keeps only the
	// builds the local routes reference, pruned whatever this pass decides.
	//
	// The rows above came from separate reads. If a records or alias pass
	// was running, or started or finished, between the clocks copy and the
	// last read (settled), they may join one table's state from before the
	// pass with another's from after it, which neither allowed; such a pass
	// decides nothing and republishes the blocks this process last wrote,
	// with their old at, and the loop tries again on the next tick.
	settled := false
	if assets != nil {
		settled = assets.auth.settled(clocks)
		in := newAssetInputs(routes, hosts, paths, aliases, owners)
		for host, h := range hosts {
			// A forward row publishes no assets block, nor does any name
			// served with it (spec §4.4): the fleet edge serves its assets.
			// Checked before an unsettled pass's republish (assets.withheld)
			// too, which would otherwise hand on the block that a row the
			// forward row replaced at the same host last wrote.
			if forwards[host] || forwards[h.TargetHost] {
				continue
			}
			if !settled {
				if b, ok := assets.withheld(host, h); ok {
					h.Assets = b
					hosts[host] = h
				}
				continue
			}
			if a, ok := assets.decide(ctx, in, clocks, host, false); ok {
				h.Assets = &edgeAssets{Paths: a.Paths, Gen: a.Gen, At: a.At.Unix(), Primary: a.Primary}
				hosts[host] = h
			}
		}
		assets.manifests.Load().prune(assets.keepBuilds(routes))
		// The home's own catch (For, Declared) answers from the last
		// settled decision; only a settled pass replaces it.
		if settled {
			assets.publishSnapshot(ctx, routes, paths, aliases, clocks)
		}
	}

	var private BoxAddresses
	if addrs != nil {
		// Region HA spec 2 §6 (A1-12): publish only what the box's address
		// source reports now. An authoritative blank publishes no address,
		// never the last one: that may be the region's EIP, which the load
		// balancer has since taken. An unknown read (a metadata hiccup)
		// writes nothing: the previous file stands and the loop retries,
		// so one failed request does not hide a healthy box from its
		// readers.
		read, ok := addrs.BoxAddresses()
		if !ok {
			return errBoxAddressesUnknown
		}
		private = read
		eip = private.Public
	} else if eip == "" && *last != nil {
		var prior edgesFile
		if err := json.Unmarshal(*last, &prior); err == nil {
			eip = prior.EIP
		}
	}

	f := ident
	if f.NamedPools == nil {
		f.NamedPools = []string{}
	}
	f.V, f.EIP, f.Hosts, f.Generation = 1, eip, hosts, ""
	f.FleetServing = nil
	if fleetServing {
		f.FleetServing = &fleetServing
	}
	f = snapshotBoxRole(f)
	// First group publication has the same reader barrier as CONTINUE.
	if a, ok := f.RoleSource.(*fixedAdmission); ok && !a.state.Admitted() && !a.groupReadersReady(time.Now()) {
		return errGroupReadersNotReady
	}
	if !slices.Contains(f.Capabilities, edgesfile.NamesCapability) {
		f.Capabilities = append(slices.Clone(f.Capabilities), edgesfile.NamesCapability)
	}
	f.BurstNotices = true
	f.HAHandover = 1
	if slices.Contains(f.Capabilities, capRegionHA1) {
		f.HATake = 1
	}
	f.PrivateIP, f.PrivateCIDR = private.Private, private.PrivateCIDR
	// Before the gate copy, so an address change is a reason to write.
	f.Addrs = boxAddrs(localAddrs)
	gateCopy := f
	gateCopy.Headroom = nil // a changing reading is not, by itself, a reason to write
	gate, err := json.Marshal(gateCopy)
	if err != nil {
		return fmt.Errorf("edges: marshal: %w", err)
	}
	// An at that advanced by less than assetRewriteAfter is not, by itself,
	// a reason to write (design §4.2: about three extra PUTs an hour). The
	// comparison holds such an at at its last written value; a write carries
	// the current one.
	cmp := gate
	if assets != nil {
		held := gateCopy
		held.Hosts = heldAssetAts(gateCopy.Hosts, *last)
		if cmp, err = json.Marshal(held); err != nil {
			return fmt.Errorf("edges: marshal: %w", err)
		}
	}
	if bytes.Equal(cmp, *last) && !(refresh && f.Headroom != nil) && !f.RolePublishRequired && !f.DrainPublishRequired {
		if assets != nil {
			assets.passDone(clocks, settled, false, nil)
		}
		return nil
	}

	f.Generation = time.Now().UTC().Format(time.RFC3339)
	body, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("edges: marshal: %w", err)
	}
	if err := putReplacing(ctx, s, edgesFileKey(box), body); err != nil {
		return err
	}
	*last = gate
	if f.RoleSource != nil {
		f.RoleSource.EdgesPublished(f.BoxRole, *f.Admitted, *f.Drained)
	}
	if f.DrainSource != nil {
		f.DrainSource.EdgesDrainPublished(f.Draining, f.HADrained, f.HADrain, f.Generation)
	}
	if assets != nil {
		assets.passDone(clocks, settled, true, f.Hosts)
	}
	return nil
}

// roleSourceGroupMember reports whether src, the writer's role source (this
// box's admission, fixedAdmission), says its box is a group member: the
// question the edge asks its admission (edge.fleetArmAdmitted). A source
// without GroupMember is not a member.
func roleSourceGroupMember(src edgesRoleSource) bool {
	g, ok := src.(interface{ GroupMember() bool })
	return ok && g.GroupMember()
}

// seedEdgesFileGate reads this box's last-published edges file at loop arm
// and returns the change-gate body (Generation cleared) to prime *last,
// mirroring seedSnapshotFingerprint's contract exactly (snapshot_loop.go):
// without this, a freshly started (or crash-looping) process's in-memory
// *last starts empty, so edgesFilePass's own change gate — bytes.Equal(gate,
// *last) — can never match on the first tick and the process republishes an
// UNCHANGED file on every restart, burning an ETag/ifMatch round trip for
// nothing (plan-2 final review, Important 1, first half).
//
// The same read also recovers the EIP hold for free: edgesFilePass's blank-
// probe fallback reads *last's EIP when this tick's probe is "", and the
// seeded gate still carries the prior file's EIP (only Generation is
// cleared). Without this seed, a box that restarts and hits a transient
// IMDS blip on its very first tick has a nil *last, the hold's `*last !=
// nil` guard never fires, and the box would publish "" — blanking a known-
// good EIP for every remote edge's dial address until the next successful
// probe (the same review's Important 1, second half; the restart-blip
// case). One seed read closes both.
//
// Any read or parse failure — no prior file yet, a corrupt object, a store
// that is down — returns nil: the loop then behaves exactly as it always
// has on a box's first-ever tick. This must never fail the loop.
func seedEdgesFileGate(ctx context.Context, s release.Store, box string) []byte {
	body, _, err := s.Get(ctx, edgesFileKey(box))
	if err != nil {
		return nil
	}
	var prior edgesFile
	if err := json.Unmarshal(body, &prior); err != nil {
		return nil
	}
	prior.Generation = ""
	prior.Headroom = nil // the gate never includes headroom: see edgesFileWrite
	gate, err := json.Marshal(prior)
	if err != nil {
		return nil
	}
	return gate
}

// edgesFileRegion resolves this box's AWS region, pure and getenv/probe-
// injectable — domainsTickConfig's own shape (agent.go): the network probe
// (readPlacementRegion, an IMDS call) is read ONCE by the caller and handed
// in as probedRegion, so this function itself never touches the network and
// its override/unset/trim contract is unit-pinned without a live IMDS
// server in the test.
//
// CARLOS_AWS_REGION, when set, wins outright — the escape hatch for testing
// and for any box this build ever runs on OFF EC2. Otherwise the IMDS
// probe's answer stands, trimmed. Neither set means "" — a box that is
// off EC2 with no override is correctly UNARMED for steering (Task 4's
// converger gates on this field parsing as an AWS region, never just
// non-empty), not an error: DNS health checks target EIPs, which never
// depended on this.
func edgesFileRegion(getenv func(string) string, probedRegion string) string {
	if override := strings.TrimSpace(getenv("CARLOS_AWS_REGION")); override != "" {
		return override
	}
	return strings.TrimSpace(probedRegion)
}

// edgesFileIdent is the edges file's identity as the loop arms it, from the
// box's environment (getenv) and the region IMDS gave (probedRegion; ""
// off EC2): everything the file says about the box that no pass re-reads.
func edgesFileIdent(getenv func(string) string, box, probedRegion, acmeDir string) edgesFile {
	// Eligibility is read once here at arm, from the reconcile config's own
	// parse, never a second reading of CARLOS_POOLS or CARLOS_INBOUND.
	sharedPool, inbound, namedPools := edgesFileEligibility(getenv)
	// edgesFileRegion applies the CARLOS_AWS_REGION override on top of the
	// probed region, pure.
	region := edgesFileRegion(getenv, probedRegion)
	// The placement code alongside it: CARLOS_REGION, the same env the
	// reconcile pass scopes by — the two vocabularies travel in one file so
	// a reader can join them without a second source.
	return edgesFile{
		AcmeDir:          acmeDir,
		Box:              box,
		Region:           region,
		Placement:        strings.TrimSpace(getenv("CARLOS_REGION")),
		DataBucket:       strings.TrimSpace(getenv("CARLOS_HIBERNATE_BUCKET")),
		DataBucketRegion: strings.TrimSpace(getenv("CARLOS_HIBERNATE_REGION")),
		// Same env, same trim, one line apart, deliberately: this boolean
		// must never disagree with the bucket beside it, and the way to
		// guarantee that is to derive both from the one read rather than to
		// ask two questions that could drift.
		HibernationConfigured: strings.TrimSpace(getenv("CARLOS_HIBERNATE_BUCKET")) != "",
		ServesSharedPool:      sharedPool,
		AcceptsInbound:        inbound,
		NamedPools:            namedPools,
		ServedPools:           edgesFileServedPools(provisionTickConfig(getenv)),
		SecretsKeyFP:          edgesFileSecretsFP(getenv),
		BoxID:                 box,
		Capabilities:          edgesFileCapabilities(getenv),
	}
}

// WriteEdgesFileFromEnv writes box's edges file to s as one pass of a box
// agent would (edgesFileLoop's identity, then edgesFileWrite over reg),
// for a box whose environment is the process's and whose IMDS region is
// probedRegion. Readers outside this package test against it (the sign-in
// floor, #852 spec §10), so they read the bytes a box writes, not a
// hand-built file.
func WriteEdgesFileFromEnv(ctx context.Context, s release.Store, reg *registry.Registry, box, probedRegion string) error {
	var last []byte
	return edgesFileWrite(ctx, s, reg, edgesFileIdent(os.Getenv, box, probedRegion, ""), "203.0.113.10", &last, true)
}

// edgesFileEligibility derives the published eligibility answers from
// the reconcile config this box actually runs with — provisionTickConfig,
// the same parse the provision tick uses — so a spelling the reconciler
// reads one way can never be published another.
func edgesFileEligibility(getenv func(string) string) (sharedPool, inbound bool, namedPools []string) {
	cfg := provisionTickConfig(getenv)
	sharedPool, inbound = cfg.SharedInstanceEligibility()
	pools, _ := cfg.ServedPools().Pools()
	namedPools = make([]string, 0, len(pools))
	for _, pool := range pools {
		if pool != "" {
			namedPools = append(namedPools, pool)
		}
	}
	return
}

// edgesFileSecretsFP fingerprints the box's secrets key, read the same way
// the config loops read it (agent.go configSyncLoop). The key itself never
// leaves this function.
func edgesFileSecretsFP(getenv func(string) string) string {
	raw := strings.TrimSpace(getenv("CARLOS_SECRETS_KEY"))
	if raw == "" {
		return ""
	}
	priv, err := appconfig.ParsePrivateKey(raw, "CARLOS_SECRETS_KEY")
	if err != nil {
		log.Printf("agent: CARLOS_SECRETS_KEY does not parse, so no secrets_key_fp is published: %v", err)
		return ""
	}
	return appconfig.KeyFingerprint(priv.PublicKey())
}

// edgesFileLoop publishes this box's edges file every 5 minutes + jitter —
// the same cadence and arming site as registrySnapshotLoop — AND within one
// watch interval of any change to this box's registry (#174).
//
// The change path is what a new host needs. Every other edge learns that this
// box homes a host from this file (internal/edge's homeMap mirror, a 30s
// poll), and until it has, a visitor steered to one of them gets that edge's
// unknown-host answer. On the timer alone that window was the whole 5min +
// jitter cycle plus the poll: a titogo sandbox host served here at +51s was a
// dead end on the uk edge for about a minute more, and could have been for
// six. Watching the registry fingerprint (the same 2s poll edge.Watch
// reloads on) closes the writer's half to seconds; what is left is the
// reader's 30s poll.
//
// It stays cheap because edgesFilePass is: local registry reads, and a
// bucket write only when the file's body (Generation aside) changed. A
// deploy or a health flip moves the fingerprint without moving the hosts,
// so it costs a pass and no write.
//
// The trigger covers what a new host needs, not every input to the file.
// Fingerprint hashes a route's row and status (so a route turning ready
// moves it), aliases' names and wildcard_domains; it does not hash a route's
// platform, provisioned or kind columns, nor an alias's dns_status. A change
// to only those still waits for the timer, and so does a newly attached
// custom domain: its pass runs at once but withholds it until the DNS sweep
// stamps it "pointing".
//
// The timer is kept for what the fingerprint deliberately does not see:
// route_aliases' dns_status (a cadence-stamped column Fingerprint excludes)
// decides which aliases are published, and a failed write must be retried
// even if nothing else changes.
//
// Platform-box job, retentionLoop's rules: skipped on fleet boxes, disabled
// with a log line when there is no deployment bucket. Single-box deployments:
// the file is published and nothing reads it yet.
//
// lifetimes is the box's lifetimes switch, runAgent's boxJudge != nil: the
// writer publishes the lifetime pair exactly when the box judges lifetimes.
//
// With CARLOS_ASSET_CACHE=1 the agent hands it the box's asset policy
// (assets; nil on an unarmed box), and the file carries each catching host's
// assets block (edge asset cache design §4.1). Two more things then make a
// pass due: a change in any local route's serving build (the policy's
// servingBuild, the activator's ServingGen; a generation switch changes no
// registry row), and an assets rewrite coming due (assetPolicy.rewriteDue: a
// published at would advance by 20 minutes or more, or the authority clocks
// first became known). The policy is the edge's too: its settled snapshots,
// stored by this loop's passes, are what the box's own catch answers from.
func edgesFileLoop(reg *registry.Registry, lifetimes bool, assets *assetPolicy, acmeDir string) {
	ctx := context.Background()
	if shouldSkipPublisherElection(os.Getenv) {
		log.Printf("agent: edges file loop is a platform-box job — skipped on a fleet box")
		return
	}
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: edges file loop disabled: %v", err)
		return
	}
	box := metricsBoxLabel(os.Getenv, readMachineID())
	// Region resolved once here at arm — the domains loop's read-once
	// precedent (domainsLoop reads its env once before the loop and threads
	// the result through every tick via cfg, never re-reading or re-probing
	// per pass). readPlacementRegion is the one IMDS call.
	ident := edgesFileIdent(os.Getenv, box, readPlacementRegion(), acmeDir)
	// Admission supplies one snapshot source to the existing publisher.
	if p := armedBoxRolePublisher.Load(); p != nil {
		ident.RoleSource = p.Source
		ident.RolePublishRequired = p.Source != nil
	}
	// The total is read once at arm; the disk half is not needed.
	ident.BoxMemTotalMiB, _ = capacityMiB(readMemBytes, func() (uint64, uint64, error) { return 0, 0, errors.ErrUnsupported })
	// The flag-derived capabilities; demo-moved-v1 joins them after its
	// watch and reader arm. offline-move-2 joins them on each pass
	// once the moves worker is armed and capable, and db-read-1 joins them
	// on each pass while the armed db-reads loop's last readiness probe
	// passed (db region forward spec §7.1). The db-reads agent's draining
	// check reads the draining flag this file publishes, stored on each
	// pass, so the box and the console's evidence rule read one value.
	baseCaps := ident.Capabilities
	dataDir := provisionTickConfig(os.Getenv).DataDir
	optDir := release.OptDir()
	// The local floor files this file publishes are refreshed hourly by
	// their own loop, on this loop's store handle (moves spec §11).
	go movesFloorLoop(ctx, store, dataDir)
	// Region HA publishes the box's own addresses, read afresh before every
	// publication (region HA spec 2 §6); off, the file is exactly what it
	// always was.
	var addrs AddressSource
	if regionHAEnabled(os.Getenv) {
		addrs = boxAddressSource(os.Getenv)
	}
	// The asset cache's publication (design §4.1): nil, and so nothing at
	// all, unless the box is armed. The agent built the policy and hands the
	// same one to the edge (drift D12); its manifests are read from this
	// loop's store handle, the deployment bucket, bound here before the
	// first pass.
	assets.bindManifests(newAssetManifestCache(store))
	if assets != nil {
		log.Printf("agent: edges file publishes asset-cache blocks once the asset store is open (CARLOS_ASSET_CACHE=1)")
	}
	log.Printf("agent: edges file loop armed (5min + jitter, and %s after a registry change, %s)", edgesFileWatchInterval, edgesFileKey(box))
	last := seedEdgesFileGate(ctx, store, box)
	sched := newEdgesFileSchedule(time.Now(), func() time.Duration {
		return 5*time.Minute + rand.N(time.Minute)
	})
	state := &edgesLoopState{sched: sched}
	tick := time.NewTicker(edgesFileWatchInterval)
	defer tick.Stop()
	fpErrs, passErrs := 0, 0
	// The EIP cannot change under a running box, so it is read once here and
	// re-read only on the timer's passes, never on every change pass: off
	// EC2 each read can block for the probe's whole timeout.
	eip := readPublicIP()
	for now := range tick.C {
		select {
		case <-edgesStampNudge:
			state.stampsChanged()
		default:
		}
		armedFixedAdmission.Load().tick(context.Background())
		fp, err := reg.Fingerprint()
		if err != nil {
			// Not fatal: the timer still publishes. Counted and throttled the
			// way edge.Watch counts its own poll errors.
			fpErrs++
			if fpErrs == 1 || fpErrs%300 == 0 {
				log.Printf("agent: edges file registry poll error (#%d): %v", fpErrs, err)
			}
		} else {
			fpErrs = 0
		}
		// The policy as the writer sees it this tick: nil until the ready
		// hook has opened the store (assetPolicy.active). Opening it changes
		// the key and makes a rewrite due, so the first blocks follow at once.
		pub := assets.active()
		key := fp
		if pub != nil && err == nil {
			key = edgesChangeKey(key, pub.servingDigest())
		}
		roleIdent := snapshotBoxRole(ident)
		// A wanted drain state not yet published is a pass on this tick
		// (region HA §25.4), with the schedule's retry backoff.
		// The start fence is re-read first: a fenced member publishes
		// draining (hadrainstate.go), and a fence change is a reason to write.
		boxDrain.refreshFence()
		drainDue := boxDrain.needsPublish()
		if !state.dueWithRole(now, key, err == nil, pub.rewriteDue() || drainDue, roleIdent) {
			continue
		}
		if state.timed() {
			eip = readPublicIP()
		}
		ident.Capabilities = withDemoMovedCapability(withDBReadCapability(withOfflineCapability(baseCaps, armedOfflineCapable()), dbReadsCapable()), os.Getenv)
		ident.Draining, ident.HADrained, ident.HADrain = boxDrain.want()
		ident.DrainSource, ident.DrainPublishRequired = boxDrain, drainDue
		dbReadsDraining.Store(ident.Draining)
		ident.Headroom = headroomFor(headroomCapabilities(ident.Capabilities), dataDir, reg)
		ident = withMovesFields(ident, dataDir, optDir)
		ident = withSeedsFields(ident, dataDir, optDir)
		passIdent := ident
		passIdent.BoxRole, passIdent.Admitted, passIdent.Drained = roleIdent.BoxRole, roleIdent.Admitted, roleIdent.Drained
		err = edgesFileWriteClaims(ctx, store, reg, passIdent, eip, &last, state.timed(), addrs, lifetimes, pub, instancectl.LocalAddresses)
		if err != nil {
			// Throttled: a bucket that refuses every write (an IAM Deny, an
			// outage) is retried on a backoff, and each retry must not be a
			// journal line.
			passErrs++
			if passErrs == 1 || passErrs%30 == 0 {
				log.Printf("agent: edges file pass failed (#%d): %v", passErrs, err)
			}
		} else {
			passErrs = 0
		}
		if err == nil {
			ident.RolePublishRequired = false
		}
		state.donePublication(now, err)
	}
}

// edgesFileWatchInterval is how often edgesFileLoop polls the registry
// fingerprint: edge.Watch's own 2s, so this file follows a route change on
// the same beat the local edge starts serving it.
const edgesFileWatchInterval = 2 * time.Second

// edgesFileSchedule decides, tick by tick, whether edgesFileLoop runs a
// pass. Pulled out of the loop so the decision is testable without a
// bucket, a registry or a clock.
//
// A pass is due when the timer is up, or when the fingerprint moved since
// the last SUCCESSFUL pass. The first fingerprint seen only baselines: the
// first timed pass stays a minute after arm, as it always was, rather than
// publishing in the loop's first two seconds.
//
// The baseline advances only when a pass succeeds, so a change whose pass
// failed is retried rather than lost until the timer — the rule edge.Watch
// keeps for a failed Reload. Unlike a Reload, a pass is a bucket write, so
// the retries back off: 2s doubling to the timer's own cadence, reset by the
// next success. A bucket that refuses every write is therefore asked about
// as often as it was before the change trigger existed, not every tick.
type edgesFileSchedule struct {
	next     time.Time            // when the timer is next due
	jitter   func() time.Duration // the cadence after each timed pass
	seen     string               // the fingerprint on the tick being decided
	baseline string               // the fingerprint the last good pass covered
	armed    bool                 // a baseline exists
	timed    bool                 // the pass being run is the timer's
	retryAt  time.Time            // no change pass before this, after a failure
	backoff  time.Duration        // the wait after the next failure
}

// Bounds on the change-pass retry backoff.
const (
	edgesFileRetryMin = 2 * time.Second
	edgesFileRetryMax = 5 * time.Minute
)

func newEdgesFileSchedule(now time.Time, jitter func() time.Duration) *edgesFileSchedule {
	return &edgesFileSchedule{next: now.Add(time.Minute), jitter: jitter}
}

// due reports whether to run a pass on this tick. fpOK=false means the
// fingerprint could not be read, which never triggers a change pass.
func (s *edgesFileSchedule) due(now time.Time, fp string, fpOK bool) bool {
	s.timed = !now.Before(s.next)
	s.seen = ""
	if fpOK {
		s.seen = fp
		if !s.armed {
			s.baseline, s.armed = fp, true
		}
	}
	changed := fpOK && fp != s.baseline && !now.Before(s.retryAt)
	return s.timed || changed
}

// done records the outcome of the pass due just asked for.
func (s *edgesFileSchedule) done(now time.Time, ok bool) {
	if s.timed {
		// The timer moves on whatever happened: a failed timed pass is
		// retried by the next timed one, exactly as before this schedule.
		s.next = now.Add(s.jitter())
	}
	if ok {
		if s.seen != "" {
			s.baseline = s.seen
		}
		s.retryAt, s.backoff = time.Time{}, 0
		return
	}
	if s.backoff == 0 {
		s.backoff = edgesFileRetryMin
	}
	s.retryAt = now.Add(s.backoff)
	s.backoff = min(2*s.backoff, edgesFileRetryMax)
}

// aliasClaimCache is the claim fold both alias legs share (the fast-converge
// leg in fullPass and the five-minute instances pass). Process-lifetime and
// package-level for the same reason withheldAliasSaid above is: there is one
// agent per process, and both legs are asking about the same deployment's
// claims, so two caches would double the cold reads and halve the hit rate
// for nothing.
//
// The fast leg is why this exists at all. It runs on every serial bump — a
// seconds cadence — and ListClaims is one List plus a GET per claim in the
// WHOLE deployment. At the hundreds of custom domains titogo is heading for,
// that is a steady drip of bucket reads on every box, sitting ahead of the
// adopt leg inside a two-second convergence promise. See domains.ClaimCache.
var aliasClaimCache domains.ClaimCache

func edgesFileServedPools(cfg provision.ReconcileConfig) edgesfile.PoolEvidence {
	return cfg.ServedPools()
}
