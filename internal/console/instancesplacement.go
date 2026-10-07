package console

import (
	"context"
	"encoding/json"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// edgesFilePrefix is where every box publishes what it serves — one object
// per box, control/edges/<box>.json, written by internal/host's edges-file
// pass and read by every edge's home map. This is the third reader of that
// prefix (internal/edge, internal/steering) and, like them, declares its own
// view of the wire shape rather than sharing a type: the writer's schema
// grows additively and each reader names only the fields it needs.
const edgesFilePrefix = "control/edges/"

// servedBy is one box that serves a host, as the instances API reports it
// (issue #337). Region is the box's AWS region as the edges file carries it
// (e.g. "eu-west-1") — the vocabulary a consumer fleet surface already shows
// from its own IMDS read — and omitted when the file predates the field.
type servedBy struct {
	Box    string `json:"box"`
	Region string `json:"region,omitempty"`
}

// edgesFilePlacementView is the reader's half of the edges-file schema this
// join needs: version, box, region, and the host set. Roles are not
// consulted — a host a box names under ANY role is served there in some
// capacity, and "where is this instance" is the question, not "who is its
// write home" (that is the home map's question, internal/edge).
type edgesFilePlacementView struct {
	V         int    `json:"v"`
	Box       string `json:"box"`
	EIP       string `json:"eip"`
	Region    string `json:"region"`
	Placement string `json:"placement"`
	// DataBucket is the box's CARLOS_HIBERNATE_BUCKET, verbatim
	// (internal/host/edgesfile.go writes it from that env and omits the key
	// entirely when it is unset). It carries the move lane's actual
	// coordinates, and doubles as positive hosting evidence from a writer
	// too old to publish HibernationConfigured.
	DataBucket string `json:"data_bucket"`
	// HibernationConfigured is the box's own answer to "is my hibernation
	// activator wired" (internal/host/edgesfile.go). A POINTER because
	// absent and false are different facts and the difference is the whole
	// point: absent is a writer that predates the field, whose capability is
	// UNKNOWN, while false is a box that published the field and said no.
	// Reading absence as no is what made an earlier version withdraw healthy
	// regions mid-roll — see placements.
	HibernationConfigured *bool `json:"hibernation_configured"`
	// ServesSharedPool and AcceptsInbound: POINTERS, absent = a writer
	// predating them (unknown). SecretsKeyFP: absent = no key, or a writer
	// predating it; AcceptsInbound's presence tells the two apart
	// (nearest-region spec §6.1, R9).
	ServesSharedPool *bool  `json:"serves_shared_pool"`
	AcceptsInbound   *bool  `json:"accepts_inbound"`
	SecretsKeyFP     string `json:"secrets_key_fp"`
	// Box evidence (region HA spec 1 §5.1). All absent on a writer that
	// predates it: BoxID "", Capabilities nil, Draining false, Headroom nil.
	BoxID        string   `json:"box_id"`
	Capabilities []string `json:"capabilities"`
	Draining     bool     `json:"draining"`
	Headroom     *struct {
		MemFreeMiB  int64 `json:"mem_free_mib"`
		DiskFreeMiB int64 `json:"disk_free_mib"`
		Awake       int   `json:"awake"`
	} `json:"headroom"`
	Hosts map[string]json.RawMessage `json:"hosts"`
	// The moves protocol (moves spec §11), read only by the Phase 1 move
	// door's floor check (selectMoveBoxes); Task 13 adds the writer's side.
	// MovesProtocol is the protocol the box speaks (absent: 0).
	// MovesFloorMinRelease is the published floor's min_release the box
	// has armed locally. PrevRelease is its carlos.prev's release, "none"
	// when it keeps none, and PrevAllowedFor the floor's min_release that
	// carlos.prev was judged at or above.
	MovesProtocol        int    `json:"moves_protocol"`
	MovesFloorMinRelease string `json:"moves_floor_min_release"`
	PrevRelease          string `json:"prev_release"`
	PrevAllowedFor       string `json:"prev_allowed_for"`
	// Fresh is not on the wire: readLiveEdgesSnapshot sets it when the
	// box's own status snapshot is still fresh (status.BoxStale). An edges
	// file is not liveness, see readLiveEdgesSnapshot.
	Fresh bool `json:"-"`
}

// livenessSaid throttles readLiveEdgesSnapshot's two diagnostics to once
// per process, the way noPointSaid does for a code with no point.
var livenessSaid sync.Map

// readLiveEdgesSnapshot is readEdgesSnapshot joined with box liveness, for
// AUTOMATIC eligibility (regionCandidates). An edges file is not evidence
// that its box is alive: nothing deletes a retired box's file, and the
// file's own Generation moves only when the file is rewritten, so a
// healthy box's is arbitrarily old (internal/edgesfile.EdgeIPs's doc
// comment has the whole argument). The status snapshot is written every
// tick, so status.BoxStale is a real liveness signal, and this is the same
// join EdgeIPs makes, over the same period.
//
// A box with no fresh snapshot, and every box when the snapshots cannot be
// loaded, is simply not Fresh. The fold then counts it for nothing, so a
// deployment whose status store is split from its deployment bucket
// (CARLOS_STATUS_BUCKET, which the console does not read) degrades to
// home-only guesses. That is safe but invisible, so both cases are said
// once: the load failure, and files found with no snapshot matching any.
// The explicit door's placements stay on the generous file-only read; a
// person asked for that region and can see it refused later.
func readLiveEdgesSnapshot(ctx context.Context, s release.Store, now time.Time) (edgesSnapshot, error) {
	snap, err := readEdgesSnapshot(ctx, s)
	if err != nil {
		return snap, err
	}
	if len(snap.Files) == 0 {
		snap.BoxesComplete = true // nothing to be incomplete about
		return snap, nil
	}
	// Completeness is carried separately from staleness: LoadBoxesComplete
	// returns what LoadBoxes would, plus whether every listed snapshot was
	// actually read. A skipped read leaves that box's liveness UNKNOWN,
	// and unknown is never "stale".
	boxes, boxesComplete, err := status.LoadBoxesComplete(ctx, s)
	if err != nil {
		if _, said := livenessSaid.LoadOrStore("load", true); !said {
			log.Printf("console: could not load box snapshots (%v), so no box outside the home counts for automatic region placement until they load", err)
		}
		return snap, nil
	}
	snap.BoxesComplete = boxesComplete
	// known is every box with a status object at all; live is the fresh
	// subset. The join key is the status snapshot's Label against the edges
	// file's own box field, the pair edgesfile.EdgeIPs joins on; the object
	// key names play no part.
	known, live := map[string]bool{}, map[string]bool{}
	for _, b := range boxes {
		known[b.Label] = true
		if !status.BoxStale(b, now, status.SnapshotPeriod) {
			live[b.Label] = true
		}
	}
	published := make(map[string]bool, len(snap.Files))
	joined := 0
	for i := range snap.Files {
		published[snap.Files[i].Box] = true
		snap.Files[i].Fresh = live[snap.Files[i].Box]
		if snap.Files[i].Fresh {
			joined++
		}
		// Ruling (B) reversed, re-review r2, on production evidence: every
		// box writes both objects and a retired box leaves both behind, so
		// an ABSENT snapshot is unknown liveness (incomplete evidence,
		// whole-request) and a STALE one is the retired box (not fresh,
		// counts for neither side, evidence complete).
		if !known[snap.Files[i].Box] {
			snap.BoxesComplete = false
			if _, said := livenessSaid.LoadOrStore("nostatus", true); !said {
				log.Printf("console: box %q has an edges file under %s but no status snapshot at all, so no region outside the home is automatically eligible until it reports; said once", snap.Files[i].Box, edgesFilePrefix)
			}
		}
	}
	// Ruling (A), re-review r2: a FRESH snapshot whose box has no edges
	// file is incomplete evidence, whole-request, like a failed read.
	// Reconcile admits a box without its edges file (its publication may
	// simply have failed), so a live box the fold cannot see could still
	// take the record. A stale snapshot with no file is a retired box and
	// is ignored.
	for label := range live {
		if !published[label] {
			snap.BoxesComplete = false
			if _, said := livenessSaid.LoadOrStore("unmatched", true); !said {
				log.Printf("console: box %q has a fresh status snapshot but no edges file under %s, so no region outside the home is automatically eligible until it publishes one; said once", label, edgesFilePrefix)
			}
		}
	}
	if joined == 0 {
		if _, said := livenessSaid.LoadOrStore("none", true); !said {
			log.Printf("console: %d edges file(s) under %s but no fresh box snapshot matched any of them, so automatic region placement sees the home alone (are edges and status in different buckets? see CARLOS_STATUS_BUCKET/CARLOS_STATUS_PREFIX)", len(snap.Files), edgesFilePrefix)
		}
	}
	return snap, nil
}

// loadEdgesJoin folds every readable edges file into host → the boxes that
// serve it, box-sorted so two consoles answer identically. Best-effort in
// the same spirit as loadBoxJoin: a failed list, an unreadable object, a
// parse failure or an unversioned file each cost only the answer that object
// would have contributed — the instances themselves are the record store's
// story and must never fail to list because a placement hint is missing.
// Keys that are not <box>.json directly under the prefix are not read at
// all, the same shape filter the other readers apply.
func loadEdgesJoin(ctx context.Context, s release.Store) map[string][]servedBy {
	out := map[string][]servedBy{}
	for _, f := range readEdgesFiles(ctx, s) {
		for host := range f.Hosts {
			out[host] = append(out[host], servedBy{Box: f.Box, Region: f.Region})
		}
	}
	for host := range out {
		sort.Slice(out[host], func(i, j int) bool { return out[host][i].Box < out[host][j].Box })
	}
	return out
}

// readEdgesFiles is the shared best-effort read under both consumers:
// list, shape-filter, parse, skip anything unreadable or unversioned. A
// failed list is an empty answer, logged — the callers each degrade to
// their pre-#337/#329 behaviour rather than failing the request. It is
// readEdgesSnapshot with the listing error folded into that empty answer.
func readEdgesFiles(ctx context.Context, s release.Store) []edgesFilePlacementView {
	if s == nil {
		return nil
	}
	snap, err := readEdgesSnapshot(ctx, s)
	if err != nil {
		log.Printf("console: api instances: could not list %s for the placement join: %v", edgesFilePrefix, err)
		return nil
	}
	return snap.Files
}

// edgesSnapshot is one read of control/edges/. Complete is false when any
// listed file could not be read or parsed: positive facts about the boxes
// that WERE read still hold, but nothing may be concluded about "every
// box" (R9's NoKeyProven, codex plan-R2 1).
type edgesSnapshot struct {
	Files    []edgesFilePlacementView
	Complete bool
	// BoxesComplete: every listed status snapshot was read, and every box
	// on either side has its counterpart, so each file's Fresh is a KNOWN
	// answer. Set only by readLiveEdgesSnapshot; a plain readEdgesSnapshot
	// carries no liveness evidence at all. Unknown liveness is not stale
	// (re-review r1 hole 2, r2 rulings (A) and (B) reversed): a snapshot
	// that could not be read, a fresh snapshot with no edges file, or an
	// edges file with no snapshot at all each make the evidence incomplete.
	BoxesComplete bool
}

// complete is the evidence bar for AUTOMATIC non-home eligibility: every
// listed edges file read and parsed, and every listed status snapshot
// read. Short of it a failing sibling may simply be missing from the fold,
// so nothing non-home is eligible for the request (ruling, re-review r1).
func (s edgesSnapshot) complete() bool { return s.Complete && s.BoxesComplete }

// readEdgesSnapshot REPORTS a failed listing instead of answering empty:
// the door must tell "could not read" (503, C28) from "no box publishes
// this code" (codex R2-2). A single unreadable or malformed file is
// skipped, as before, and marks the snapshot incomplete.
func readEdgesSnapshot(ctx context.Context, s release.Store) (edgesSnapshot, error) {
	keys, err := s.List(ctx, edgesFilePrefix)
	if err != nil {
		return edgesSnapshot{}, err
	}
	snap := edgesSnapshot{Complete: true}
	for _, key := range keys {
		name, ok := strings.CutPrefix(key, edgesFilePrefix)
		if !ok || !strings.HasSuffix(name, ".json") || strings.Contains(name, "/") {
			continue
		}
		body, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("console: api instances: could not read %s for the placement join: %v", key, err)
			snap.Complete = false
			continue
		}
		var f edgesFilePlacementView
		if err := json.Unmarshal(body, &f); err != nil || f.V < 1 || f.Box == "" {
			log.Printf("console: api instances: skipping %s in the placement join: not a versioned edges file", key)
			snap.Complete = false
			continue
		}
		snap.Files = append(snap.Files, f)
	}
	return snap, nil
}

