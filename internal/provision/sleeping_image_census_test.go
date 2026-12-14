package provision

// PublishOver still CAS-writes the box's own verify key, after checking
// the reference and dropping concurrent removals. Only the body fitting
// changed. Same three attempts, no instance record or additional write.
func sleepingImageWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), hostsCheckPending1952WriteCensusInventory()...)
	for i, e := range entries {
		if e.File == "internal/dbverify/dbverify.go" && e.Unit == "PublishOver" {
			if e.Class != "nonrecord" || e.Kinds != "sel:Put" {
				panic("PublishOver classification changed")
			}
			entries[i].Digest = "1c1e121a3f08fd5b14c26af70cfd7e79a858c2de7aa14876a9b48a354dd7535b"
			return entries
		}
	}
	panic("PublishOver missing from record-write census")
}
