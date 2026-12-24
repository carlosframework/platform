package provision

// mediaConversionProgressWriteCensusInventory is the record-write census for
// branch media-conversion-progress (video conversion spec §11 A10), layered
// on operatorSeeWriteCensusInventory, main's newest. Reviewed by the branch
// author against the source.
//
// No record field and no record writer is new.
//
// Re-pinned, kinds and class unchanged: FakeGrants.Put
// (internal/media/mediatest/grants.go), the in-memory test fake's PUT
// through a presigned transfer URL, also takes a job's progress object. That
// one may be overwritten, so it is not create-only as the others are. It
// goes in the fake's own Progress map; it reaches no store and builds no
// record key.
func mediaConversionProgressWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), operatorSeeWriteCensusInventory()...)
	for i, e := range entries {
		if e.File == "internal/media/mediatest/grants.go" && e.Unit == "FakeGrants.Put" {
			entries[i].Digest = "bbb3d0c76e3b47cf82cfb379282398ded81ad96a6b774d77b3eb5676169522fa"
			return entries
		}
	}
	panic("media-conversion-progress re-pins an unlisted unit")
}
