package provision

// Record-write census entries for durability plan 3a (branch
// durability-3a-escrow; plan
// docs/superpowers/plans/2026-10-30-durability-step3-escrow-fence-restore.md),
// layered on consoleProtectionTabWriteCensusInventory (main's newest at
// b4d8db83). Reviewed by the branch author against the source; the census
// approval is recorded on #280 with the root-read card
// (docs/superpowers/notes/census-proposal-durability-3a-escrow.md). No
// record write is added or reclassified:
//   - internal/layout/plan.go nestedFiles (key-site), re-pinned (Task 1):
//     it builds the same nine paths, byte for byte, through artifactPaths
//     from pubclass.FileBases instead of listing them. The same "instances"
//     literal, the socket's mount-visible run directory (a directory name,
//     not a record): still key-site.
//   - internal/layout/extras.go var platformNames (key-site), re-pinned
//     (Task 4): one more platform name, ".escrow" (the escrow ledgers'
//     directory), so UnattributedEntries never reports it. The same
//     "instances" literal, a directory name: still key-site.
//   - internal/activator/paths.go ExecBackend.pathsFor (key-site) moved
//     whole to ExecBackend.pathsAt (Task 4): pathsFor now only classifies
//     and calls pathsAt, which holds the same body, so the escrow sweep can
//     hand it a classification made against the rows it was given. The same
//     "instances" literal (the nested run directory's name): still
//     key-site, under the new unit name.
//   - internal/console/fleetsecretskey.go Server.fleetHasInstances (Task 6,
//     fix round 1), new key-site: lists one RecordsPrefix key per retained
//     placed app to refuse key replacement. No record body read or write.
func durability3aEscrowWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), rootfsApps6WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/layout/plan.go", "nestedFiles", "key-site", "lit:instances", "39ac6611151b89527e86ed0ae7a61dc400ad33f6c7d5c7627119548d4353f1ef"},
		{"internal/layout/extras.go", "var platformNames", "key-site", "lit:instances", "be1f540599829ff0e62deceec769e716e0ec11c575afdf8f5b66d06bb6535e4e"},
	}
	// moves: a unit whose body moved whole under another name, keeping
	// its class and site kinds.
	moves := []struct {
		from string
		to   censusEntry
	}{
		{"ExecBackend.pathsFor", censusEntry{"internal/activator/paths.go", "ExecBackend.pathsAt", "key-site", "lit:instances", "1b6ac30aeed48d9818da84b8c8638a3931a40af3d47821afac2c90a690206f61"}},
	}
	for _, m := range moves {
		found := false
		for i, e := range entries {
			if e.File == m.to.File && e.Unit == m.from {
				if e.Class != m.to.Class || e.Kinds != m.to.Kinds {
					panic("durability-3a-escrow move changes the class or kinds of " + e.File + ":" + e.Unit)
				}
				entries[i], found = m.to, true
			}
		}
		if !found {
			panic("durability-3a-escrow move of an unlisted unit " + m.to.File + ":" + m.from)
		}
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("durability-3a-escrow re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("durability-3a-escrow re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries, censusEntry{
		"internal/console/fleetsecretskey.go", "Server.fleetHasInstances", "key-site", "key:RecordsPrefix", "1cc1f079e3c2765a10ebcff8e676d8240e41e499bc2e80480ade35e53f24ed4b",
	})
}
