package provision

// Record-write census entries for #1761 (managed boxes turn on overlap
// swaps), layered on managedFleets2cWriteCensusInventory (main's newest
// layer at f7ff0def). One reviewed unit is re-pinned, class and kinds
// unchanged; the branch adds no record-write unit. Reviewed by the branch
// author; independent approval is the controller's, with the branch census
// card (census-proposal-fix-1761-managed-overlap.md).
//
//   - managedboot.ManagedHostEnv (internal/managedboot/hostenv.go) adds one
//     host.env entry, swapflag.Env=swapflag.Overlap (CARLOS_SWAP=overlap),
//     to the map it returns. It still writes nothing; its "instances"
//     literal is the unchanged CARLOS_HIBERNATE_PREFIX value, not a record
//     key. Witnessed by TestManagedBootNoDeploymentAuthority and
//     TestManagedBoxArmsOverlapFromItsHostEnv.
func fix1761WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), managedFleets2cWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/managedboot/hostenv.go", "ManagedHostEnv", "key-site", "lit:instances", "1942ab32625fc1b604101bfdb7b1a44638a7d80acffc85c7c722d4423252249f"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fix-1761 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("fix-1761 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
