package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

const statelessRuntimeFloorMsg = "this box needs platform %s or later to run a stateless release. update the box and try again"

func atStatelessRuntimeFloor(version string) bool {
	v, ok := release.ParseReleaseVersion(version)
	floor, valid := release.ParseReleaseVersion(release.StatelessRuntimeFloor)
	return ok && valid && v.Compare(floor) >= 0
}

// R25 judges channels followed by reported boxes, plus an assigned fleet box.
// Stateful selections read no platform evidence.
func (s *Server) statelessRuntimeRefusal(ctx context.Context, _ string, m *release.Manifest, fleet *fleetView, box string) *doorRefusal {
	if m == nil || !m.Stateless {
		return nil
	}
	ref := &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(statelessRuntimeFloorMsg, release.StatelessRuntimeFloor)}
	if s.cfg.Releases == nil || s.cfg.Key == nil {
		return ref
	}
	allowed, err := memoize(ctx, "stateless-system-pointer:followed", func() (bool, error) {
		boxes, complete, err := s.loadBoxes(ctx, s.cfg.Releases, "")
		if err != nil || !complete {
			return false, err
		}
		followed := make(map[string]bool)
		for _, b := range freshHeartbeats(boxes, time.Now()) {
			channel := release.RungStable
			if b.Metrics != nil && b.Metrics.SystemChannel != "" {
				channel = b.Metrics.SystemChannel
			}
			followed[channel] = true
		}
		for _, channel := range slices.Sorted(maps.Keys(followed)) {
			cur, _, err := release.GetSystemPointer(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key).RootPublicKey(), release.SystemComponentRouter, channel)
			if err != nil || cur == nil || !atStatelessRuntimeFloor(cur.Current.Version) {
				return false, err
			}
		}
		return true, nil
	})
	if err != nil || !allowed {
		return ref
	}
	if fleet != nil && box != "" {
		for _, b := range fleet.Boxes {
			if b.Label == box && atStatelessRuntimeFloor(b.Release) {
				return nil
			}
		}
		return ref
	}
	return nil
}

func (s *Server) statelessVersionRefusal(ctx context.Context, acct, app, channel, version string) *doorRefusal {
	// R23: a pruned or unreadable manifest must not block emergency rollback.
	// Only a readable stateless declaration triggers this floor.
	m, err := memoize(ctx, "stateless-manifest:"+release.ManifestKey(acct, app, version), func() (*release.Manifest, error) {
		return release.GetManifest(ctx, s.cfg.Releases, acct, app, version)
	})
	if err != nil {
		return nil
	}
	return s.statelessPublicationRefusal(ctx, acct, app, channel, m, nil, "")
}

type statelessSelectionError struct{ ref *doorRefusal }

func (e *statelessSelectionError) Error() string { return e.ref.Msg }

// The callback judges the version from the pointer used by the conditional
// write, so a rollback or bake waiver cannot select an unchecked successor.
func (s *Server) statelessSelectionGuard(ctx context.Context, acct, app, channel string) func(string) error {
	return func(version string) error {
		cfg, err := s.copiesDefault(ctx, acct, app)
		if err != nil || cfg.explicit {
			account := &Account{Sqid: acct}
			if err == nil {
				account, err = s.store.AccountBySqid(acct)
				if err != nil || account == nil {
					return &statelessSelectionError{copiesUnavailable()}
				}
			}
			if ref := s.copiesPublicationRefusal(ctx, account, app, nil, version, false); ref != nil {
				return &statelessSelectionError{ref}
			}
		}
		if ref := s.statelessVersionRefusal(ctx, acct, app, channel, version); ref != nil {
			return &statelessSelectionError{ref}
		}
		return nil
	}
}

// The three questions every rootfs door asks (rootfs apps spec §5.0, §5.7;
// Plan 4 Task 2): what the creating release says (rootfsHeadFor), whether a
// placement is the account's own boxes (rootfsPlacementRefusal), and whether
// a box there has passed its rootfs check (rootfsReadyRefusal). The console
// asks for a clear message; the box's own refusal (Plan 2) is the one that
// counts, and nothing here replaces it.

