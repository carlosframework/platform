package provision

// Record-write census entries for operator-pages (the operator pages: the
// background job registry, jobs.go), layered on
// usageAttribution390WriteCensusInventory (main's newest at 0a32ce38).
// Reviewed by the branch author. No record write is added, removed or
// reclassified; every write call, its key, its body and its CAS are as
// before. Each unit below is re-pinned because its body changed around its
// sites:
//   - Server.auditRunEnd: a jobFailed line beside the audit marker Put's
//     failure log. Same Put: nonrecord.
//   - Server.sweepExpireQueued, Server.sweepLostRun, Server.sweepTerminalRun
//     (run sweep, now run under jobs.Run): a jobFailed line beside each
//     failure log. Same SetRecordRun calls: record-writer.
//   - Server.abandonSeed (seeds pass, under jobs.Run): a jobFailed line
//     beside the abandon failure log. Same SetRecordSeed: record-writer.
//   - Server.allocCleanLocked, Server.allocPrevOwnerCleanLocked,
//     Server.allocRecordLocked, Server.deleteUnderRetiredSlot (lifetimes):
//     jobFailed lines beside the "(pending)" logs; allocRecordLocked names
//     the landed incarnation when the re-read had no error. Same
//     deleteRecordIfMatch keys and the same create-only WriteRecord.
//   - Server.migrationStepsLocked, Server.migrationFinishLocked: their logf
//     also calls migrationJobFailed, and settleMigration takes ctx (it
//     writes only the console's own SQL row). Same RecordKey and the same
//     WriteRecord in migrationFinishLocked.
//   - Server.migratePreLifetimeRecords: a jobFailed line beside the
//     per-host failure log. Same RecordKey listing: key-site.
//   - Server.retireRecordWithLifetimeLocked: a jobFailed line beside the
//     "migrate it first" log. Same RecordKey: key-site.
//   - Server.retirementStepsLocked: each "(pending)" log-and-return is the
//     pending helper (the same log text, plus jobFailed), and settleRetirement
//     takes ctx. Same tombstone WriteRecord, key and CAS: record-writer.
//   - NewServer: the job registry, alertsNow and the last-seen map in the
//     Server literal, and the operator pages' GET routes (/static/,
//     /fleet/...). Same "instances" route literals: key-site.
func operatorPagesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), usageAttribution390WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apirunsfollow.go", "Server.auditRunEnd", "nonrecord", "sel:Put", "719ff6a6da391152feec348d364d4587556d388bef7e3a4cb6123376b22cdef7"},
		{"internal/console/runsweep.go", "Server.sweepExpireQueued", "record-writer", "key:SetRecordRun", "0db76cc0477f077dfef91990a2c4324339db00f6158e00a61f5804dab7d7b636"},
		{"internal/console/runsweep.go", "Server.sweepLostRun", "record-writer", "key:SetRecordRun", "e525f7c4cd3a5d50419548da1656d327ffc0ac4108b146898d0fdde30ebb194b"},
		{"internal/console/runsweep.go", "Server.sweepTerminalRun", "record-writer", "key:SetRecordRun", "725638feedd82cc6aea59a19e5a0a16625f96636c9ab5d4ed8c6ad9a6a2b2951"},
		{"internal/console/seedsweep.go", "Server.abandonSeed", "record-writer", "key:SetRecordSeed", "18130dd2ed43afeb1313aa13c86336b5f441ab4ca482344f0ea48a6478a1535e"},
		{"internal/console/lifetimes_create.go", "Server.allocCleanLocked", "key-site", "key:RecordKey", "671ae812ca5e058c27bdf368a5cdfb4165e0d414a3ae607e3b3f66c7552c90cf"},
		{"internal/console/lifetimes_create.go", "Server.allocPrevOwnerCleanLocked", "key-site", "key:ParseRecordKey", "5b54d1a4f9e7314ba70072e91d8f641503da97a42d016f8dcad1a21f832cd5f4"},
		{"internal/console/lifetimes_create.go", "Server.allocRecordLocked", "record-writer", "key:RecordKey,key:WriteRecord", "0a307bc8243aaafc6545102d97d66312d73722128e3e78a1ddaef0e91cd46603"},
		{"internal/console/lifetimes_create.go", "Server.deleteUnderRetiredSlot", "key-site", "key:RecordKey", "3fcb5cb285e42db1823c06d968a6240672df2bf18d5fddc3a5fe348f3620779d"},
		{"internal/console/lifetimes_migrate.go", "Server.migratePreLifetimeRecords", "key-site", "key:RecordKey", "f0204318e9a10bfbef70c7f156bec4a8f93fc0c49ae144d5a56290ec05179aab"},
		{"internal/console/lifetimes_migrate.go", "Server.migrationFinishLocked", "record-writer", "key:RecordKey,key:WriteRecord", "9619d5466e2ad35edf044def6c6de2f4f62d2e94c66dc7d1ce403df8dbbed0d0"},
		{"internal/console/lifetimes_migrate.go", "Server.migrationStepsLocked", "key-site", "key:RecordKey", "9d8e5d8c2ef0c9b9ffe3c131deb7816e5f5982aae2a05c3a513bfd6f47c8b628"},
		{"internal/console/lifetimes_retire.go", "Server.retireRecordWithLifetimeLocked", "key-site", "key:RecordKey", "6f2aea3239588154c58d7cbed7caea5cc3af19ae3bfa4def554d87dfc235063f"},
		{"internal/console/lifetimes_retire.go", "Server.retirementStepsLocked", "record-writer", "key:RecordKey,key:WriteRecord", "37262ef85920c52639c0f98cbb754d5c5b774f4ce6c95e13ac7b3fd40d65f2f5"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "5ff085422cad0c3c970620e42c27b07463008a94a3e544ff1c522bd88707a544"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("operator-pages replacement reclassifies " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("operator-pages replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
