package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/version"
)

// Managed fleets 1b (spec "1b addendum", rules 1, 7, 8, 10, 11): on a fleet
// with two or more boxes the console names, at create, the box that runs a
// new instance (provision.Record.FleetBox). Only behind the activation gate
// (labelActive): until every box of the deployment and the console run a
// release that honours the label, and while the fleet holds sidecars or a
// record the platform cannot move, the fleet stays unlabelled, as on main.
//
// The view a decision reads is loadFleetView's: the fleet's registry boxes
// joined with their heartbeats, the deployment's complete heartbeat listing
// for the gate, and the fleet's record inventory, cached per fleet so a
// second read re-reads only the records whose ETag moved (Global
// Constraints, request budget). The relabel worker (Task 6) reads the same
// view, the same chooser and the same lock.

// fleetView is one fleet as a labelling decision reads it.
//
// Active: the fleet has two or more active boxes (gate a) and every read
// the view is built from was complete. HasSidecars: some sidecar record is
// placed on the fleet (gate b). DeploymentCurrent: every heartbeat of the
// deployment, platform and fleet, and the console itself report a release
// at or above release.FleetBoxLabelFloor, from a complete listing, and
// every active box of the fleet has a heartbeat (gates c and d). Unmovable: some record on the fleet fails movable (rule 11).
// Load counts assigned copies, or one for a legacy box label. Static
// records count toward neither (fleetLabelsRecord). Records is the
// inventory the view was built from (every record placed on the fleet,
// static ones included), read only when the fleet has two or more active
// boxes; the relabel worker and the drain act on it. Complete: every read
// above was whole; on a one-box view it is set only when the caller asked
// for the whole view, as the relabel worker does for a fleet whose other
// box was detached after being named on a record (relabelView).
// HeartbeatsWhole: the fleet's heartbeat listing was read and complete (on
// a one-box view, only when it is read at all), so a box absent from it or
// silent in it has not reported (managed fleets 2c-lite Task 7).
type fleetView struct {
	Boxes                                  []fleetBoxView
	Active, HasSidecars, DeploymentCurrent bool
	Unmovable                              bool
	Load                                   map[string]int
	Records                                []provision.Record
	Complete                               bool
	HeartbeatsWhole                        bool
	ReplicaApps                            map[AppRef]bool
	ReplicaDirty                           map[AppRef]bool
	RecordETags                            map[string]string
	ReplicaManifests                       map[string]*release.Manifest
	ReplicaCounts                          map[AppRef]int
	ReplicaSizes                           map[string]string
	// DestRefused is the boxes appDestinationRefusal refuses for the one
	// app being placed (#892 S2 P7: replica placement and the copies door
	// set it on their own copy of the view); nil refuses none.
	DestRefused map[string]bool
	// Maintenance is the fleet's box in maintenance (#1900), nil when none.
	// reconcileReplicaFleet reads it from the store itself; CopyHealthy is
	// what it read from the hub for the records with a copy on that box:
	// record key, box, whether that copy serves (maintenanceCopyHealth).
	Maintenance *fleetMaintenance
	CopyHealthy map[string]map[string]bool
	// MaintenanceReleased collects, during one placement pass, the owed
	// records the box in maintenance cannot take back.
	MaintenanceReleased map[string]bool
}

