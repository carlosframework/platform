package provision

// Record-write census entries for instance restore (#658), layered on
// firstRunNextStepsWriteCensusInventory (the inventory TestPlan9B8RecordWriteCensus
// used before this branch). Reviewed by the branch author and the
// cross-model reviewer (Astra) with the branch. No record write is added and
// no class or kind changes:
//   - Server.createRecordWithLifetimeLocked (Task 3): keeps the mark step's
//     observation (markForCreate now returns it) and sets the allocation's
//     restore_origin from it before BeginAllocation. A SQL column only; no
//     new bucket write. key-site / key:RecordKey, as before.
//     Task 6 adds a restore's deciding restoreProof after the regional
//     recheck (a duplicate is ErrCASConflict, any refusal a hostsUsedError,
//     nothing written), lets an eligible restore pass markForCreate's S1,
//     sets the allocation's restore_of (SQL), and swaps S1 for C2 on an
//     ordinary create when restoreHint finds a restore would pass. It reads
//     only (the mark, slot, record, SQL rows, the staging list); the record
//     it writes is the same create's, through the same allocation path.
//     For a restore, gateDataCreate (S5, S4) runs before the deciding
//     restoreProof and not again at the mark (review round 1, P2); reads
//     only. key-site / key:RecordKey, as before.
//   - Server.retireRecordWithLifetimeLocked (Task 4): passes the captured
//     body (obs.Raw at RecordETag; nil after a same-call migration) to
//     BeginRetirement as RecordBody. A SQL column only; the same record key.
//     key-site / key:RecordKey, as before.
//   - Server.retirementStepsLocked (Task 4): marks the row restorable
//     (MarkRetirementRestorable, SQL) when N1's write lands or a proven
//     tombstone is observed, before N2/N3, and is pending if that update
//     fails. Its one record write is the same N1 tombstone through
//     WriteRecord on the same captured ETag. record-writer /
//     key:RecordKey,key:WriteRecord, as before.
func instanceRestore658WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), firstRunNextStepsWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked", "key-site", "key:RecordKey", "e338351f788f6cded8733a1abaa02e1c87befcd04e54594d62f4e2f22a4928dc"},
		{"internal/console/lifetimes_retire.go", "Server.retireRecordWithLifetimeLocked", "key-site", "key:RecordKey", "e5b8fe974a0c6c21e08e059ec6baab1c569766d90c8a84aff405f02cdc51ba37"},
		{"internal/console/lifetimes_retire.go", "Server.retirementStepsLocked", "record-writer", "key:RecordKey,key:WriteRecord", "e5bc1a1ef3ddba02c75217b18a71155f5fdbb82c67494cb60c57021ef05f2252"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("instance-restore-658 replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
