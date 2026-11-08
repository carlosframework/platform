package provision

// Record-write census entry for the account home's Getting started card
// (branch design-first-run-next-steps), layered on
// claimSourceWriteCensusInventory (main's newest). Reviewed by the branch's
// fix implementer against git diff main -- internal/console/server.go. No
// record write is added, moved or reclassified:
//   - NewServer: the only change is four registrations,
//     POST /a/{sqid}/getting-started/{hide,show,skip,done}
//     (internal/console/gettingstarted_handlers.go), and their comment.
//     The handlers write the console's SQLite getting_started_marks table
//     only (gettingstarted_store.go); none writes a bucket record. Kinds
//     are unchanged: the existing "instances" literal keeps it a key-site.
func firstRunNextStepsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), claimSourceWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "573178a5ac4a392c58c942cedc0538b58b7796256e276a6f5c1de9566585e826"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("first-run next steps re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("first-run next steps re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