// fleetBoxView is one active box of the fleet (registry status "active"),
// with what its newest heartbeat says. A box with no heartbeat is not
// fresh and has a zero LastSeen and an empty Release (the release that
// heartbeat names). Draining and DrainingSince are the registry's drain
// mark (Task 6), Labelled whether the console ever named the box on a
// record.
type fleetBoxView struct {
	Label                                                                     string
	Fresh, Draining, RootfsReady, AtRootfsFloor, AtLabelFloor, AtReplicaFloor bool
	TotalMiB                                                                  int64
	Labelled                                                                  bool
	LastSeen, DrainingSince                                                   time.Time
	Release                                                                   string
	// RollbackAtReplicaFloor: no automatic rollback can put this box below
	// StatelessReplicasFloor (#511 R16 and its amendment): its heartbeat's
	// prev_release (carlos.prev) is at the floor or "none", or its last
	// system apply has finished (apply_finished), since only an unfinished
	// apply restores carlos.prev. An unknown prev and a missing
	// apply_finished are neither.
	RollbackAtReplicaFloor bool
	// AtFleetSizesFloor and RollbackAtFleetSizesFloor are the same pair at
	// release.FleetSizesFloor (#892 S2 P3), judged exactly as the replica
	// pair: the heartbeat's release at the floor; its prev_release at the
	// floor or "none", or its last apply finished.
	AtFleetSizesFloor, RollbackAtFleetSizesFloor bool
	// AtProcessSizesFloor and RollbackAtProcessSizesFloor are the same pair
	// at release.ProcessSizesFloor (#1743, spec §6.8).
	AtProcessSizesFloor, RollbackAtProcessSizesFloor bool
	// HostClaims and GVisor are the two box modes in which workers do not
	// run, so a process size cannot be honoured (spec §3): the heartbeat's
	// host_claim_enabled, and an effective execution sandbox of gVisor.
	//
	// GVisor false alone does not say the box runs without gVisor. A box
	// at the floor can report metrics with no exec_sandbox (a transport
	// failure to root, a stale build, an older root), and a missing report
	// is unknown (status.ExecSandbox). SandboxKnown is true only when the
	// heartbeat names an effective sandbox this console knows; a box whose
	// sandbox is unknown may not take a process size
	// (processSizeAdmissible).
	HostClaims, GVisor, SandboxKnown bool
	// Hosting is how many instance routes (resident and hibernating, never
	// static) the box's newest heartbeat says it holds (#1900: the box's
	// own word that maintenance has emptied it).
	Hosting int
}

// fleetBoxViewOf is an active registry box before its heartbeat is read.
func fleetBoxViewOf(b registry.FleetBox) fleetBoxView {
	v := fleetBoxView{Label: b.Label, Labelled: b.LabelledAt != 0}
	if b.DrainingSince != 0 {
		v.Draining, v.DrainingSince = true, time.Unix(0, b.DrainingSince)
	}
	return v
}

// joinBeats fills each box's heartbeat facts from hbs, as of now, and
// reports whether some box has no heartbeat at all.
func joinBeats(boxes []fleetBoxView, hbs []status.Box, now time.Time) (unheard bool) {
	beat := make(map[string]status.Box, len(hbs))
	for _, b := range hbs {
		beat[b.Label] = b
	}
	for i := range boxes {
		b, ok := beat[boxes[i].Label]
		if !ok {
			unheard = true
			continue
		}
		boxes[i].Fresh = !status.BoxStale(b, now, status.SnapshotPeriod)
		boxes[i].RootfsReady = boxRootfsReady(b)
		boxes[i].AtRootfsFloor = boxAtRootfsFloor(b)
		boxes[i].AtLabelFloor = boxAtLabelFloor(b)
		boxes[i].LastSeen = b.GeneratedAt
		boxes[i].Hosting = b.Routes.Resident + b.Routes.Hibernating
		if b.Metrics != nil {
			boxes[i].Release = b.Metrics.Release
			if b.Metrics.MemTotalBytes != nil && boxes[i].Fresh {
				boxes[i].TotalMiB = *b.Metrics.MemTotalBytes >> 20
			}
			boxes[i].AtReplicaFloor = atReplicaFloor(b.Metrics.Release)
			boxes[i].RollbackAtReplicaFloor = b.Metrics.PrevRelease == "none" || atReplicaFloor(b.Metrics.PrevRelease) || b.Metrics.ApplyFinished
			boxes[i].AtFleetSizesFloor = atFleetSizesFloor(b.Metrics.Release)
			boxes[i].RollbackAtFleetSizesFloor = fleetSizesRollbackAtFloor(b.Metrics)
			boxes[i].AtProcessSizesFloor = atProcessSizesFloor(b.Metrics.Release)
			boxes[i].RollbackAtProcessSizesFloor = processSizesRollbackAtFloor(b.Metrics)
			boxes[i].HostClaims = b.Metrics.HostClaimEnabled
			boxes[i].SandboxKnown, boxes[i].GVisor = boxSandbox(b.Metrics)
		}
	}
	return unheard
}

