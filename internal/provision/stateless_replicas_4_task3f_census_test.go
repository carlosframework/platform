package provision

// statelessReplicas4Task3FWriteCensusInventory is stateless replicas Plan 4
// Task 3F's review of the record-write census (#511 F11), layered on Task
// 3's. Self-review only; the independent #280 verdict is the controller's.
//
//   - prepareStateless: a hold's pinned wake whose re-read row differs from
//     the row its swap prepared on (the release's build-state write and the
//     stop's next-due write land in between) moves the preparation onto the
//     wake's row, after the prepared row passes statelessCurrent and before
//     the wake's row is checked the same way. It writes no record; its
//     record reference is still the statelessRecordKey observation, now
//     also set to the wake's row.
//   - prepareStatelessRelease: a begin the writer refuses reads as
//     errReplicaObservationBehind (SR-4-C55), not as an unknown result. An
//     error mapping only; the same SetRecordReplicaRelease writes through
//     the coordinator client, and its source holds no record-write site of
//     its own.
//   - No new record writer.
//
// Fix round 1, self-review:
//   - statelessCurrent: its two refusals return errStatelessRowChanged, which
//     is ErrFenced to every caller; the statelessRecordKey reference is
//     unchanged. No record write.
//   - prepareStateless: the rebase also requires the same Incarnation,
//     ServingSeq, HoldOp and Version (sameRowLifetime). Still no record
//     write.
//   - replicaCoordinatorStore.releaseState and Server.handleReplicaRelease:
//     a writer refusal now carries the record's ReplicaDeploy as the same
//     call already read it (replicas.ReleaseRefused; the console's 409
//     body). The write is the same SetRecordReplicaRelease, under the same
//     lock, term and proof checks; the extra is a clone of a value already
//     read. No new read or write path.
func statelessReplicas4Task3FWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessReplicas4Task3WriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/activator/stateless.go", "Service.prepareStateless", "reference", "key:statelessRecordKey", "5feaf2e3e8d7f3c6a2cd2b86aa837bd926d26913dc4a79ae473c5af7a8e50c6b"},
		{"internal/activator/stateless.go", "Service.statelessCurrent", "reference", "key:statelessRecordKey", "bb80cfe535efc3a5b30d4a81ab759242e46dc6fd7bc41de9638e8c01f74cc4dc"},
		{"internal/console/replicacoordinator.go", "Server.handleReplicaRelease", "record-writer", "key:SetRecordReplicaRelease", "69e76952aedbcc5d59316523d687ed9574184de601414ed77a7e9c342a49ee79"},
		{"internal/host/replicacoordinator.go", "replicaCoordinatorStore.releaseState", "record-writer", "key:SetRecordReplicaRelease", "8189624abfbfe7f287b3b35b57ff92abfe3aabadb2d5950b1e8aea79be77e6b7"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			entries = append(entries, r)
		}
	}
	return entries
}
