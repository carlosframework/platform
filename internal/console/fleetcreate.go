package console

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Fleet record labels D1 (#1008 option B, spec §6): on a fleet with two or
// more active boxes, a create of a process the platform runs is labelled
// at create, or refused, before any record, environment or claim write. It
// is never created unlabelled: every box of the fleet would serve it.
// Static and Addr/Addrs records (no process the platform runs), seeded and
// imported creates (seedPlacementRefusal), demos (demo_publish.go) and
// host-claim consoles are not asked; the create door decides which
// (fleetCreateApplies).

// fleetCreateRetryAfter is the Retry-After, in seconds, of a C39 refusal.
const fleetCreateRetryAfter = "30"

// msgFleetCreateNotRelease is D1's floor refusal when this console's build is
// not a release version (#1060): build, fleet. copy SR-6-C06
func msgFleetCreateNotRelease(build, fleet string) string {
	return fmt.Sprintf("this console runs %s, which is not a release build. it cannot tie new instances to a box of fleet %s. run a release build", build, fleet)
}

// msgFleetCreateUnavailable is C39: no box of the fleet can take the new
// instance right now (an incomplete view, sidecars, a release below the
// label floor, no destination, or a failed mark).
func msgFleetCreateUnavailable(fleet string) string {
	return fmt.Sprintf("no box of fleet %s can take a new instance right now. try again in a minute", fleet) // approved copy (C39), Luna review by Paul's delegation 2026-11-14
}

// msgFleetCreateUnplaceable is C42: host is a process the platform cannot
// place on one box or move, on a fleet with more than one box. reason is
// one of C31's (unmovableReasonText).
func msgFleetCreateUnplaceable(host, reason string) string {
	return fmt.Sprintf("%s cannot run on a fleet with more than one box: %s", host, reason) // approved copy (C42), Luna review by Paul's delegation 2026-11-14
}

// unmovableReasonText is the console's copy of C31's reasons (C46), by
// unmovableReason's key. C42 names one of them. The CLI keeps its own
// (labelUnmovableReasons, package main); TestInstancesLabelCopyKeysPresent
// holds the two to the same words.
var unmovableReasonText = map[string]string{
	"addr":      "it is served from an address the platform does not manage", // approved copy (C46), Luna review by Paul's delegation 2026-11-14
	"always_on": "it never sleeps and keeps a local database",                // approved copy (C46), Luna review by Paul's delegation 2026-11-14
	"unit":      "it runs as a system unit",                                  // approved copy (C46), Luna review by Paul's delegation 2026-11-14
	"ha":        "it is a high availability instance",                        // approved copy (C46), Luna review by Paul's delegation 2026-11-14
	"demo":      "it is a demo",                                              // approved copy (C46), Luna review by Paul's delegation 2026-11-14
}

// fleetCreateApplies reports whether D1 decides a create of rec on a fleet
// whose view the door read under the fleet's lock (v, verr): not on a
// host-claim console, only for a record whose process the platform runs
// (not static, no Addr or Addrs), and only on a fleet with two or more
// active boxes. A view that failed counts unless it proved exactly one
// active box: a fleet whose boxes could not be counted is not assumed to
// have one.
func (s *Server) fleetCreateApplies(v fleetView, verr error, rec provision.Record) bool {
	if s.cfg.HostClaim || !fleetLabelsRecord(rec) || rec.Addr != "" || len(rec.Addrs) > 0 {
		return false
	}
	if verr != nil {
		return len(v.Boxes) != 1
	}
	return len(v.Boxes) >= 2
}

// fleetCreateLabel is D1's decision for rec on fleet, whose view (v, verr)
// the caller read under the fleet's lock and still holds. head is the
// channel head the create follows (nil when there is none yet); only its
// version is trusted. headErr is the head's read failure
// (readChannelHeadChecked): a selected release that could not be read is
// not one that does not exist. In order: a unit-backed record is C42 (409),
// whatever its manifest; a head that could not be read is C39 (503); the
// head's manifest is read again and verified against its signed promotion
// record (release.AuthorizedManifest), and one that cannot be is C39; a record the platform cannot place or move, judged with
// that verified manifest, is C42; then an incomplete view, sidecars on the fleet, any active box or the console
// below release.FleetRecordLabelFloor (fleetAtRecordFloor, the label
// door's check; SR-6-C06 with no Retry-After when this console's build is
// not a release, #1060), no destination, and a failed mark are C39 (503), with the
// stateless publication refusal between the destination and the mark.
// Otherwise the box is marked labelled and rec carries it (FleetBox,
// FleetBoxAt). A new record has no data, so it is not FleetBoxMoved: an
// empty first start is right for it.
func (s *Server) fleetCreateLabel(ctx context.Context, reg consoleRegistry, fleet string, v fleetView, verr error, rec *provision.Record, head *channelHead, headErr error) *doorRefusal {
	return s.fleetCreateLabelIn(ctx, reg, fleet, v, verr, rec, head, headErr, v.Boxes, msgFleetCreateUnplaceable)
}

// fleetCreateLabelIn is fleetCreateLabel choosing among boxes, the active
// boxes of fleet the caller admits: all of the view's for D1, and the one
// box of a one-box fleet for a create of an app with a process size
// (sizedCreate, #1743), which D1 does not decide. Everything else is the
// same decision: the box is marked labelled, the record's label time is
// stamped, and the movable, sidecar and label-floor checks run.
// unplaceable words a record the platform cannot place, from its host and
// C46's reason: C42 for D1, and PZ-58 for the sized create, whose fleet
// has one box.
func (s *Server) fleetCreateLabelIn(ctx context.Context, reg consoleRegistry, fleet string, v fleetView, verr error, rec *provision.Record, head *channelHead, headErr error, boxes []fleetBoxView, unplaceable func(host, reason string) string) *doorRefusal {
	v.Boxes = boxes
	unavailable := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgFleetCreateUnavailable(fleet)}
	tag := fmt.Sprintf("console: api instances create %s/%s/%s: fleet %s", rec.Account, rec.App, rec.Host, fleet)
	// A system unit is never placed on one box. movable refuses it too
	// (M2 review P1); this answers first, before the manifest is read.
	if rec.Unit != "" {
		return &doorRefusal{Status: http.StatusConflict, Msg: unplaceable(rec.Host, unmovableReasonText["unit"])}
	}
	if headErr != nil {
		log.Printf("%s: selected release cannot be read (%v); refused", tag, headErr)
		return unavailable
	}
	// The head's manifest was read without its digest checked
	// (readChannelHead): only the verified one decides eligibility and the
	// stateless destination.
	var m *release.Manifest
	if head != nil {
		var err error
		if m, err = release.AuthorizedManifest(ctx, s.cfg.Releases, s.cfg.ReleasePub, rec.Account, rec.App, head.Version); err != nil || m == nil {
			log.Printf("%s: manifest %s cannot be verified (%v); refused", tag, head.Version, err)
			return unavailable
		}
	}
	ok := movable(*rec)
	if m != nil {
		ok = movable(*rec, m)
	}
	if !ok {
		return &doorRefusal{Status: http.StatusConflict, Msg: unplaceable(rec.Host, unmovableReasonText[unmovableReason(*rec)])}
	}
	switch {
	case verr != nil || !v.Complete:
		log.Printf("%s: view incomplete (%v); refused", tag, verr)
		return unavailable
	case v.HasSidecars:
		log.Printf("%s: has sidecars; refused", tag)
		return unavailable
	case !s.fleetAtRecordFloor(v):
		log.Printf("%s: below the record label floor %s; refused", tag, release.FleetRecordLabelFloor)
		// A console build that is not a release stays below the floor
		// (#1060), and retrying never helps: same status, but its own
		// message, so the door sets no Retry-After (that is C39's only).
		if build := s.replicaBuild(); release.NotReleaseBuild(build) {
			return &doorRefusal{Status: unavailable.Status, Msg: msgFleetCreateNotRelease(build, fleet)}
		}
		return unavailable
	}
	box := v.chooseMoveDestination(rec.Runtime == provision.RuntimeRootfsV1, m != nil && m.Stateless, "", nil)
	if box == "" {
		log.Printf("%s: no box can take it; refused", tag)
		return unavailable
	}
	if m != nil {
		if ref := s.statelessPublicationRefusal(ctx, rec.Account, rec.App, rec.Channel, m, &v, box); ref != nil {
			return ref
		}
	}
	if s.createBeforeMark != nil {
		s.createBeforeMark(rec.Host)
	}
	now := time.Now()
	if err := reg.MarkFleetBoxLabelled(fleet, box, now.UnixNano()); err != nil {
		log.Printf("%s: mark %s labelled: %v; refused", tag, box, err)
		return unavailable
	}
	rec.FleetBox, rec.FleetBoxAt = box, now.UTC().Format(time.RFC3339Nano)
	return nil
}