// destinationFor is chooseDestination's test of one box: fresh, not
// draining, at the label floor, and, for a rootfs record, rootfs-ready at
// the rootfs floor.
func (b fleetBoxView) destinationFor(rootfs bool) bool {
	if !b.Fresh || b.Draining || !b.AtLabelFloor {
		return false
	}
	return !rootfs || (b.RootfsReady && b.AtRootfsFloor)
}

// labelActive is the activation gate: the console labels this fleet's
// records only when it has two or more active boxes and was read whole, has
// no sidecars, the deployment and the console are at the label floor, and
// every record on it is one the platform can move.
func (v fleetView) labelActive() bool {
	return v.Active && !v.HasSidecars && v.DeploymentCurrent && !v.Unmovable
}

// chooseDestination is rule 1's choice: among the boxes that are fresh, not
// draining, at the label floor and not exclude (and, for a rootfs record,
// rootfs-ready at the rootfs floor), the one holding the fewest records,
// ties broken by label. "" when there is none. It asks nothing of the other
// boxes, so a survivor is chosen whatever state its siblings are in.
func (v fleetView) chooseDestination(rootfs bool, exclude string) string {
	return v.chooseMoveDestination(rootfs, false, exclude, nil)
}

// chooseMoveDestination is chooseDestination for a record a label is acted
// on (the relabel worker and the drain). A record whose verified selected
// release is stateless (movableVerified) also needs a box at the stateless
// runtime floor (release.StatelessRuntimeFloor), above the label floor, as
// one-copy placement asks (replicaCandidates): a box below it cannot run
// the release (M1 review Astra P1-1). refused is the boxes the record's
// app may not be put on (appDestinationsRefused, #892 S2 P7), skipped like
// any other unfit box; nil refuses none.
func (v fleetView) chooseMoveDestination(rootfs, stateless bool, exclude string, refused map[string]bool) string {
	best, bestLoad := "", 0
	for _, b := range v.Boxes {
		if b.Label == exclude || refused[b.Label] || !b.destinationFor(rootfs) || (stateless && !atStatelessRuntimeFloor(b.Release)) {
			continue
		}
		load := v.Load[b.Label]
		if best == "" || load < bestLoad || (load == bestLoad && b.Label < best) {
			best, bestLoad = b.Label, load
		}
	}
	return best
}

// fleetLabelsRecord reports whether labelling is about rec at all: every
// record but a static one. A static record has no process; every box of
// the fleet mints and serves it from the bucket, as on main, so it is never
// labelled, holds no load and never closes the gate (controller ruling,
// Task 2 review round 1). movable is asked only of the records this admits.
func fleetLabelsRecord(rec provision.Record) bool {
	return rec.KindOrDefault() != "static"
}

// movable reports whether rec is a process the platform runs and can stop
// on one box and start on another by relabelling: no upstream address the
// platform does not manage (Addr, Addrs), and either a rootfs runtime or a
// hibernation that is not switched off. An HA record is never movable: HA
// hosts are outside 1b's move machinery (controller ruling 3, Task 6), so a
// fleet holding one is never labelled and a drain refuses it. A unit-backed
// record is never movable either, whatever its hibernation, manifest or
// assignment: its system unit belongs to the machine it runs on (M2 review
// P1). An always-on binary additionally needs the caller's verified
// selected stateless manifest.
func movable(rec provision.Record, verified ...*release.Manifest) bool {
	if neverMovable(rec) {
		return false
	}
	if rec.Runtime == "" && rec.Hibernate != nil && !*rec.Hibernate && len(verified) == 1 {
		_, err := provision.WithReplicaAssignmentManifest(context.Background(), rec, verified[0])
		return err == nil
	}
	return rec.Runtime == provision.RuntimeRootfsV1 || rec.Hibernate == nil || *rec.Hibernate
}

