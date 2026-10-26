package provision

// Record-write census entries for retire-window-all-deletes-415 (#415: every
// console record delete marks the canary-retire guard's window), layered on
// edgeAssetCache3WriteCensusInventory (main's newest at 76bd4d3a). Reviewed by
// the branch author and the cross-model reviewer (Astra) with the branch.
// No record write is added and no class changes: each unit below deletes
// the same key on the same ETag as before, now through
// Server.deleteRecordIfMatch, which first notes the record's account and
// app in the console's in-memory deletion log (noteRecordDeletion), then
// calls release.DeleteIfMatch exactly as the unit did.
//   - Server.allocCleanLocked: both stale bodies (its own key, and the
//     previous owner's under plan.ownerAccount/ownerApp) through
//     deleteRecordIfMatch; the inline note it had is folded into it.
//   - Server.allocPrevOwnerCleanLocked: the previous owner's stale body,
//     noted under the account and app parsed from PrevOwnerKey.
//   - Server.deleteUnderRetiredSlot, Server.retireStaleLocked and
//     Server.migrationStepsLocked (the corrupt body): the same deletes,
//     through deleteRecordIfMatch.
//   - Server.retirementStepsLocked notes the deletion at entry (its N1
//     tombstone write, which detach and recovery both reach); its writes
//     are unchanged: record-writer through WriteRecord, as before.
func retireWindow415WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), edgeAssetCache3WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/lifetimes_create.go", "Server.allocCleanLocked", "key-site", "key:RecordKey", "cc587263d87180aad2bbef56f4a4bd94fcf15e57689a56af349cc25e11d6cfd0"},
		{"internal/console/lifetimes_create.go", "Server.allocPrevOwnerCleanLocked", "key-site", "key:ParseRecordKey", "a7234b19c973c64cf871b28bbb7919ea551424b02f54c2ac8ddb5fcb87ef16c3"},
		{"internal/console/lifetimes_create.go", "Server.deleteUnderRetiredSlot", "key-site", "key:RecordKey", "3e98113f58a05931ad03589092b21c6950f8cb40fd2fe5797dea8d0bb7cd6305"},
		{"internal/console/lifetimes_migrate.go", "Server.migrationStepsLocked", "key-site", "key:RecordKey", "4170f91be275bbc4d3d146e432636d53f28dbaf9fe6fb11c46607f9d6de1a224"},
		{"internal/console/lifetimes_retire.go", "Server.retireStaleLocked", "key-site", "key:RecordKey", "3282374a0741dc30178ce64592d80484f6795890c2fb4fc3e6a84a54c7316f5a"},
		{"internal/console/lifetimes_retire.go", "Server.retirementStepsLocked", "record-writer", "key:RecordKey,key:WriteRecord", "6b5e6a9f75006a111b926f8cc96c014c77a1814db7451df49c9a932c8a506d8d"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("retire-window-415 replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
