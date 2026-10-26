package provision

// Record-write census entries for nearest-region never-reuse merge B (branch
// nearest-region-b, reworked to offline activation on Paul's cut, #404),
// layered on retireAppLock407WriteCensusInventory (main's chain tip). Reviewed by the branch
// author; the census approval is recorded on #280.
//   - WriteHostsState (provision), new: the one Put of control/hosts-used/@mode.
//     No record key or body: nonrecord. WriteHostsMode writes through it.
//   - recordFacts (console), new: activation's source 1, lists apps/ and reads
//     each record key (IsRecordKey; "sidecars" names the key shape). Reads
//     only: key-site.
//   - Server.hostsTripwire (console), new: the start-up check, lists apps/
//     and control/hosts-used/ and reads each record key with no mark. Reads
//     only: key-site.
//   - HostsFromBoxListing (internal/layout), new: pure mapping of a box's
//     data-directory listing ("instances" is the layout's directory name).
//     No store: key-site.
//   - beforeRecord, refuseDataRecords, migrationRecordHost (root), new:
//     carlos accounts migrate's check before a record copy, and over the
//     whole plan before any write: read the source and destination record
//     keys and refuse a data-kind record. No write of their own: key-site.
//   - Server.createRecordMarked, Server.createSidecarMarked (console),
//     re-pinned: gateDataCreate (S5, S4) before the mark. Their create-only
//     writes are unchanged: record-writer.
//   - Server.allocRecordLocked, re-pinned: a recovery replay of a data-kind
//     allocation marks first, or requires the mark once active. Its
//     create-only WriteRecord is unchanged: record-writer.
//   - Server.createRecordWithLifetimeLocked, re-pinned: passes doorMarked,
//     and gateDataCreate before the mark. Same sites: key-site.
//   - Server.placeAppTarget, re-pinned: S3 first once the history is active
//     or invalidated, and a refusal when the mode cannot be read. Its write
//     sites are unchanged: record-writer.
//   - Server.registerCLIRoutes, re-pinned (merge A's status door's
//     neighbourhood only). Same literals: key-site.
func nearestRegionBWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), retireAppLock407WriteCensusInventory()...)
	for _, r := range []struct{ file, unit string }{
		{"internal/provision/hostsused.go", "WriteHostsMode"},
	} {
		found := false
		for i, e := range entries {
			if e.File == r.file && e.Unit == r.unit {
				entries = append(entries[:i], entries[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			panic("nearest-region-b removal of an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	replacements := []censusEntry{
		{"internal/provision/hostsused.go", "WriteHostsState", "nonrecord", "sel:Put", "5f1b95198e45dedc9715d73a57bfa57cb1305d364895cd981375e0ed3610c8da"},
		{"internal/layout/hostsused.go", "HostsFromBoxListing", "key-site", "lit:instances", "b3c85cf9c369941664a8bdb7dcf1fe92b37c8b5ffd719d963e1f88243712d577"},
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "ddc51fe231e4cb856b4956ab8152695f4c81852d643a8ff3ed20e21d3bc9b318"},
		{"internal/console/lifetimes_create.go", "Server.allocRecordLocked", "record-writer", "key:RecordKey,key:WriteRecord", "302a206cc99aff175e7fe59e8d63c7d25424adad16cfef64f315fce5d19401f4"},
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked", "key-site", "key:RecordKey", "f18477b47f99098a3bd3e3597cc89d1487e7597d0cbb0449a02db5370d4c3ee7"},
		{"internal/console/hostsused_activate.go", "recordFacts", "key-site", "key:IsRecordKey,lit:sidecars", "98c7830b6fb3af8129f9b9d6a8fe27597a9efcecfd44782b209da911f9210771"},
		{"internal/console/hostsused_tripwire.go", "Server.hostsTripwire", "key-site", "key:IsRecordKey,lit:instances,lit:sidecars", "6a503a4b29f7909c45ec6a3e52a33a2e5a8b8b37a816942cabba9fa6f80faeba"},
		{"accounts_hostsused.go", "beforeRecord", "key-site", "key:IsRecordKey", "73e989d07dfde038fd917d004c16d2119afcedf5f76a26e85a6800cf0a950a58"},
		{"accounts_hostsused.go", "refuseDataRecords", "key-site", "key:IsRecordKey", "c7aee0366810562cd3bda840fac75533ec420ce76b277d267216e963f8415114"},
		{"internal/console/hostsused.go", "Server.createRecordMarked", "record-writer", "key:CreateRecord,key:RecordKey", "1c2b1885e944a631a1a7af9bbc3133ff0dbef66cef09eaa8ffaf87519337f3e8"},
		{"internal/console/hostsused.go", "Server.createSidecarMarked", "record-writer", "key:CreateSidecarRecord,key:SidecarRecordKey", "316c654471b9048f246c046b88432f4b679c66249bb1d3fd88b15ea4406474e0"},
		{"accounts_hostsused.go", "migrationRecordHost", "key-site", "lit:sidecars", "709eb800cebb6e9a9fa6ba40caf9bed51ab4ecc81b22676270aab28eefeddbb3"},
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "25cb2b7d4f7d264d8a45e5b9306f8f7f95fe886237fd88b9e4a492d7e66e90e3"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			entries = append(entries, r)
		}
	}
	return entries
}
