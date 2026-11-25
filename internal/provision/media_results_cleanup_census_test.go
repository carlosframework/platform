package provision

// mediaResultsCleanupWriteCensusInventory is the record-write census for
// branch media-results-cleanup (video conversion spec §11 A8), layered on
// domainTransfersWriteCensusInventory (re-chained when main was merged in
// on 2026-11-25; was fleetRestartWakeWriteCensusInventory). Reviewed by
// the branch author against the source. One new unit, no class or site
// kind changes:
//
//   - FakeGrants.Put (internal/media/mediatest/grants.go): the in-memory
//     test fake's create-only PUT through a presigned transfer URL, which
//     tests use to play a leaked transfer. It writes the fake's own Results
//     and Objects maps; it reaches no store and builds no record key.
func mediaResultsCleanupWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), domainTransfersWriteCensusInventory()...)
	for _, e := range entries {
		if e.File == "internal/media/mediatest/grants.go" && e.Unit == "FakeGrants.Put" {
			panic("media-results-cleanup census: FakeGrants.Put is already listed")
		}
	}
	return append(entries, censusEntry{"internal/media/mediatest/grants.go", "FakeGrants.Put", "nonrecord", "def:Put", "c9d1ef301f91185c7f0c52e7cc1dda7cb5ede4b0992a98b7489a455fdc1f11cc"})
}
