package provision

// offlineLandingParkWriteCensusInventory is the record-write census for
// branch offline-landing-park-unreadable-env (K6: the offline landing parks
// what the target held, refuses an entry its owner could not read once it
// lands, and records its admission), layered on
// createLifetimeTidyWriteCensusInventory, main's newest. Proposed by the
// branch author against the source; the independent reviewer approves or
// rejects each re-pin.
//
// No record field, record writer or write site is new, and no class or
// kind changes. Three units are re-pinned:
//
//   - movesWorker.offlineArchive (internal/host/movesoffline_seal.go),
//     nonrecord, sel:Put: its two Put calls are unchanged, one for the
//     sealed archive and one for its manifest, both under the move's
//     prefix in the target data bucket (the manifest Put can fail after
//     the archive's succeeds, as before). Before both, it now reads back the archive it just built (landable,
//     archive.Inspect) and refuses the files item when an entry would land
//     unreadable by its owner (MV-O213), so such an archive is never put; a
//     read-back that fails otherwise is the pass's error, retried. No record
//     key is built or written.
//   - HostsFromBoxListing (internal/layout/hostsused.go), key-site,
//     lit:instances: a pure mapping of a box's listing that writes nothing.
//     It now skips an offline move's parked or staged top-level entry
//     (pubclass.IsMoveArtifact, exact .mvpark-/.mvstage- names) and
//     everything beneath it, mapping none of it to a host.
//   - ImportPathsClear (internal/layout/importstorage.go), key-site,
//     lit:instances: a read-only walk of the data directory that writes
//     nothing. It now neither descends into nor counts an offline move's
//     parked or staged top-level entry (pubclass.IsMoveArtifact), as it
//     already skipped every non-hidden top-level entry, the raw instances
//     directory and .offline-moves.
func offlineLandingParkWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), createLifetimeTidyWriteCensusInventory()...)
	repins := map[[2]string]string{
		{"internal/host/movesoffline_seal.go", "movesWorker.offlineArchive"}: "3a9ff16a88cb485a76001179343988eb5b0a844892c28f6510d1aaf5e867d57e",
		{"internal/layout/hostsused.go", "HostsFromBoxListing"}:              "fbccd8cf866c4bbe527368ef29e6cfa02211eff70e792e785319ef158e3864f7",
		{"internal/layout/importstorage.go", "ImportPathsClear"}:             "b14b2b63497d6b7bb4b152b62ce9a13f6c9801337fda18a94638edc89039c16b",
	}
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("offline-landing-park-unreadable-env re-pins an unlisted unit")
	}
	return entries
}
