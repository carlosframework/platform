package console

import (
	"github.com/carlosframework/platform/internal/boxchoice"
)

// The box eligibility predicate and the choice live in internal/boxchoice,
// the contract console and moves share. These names keep console's own
// vocabulary.
type (
	boxCandidate = boxchoice.Candidate
	rosterBox    = boxchoice.RosterBox
	boxLoad      = boxchoice.Load
)

// eligibleBoxes is boxchoice.Eligible on console's edges snapshot. The
// snapshot is complete only when both its files and its liveness are
// (edgesSnapshot.complete).
func eligibleBoxes(snap edgesSnapshot, roster map[string]rosterBox, placement, awsRegion, homeName, expectedFP string, lost map[string]bool) []boxCandidate {
	return boxchoice.Eligible(boxSnapshot(snap), roster, placement, awsRegion, homeName, expectedFP, lost)
}

// boxSnapshot carries every field the predicate reads. A field dropped here
// would silently read as absent, so console's eligibility tests run through
// this conversion.
func boxSnapshot(snap edgesSnapshot) boxchoice.Snapshot {
	out := boxchoice.Snapshot{Complete: snap.complete(), Boxes: make([]boxchoice.Box, 0, len(snap.Files))}
	for _, f := range snap.Files {
		b := boxchoice.Box{
			Box: f.Box, BoxID: f.BoxID, EIP: f.EIP, Region: f.Region, Placement: f.Placement,
			HibernationConfigured: f.HibernationConfigured, ServesSharedPool: f.ServesSharedPool,
			AcceptsInbound: f.AcceptsInbound, SecretsKeyFP: f.SecretsKeyFP, Capabilities: f.Capabilities,
			Draining: f.Draining, Fresh: f.Fresh,
		}
		if f.Headroom != nil {
			b.Headroom = &boxchoice.Headroom{MemFreeMiB: f.Headroom.MemFreeMiB, DiskFreeMiB: f.Headroom.DiskFreeMiB, Awake: f.Headroom.Awake}
		}
		out.Boxes = append(out.Boxes, b)
	}
	return out
}

// chooseBox is boxchoice.Choose.
func chooseBox(host string, cands []boxCandidate, running map[string]boxLoad, app string) (boxCandidate, bool) {
	return boxchoice.Choose(host, cands, running, app)
}
