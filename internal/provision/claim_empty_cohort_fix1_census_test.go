package provision

// plan14ClaimEmptyCohortFix1WriteCensusInventory is the record-write
// inventory for claim-empty-cohort-done's fix round 1, PROPOSED (the ruling
// is owed; docs/superpowers/notes/census-proposal-claim-step8-readiness.md,
// "Fix round 1").
//
//   - Backfill.Done, re-reviewed: it lists the records again (through
//     doneRecords: hostops.Apps and hostops.Records, reads only) immediately
//     before its one Put and once more after the readback. The Put, its key
//     (the backfill manifest) and its If-Match on the collecting etag are
//     unchanged, and it writes no record. Still nonrecord.
func plan14ClaimEmptyCohortFix1WriteCensusInventory() []censusEntry {
	entries := plan14ClaimStep8ReadinessWriteCensusInventory()
	kept := make([]censusEntry, 0, len(entries)+1)
	for _, e := range entries {
		if e.File == "internal/hostops/backfill_publish.go" && e.Unit == "Backfill.Done" {
			continue
		}
		kept = append(kept, e)
	}
	return append(kept,
		censusEntry{"internal/hostops/backfill_publish.go", "Backfill.Done", "nonrecord", "sel:Put", "c8b9e7f6ab7245c3d26fe472bf12ed11da40acb4113aec9567b99280b5a1a219"},
	)
}

// plan14ClaimMergeMovesOfflineWriteCensusInventory was this branch's write
// census with moves-offline's overlay (merged to main as 7af8815) applied on
// top. Since claim-merge-main-3 the chain starts from main's tip
// (movesOfflinePrecopyWriteCensusInventory, which carries moves-offline,
// scan-demand-revival, plans-caps and moves-offline-precopy), so this is a
// pass-through: re-applying the older moves-offline overlay here would undo
// precopy's re-freeze of offlineTakeSeal.
func plan14ClaimMergeMovesOfflineWriteCensusInventory() []censusEntry {
	return plan14ClaimEmptyCohortFix1WriteCensusInventory()
}

// plan14ClaimRosterBindingWriteCensusInventory is the record-write inventory
// for the roster binding build (design-roster-revision-holds.md rev 3 and
// section 7, tasks 1 to 7), PROPOSED (the ruling is owed;
// docs/superpowers/notes/census-proposal-claim-step8-readiness.md, "Roster
// binding"), on top of the merged inventory above. Six key-site units are
// re-reviewed: each compares or produces an installation stamp, which is now
// the box binding (hostactors.BoxBinding) in place of the roster write
// counter. Their kinds are unchanged, none writes an instance or sidecar
// record, and each keeps its class.
//
//   - installRecoveryRemote: the rebind request's successor carries the
//     actor's binding. The request still names the record key and ETag it
//     read; root writes nothing to the record.
//   - servingParkStateDirectory: the actor must carry a binding, and the
//     inventory's stamp must equal it.
//   - executionAuthority: the authority carries the fresh actor's binding.
//   - commitRootInventoryPending: the inventory's stamp must equal the fresh
//     InventoryActor's binding, and a target stamp, when sent, the
//     inventory's (fix round 1, finding 2).
//   - recoverRootInventory: a pending intent stamped under another binding
//     than the startup binding is settled through the guard's
//     SettleObsoleteRootInventory (host-local guard state: the intent
//     cleared, the record quarantined and marked settled), never replayed
//     (fix round 1, finding 1). It reads the inventory version only, and
//     decides obsolescence on the inventory's validated stamp alone
//     (finding 2). A superseded-claim abandonment ends in the same settled
//     state, with the same reconciliation (fix round 2).
//   - rebindRecoveryInventory: the successor and the predecessor inventory
//     must both carry the fresh actor's binding.
//
// Not listed, and not a record write in this census's sense: B3's
// hostguard Guard.SettleObsoleteColdHandover. It rewrites the guard's own
// host-local record (recordDir.write: the <host>.json fence and stamp state
// under root's guard directory) and, through its record callback, the cold
// handover journal (writeColdJournal, under root's retire directory). Neither
// is an instance or sidecar record in the deployment store, and the unit
// names no Put-family method, record-key constructor or record literal, so
// the scanner does not see it, exactly as it does not see its siblings that
// make the same guard write (BeginColdHandover, CompleteColdHandover,
// AbandonColdHandover). hostguard's writeRecord is listed only because its
// name ends in writerecord. The Plan 14 overlay pins the new unit.
func plan14ClaimRosterBindingWriteCensusInventory() []censusEntry {
	replacements := []censusEntry{
		{"internal/host/claimrecovery_remote.go", "claimCrossBoxHandover.installRecoveryRemote", "key-site", "key:RecordKey", "999a89cc8558d09465cbabb455f19a2974cef0ab92935536dcbe68c09db86b8f"},
		{"internal/host/claimservingparksource_linux.go", "servingParkStateDirectory", "key-site", "lit:instances", "3596d8a75440c454d0acfa8033a8bf67cbae0625911925a0bb45140975d55baa"},
		{"internal/host/rootexecution_authority.go", "ClaimRootHTTP.executionAuthority", "key-site", "key:RecordKey,lit:instances", "00818a660276f82be32f4753aae26edc547ef55654c51c6dec81fdd2e9404cdd"},
		{"internal/host/rootinventory.go", "ClaimRootHTTP.commitRootInventoryPending", "key-site", "key:RecordKey", "bb679c624346c0392db6f7dcddbf75aa1d96baf93e614cc509217d2c2a69d24a"},
		{"internal/host/rootinventory.go", "ClaimRootHTTP.recoverRootInventory", "key-site", "key:RecordKey", "877fbabf76173278757f8696582c56e361934986052fa02fce12cec20ce364d1"},
		{"internal/host/rootrecovery_rebind.go", "ClaimRootHTTP.rebindRecoveryInventory", "key-site", "key:RecordKey", "0e9f3ee60e6077c46c5a951be7abe6878ec79f76a71f78872ac9e54d519a66f4"},
	}
	entries := plan14ClaimMergeMovesOfflineWriteCensusInventory()
	for _, replacement := range replacements {
		found := false
		for i, entry := range entries {
			if entry.File == replacement.File && entry.Unit == replacement.Unit {
				if entry.Class != replacement.Class || entry.Kinds != replacement.Kinds {
					panic("roster binding re-pin changes the class or kinds of " + entry.File + ":" + entry.Unit)
				}
				entries[i], found = replacement, true
				break
			}
		}
		if !found {
			panic("roster binding re-pin of an unlisted unit " + replacement.File + ":" + replacement.Unit)
		}
	}
	return entries
}
