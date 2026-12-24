package provision

// consoleBackupWriteCensusInventory is the record-write census for branch
// console-db-backup, layered on mediaConversionProgressWriteCensusInventory. Reviewed by
// the branch author against the source:
//
//   - putOwner (internal/consolebackup/owner.go), added: writes the one fixed
//     key control/console-db/owner.json, which names every copy of the console
//     database beside it. No instance or sidecar record. nonrecord.
func consoleBackupWriteCensusInventory() []censusEntry {
	return append(mediaConversionProgressWriteCensusInventory(),
		censusEntry{"internal/consolebackup/owner.go", "putOwner", "nonrecord", "sel:Put", "f931648d4c94d874fe053091792089085b8d9fc67bf145c954e9452aa015785c"})
}