// neverMovable is movable's refusal that no manifest changes: a demo, an
// address the platform does not manage, an HA record or a system unit.
func neverMovable(rec provision.Record) bool {
	return rec.Demo != nil || rec.Addr != "" || len(rec.Addrs) > 0 || rec.HA || rec.Unit != ""
}

// movableVerified is movable for a record a label is acted on (R3, #1008
// option B): an always-on binary (no runtime, hibernation switched off) is
// judged with its verified selected manifest (replicaSelected), so a
// labelled one-copy stateless record moves like any other. Every other
// record is movable(rec). A manifest that cannot be read or verified is
// (false, false, err): the caller logs it and leaves the record where it
// is. stateless reports that the verified selected manifest declares a
// stateless release, so its destination must be at the stateless runtime
// floor (chooseMoveDestination).
func (s *Server) movableVerified(ctx context.Context, rec provision.Record) (ok, stateless bool, err error) {
	if neverMovable(rec) {
		// No manifest can make it movable, so none is read: an unreadable
		// one would answer an error for a record that is refused anyway.
		return false, false, nil
	}
	if rec.Runtime == "" && rec.Hibernate != nil && !*rec.Hibernate {
		m, err := s.replicaSelected(ctx, rec)
		if err != nil {
			return false, false, err
		}
		return movable(rec, m), m != nil && m.Stateless, nil
	}
	return movable(rec), false, nil
}

// atLabelFloor reports whether a platform release parses at or above
// release.FleetBoxLabelFloor. Missing or unparseable is false.
func atLabelFloor(rel string) bool {
	v, ok := release.ParseReleaseVersion(rel)
	floor, _ := release.ParseReleaseVersion(release.FleetBoxLabelFloor)
	return ok && v.Compare(floor) >= 0
}

// boxAtLabelFloor is atLabelFloor of the release a heartbeat names.
func boxAtLabelFloor(b status.Box) bool {
	return b.Metrics != nil && atLabelFloor(b.Metrics.Release)
}

// consoleAtLabelFloor is gate d: this console's own release.
func (s *Server) consoleAtLabelFloor() bool {
	build := s.consoleBuild
	if build == "" {
		build = version.Build
	}
	return atLabelFloor(build)
}

