package provision

// fleetSeededCreate1WriteCensusInventory is the record-write census for
// slice 1 of seeded instances on a customer fleet (#1139, branch
// fleet-seeded-create-1: file seeds on a region), layered on
// domainsPlan2aWriteCensusInventory (main's newest at the merge of
// origin/main 40d86b44c; platformAccounts1WriteCensusInventory at branch
// time).
// Reviewed by the branch author against the source. No class or site kind
// changes; two units are new, and one site moved to a new unit.
//
// New:
//
//   - Server.abortFileSeed (internal/console/seedfile.go): moves a file
//     seed to aborted with a reason through the record CAS
//     (provision.SetRecordSeed with SeedAbortFileUploadBecause), which acts
//     only while that seed id is still reserving; then bumps the serial.
//     It is the file seed begin's abort after a write (a failed record
//     write, store provisioning, a sibling's apex) and the upload's
//     length/sha256 mismatch abort in spoolImport (Paul, 2026-11-20).
//     record-writer / key:SetRecordSeed, as runImportUpload's own abort.
//     beginFileSeed itself writes through createSeedRecord, and spoolImport
//     through abortFileSeed, so neither has a site of its own.
//
//   - Server.fileSeedDeleteRule (internal/console/seedfile.go, slice 1
//     review P2-1): the delete door's rule for a file seed that never
//     became ready. Reserving: SetRecordSeed with
//     SeedAbortFileUploadBecause (a CAS that acts only while it is still
//     reserving), then the serial and a 202 with FS-13. Aborted: the same
//     202, no write. Rolled-back: finishSeed (through finishImport), which
//     deletes the record after its store, snapshot and replica.
//     record-writer / key:SetRecordSeed, as importDeleteRule.
//
// Re-pinned:
//   - Server.runImportUpload (console): dispatches on the seed's kind. A
//     file seed aborts with SeedAbortFileUploadBecause and lands with
//     SeedPublishFile (reserving to ready), then bumps the serial; an
//     import keeps SeedAbortUploadBecause and SeedUploaded. The same
//     SetRecordSeed writes, the same put to the data bucket at
//     seeds.SnapshotKey.
//   - Server.handleAPIImportStopped, Server.handleAPIImportCommit,
//     Server.handleAPIImportAbort (console): importGate takes upload=false,
//     so a file seed is refused there (SD-N59) as before; their writes are
//     unchanged.
//   - Server.finishSeedOnce (console): a file seed's finish deletes the
//     region replica as a --from seed's does (KindFile beside
//     KindReplica); deleteSeedReplica's own rail is unchanged. A read of
//     the record key, as before.
//   - Reconcile (provision): Task 4's abortRetiresRow(rec) in place of the
//     inline replica check, so an aborted file seed's row is retired
//     before its rollback, as --from's. The key site is unchanged.
//   - apiSession.instanceDelete (root CLI): moved from apimode.go to
//     instances_delete.go (slice 1 review), where it now calls
//     apiSession.instanceDeleteAnswer, which holds the DELETE of
//     /instances/<host> it held and also reads a 202's FS-13 sentence. The
//     entry follows the site: instanceDeleteAnswer, key-site /
//     lit:instances as before; instanceDelete has no site of its own.
//   - finishAbortedSeed (provision): Task 4, a file seed's purge of its
//     marked local snapshot runs as --from's; the same SetRecordSeed to
//     rolled-back.
func fleetSeededCreate1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), domainsPlan2aWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/apiinstanceimport.go", "Server.handleAPIImportAbort", "record-writer", "key:SetRecordSeed", "149b2356c0e65cd2c348873d9892b07b48e8dace9eecc6d8e43ebc862da6e5a9"},
		{"internal/console/apiinstanceimport.go", "Server.handleAPIImportCommit", "record-writer", "key:SetRecordSeed", "7d2c05814ee90e4981a09edd80378f852355d1ee3b247f2e192c51d694208131"},
		{"internal/console/apiinstanceimport.go", "Server.handleAPIImportStopped", "record-writer", "key:SetRecordSeed", "31e821dd3111fdba5dc09c33338deb7944ab44f06d8ba4cd5a3ed11430397fc0"},
		{"internal/console/apiinstanceimport.go", "Server.runImportUpload", "record-writer", "key:SetRecordSeed", "c84fc2edd41a2b5265ee990b4f0f9fdbe8cbb8de6e392957770c7ab341e94b27"},
		{"internal/console/seedfinish.go", "Server.finishSeedOnce", "key-site", "key:RecordKey", "597f1f6dbbd8a8d72a6e34d29671e03252eab4e81fb9cf1e9f1ced62fb338920"},
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:RecordKey", "684e5d0a0c9bd33c9b99c8b1bf7f10180df09344ee6884ebb67313affe25dace"},
		// Slice 1 review P2-1: a file seed that never became ready goes to fileSeedDeleteRule, not the ordinary delete; import and every other record unchanged.
		{"internal/console/apiinstanceimport.go", "Server.importDeleteRule", "record-writer", "key:SetRecordSeed", "42cc7609d4a442eae2d2f93f19f9322b15febb711c704aef28cf340ffc5468a6"},
		{"internal/provision/seedreconcile.go", "finishAbortedSeed", "record-writer", "key:SetRecordSeed", "0fc8fcbd23d702ad1374f2343707fbfbbae0760a1dfe674e4c83ddcdae1b07bf"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fleet-seeded-create-1 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("fleet-seeded-create-1 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	// apiSession.instanceDelete moved from apimode.go (the ratchet record's
	// apimode.go move) and its DELETE site into instanceDeleteAnswer in
	// instances_delete.go: same class and kinds, the new unit's digest.
	moved := false
	for i, e := range entries {
		if e.File == "apimode.go" && e.Unit == "apiSession.instanceDelete" {
			if e.Class != "key-site" || e.Kinds != "lit:instances" {
				panic("fleet-seeded-create-1 census: classification changed for apiSession.instanceDelete")
			}
			entries[i] = censusEntry{"instances_delete.go", "apiSession.instanceDeleteAnswer", "key-site", "lit:instances", "cfd550d41c1c0fec7c7697aee74f46105861d7bdf19100b273ffde02e08023d8"}
			moved = true
		}
	}
	if !moved {
		panic("fleet-seeded-create-1 census: apiSession.instanceDelete is not in the base inventory")
	}
	return append(entries,
		censusEntry{"internal/console/seedfile.go", "Server.abortFileSeed", "record-writer", "key:SetRecordSeed", "9098c1c4ca105896f2ac3275d7ab0044527b95be69ca15de41179a3b340c542e"},
		censusEntry{"internal/console/seedfile.go", "Server.fileSeedDeleteRule", "record-writer", "key:SetRecordSeed", "581cc2dc1de31018c1bd6f3f04866a201d7dee6b1474a383231f5f9937656cc9"},
	)
}
