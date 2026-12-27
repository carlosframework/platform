package provision

// singleBoxGenerationsWriteCensusInventory is the record-write census for
// single-box generations (#2161), layered on
// haReadinessWriteCensusInventory. No record write is added. The branch
// author's reading of the source, for the branch's reviewer to check:
//
//   - const generationsPrefix (internal/activator/hawake.go), new: the
//     CARLOS_HIBERNATE_PREFIX value CARLOS_HA_GENERATIONS=single asks for.
//     generationsModeOf compares the box's setting with it. It names a
//     prefix in the region's data bucket, never a record key, and nothing
//     is read or written with it. Witnessed by TestGenerationsSwitchParse.
func singleBoxGenerationsWriteCensusInventory() []censusEntry {
	return append(append([]censusEntry(nil), haReadinessWriteCensusInventory()...),
		censusEntry{"internal/activator/hawake.go", "const generationsPrefix", "key-site", "lit:instances", "1c3fd4a520b56d991f673b988c75fb33f9f79284f4a12236664b0c1372b14cdd"})
}