// The refusals, one row of the copy deck each (RFS-4-C01, C02, C05 to C08,
// C139, C140).
const (
	// rootfsNotOwnBoxesMsg is RFS-4-C01, filled with the app. <name> and
	// <fleet> stay as written: the user fills them in.
	rootfsNotOwnBoxesMsg = "%s is a rootfs app, and a rootfs app runs only on boxes your account owns. a rootfs app is placed when it is made: create a new app with carlos apps create <name> --place fleet/<fleet> and ship to it"
	// rootfsPoolMsg is RFS-4-C02, filled with the app.
	rootfsPoolMsg = "%s is a rootfs app, and a rootfs app does not run in a dedicated pool yet. create the instance without a pool"
	// rootfsFleetNotReadyMsg is RFS-4-C05, filled with the fleet's name.
	rootfsFleetNotReadyMsg = "none of fleet %s's boxes can run a rootfs app yet. a box can once it runs a platform release with rootfs support, on the nested layout, with overlap deploys on, and has passed its rootfs check"
	// rootfsRegionNotReadyMsg is RFS-4-C06, filled with the region's name.
	rootfsRegionNotReadyMsg = "no box in %s can run a rootfs app yet. a box can once it runs a platform release with rootfs support, on the nested layout, with overlap deploys on, and has passed its rootfs check"
	// rootfsFleetBelowFloorMsg is RFS-4-C139, filled with the fleet's name,
	// the first fresh box below the floor and the release it runs.
	rootfsFleetBelowFloorMsg = "fleet %s has a box on a platform release older than v0.29.0 (%s runs %s). every box of the fleet needs v0.29.0 or later before it can run a rootfs app"
	// rootfsRegionBelowFloorMsg is RFS-4-C140, filled with the region's
	// name, the box, its release, and the region's name again.
	rootfsRegionBelowFloorMsg = "%s has a box on a platform release older than v0.29.0 (%s runs %s). every box in %s needs v0.29.0 or later before it can run a rootfs app"
	// rootfsReadyUnreadableMsg is RFS-4-C07.
	rootfsReadyUnreadableMsg = "could not check which boxes can run a rootfs app. try again"
	// rootfsReleasesUnreadableMsg is RFS-4-C08.
	rootfsReleasesUnreadableMsg = "could not read this app's releases. try again"
	// rootfsSeededMsg is RFS-4-C09, filled with the app.
	rootfsSeededMsg = "%s is a rootfs app, and a new rootfs instance cannot start from a copy of another database yet. create it empty, then load the data from your app"
	// rootfsReplicaMsg is RFS-4-C10, filled with the app.
	rootfsReplicaMsg = "%s is a rootfs app, and a rootfs app has no replicas yet"
	// rootfsFirstShipMsg is RFS-4-C11, filled with the app, how many
	// binary instances it has and the first of their hosts in sort order.
	rootfsFirstShipMsg = "%s already has %d instances made before its first release, such as %s. an app's first release decides its kind, and those instances were made for a binary app. delete them, ship again, then create them again"
)

// rootfsHead is what the release an instance would be created from says
// about its runtime. Kind and hibernation are per app and fixed at the first
// ship (§5.0), so any readable release of the app answers for all of them.
type rootfsHead struct {
	Rootfs    bool   // the creating release is a rootfs release
	Hibernate bool   // its manifest's opt-in (spec §5.0, R5)
	Version   string // the release it was read from
	Unfixed   bool   // no release and no kind marker: no first ship has fixed the app's kind yet (Astra R2 finding 2); Rootfs is false
}

// rootfsHeadFor reads the channel's head and, when it names a version, that
// manifest: a readable head answers alone, the same two reads
// staticHeadRefusal makes. With no pointer, an empty version, or any pointer
// or manifest read error, it falls back to release.EstablishedKind (the
// release history, then the kind marker of a first ship still publishing),
// so a head the console cannot read never decides binary by itself (Review
// Focus 1). A history it cannot read refuses with C08 at 502.
//
// A binary or static app answers the zero rootfsHead, wherever the answer
// came from: only a rootfs head carries a version and hibernation.
func (s *Server) rootfsHeadFor(ctx context.Context, sqid, app, channel string) (rootfsHead, *doorRefusal) {
	return s.rootfsHeadFrom(ctx, sqid, app, s.readChannelHead(ctx, sqid, app, channel))
}

// channelHead is a channel's head as one read found it: the version its
// verified pointer names and that version's manifest, both read.
type channelHead struct {
	Version  string
	Manifest *release.Manifest
}

// readChannelHead reads the channel's pointer and the manifest it names,
// once. nil when either read fails or the pointer names nothing: the
// callers decide what an unread head means (staticHeadRefusal passes it,
// rootfsHeadFrom falls back to the app's history).
func (s *Server) readChannelHead(ctx context.Context, sqid, app, channel string) *channelHead {
	head, _ := s.readChannelHeadChecked(ctx, sqid, app, channel)
	return head
}

