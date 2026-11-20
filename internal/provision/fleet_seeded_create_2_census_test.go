package provision

// fleetSeededCreate2WriteCensusInventory is the record-write census for
// slice 2 of seeded instances on a customer fleet (#1139, branch
// fleet-seeded-create-2: file seeds on a fleet box), layered on
// fleetSeededCreate1WriteCensusInventory (main's newest at origin/main
// 82e237a95, the slice 1 merge).
// Reviewed by the branch author against the source. No unit is added or
// removed, and no class or site kind changes.
//
// Re-pinned:
//   - finishAbortedSeed (provision/seedreconcile.go): a file seed on a
//     customer-fleet box returns early into rollbackFleetFileSeed before
//     anything else. The unit's own record write is unchanged: the same
//     SetRecordSeed to rolled-back for every other seed.
//
// Not in the inventory, because they write no record:
//   - rollbackFleetFileSeed (provision/seedfleet.go) reports to the console's
//     seeds door and writes no record and no object; the door's handlers
//     are the console's (slice 3).
//   - The box's door client (host/seedfleetdoor.go) is an HTTP POST. It has
//     no store Put and no record primitive.
//
// seedPlacedHook (host/seedwiring.go) is in the inventory and its source is
// unchanged, so its digest stands.
func fleetSeededCreate2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetSeededCreate1WriteCensusInventory()...)
	repin := censusEntry{"internal/provision/seedreconcile.go", "finishAbortedSeed", "record-writer", "key:SetRecordSeed", "a72f9f605dc4a24eee54400723c31b55ab4f33d171dc1e9630e1479a466bc665"}
	for i, e := range entries {
		if e.File == repin.File && e.Unit == repin.Unit {
			if e.Class != repin.Class || e.Kinds != repin.Kinds {
				panic("fleet-seeded-create-2 census: classification changed for " + repin.File + ":" + repin.Unit)
			}
			entries[i] = repin
			return entries
		}
	}
	panic("fleet-seeded-create-2 census: re-pin of an unlisted unit " + repin.File + ":" + repin.Unit)
}
