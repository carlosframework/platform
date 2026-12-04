package provision

// markerLegs1682WriteCensusInventory is the #1682 M2 review of the
// record-write census: two record writers keep their kinds and class, and
// only their digests move.
//
//   - bucketRunSink.Pickup (internal/host/runrelay.go): its one
//     SetRecordRun(RunPick) now runs under context.WithTimeout(ctx,
//     pickupCASBound), cancelled right after; pickedAnyway's read-back keeps
//     the caller's context. The same key, the same transition, no new write.
//   - runsWorker.closeInterrupted (internal/host/runs.go): its body runs
//     under context.WithTimeout(ctx, runReadBound); the same result write and
//     SetRecordRun(RunFinish), no new write.
func markerLegs1682WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), h3m2BulkBindWriteCensusInventory()...)
	for _, reviewed := range []censusEntry{
		{"internal/host/runrelay.go", "bucketRunSink.Pickup", "record-writer", "key:SetRecordRun", "92a93061e5f6cd4c00c05401ec8a6f396a89db0e8749b915ef0f94d1f8dafe7a"},
		{"internal/host/runs.go", "runsWorker.closeInterrupted", "record-writer", "key:SetRecordRun", "1e01c4233025d1c6eea964fddd5bf10004556799de099feec3407ac3ee39d3ca"},
	} {
		found := false
		for i, e := range entries {
			if e.File == reviewed.File && e.Unit == reviewed.Unit {
				entries[i], found = reviewed, true
			}
		}
		if !found {
			entries = append(entries, reviewed)
		}
	}
	return entries
}
