package provision

// Fix round 2b fences every mutation after an uncertain manifest PUT.
// Commit retains its manifest-only nonrecord classification, removes the
// inflight replacement PUT, and requires a storage read before restaging.
func durability3aBranchFix2bWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), durability3aBranchFixWriteCensusInventory()...)
	repin := censusEntry{"internal/hostfiles/publisher.go", "Publisher.Commit", "nonrecord", "sel:Put", "0a4b61d13263b7f94e9e28d5c07335949b72114e9472de3b3722cf0f262631b1"}
	for i, e := range entries {
		if e.File == repin.File && e.Unit == repin.Unit {
			if e.Class != repin.Class || e.Kinds != repin.Kinds {
				panic("durability-3a fix 2b changes Commit classification")
			}
			entries[i] = repin
			return entries
		}
	}
	panic("durability-3a fix 2b re-pin of unlisted Commit")
}
