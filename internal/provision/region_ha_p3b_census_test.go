package provision

// P3b Task 4 moved bootstrap's directory creation into bootstrapWithGroup.
// Its "instances" literals still name local directories, not bucket records.
// Author inspection only; independent approval belongs to the P3b census card.
func regionHAP3bWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessPlacementWriteCensusInventory()...)
	for i, entry := range entries {
		if entry.File == "internal/host/bootstrap.go" && entry.Unit == "bootstrapWith" {
			if entry.Class != "key-site" || entry.Kinds != "lit:instances" {
				panic("P3b bootstrap move changes the record-write class or kinds")
			}
			entries[i] = censusEntry{
				File: "internal/host/bootstrap.go", Unit: "bootstrapWithGroup",
				Class: "key-site", Kinds: "lit:instances",
				Digest: "d9b7fc46e56bef323e21d60f03cc6d346b6e2d55eb5e76b294d6fb66b41e96cc",
			}
			return entries
		}
	}
	panic("P3b bootstrap move has no previous inventory entry")
}