// placementCapability is what one placement code's boxes can do, folded
// across every box publishing that code. Three separate facts, because the
// three doors that consult them are asking three different questions, and
// conflating those is how a static site came to be refused for want of an
// activator it never needed.
type placementCapability struct {
	// Reachable: some box publishing this code has a dial address. A box
	// nothing can reach is not a landing target for anything.
	Reachable bool
	// Hosting: some reachable box publishing this code has its hibernation
	// activator configured. Only a SOCKET-BACKED INSTANCE needs this — a
	// static route is served from bucket bytes by every edge, and an
	// addr-backed service proxies to a process the platform never spawns.
	Hosting bool
	// Staging: some reachable box publishing this code publishes actual
	// data-bucket COORDINATES, which is the move door's requirement and is
	// strictly stronger than Hosting. internal/host's moveTargets drops any
	// target whose file carries no data_bucket, and runMoveRound then
	// reports "target region %s publishes no data bucket yet — waiting" for
	// as long as the record lives. A door admitting such a move promises
	// something the worker refuses forever.
	Staging bool
}

// placements folds the fleet's edges files into each published placement
// code's capability (issue #329, discussion #110). The second return reports
// whether ANY file carried a placement code at all: false means the fleet
// predates the field (or the read failed) and the create gate stays DORMANT,
// accepting what it always accepted, so rolling boxes and console in either
// order is safe.
//
// The hosting question is answered PER BOX, from that box's own
// hibernation_configured field, and is never inferred across boxes. That
// distinction is what discussion #110's review paid for. An earlier version
// keyed hosting on data_bucket alone — and because an absent data_bucket is
// exactly what an OLD WRITER and a bucket-less new box both produce, it had
// to decide when silence meant "no". It decided by asking whether any OTHER
// box had spoken, so the first box in a fleet to adopt a bucket-publishing
// build withdrew every region that had not yet rolled, all of them healthy:
// minutes for an uninterrupted fleet-wide roll, hours at one box an hour,
// unbounded if a roll stalled. One writer's upgrade cannot establish another
// writer's capabilities.
//
// So each file answers only for itself, and UNKNOWN is not NO:
//
//	hibernation_configured present → that box's own answer, believed
//	absent                         → a writer predating the field: unknown,
//	                                 and it keeps the eligibility it had
//	                                 before the field existed
//
// That last line is what makes a box roll safe in either direction, and it
// is deliberately generous. A genuinely unconfigured box on an old build
// stays eligible until it rolls and says so, so a create into it can still
// strand — but that is the bug we already had, whereas refusing creates into
// regions that host perfectly well would be a new one, caused BY the fix.
//
// None of these three is a promise that a wake will SUCCEED. A box whose IAM
// role cannot reach the bucket it names, or whose CARLOS_HIBERNATE_REGION is
// wrong, publishes hibernation_configured true and fails every lease. This
// is configuration, which is all an edges file can honestly carry.
func placements(ctx context.Context, s release.Store) (caps map[string]placementCapability, published bool) {
	caps = map[string]placementCapability{}
	for _, f := range readEdgesFiles(ctx, s) {
		if f.Placement == "" {
			continue
		}
		published = true
		c := caps[f.Placement]
		// Every capability below is gated on reachability: a box with no
		// dial address contributes nothing, however well configured it is.
		// The code is still RECORDED, so an unreachable region reads as
		// known-and-unarmed rather than as absent.
		if f.EIP == "" {
			caps[f.Placement] = c
			continue
		}
		// Unknown is not no. An absent hibernation_configured with no
		// data_bucket is a writer that predates the field, and it keeps the
		// eligibility it had before the field existed.
		hosting := true
		if f.HibernationConfigured != nil {
			hosting = *f.HibernationConfigured
		}
		c.Reachable = true
		c.Hosting = c.Hosting || hosting
		c.Staging = c.Staging || f.DataBucket != ""
		caps[f.Placement] = c
	}
	return caps, published
}

// armedPlacements is the picker answer in the shape its callers have always
// taken: code -> "can take an instance right now", which is Reachable AND
// Hosting.
func armedPlacements(ctx context.Context, s release.Store) (set map[string]bool, published bool) {
	caps, published := placements(ctx, s)
	return hostingSet(caps), published
}

// hostingSet and reachableSet project a capability map onto the one axis a
// particular refusal is about, so the list a caller is handed names regions
// that would actually satisfy the bar they just failed.
func hostingSet(caps map[string]placementCapability) map[string]bool {
	set := make(map[string]bool, len(caps))
	for code, c := range caps {
		set[code] = c.Reachable && c.Hosting
	}
	return set
}

func reachableSet(caps map[string]placementCapability) map[string]bool {
	set := make(map[string]bool, len(caps))
	for code, c := range caps {
		set[code] = c.Reachable
	}
	return set
}
