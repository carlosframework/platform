package console

import (
	"crypto/sha256"
	"encoding/hex"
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

// rosterBox is what the roster (control/host-actors.json, claim D7) says
// about one active box: the placement it is enrolled in and the cloud
// identity enrollment proved from its boxid record (spec §5.1, H11). The
// caller passes active entries only.
type rosterBox struct {
	Placement string
	Cloud     boxid.Cloud
}

// eligibleBoxes is regionCandidates' predicate applied to one box at a time,
// plus what a multi-box region adds: a roster entry for the file's box_id,
// enrolled in this placement, whose proven cloud is in awsRegion (the AWS
// region the roster records for this placement), the HA capability, not
// draining, not lost. Two boxes that each satisfy half of it never add up
// to one. The edges file is evidence of liveness and configuration only:
// identity and region come from the roster (spec §5.1).
//
// An incomplete snapshot offers nothing: an unread file could be the one
// box that would change the answer.
func eligibleBoxes(snap edgesSnapshot, roster map[string]rosterBox, placement, awsRegion, homeName, expectedFP string, lost map[string]bool) []boxCandidate {
	if !snap.complete() || expectedFP == "" || awsRegion == "" {
		return nil
	}
	home := func(code string) string {
		if homeName != "" && code == homeName {
			return ""
		}
		return code
	}
	var out []boxCandidate
	for _, f := range snap.Files {
		want := home(placement)
		rb, ok := roster[f.BoxID]
		switch {
		case home(f.Placement) != want:
		case !f.Fresh, f.EIP == "", f.BoxID == "":
		case !ok || !rb.Cloud.Complete():
		case home(rb.Placement) != want:
			// The file's placement is the box's own word; the roster's is
			// the enrollment's. Both must agree.
		case rb.Cloud.Region != awsRegion, f.Region != awsRegion:
			// The AWS region was proven at enrollment: a box enrolled in
			// another region is not in this placement, whatever its file
			// says.
		case !isTrue(f.HibernationConfigured), !isTrue(f.ServesSharedPool), !isTrue(f.AcceptsInbound):
		case f.SecretsKeyFP != expectedFP:
		case !slices.Contains(f.Capabilities, "region-ha-1"):
		case f.Draining, lost[f.BoxID]:
		default:
			c := boxCandidate{BoxID: f.BoxID, Region: rb.Cloud.Region}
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

// chooseBox is spec 1 §5.2's choose() until spec 2 (H12): prefer a box
// that runs no instance of this app (soft spread: it never refuses), then
// the fewest hosts overall, then the greatest hexadecimal SHA-256 of
// host + "\x00" + box reference (claim P5-D2), then the smallest reference
// if two hashes are equal.
func chooseBox(host string, cands []boxCandidate, running map[string]boxLoad, app string) (boxCandidate, bool) {
	if len(cands) == 0 {
		return boxCandidate{}, false
	}
	tie := func(ref string) string {
		sum := sha256.Sum256([]byte(host + "\x00" + ref))
		return hex.EncodeToString(sum[:])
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
		case tie(c.BoxID) != tie(best.BoxID):
			if tie(c.BoxID) > tie(best.BoxID) {
				best = c
			}
		case c.BoxID < best.BoxID:
			best = c
		}
	}
	return best, true
}
