package provision

// Record-write census entries for #446 (branch fresh-box-446), layered on
// consoleSlowWritesWriteCensusInventory (main's newest at 20a82670).
// Reviewed by the branch author against the source; the census approval is
// recorded on #280 with the root-read card
// (docs/superpowers/notes/census-proposal-fresh-box-446.md). The one entry
// is a re-pin: the class and the site kinds are unchanged, only the source
// moved. No unit joins or leaves the inventory.
//   - bootstrapWith (host), re-pinned: a live bootstrap runs
//     systemd-tmpfiles --create on the conf it just wrote before it arms any
//     unit. The same "instances" literal (a directory name, not a record):
//     key-site.
func freshBox446WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), consoleSlowWritesWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/host/bootstrap.go", "bootstrapWith", "key-site", "lit:instances", "f140d3f7c5f9569b094a55936a584becac8b3d7606ee9beff1713c141091f05e"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fresh-box-446 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("fresh-box-446 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
