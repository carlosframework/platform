package provision

// Whole-branch fix round 1 for durability 3a. Publisher.Commit keeps the
// same manifest PUTs and the same nonrecord classification. Its existing
// recovery GET error now carries CommitRecoveryReadError so the caller can
// refuse launch. No record key or write authority is added.
func durability3aBranchFixWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), durability3aEscrowWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/hostfiles/publisher.go", "Publisher.Commit", "nonrecord", "sel:Put", "1c1d647c9a6cdca840b8d0fd50765b98aa650fe561e654c57912aab1ffd07cf1"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("durability-3a branch fix re-pin changes class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("durability-3a branch fix re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