// readChannelHeadChecked is readChannelHead that tells "no selected
// release" from "could not read it" (M2 review P2): (nil, nil) when there
// is no store, no pointer, or a pointer naming no version; (nil, err) when
// the pointer cannot be read or verified, or the manifest it names cannot
// be read. D1 refuses on the error; the other callers keep nil.
func (s *Server) readChannelHeadChecked(ctx context.Context, sqid, app, channel string) (*channelHead, error) {
	if s.cfg.Releases == nil {
		return nil, nil
	}
	ptr, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app, channel)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("channel %s: %w", channel, err)
	case ptr == nil || ptr.Version == "":
		return nil, nil
	}
	m, err := release.GetManifest(ctx, s.cfg.Releases, sqid, app, ptr.Version)
	if err != nil {
		return nil, fmt.Errorf("manifest %s: %w", ptr.Version, err)
	}
	if m == nil {
		return nil, fmt.Errorf("manifest %s: none", ptr.Version)
	}
	return &channelHead{Version: ptr.Version, Manifest: m}, nil
}

// rootfsHeadFrom is rootfsHeadFor on a head already read (Astra r1 P2-2:
// the create door reads it once, for this and staticHeadRefusal). A read
// head answers alone; a nil one falls back to the history, fail closed.
func (s *Server) rootfsHeadFrom(ctx context.Context, sqid, app string, head *channelHead) (rootfsHead, *doorRefusal) {
	if s.cfg.Releases == nil {
		return rootfsHead{}, &doorRefusal{Status: http.StatusBadGateway, Msg: rootfsReleasesUnreadableMsg}
	}
	if head != nil {
		if head.Manifest.Kind != release.KindRootfs {
			return rootfsHead{}, nil
		}
		return rootfsHead{Rootfs: true, Hibernate: head.Manifest.Hibernate, Version: head.Version}, nil
	}
	info, err := release.EstablishedKind(ctx, s.cfg.Releases, sqid, app)
	switch {
	case err != nil:
		log.Printf("console: rootfs head %s/%s: read the app's kind: %v", sqid, app, err)
		return rootfsHead{}, &doorRefusal{Status: http.StatusBadGateway, Msg: rootfsReleasesUnreadableMsg}
	case info.Kind == "":
		return rootfsHead{Unfixed: true}, nil
	case info.Kind != release.KindRootfs:
		return rootfsHead{}, nil
	}
	return rootfsHead{Rootfs: true, Hibernate: info.Hibernate, Version: info.Version}, nil
}

// rootfsPlacementRefusal is the ownership half of the box's placement
// predicate (spec §5.7, host.OwnBoxAllowed, mirrored), read from the fleet
// row the fleet owner record is written from (D7). Pools refuse first, on
// every deployment, because Plan 3 D6 refuses a pooled rootfs record
// whatever the deployment (D9). Then a single-tenant deployment allows any
// box; a shared one allows only a fleet the account owns (ownsFleet, the
// rule plans-caps already uses). A fleet row that cannot be read answers as
// the place door does, 500 "could not check the fleet".
func (s *Server) rootfsPlacementRefusal(reg consoleRegistry, acct *Account, app, placed, pool string) *doorRefusal {
	if pool != "" {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(rootfsPoolMsg, app)}
	}
	if s.cfg.DeploymentSingleTenant {
		return nil
	}
	own, err := ownsFleet(reg, acct, placed)
	if err != nil {
		log.Printf("console: rootfs placement %s/%s: read fleet %q: %v", acct.Sqid, app, placed, err)
		return &doorRefusal{Status: http.StatusInternalServerError, Msg: "could not check the fleet"}
	}
	if !own {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(rootfsNotOwnBoxesMsg, app)}
	}
	return nil
}

