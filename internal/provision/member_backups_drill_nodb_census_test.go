package provision

// memberBackupsDrillNodbWriteCensusInventory is the review of the restore
// drill's no-database fix (member-backups-drill-nodb, #898) of the
// record-write census, layered on staticSiteGeo962WriteCensusInventory.
//
// The drill now records the hosts it left out for having no database in a
// new, additive field of its own record, left_out, beside hosts. Two units
// are re-digested; no record write is added and no class or kind changes.
// Neither touches an instance record or a sidecar:
//   - dbverify.PublishOver: the same Get-then-CAS Put of
//     dbverify.KeyFor(rec.Box), three attempts, with the same
//     ErrInvalidRef refusal. Inside each attempt the hosts the caller knew
//     that the record in the bucket no longer has, in hosts or in
//     left_out, are deleted from rec's hosts and left_out both. It writes
//     nothing else and no record path. nonrecord / sel:Put, as before.
//   - dbverify.RemoveHost: the same load, delete and CAS Put of box ref's
//     own record at KeyFor(ref) inside each attempt; it now deletes the
//     host from left_out as well as from hosts, and does nothing when it is
//     in neither. Other boxes' records are never touched. nonrecord /
//     sel:Put, as before.
func memberBackupsDrillNodbWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), staticSiteGeo962WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/dbverify/dbverify.go", "PublishOver", "nonrecord", "sel:Put", "ffbd3d714522880a236b80fa45136872739d864305243979bf181e17057ee7dd"},
		{"internal/dbverify/dbverify.go", "RemoveHost", "nonrecord", "sel:Put", "78aad0af7e4d298fd00814984f0bd9e4ecce9d95b8007e11658b75b7e8e14779"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("member-backups-drill-nodb census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("member-backups-drill-nodb census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