// lockFleet takes fleet's mutex: a create holds it from loadFleetView
// through its record write, so two creates never choose from the same
// counts, and the relabel worker holds it across a fleet's pass.
func (s *Server) lockFleet(fleet string) (unlock func()) {
	m, _ := s.fleetLocks.LoadOrStore(fleet, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// msgSidecarNeedsSingleBoxFleet is the sidecar create door's refusal on a
// fleet with two or more active boxes (rule 10).
func msgSidecarNeedsSingleBoxFleet(fleet string) string {
	return fmt.Sprintf("sidecars run only on a fleet with one box for now. fleet %s has more than one", fleet)
}

// loadDeploymentBoxesComplete reads every heartbeat of the deployment: the
// platform's (status/boxes/, every region and pool) and each fleet's
// (fleets/<name>/status/boxes/), through loadBoxes, so a request reads each
// prefix once. complete is the AND of every prefix's own flag: a heartbeat
// skipped as unreadable, oversize or corrupt, a capped listing, a fleet
// prefix that would not list, or a fleet set that could not be read makes it
// false. err is the platform listing's. Unlike systemBoxes, which drops the
// per-prefix flag, nothing partial reads as whole here.
func (s *Server) loadDeploymentBoxesComplete(ctx context.Context) (boxes []status.Box, complete bool, err error) {
	if s.cfg.Releases == nil {
		return nil, false, errors.New("no release store configured")
	}
	_, fleets, fleetsErr := s.systemFleets()
	prefixes := []string{""}
	for _, f := range fleets {
		prefixes = append(prefixes, "fleets/"+f.Name+"/")
	}
	type read struct {
		boxes    []status.Box
		complete bool
		err      error
	}
	reads := make([]read, len(prefixes))
	forEachLimit(len(prefixes), readConcurrency, func(i int) {
		b, c, err := s.loadBoxes(ctx, s.cfg.Releases, prefixes[i])
		reads[i] = read{b, c, err}
	})
	if reads[0].err != nil {
		return nil, false, reads[0].err
	}
	complete = fleetsErr == nil
	if fleetsErr != nil {
		log.Printf("console: deployment boxes: list fleets: %v", fleetsErr)
	}
	for i, r := range reads {
		if r.err != nil {
			log.Printf("console: deployment boxes: %sstatus/boxes/: %v", prefixes[i], r.err)
			complete = false
			continue
		}
		complete = complete && r.complete
		boxes = append(boxes, r.boxes...)
	}
	return boxes, complete, nil
}

// loadFleetView is loadFleetViewAt as of time.Now().
func (s *Server) loadFleetView(ctx context.Context, fleet string) (fleetView, error) {
	return s.loadFleetViewAt(ctx, fleet, time.Now())
}

// loadFleetViewAt reads fleet as a labelling decision needs it, judging
// each box's heartbeat as of now. Only a registry that cannot be read is an
// error. A fleet with fewer than two active boxes is never Active (new
// labelling needs two). One that was never labelled reads nothing more;
// one that was still has its boxes' heartbeats read, so a rollback below
// the floor still pauses it and raises the alert (branch review R1, P2-2).
// Otherwise anything that could not be read whole (the fleet's heartbeats,
// the deployment's, the inventory) leaves Active false.
func (s *Server) loadFleetViewAt(ctx context.Context, fleet string, now time.Time) (fleetView, error) {
	return s.loadFleetViewRequiredAt(ctx, fleet, now, false)
}

// Count admission needs the complete view even when labelling is inactive.
func (s *Server) loadFleetViewRequiredAt(ctx context.Context, fleet string, now time.Time, requireComplete bool) (fleetView, error) {
	v := fleetView{Load: map[string]int{}}
	reg, err := s.openPassRegistry()
	if err != nil {
		return v, err
	}
	regBoxes, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		return v, err
	}
	for _, b := range regBoxes {
		if b.Status == "active" {
			v.Boxes = append(v.Boxes, fleetBoxViewOf(b))
		}
	}
	slices.SortFunc(v.Boxes, func(a, b fleetBoxView) int { return strings.Compare(a.Label, b.Label) })
	if s.cfg.Releases == nil {
		return v, nil
	}
	v.ReplicaApps, v.ReplicaDirty, err = s.replicaFleetState(ctx, fleet)
	if err != nil {
		return v, err
	}
	if !requireComplete && len(v.Boxes) < 2 && len(v.ReplicaApps) == 0 {
		if !v.labelled() {
			return v, nil
		}
		hbs, complete, err := s.loadBoxes(ctx, s.cfg.Releases, "fleets/"+fleet+"/")
		if err != nil || !complete {
			log.Printf("console: fleet %s view: heartbeats: complete %v, %v", fleet, complete, err)
		}
		v.HeartbeatsWhole = err == nil && complete
		joinBeats(v.Boxes, hbs, now)
		return v, nil
	}
	// The fleet's heartbeats are read twice below, alone and in the
	// deployment's listing: a caller with no request memo (a background
	// pass) gets one for the box reports, so each prefix is read once.
	if memoOf(ctx, boxesMemoKey("")) == nil {
		ctx = withWriteMemo(ctx)
	}

	whole := true
	hbs, hbComplete, err := s.loadBoxes(ctx, s.cfg.Releases, "fleets/"+fleet+"/")
	if err != nil || !hbComplete {
		log.Printf("console: fleet %s view: heartbeats: complete %v, %v", fleet, hbComplete, err)
		whole = false
	}
	v.HeartbeatsWhole = err == nil && hbComplete
	// Every active box must have said which release it runs: one with no
	// heartbeat at all (attached and never reported, or silent past the
	// listing's horizon) is a version the gate cannot read.
	unheard := joinBeats(v.Boxes, hbs, now)

	deploy, deployComplete, err := s.loadDeploymentBoxesComplete(ctx)
	if err != nil || !deployComplete {
		log.Printf("console: fleet %s view: deployment heartbeats: complete %v, %v", fleet, deployComplete, err)
		whole = false
	}
	current := err == nil && deployComplete && !unheard && s.consoleAtLabelFloor()
	for _, b := range deploy {
		current = current && boxAtLabelFloor(b)
	}
	v.DeploymentCurrent = current

	recs, sidecars, invComplete, err := s.fleetInventoryFor(ctx, fleet)
	if err != nil || !invComplete {
		log.Printf("console: fleet %s view: inventory: complete %v, %v", fleet, invComplete, err)
		whole = false
	}
	v.Records = recs
	inv := s.fleetInventory(fleet)
	inv.mu.Lock()
	v.RecordETags = make(map[string]string, len(inv.records))
	for key, object := range inv.records {
		v.RecordETags[key] = object.etag
	}
	inv.mu.Unlock()
	for _, rec := range recs {
		if !fleetLabelsRecord(rec) {
			continue
		}
		if rec.ReplicaAssignment != nil {
			v.ReplicaApps[AppRef{Sqid: rec.Account, App: rec.App}] = true
			for _, box := range rec.ReplicaAssignment.Boxes {
				v.Load[box]++
			}
		} else if rec.FleetBox != "" {
			v.Load[rec.FleetBox]++
		}
		if rec.ReplicaAssignment == nil && !movable(rec) {
			v.Unmovable = true
		}
	}
	v.HasSidecars = sidecars > 0
	v.Complete = whole
	v.Active = whole && len(v.Boxes) >= 2
	return v, nil
}

// fleetInventoryMaxPerApp bounds the keys the inventory reads under one
// app's instances/ or sidecars/; more makes the inventory incomplete.
const fleetInventoryMaxPerApp = 10000

// fleetInventory is one fleet's record cache (Global Constraints, request
// budget): per instance record key, the ETag and body last read; per
// sidecar record key, the ETag listed and the record. A load lists each
// placed app's instances/ and sidecars/ with their ETags and reads only the
// keys whose ETag differs from the cached one (or that a store without
// ETags cannot vouch for). Lifetime validity is never cached: under a judge
// every record is judged again on each load (the judge reads the slot),
// with the cached body standing in for the record's own read.
type fleetInventory struct {
	mu       sync.Mutex
	records  map[string]inventoryObject
	sidecars map[string]inventorySidecar
}

type inventoryObject struct {
	etag string
	raw  []byte
}

type inventorySidecar struct {
	etag string
	rec  provision.SidecarRecord
}

// fleetInventory is fleet's cache, made on first use.
func (s *Server) fleetInventory(fleet string) *fleetInventory {
	inv, _ := s.fleetInventories.LoadOrStore(fleet, &fleetInventory{})
	return inv.(*fleetInventory)
}

// fleetInventoryFor is fleet's inventory: every instance record placed on
// it (Region "fleet/<name>") that its lifetime vouches for, as
// ListRecordsCompleteJudged reads them under the context's judge, and how
// many sidecar records are placed on it, as ListSidecarRecordsStrict reads
// them, across every app placed on the fleet. complete is false when a
// listing failed or was capped, or a record or sidecar could not be read or
// judged. err is the placed apps' own read.
func (s *Server) fleetInventoryFor(ctx context.Context, fleet string) (records []provision.Record, sidecars int, complete bool, err error) {
	st := s.cfg.Releases
	if st == nil {
		return nil, 0, false, errors.New("no release store configured")
	}
	placement := registry.PlacementTarget(fleet)
	apps, err := s.fleetInventoryApps(ctx, placement)
	if err != nil {
		return nil, 0, false, err
	}
	inv := s.fleetInventory(fleet)
	inv.mu.Lock()
	defer inv.mu.Unlock()
	nextRecs := map[string]inventoryObject{}
	nextSide := map[string]inventorySidecar{}
	complete = true
	j := provision.JudgeFrom(ctx)
	for _, a := range apps {
		recs, ok := inv.readRecords(ctx, st, j, a, nextRecs)
		complete = complete && ok
		for _, rec := range recs {
			if rec.Region == placement {
				records = append(records, rec)
			}
		}
		side, ok := inv.readSidecars(ctx, st, a, nextSide)
		complete = complete && ok
		for _, rec := range side {
			if rec.Region == placement {
				sidecars++
			}
		}
	}
	inv.records, inv.sidecars = nextRecs, nextSide
	return records, sidecars, complete, nil
}

// fleetInventoryApps is every app placed on placement: the store's placement
// column (AppsPlacedOn), and any app whose instance routes in the registry
// still carry it from a build older than the column (appPlacement's
// fallback). No registry, or none yet, adds nothing; a registry that exists
// and cannot be read is an error.
func (s *Server) fleetInventoryApps(ctx context.Context, placement string) ([]AppRef, error) {
	apps, err := s.store.AppsPlacedOn(ctx, placement)
	if err != nil {
		return nil, err
	}
	seen := map[AppRef]bool{}
	for _, a := range apps {
		seen[a] = true
	}
	if s.cfg.Registry != "" {
		reg, err := s.openPassRegistry()
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return nil, err
		default:
			routes, err := reg.List()
			if err != nil {
				return nil, err
			}
			for _, rt := range routes {
				if rt.IsForward() || rt.Region != placement || rt.App == "" {
					continue
				}
				if a := (AppRef{Sqid: release.RouteAccount(rt), App: rt.App}); !seen[a] {
					seen[a] = true
					apps = append(apps, a)
				}
			}
		}
	}
	sort.Slice(apps, func(i, k int) bool {
		if apps[i].Sqid != apps[k].Sqid {
			return apps[i].Sqid < apps[k].Sqid
		}
		return apps[i].App < apps[k].App
	})
	return apps, nil
}

