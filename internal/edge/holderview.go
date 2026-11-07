package edge

import (
	"encoding/json"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edgesfile"
)

// boxInView reports whether the box labelled ref is a valid forward target for
// this box at now, and the address to dial it at.
//
// "In view" is the edge's half of region HA forwarding: ref is another box in
// this box's own region and placement, writing to the same data store with the
// same secrets key. The test is made on the fold's own files, so it needs no
// request to the bucket. It does not age the file: a file's generation moves
// only when the file is rewritten, and the writer skips unchanged rewrites, so
// a healthy box's generation is arbitrarily old. Liveness comes from the
// caller, which names a holder only by an unexpired lease or the platform's
// header, and drops one that fails the dial. Every rule fails closed: a file this build cannot read a field from
// is out of view, and with no file of this box's own there is nothing to
// compare against, so nothing is in view.
//
//   - ref is not this box (a box never forwards to itself);
//   - its region and placement equal this box's own file's;
//   - its data bucket is non-empty and equals this box's;
//   - its secrets key fingerprint equals this box's. Both empty is equal: a
//     deployment with no key. One empty is a mismatch.
//
// dial is edgesfile.Reader.Dial for the file, built as foldHomes builds its
// reader: this box's own file as Self and this edge's region HA switch. A box
// whose file offers no dialable address is out. now is unused; the signature
// is the one the forwarding callers are written against.
func (m *homeMap) boxInView(ref string, now time.Time) (dial string, ok bool) {
	if ref == "" || m.self == "" || ref == m.self {
		return "", false
	}
	var own, peer edgesFileView
	ownKnown, peerKnown := false, false
	for _, f := range m.snapshot().files {
		switch f.Box {
		case m.self:
			own, ownKnown = f, true
		case ref:
			peer, peerKnown = f, true
		}
	}
	if !ownKnown || !peerKnown {
		return "", false
	}
	if peer.Region != own.Region || peer.Placement != own.Placement {
		return "", false
	}
	if peer.DataBucket == "" || peer.DataBucket != own.DataBucket || peer.SecretsKeyFP != own.SecretsKeyFP {
		return "", false
	}
	reader := edgesfile.Reader{Box: m.self, Self: own.dialPoint(), SelfKnown: true, PrivateDial: m.privateDial}
	dial = reader.Dial(peer.dialPoint())
	return dial, dial != ""
}

// boxInRegionView validates a holder against the destination box's region.
// The sender's file chooses public or private dialing; it does not define
// the destination's placement or data store.
func (m *homeMap) boxInRegionView(ref, destination string, now time.Time) (string, bool) {
	if m == nil || ref == "" || ref == "none" || ref == m.self {
		return "", false
	}
	return m.boxInRegionSnapshot(m.snapshot(), ref, destination, now)
}

func (m *homeMap) boxInRegionSnapshot(snap *homeSnapshot, ref, destination string, now time.Time) (string, bool) {
	if ref == "" || ref == "none" || ref == m.self {
		return "", false
	}
	var own, target, peer edgesFileView
	var ownKnown, targetKnown, peerKnown bool
	for _, f := range snap.files {
		if f.Box == m.self {
			own, ownKnown = f, true
		}
		if f.Box == destination {
			target, targetKnown = f, true
		}
		if f.Box == ref {
			peer, peerKnown = f, true
		}
	}
	if !targetKnown || !peerKnown || target.Region == "" || peer.Region != target.Region || peer.Placement != target.Placement || peer.placementNull || target.placementNull {
		return "", false
	}
	if peer.DataBucket == "" || peer.DataBucket != target.DataBucket || peer.SecretsKeyFP != target.SecretsKeyFP || !peer.HomeEligible() {
		return "", false
	}
	var generation string
	if json.Unmarshal(peer.Generation, &generation) != nil || !boxchoice.HeadroomFresh(generation, now) {
		return "", false
	}
	reader := edgesfile.Reader{Box: m.self, Self: own.dialPoint(), SelfKnown: ownKnown, PrivateDial: m.privateDial}
	dial := reader.Dial(peer.dialPoint())
	return dial, dial != ""
}
