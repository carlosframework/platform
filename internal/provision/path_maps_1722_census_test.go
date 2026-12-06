package provision

// Record-write census entries for #1722 (branch path-maps-1722,
// owner-written path maps), layered on
// fleetInstanceMetrics1716WriteCensusInventory (main's newest as merged
// into this branch). Reviewed by the branch author against the source; the
// census approval is recorded on #280 with the root-read card
// (docs/superpowers/notes/census-proposal-path-maps-1722.md). No record
// write is added.
//   - claimRawSetClaimPaths (domains), re-pinned: refuses the reserved
//     .carlos prefix (ErrReservedPathPrefix) before the existing prefix and
//     target checks; the same owner gate and the same Put. nonrecord.
func pathMaps1722WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetInstanceMetrics1716WriteCensusInventory()...)
	r := censusEntry{"internal/domains/claims.go", "claimRawSetClaimPaths", "nonrecord", "sel:Put", "d7310e709eca3f0603a0e7fc4894fc6c4b6d7593eb7fbf35579d5020180b2587"}
	for i, e := range entries {
		if e.File == r.File && e.Unit == r.Unit {
			if e.Class != r.Class || e.Kinds != r.Kinds {
				panic("path-maps-1722 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
			}
			entries[i] = r
			return entries
		}
	}
	panic("path-maps-1722 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
}
