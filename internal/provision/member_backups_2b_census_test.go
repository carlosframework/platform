package provision

// memberBackups2bWriteCensusInventory is the member backups slice 2b
// (#898) review of the record-write census, layered on
// memberBackupsDrillNodbWriteCensusInventory (the tip on main when 2b was
// re-based, 2026-11-13). Slice 2b's console reads restore
// tests and dates an instance's current copy from its record (copySince);
// the two writes that change Region outside a guarded move now date that
// change on the record they already write.
//
// Two units are re-digested; no record write is added and no class or kind
// changes:
//
//   - SetRecordRegion: inside its existing updateRecord mutation, when the
//     region changes (the branch that already clears FleetBox and
//     FleetBoxAt), it also sets RegionChangedAt to the current UTC time. A
//     same-region write leaves it as read. The same record, key and CAS;
//     the same refusals before any change. record-writer /
//     key:SetRecordRegion,key:updateRecord, as before.
//
//   - var routeDecls: slice 2b adds two route rows, the operator page
//     GET /fleet/backups and the system door GET /api/cli/system/backups.
//     Its key literals are unchanged (lit:instances,lit:sidecars); no
//     record write. key-site, as before.
//
// MoveComplete (the legacy move's cut) sets RegionChangedAt in the same
// mutation that flips Region; it names no key or writer, so it has no row
// here. Record gains the field region_changed_at (omitted when zero).
func memberBackups2bWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), memberBackupsDrillNodbWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/provision/provision.go", "SetRecordRegion", "record-writer", "key:SetRecordRegion,key:updateRecord", "d83bfb0b5ae6a619aa1171b113124926615527378f54c0a185f4e759ccee727d"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "380b1d6e75008bba35f2dd6a5a80ae7b738dff523c071e87ad3ed56798131b58"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("member-backups-2b census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("member-backups-2b census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
