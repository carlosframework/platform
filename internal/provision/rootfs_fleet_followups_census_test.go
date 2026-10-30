package provision

// Record-write census entries for the rootfs fleet follow-ups (#366,
// branch rootfs-fleet-followups), layered on
// rootfsCheckVolumesWriteCensusInventory (main's newest at 43c8677a, merged
// into the branch; it layers on fleetSecretsKeyWriteCensusInventory, the
// newest at the branch's base 1fa2a99b). Reviewed by the branch author against the source; the census
// approval is recorded on #280 with the root-read card
// (docs/superpowers/notes/census-proposal-rootfs-fleet-followups.md).
//
// One re-pin, no new unit:
//   - internal/console/apiinstances.go Server.handleAPIInstanceList
//     (key-site): after instanceHealth, fleetHealth fills the health word of
//     a fleet-placed record still unknown from the rollout join the handler
//     already loads (join.rollout, its tenant rule kept). The record listing
//     and its literal are unchanged; it writes no record.
func rootfsFleetFollowupsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), rootfsCheckVolumesWriteCensusInventory()...)
	repins := []censusEntry{
		// rootfs-fleet-followups: fleetHealth after instanceHealth; the same listing and literal.
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "fc3da89d5a32eeed50e4a5c4811d2f90e0a2bce9a49bd2d71694844d5b1009d3"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("rootfs-fleet-followups re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("rootfs-fleet-followups re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
