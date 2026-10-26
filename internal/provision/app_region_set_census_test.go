package provision

// Record-write census entries for branch app-region-set (carlos apps
// region: changing an app's stored region, the default for its new
// instances), layered on regionLabelsWriteCensusInventory (main's newest at
// the branch point b1d00ca7). Reviewed by the branch author; the root-read
// card is docs/superpowers/notes/census-proposal-app-region-set.md. No
// record write is added anywhere and no class or site kind changes: the
// change writes the console's own apps row in SQLite, never a record.
//   - Server.registerCLIRoutes: registers GET and PUT
//     /api/cli/apps/{account}/{app}/region (appregionset.go). Same
//     "instances" and "sidecars" literals: still key-site.
//   - NewServer: registers POST /a/{sqid}/apps/{app}/region. Same
//     "instances" literal: still key-site.
func appRegionSetWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), regionLabelsWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "390e86260d25e9bf4968d5268a3d4842656c6594cbd497397302ece8b61e3a26"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "b9b22ee5933f80618afa83e46c228632af67a7d2e5a15d3dae4a11dddff4bf77"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			entries = append(entries, r)
		}
	}
	return entries
}
