package provision

// The managed-box-lapse record-write census overlay (#457): plangrace.go's
// capID const block gains capUnpaidBoxes, a cap row in the console's own
// database. No record write is added.
func managedBoxLapseWriteCensusInventory() []censusEntry {
	const unit = "internal/console/plangrace.go:const#1"
	entries := append([]censusEntry(nil), undoKeepsDataWriteCensusInventory()...)
	for i, e := range entries {
		if e.File+":"+e.Unit == unit {
			entries[i].Digest = "3a03acf2ecce690a5893f673f350de40cb72e46874d9c6a04ec4b87cb65e5e0c"
			return entries
		}
	}
	panic("managed-box-lapse re-pins an unlisted unit")
}
