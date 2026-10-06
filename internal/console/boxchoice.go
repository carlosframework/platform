package console

import (
	"slices"
	"sort"

	"github.com/carlosframework/platform/internal/boxid"
)

// boxCandidate is one box that may be named as a host's executor (region HA
// spec 1 §2, "eligible box").
type boxCandidate struct {
	BoxID                   string
	Region                  string
	MemFreeMiB, DiskFreeMiB int64
	Awake                   int
}

// eligibleBoxes is regionCandidates' predicate applied to one box at a time,
// plus what a multi-box region adds: a verified box record that agrees with
// the file's box_id and whose signed region is awsRegion (the AWS region
// the caller expects for this placement), the HA capability, not draining,
// not lost. Two boxes
// that each satisfy half of it never add up to one.
//
// An incomplete snapshot offers nothing: an unread file could be the one
// box that would change the answer.
func eligibleBoxes(snap edgesSnapshot, verified map[string]boxid.Identity, placement, awsRegion, homeName, expectedFP string, lost map[string]bool) []boxCandidate {
	if !snap.complete() || expectedFP == "" || awsRegion == "" {
		return nil
	}
	var out []boxCandidate
	for _, f := range snap.Files {
		code := f.Placement
		if code == "" || (homeName != "" && code == homeName) {
			code = ""
		}
		want := placement
		if homeName != "" && want == homeName {
			want = ""
		}
		id, ok := verified[f.BoxID]
		switch {
		case code != want:
		case !f.Fresh, f.EIP == "", f.BoxID == "":
		case !ok || id.InstanceID == "":
		case id.Region != awsRegion, f.Region != awsRegion:
			// The placement code is the box's own word. The AWS region is
			// signed: a box whose identity is in another region is not in
			// this placement, whatever its file says.
		case !isTrue(f.HibernationConfigured), !isTrue(f.ServesSharedPool), !isTrue(f.AcceptsInbound):
		case f.SecretsKeyFP != expectedFP:
		case !slices.Contains(f.Capabilities, "region-ha-1"):
		case f.Draining, lost[f.BoxID]:
		default:
			c := boxCandidate{BoxID: f.BoxID, Region: id.Region}
			if f.Headroom != nil {
				c.MemFreeMiB, c.DiskFreeMiB, c.Awake = f.Headroom.MemFreeMiB, f.Headroom.DiskFreeMiB, f.Headroom.Awake
			}
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BoxID < out[j].BoxID })
	return out
}

// boxLoad is what claims already place on a box.
type boxLoad struct {
	Hosts int
	Apps  map[string]int // "acct/app" -> hosts of that app
}

// chooseBox is spec 1 §5.2's interim rule until spec 2: prefer a box that
// runs no instance of this app (soft spread: it never refuses), then the
// fewest hosts overall, then the lowest box id.
func chooseBox(cands []boxCandidate, running map[string]boxLoad, app string) (boxCandidate, bool) {
	if len(cands) == 0 {
		return boxCandidate{}, false
	}
	best := cands[0]
	for _, c := range cands[1:] {
		cl, bl := running[c.BoxID], running[best.BoxID]
		cRuns, bRuns := cl.Apps[app] > 0, bl.Apps[app] > 0
		switch {
		case cRuns != bRuns:
			if !cRuns {
				best = c
			}
		case cl.Hosts != bl.Hosts:
			if cl.Hosts < bl.Hosts {
				best = c
			}
		case c.BoxID < best.BoxID:
			best = c
		}
	}
	return best, true
}
