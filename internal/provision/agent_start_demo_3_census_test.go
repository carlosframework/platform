package provision

// Part 3b source review: both units retain their existing key-site class.
// Reconcile adds the claim hold to its existing hold decision; no new store
// write or record key. runningThings was changed by Task 2: it records hosts
// already counted, then adds the outstanding SQL claim reservations. Its
// only object-store access remains the same bounded prefix lists. Neither
// unit bypasses WriteRecord. Part 3d also reviews Part 3c's main dispatch:
// __demo-snapshot accepts no arguments, runs the fixed non-root worker and
// returns before public dispatch. The instances/sidecars literals and their
// calls are unchanged; no new record write. Independent review is pending.
// Tasks 4/5 self-review, independent approval remains with the controller.
// The seed upload writes only SnapshotKey through PutObjectFrom; its record
// transition uses SetRecordSeed. Other new record writers use the typed seed
// API or WriteRecord. finishDemoClaimAbort excludes record keys from purge.
// finishSeedOnce and journalPass retain their key-site classes: claim seeds
// add refusal/cleanup checks, not a second record Put primitive.
// Reconcile closes an orphan seed's gate and proves local cleanup before
// deleting its registry row. WriteRecord keeps its sequencing/CAS rules;
// its scoped hold writer can change only a bound demo's own claim hold.
// Task 6 self-review: publishDemoMoved writes only the fixed signed snapshot
// key. BumpChangeIndex passes Put to the existing CAS loop, whose sole write
// is control/changes.json. finishDemoClaim keeps its typed SetRecordSeed call;
// only the moved publisher call changes. Independent approval is pending.
func agentStartDemo3WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), demoAPISiteRouteWriteCensusInventory()...)
	for _, next := range []censusEntry{
		{"internal/release/changeindex.go", "BumpChangeIndex", "nonrecord", "sel:Put", "857da9ea14d535d0362ab1b5878efc577e45f4bbf655a33e59baa1a40b8ff132"},
		{"internal/console/demo_claim_moved.go", "Server.publishDemoMoved", "nonrecord", "sel:Put", "f229655ba4a335ab5c48bea6132270f1c3ab1fc1cbe1fa8c220894b860e02c74"},
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "10fd9b177a6bfbf46dac51134a3b1db2212c234ff9e35035c08de329bf505545"},
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "e31dcb19a6022bbaf69e69736666a2f48991db5d5bfd1c8ed5b4680f0c738ed1"},
		{"internal/console/plancaps.go", "Server.runningThings", "key-site", "key:ParseRecordKey,key:RecordsPrefix", "5079fd758e620905ab39fdfe6b44ac1214ab155abb988b0edfa395a2a6d83aab"},
		{"internal/console/seedfinish.go", "Server.finishSeedOnce", "key-site", "key:RecordKey", "a6b0b3fa6002e4266dda8d97338fd087b48bb405a437ce0b43f8f72a5b580772"},
		{"internal/provision/record_sequence.go", "WriteRecord", "record-primitive", "key:IsRecordKey,key:WriteRecord,key:preparedRecordKey,sel:Put", "662234cef59a4fafa59dc0c2e46d3b081872e044da7e756573113bcf8fa6aa48"},
		{"internal/provision/seedreconcile.go", "journalPass", "key-site", "key:RecordKey", "61c3ba65d7fbe5c1f9a129c2320033d11f2a07a24e8e97a93321ace338fb9dd3"},
		{"internal/console/demo_claim_seed.go", "Server.publishDemoClaimSeed", "foreign-recordkey", "key:SetRecordSeed,sel:PutObjectFrom", "9f14bb92e70c1a19c84c04b716d01a07b28039f79d17924d5c95d181c467acda"},
		{"internal/console/demo_claim_seed.go", "Server.requestDemoClaimSeedAbort", "record-writer", "key:SetRecordSeed", "94501d591a5a7ce4eda8b291530928967da3b5aec43d80608682c9d11a2137ad"},
		{"internal/console/demo_claim_transfer.go", "Server.finishDemoClaim", "record-writer", "key:SetRecordSeed", "629199506ee6cfe45680baaa41fcd34abf3ab78b2a289ac5d5f2bf9d8349ecd5"},
		{"internal/console/demo_claim_transfer.go", "Server.finishDemoClaimAbort", "key-site", "key:IsRecordKey", "ad2e5ad2046445529c09ee4054ccb1587849c2f1c6a037a84cfc7f44a6981224"},
		{"internal/provision/demo_claim_hold.go", "SetDemoClaimHold", "record-writer", "key:RecordKey,key:WriteRecord", "d9e48616f87d7c42a4e590ca069b7d53346600c86d353059785a61cd50d57f4b"},
		{"internal/provision/demo_claim_seed.go", "abortDemoClaimSeed", "record-writer", "key:SetRecordSeed", "d12bbba6be4f28897d11d1d916229373ca4a4a69585c39fcb6e685ee66c7735d"},
	} {
		found := false
		for i, old := range entries {
			if old.File == next.File && old.Unit == next.Unit {
				entries[i] = next
				found = true
				break
			}
		}
		if !found {
			entries = append(entries, next)
		}
	}
	return entries
}