// rootfsReadyRefusal is the box-local half of the predicate
// (host.RootfsBoxReady, as each box publishes it): one fresh box of the
// placement that says rootfs_ready is enough, given the version barrier
// below. For a fleet the candidates are
// its heartbeats whose label the registry lists as an active box of that
// fleet, the same join the fleet page makes, so a detached box's heartbeat,
// still fresh for a while, never counts. Otherwise they are the platform's
// boxes whose region is region (the home is ""). Box snapshots carry no
// pools, so on a single-tenant deployment a box serving dedicated pools only
// still counts; the box's own refusal covers it.
//
// The mixed-version barrier (whole-branch review P1-2; ruling: refuse up
// front): every fresh candidate must also run a platform release at or
// above release.RootfsLifecycleFloor. A box from before it (v0.28.17 on
// already publishes rootfs_ready) decodes a rootfs record without its
// runtime and mints a binary row for it, which no later upgrade repairs,
// and any box of the placement reconciles the record, not only the one
// that serves it. A release that is missing or does not parse (a sha,
// "dev") counts as below. Stale boxes are not candidates, as for
// readiness.
//
// A fresh candidate below the floor that names its release: 409 C139
// naming the fleet, or C140 naming the region, with the first such box
// (by label) and its release. None ready, or a fresh candidate below the
// floor that names no release (a heartbeat with no metrics): 409 C05 or
// C06. A read that fails, or any heartbeat that could not be read
// (LoadBoxesComplete: incomplete evidence is neither ready nor not
// ready): 503 C07.
func (s *Server) rootfsReadyRefusal(ctx context.Context, reg consoleRegistry, placed, region string) *doorRefusal {
	unreadable := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: rootfsReadyUnreadableMsg}
	if s.cfg.Releases == nil {
		return unreadable
	}
	now := time.Now()
	fresh := func(b status.Box) bool { return !status.BoxStale(b, now, status.SnapshotPeriod) }
	// admits: some fresh candidate is ready, and none is below the floor.
	// When one is below it, old is the first by label that names a release.
	admits := func(candidates []status.Box) (ok bool, old *status.Box) {
		anyReady, below := false, false
		for _, b := range candidates {
			if !fresh(b) {
				continue
			}
			if !boxAtRootfsFloor(b) {
				below = true
				if b.Metrics != nil && b.Metrics.Release != "" && (old == nil || b.Label < old.Label) {
					old = &b
				}
				continue
			}
			anyReady = anyReady || boxRootfsReady(b)
		}
		return anyReady && !below, old
	}
	if fleet, ok := registry.FleetPlacement(placed); ok {
		regBoxes, err := reg.ListFleetBoxes(fleet)
		if err != nil {
			log.Printf("console: rootfs ready: list fleet %s's boxes: %v", fleet, err)
			return unreadable
		}
		active := map[string]bool{}
		for _, b := range regBoxes {
			if b.Status == "active" {
				active[b.Label] = true
			}
		}
		hbs, complete, err := status.LoadBoxesComplete(ctx, release.NewPrefixStore(s.cfg.Releases, "fleets/"+fleet+"/"))
		if err != nil || !complete {
			log.Printf("console: rootfs ready: load fleet %s's heartbeats: complete %v, %v", fleet, complete, err)
			return unreadable
		}
		var candidates []status.Box
		for _, b := range hbs {
			if active[b.Label] {
				candidates = append(candidates, b)
			}
		}
		ok, old := admits(candidates)
		if ok {
			return nil
		}
		if old != nil {
			return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(rootfsFleetBelowFloorMsg, fleet, old.Label, old.Metrics.Release)}
		}
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(rootfsFleetNotReadyMsg, fleet)}
	}
	hbs, complete, err := status.LoadBoxesComplete(ctx, s.cfg.Releases)
	if err != nil || !complete {
		log.Printf("console: rootfs ready: load the platform's heartbeats: complete %v, %v", complete, err)
		return unreadable
	}
	var candidates []status.Box
	for _, b := range hbs {
		if s.homeRegionIn(b.Region) == region {
			candidates = append(candidates, b)
		}
	}
	ok, old := admits(candidates)
	if ok {
		return nil
	}
	name := s.rootfsRegionName(ctx, region)
	if old != nil {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(rootfsRegionBelowFloorMsg, name, old.Label, old.Metrics.Release, name)}
	}
	return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(rootfsRegionNotReadyMsg, name)}
}

// rootfsRegionName is a region as C06 names it: its place, the name the
// create door's other region refusals give (hostsTargetRefusal), or the word
// home for a home with no name configured, as offlineName says it.
func (s *Server) rootfsRegionName(ctx context.Context, region string) string {
	if name := s.placeOf(region, s.candsOrHome(ctx)); name != "" {
		return name
	}
	return s.offlineName(region)
}

