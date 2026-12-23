package provision

// consolePagesWriteCensusInventory is the record-write census for the console
// pages, layered on leaseUnusableBackupWriteCensusInventory, main's newest.
// Reviewed by the branch author. No record write is added anywhere.
//
// Server.pageRecords' body moved to Server.pageRecordsWhole, which also says
// whether every listed record read; pageRecords calls it and drops that. The
// same RecordsPrefix listing and judged reads: still key-site.
func consolePagesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), leaseUnusableBackupWriteCensusInventory()...)
	for i, e := range entries {
		if e.File == "internal/console/remoteinstances.go" && e.Unit == "Server.pageRecords" {
			entries[i] = censusEntry{e.File, "Server.pageRecordsWhole", e.Class, e.Kinds, "b36f5d3062fed7124a5dc254b78a8a9d0726cf54dd0e065a1593909f6d1a4062"}
			return entries
		}
	}
	panic("console-pages replacement of an unlisted unit")
}
