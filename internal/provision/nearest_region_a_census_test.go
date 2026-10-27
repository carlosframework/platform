package provision

// Record-write census entries for nearest-region never-reuse merge A (branch
// nearest-region-a, plan docs/superpowers/plans/2026-10-26-nearest-region-never-reuse.md
// Tasks 2-4), layered on appRegionSetWriteCensusInventory (main's newest at
// 25bfb7a5). Reviewed by the branch author; the census approval is recorded
// on #280 with the root-read card
// (docs/superpowers/notes/census-proposal-nearest-region-a.md).
//   - WriteRecord, re-pinned: it now refuses an in-place write that changes
//     the record's kind (checkKindUnchanged), except a create from {} or a
//     tombstone. Its one Put is unchanged: still the record-primitive.
//   - MarkHostUsed, WriteHostsMode, WriteHostsFloor, new: each Puts one
//     object under control/hosts-used/ (a hostname's mark, @mode, @floor).
//     No record key, no record body: nonrecord.
//   - Server.createRecordMarked, Server.createSidecarMarked (console), new:
//     the hostname history's mark (markBeforeCreate, a create-only Put under
//     control/hosts-used/ through provision.MarkHostUsed), then the same
//     create-only CreateRecord / CreateSidecarRecord the doors called
//     before. On a conflicting mark once active they read the door's own
//     record key (RecordKey / SidecarRecordKey) to answer a duplicate as the
//     write would. record-writer.
//   - Server.handleAPIInstanceCreate, Server.createSeedRecord,
//     Server.handleAPISidecarCreate: their CreateRecord and
//     CreateSidecarRecord calls moved into the two units above, so they no
//     longer name a write site and leave the inventory.
//   - Server.createRecordWithLifetimeLocked, re-pinned: it marks a data
//     kind's hostname (markForCreate) before BeginAllocation. Same
//     RecordKey site: still key-site.
//   - Server.registerCLIRoutes, re-pinned: it registers GET
//     /api/cli/system/hosts-used/status (plan Task 4), a read-only operator
//     door. Same "instances" and "sidecars" literals: still key-site.
func nearestRegionAWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), appRegionSetWriteCensusInventory()...)
	for _, r := range []struct{ file, unit string }{
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceCreate"},
		{"internal/console/apiinstanceseed.go", "Server.createSeedRecord"},
		{"internal/console/apisidecars.go", "Server.handleAPISidecarCreate"},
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
			panic("nearest-region-a removal of an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	replacements := []censusEntry{
		{"internal/console/hostsused.go", "Server.createRecordMarked", "record-writer", "key:CreateRecord,key:RecordKey", "a6f3c61d177171b3b1100ac178e0f84dd195eb9294aee117b64264c2a09be12d"},
		{"internal/console/hostsused.go", "Server.createSidecarMarked", "record-writer", "key:CreateSidecarRecord,key:SidecarRecordKey", "3df0c9053fcd071af9a371cf70413ab9ed99dedc9d3bc0bd69b1821cb2ab2b3a"},
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "25cb2b7d4f7d264d8a45e5b9306f8f7f95fe886237fd88b9e4a492d7e66e90e3"},
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked", "key-site", "key:RecordKey", "c3b601f16c8ceeb03f7a9512d9c079ad2eadb5414036beeeb032fd622b587a92"},
		{"internal/provision/hostsused.go", "MarkHostUsed", "nonrecord", "sel:Put", "439f9ca1443f2c815f2ddb18b4732285d236d745fb660de66dc3a175b4532fd3"},
		// Re-digested for nearest-region-followups (#442, census-ruling-nearest-region-followups): a floor with an empty commit is refused before the Put, which is unchanged. No record key.
		{"internal/provision/hostsused.go", "WriteHostsFloor", "nonrecord", "sel:Put", "bafbd7294aec67c69a614209b37d010eb1f4940aee5d68d4c56b14211394fee6"},
		{"internal/provision/hostsused.go", "WriteHostsMode", "nonrecord", "sel:Put", "21147fa65d21d7a074589ca4ea6cf2ec9852a7ab42ca3acaac429562d8f22146"},
		{"internal/provision/record_sequence.go", "WriteRecord", "record-primitive", "key:IsRecordKey,key:WriteRecord,key:preparedRecordKey,sel:Put", "d58d11066b4e4445e4295170de0f4aec1d9c8c046f1a9fc4cd79fc6e6353d527"},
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