// boxRootfsReady is the one reader of a box's rootfs_ready (D2): the box
// folds every box-local rule into it (claim control off, the nested layout,
// the rootfs probe passed this boot, overlap swaps).
func boxRootfsReady(b status.Box) bool {
	return b.Metrics != nil && b.Metrics.RootfsReady
}

// boxAtRootfsFloor reports whether a box's heartbeat names a platform
// release (BoxMetrics.Release, its version.Build) that parses at or above
// release.RootfsLifecycleFloor, the first release whose record reader
// keeps a rootfs record's runtime. Missing or unparseable is false.
func boxAtRootfsFloor(b status.Box) bool {
	if b.Metrics == nil {
		return false
	}
	v, ok := release.ParseReleaseVersion(b.Metrics.Release)
	return ok && v.Compare(release.RootfsLifecycleFloor) >= 0
}

// rootfsCreateRefusal is the create door's refusals for a socket-backed
// instance of an app whose creating release is rootfs (Plan 4 Task 3), in
// this order: a seeded create (C09: copying a database into a new rootfs
// instance is not in v1, and the seed doors write their own records, so
// they are never reached), a replica (C10: one box per instance, spec §2),
// then the placement (C01, C02) and a ready box there (C05, C06, C07).
// region is the record's region, which is placed itself for a placed app.
//
// Claim consoles (row 3.6, accepted): with cfg.HostClaim the door's
// chooser picks a box without asking about rootfs readiness, but a box with
// claim control armed publishes rootfs_ready false, so C05 or C06 refuses
// the create here first.
//
// fleetActive is the placed fleet's view when the label gate is open
// (managed fleets 1b, rule 7): then the box the create will be labelled to
// decides readiness (rootfsChosenBoxRefusal), not the fleet's other boxes.
// nil asks as before.
func (s *Server) rootfsCreateRefusal(ctx context.Context, reg consoleRegistry, acct *Account, app, placed, region, pool, role string, seeded bool, fleetActive *fleetView) *doorRefusal {
	switch {
	case seeded:
		return &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: fmt.Sprintf(rootfsSeededMsg, app)}
	case role == "replica":
		return &doorRefusal{Status: http.StatusUnprocessableEntity, Msg: fmt.Sprintf(rootfsReplicaMsg, app)}
	}
	if ref := s.rootfsPlacementRefusal(reg, acct, app, placed, pool); ref != nil {
		return ref
	}
	if fleetActive != nil {
		return rootfsChosenBoxRefusal(placed, *fleetActive)
	}
	return s.rootfsReadyRefusal(ctx, reg, placed, region)
}

// rootfsChosenBoxRefusal is rule 7 of managed fleets 1b: on a fleet the
// console labels, a rootfs placement is admitted when the box the record
// will be labelled to is rootfs-ready at the rootfs floor (chooseDestination
// asks both), which replaces "one fresh box ready and every box on the
// floor". The gate already holds every box of the deployment at the label
// floor, which is above the rootfs floor. No such box is today's refusal
// for a fleet with none ready, C05.
func rootfsChosenBoxRefusal(placed string, v fleetView) *doorRefusal {
	if v.chooseDestination(true, "") != "" {
		return nil
	}
	fleet, _ := registry.FleetPlacement(placed)
	return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(rootfsFleetNotReadyMsg, fleet)}
}

// The first-kind boundary (Astra R2 finding 2; Plan 4 row 3.2). The create
// door reads the app's kind before any lock. When no release and no kind
// marker fixed it yet (rootfsHead.Unfixed), a first rootfs ship may fix it
// rootfs (its marker, release.EstablishFirstKind) between that read and the
// record write, and the door would mint a binary record for a rootfs app:
// permanent (§5.0), and never served. So the door marks its request context
// with withUnfixedFirstKind, and every console writer of an instance record
// (createRecordMarked, createRecordWithLifetimeLocked; the seed and import
// doors write through the same two) asks firstKindRecheck while holding the
// app's lock (s.lockApp), before it writes anything. A first ship that fixed
// the kind before the writer took the lock is seen there and the create
// refuses with the door's try-again sentence, writing nothing; the retry
// reads the marker and mints rootfs. A first ship that takes the lock after
// the write sees the record and counts it (Plan 4 Task 5).
//
// The door does not hold the lock itself: every writer already takes it, the
// lock does not re-enter, and the account lock (planLock) must come first.
// An app whose kind is fixed is never marked: its kind cannot change.
//
// Claim consoles (row 3.6, accepted): the claim path (beginClaimCreate,
// finishClaimCreate) writes its record without the app lock, so the
// boundary does not hold there. Claims are shelved, and a box with claim
// control armed publishes rootfs_ready false, so no rootfs instance can be
// created on such a console anyway.