// listKeyETags lists prefix with each key's ETag. A store without
// ETagLister is listed plainly with no ETags, which only costs the reads the
// ETags would have saved. A store with it that fails answers the failure:
// a second, plain listing is neither in the budget nor evidence that the
// first one's failure meant nothing (Task 2 review round 1).
func listKeyETags(ctx context.Context, st release.Store, prefix string) ([]release.KeyETag, error) {
	if l, ok := st.(release.ETagLister); ok {
		return l.ListETags(ctx, prefix)
	}
	keys, err := st.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	kes := make([]release.KeyETag, len(keys))
	for i, k := range keys {
		kes[i] = release.KeyETag{Key: k}
	}
	return kes, nil
}

// carry keeps every cached entry under prefix for the next load, for an app
// whose listing failed: its keys are unknown this time, not gone.
func carry[T any](from, to map[string]T, prefix string) {
	for k, v := range from {
		if strings.HasPrefix(k, prefix) {
			to[k] = v
		}
	}
}

// readRecords is one placed app's instance records, judged as
// ListRecordsCompleteJudged judges them, reading a record's body only when
// its listed ETag is not the cached one. Entries for next are the records
// read or kept. ok is false when the listing failed or was capped, or a
// record could not be read or judged.
func (inv *fleetInventory) readRecords(ctx context.Context, st release.Store, j *provision.LifetimeJudge, a AppRef, next map[string]inventoryObject) ([]provision.Record, bool) {
	prefix := provision.RecordsPrefix(a.Sqid, a.App)
	kes, err := listKeyETags(ctx, st, prefix)
	if err != nil {
		log.Printf("console: fleet inventory %s/%s: list instances: %v", a.Sqid, a.App, err)
		carry(inv.records, next, prefix)
		return nil, false
	}
	ok := true
	type entry struct {
		key, host, etag string
	}
	var entries []entry
	for _, ke := range kes {
		if !provision.IsInstanceRecordKeyOf(ke.Key, a.Sqid, a.App) {
			continue
		}
		host := strings.TrimSuffix(strings.TrimPrefix(ke.Key, prefix), ".json")
		entries = append(entries, entry{ke.Key, host, ke.ETag})
	}
	sort.Slice(entries, func(i, k int) bool { return entries[i].host < entries[k].host })
	if len(entries) > fleetInventoryMaxPerApp {
		log.Printf("console: fleet inventory %s/%s: %d instance records, reading the first %d", a.Sqid, a.App, len(entries), fleetInventoryMaxPerApp)
		entries = entries[:fleetInventoryMaxPerApp]
		ok = false
	}
	type read struct {
		rec   *provision.Record
		keep  *inventoryObject
		whole bool
	}
	reads := make([]read, len(entries))
	forEachLimit(len(entries), readConcurrency, func(i int) {
		e := entries[i]
		var obs provision.Observation
		if prev, hit := inv.records[e.key]; hit && e.etag != "" && prev.etag == e.etag {
			obs = j.ObserveWith(ctx, st, a.Sqid, a.App, e.host, prev.raw, prev.etag, nil)
		} else {
			obs = j.Observe(ctx, st, a.Sqid, a.App, e.host)
		}
		r := read{whole: true}
		switch {
		case obs.Verdict == provision.LifetimeUnreadable || obs.Verdict == provision.LifetimeCorrupt:
			log.Printf("console: fleet inventory %s/%s/%s: %v", a.Sqid, a.App, e.host, obs.Err)
			r.whole = false
		case !obs.Present:
			// Gone since the listing.
		default:
			r.keep = &inventoryObject{etag: obs.ETag, raw: obs.Raw}
			if obs.Verdict != provision.LifetimeStale && obs.Rec != nil && !obs.Rec.Retired {
				r.rec = obs.Rec
			}
		}
		reads[i] = r
	})
	var recs []provision.Record
	for i, r := range reads {
		ok = ok && r.whole
		if r.keep != nil {
			next[entries[i].key] = *r.keep
		}
		if r.rec != nil {
			recs = append(recs, *r.rec)
		}
	}
	return recs, ok
}

// readSidecars is one placed app's sidecar records, read as
// ListSidecarRecordsStrict reads them, reading a record only when its
// listed ETag is not the cached one. ok is false when the listing failed or
// was capped, or a record could not be read.
func (inv *fleetInventory) readSidecars(ctx context.Context, st release.Store, a AppRef, next map[string]inventorySidecar) ([]provision.SidecarRecord, bool) {
	prefix := provision.SidecarsPrefix(a.Sqid, a.App)
	kes, err := listKeyETags(ctx, st, prefix)
	if err != nil {
		log.Printf("console: fleet inventory %s/%s: list sidecars: %v", a.Sqid, a.App, err)
		carry(inv.sidecars, next, prefix)
		return nil, false
	}
	ok := true
	type entry struct {
		key, name, etag string
	}
	var entries []entry
	for _, ke := range kes {
		rest, found := strings.CutPrefix(ke.Key, prefix)
		if !found || rest == "" || strings.Contains(rest, "/") {
			continue
		}
		name, found := strings.CutSuffix(rest, ".json")
		if !found || name == "" {
			continue
		}
		entries = append(entries, entry{ke.Key, name, ke.ETag})
	}
	if len(entries) > fleetInventoryMaxPerApp {
		log.Printf("console: fleet inventory %s/%s: %d sidecar records, reading the first %d", a.Sqid, a.App, len(entries), fleetInventoryMaxPerApp)
		entries = entries[:fleetInventoryMaxPerApp]
		ok = false
	}
	var recs []provision.SidecarRecord
	for _, e := range entries {
		if prev, hit := inv.sidecars[e.key]; hit && e.etag != "" && prev.etag == e.etag {
			next[e.key] = prev
			recs = append(recs, prev.rec)
			continue
		}
		rec, err := provision.GetSidecarRecord(ctx, st, a.Sqid, a.App, e.name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			log.Printf("console: fleet inventory %s/%s: sidecar %s: %v", a.Sqid, a.App, e.name, err)
			ok = false
			continue
		}
		next[e.key] = inventorySidecar{etag: e.etag, rec: *rec}
		recs = append(recs, *rec)
	}
	return recs, ok
}