// unfixedFirstKind names the app a create door found unfixed.
type unfixedFirstKind struct{ acct, app string }

type unfixedFirstKindKey struct{}

// withUnfixedFirstKind marks ctx as a create of acct/app whose door read no
// release and no kind marker.
func withUnfixedFirstKind(ctx context.Context, acct, app string) context.Context {
	return context.WithValue(ctx, unfixedFirstKindKey{}, unfixedFirstKind{acct, app})
}

// errFirstKindFixedRootfs is firstKindRecheck's refusal: a first rootfs ship
// fixed the app's kind after the door read it. The writers return it before
// any write; the doors answer it with their try-again sentence.
var errFirstKindFixedRootfs = errors.New("console: a first rootfs ship fixed the app's kind after the create door read it, so this binary record was not written")

// firstKindRecheck is the boundary's check, made by a record writer holding
// rec's app lock: for a socket-backed record with no runtime, created
// through a door that found its app unfixed, the app's kind read again. Now
// rootfs refuses (errFirstKindFixedRootfs); a kind it cannot read refuses
// too (fail closed). Every other write passes with no read.
func (s *Server) firstKindRecheck(ctx context.Context, rec provision.Record) error {
	door, ok := ctx.Value(unfixedFirstKindKey{}).(unfixedFirstKind)
	if !ok || door != (unfixedFirstKind{rec.Account, rec.App}) || rec.Runtime != "" || !rec.DerivesPaths() {
		return nil
	}
	info, err := release.EstablishedKind(ctx, s.cfg.Releases, rec.Account, rec.App)
	if err != nil {
		return fmt.Errorf("console: read %s/%s's kind again under the app lock: %w", rec.Account, rec.App, err)
	}
	if info.Kind == release.KindRootfs {
		return errFirstKindFixedRootfs
	}
	return nil
}

// firstRootfsShipRefusal is the first rootfs release's refusal (RFS-4-C11;
// Plan 4 Task 5): the app's instances made before any release are binary
// for ever (§5.0), so a first release that would make the app rootfs is
// refused while any is left. It counts the app's records that run a
// process the platform starts (DerivesPaths) and have no runtime, read
// with the strict judged listing the place door uses (placeRecords, row
// 5.2): a record that does not read could be one of them, so it refuses
// with RFS-1-C79 at 503, fail closed. A tombstone is no instance.
//
// It counts the app's pending lifetime allocations too (Astra Task 5 r1
// P1): a create whose slot or record write failed has its binary body
// durable in the allocation, and recovery writes that body later, so it is
// an instance made before the first release as much as a record is. A
// body that does not decode, or allocations that cannot be listed, refuse
// with C79 as well.
//
// The caller holds the app lock (fixFirstRootfsKind), so no record write
// and no allocation lands between this count and the kind marker.
func (s *Server) firstRootfsShipRefusal(ctx context.Context, acct *Account, app string) *doorRefusal {
	unchecked := func(what string, err error) *doorRefusal {
		log.Printf("console: api ship %s/%s: count the instances made before the first release: %s: %v", acct.Sqid, app, what, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: shipKindUnchecked}
	}
	recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct.Sqid, app)
	if err != nil {
		return unchecked("records", err)
	}
	binary := map[string]bool{}
	for _, rec := range recs {
		if binaryInstance(rec) {
			binary[rec.Host] = true
		}
	}
	allocs, err := s.store.PendingLifetimesForApp(acct.Sqid, app)
	if err != nil {
		return unchecked("pending allocations", err)
	}
	for _, a := range allocs {
		var rec provision.Record
		if err := json.Unmarshal(a.Body, &rec); err != nil {
			return unchecked("allocation "+a.OpID, err)
		}
		if binaryInstance(rec) {
			binary[a.Host] = true
		}
	}
	if len(binary) == 0 {
		return nil
	}
	hosts := slices.Sorted(maps.Keys(binary))
	return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(rootfsFirstShipMsg, app, len(hosts), hosts[0])}
}

// binaryInstance reports whether rec is an instance the platform starts
// (DerivesPaths) minted for a binary app: no runtime, and not a tombstone.
func binaryInstance(rec provision.Record) bool {
	return !rec.Retired && rec.DerivesPaths() && rec.Runtime == ""
}
