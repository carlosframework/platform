package provision

// appIconsWriteCensusInventory is the record-write census for branch
// console-app-icons, layered on consolePagesWriteCensusInventory. No record
// write is added or changed. Reviewed by the branch author against the
// source:
//
//   - var routeDecls (internal/console/routedecls.go), re-pinned: four
//     routes, an app's icon read and set in the browser, and set and removed
//     by the CLI. The icon is a row of the console's own database. key-site,
//     as before.
//   - var linkedPolicies (internal/console/linkedpolicy.go), re-pinned: the
//     same routes' policy for a linked app. key-site, as before.
func appIconsWriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/routedecls.go", "var routeDecls"}:       "ef3b9a6ff72fa19979dacbeaa333c478144a018b7fd103fb0688799b94572068",
		{"internal/console/linkedpolicy.go", "var linkedPolicies"}: "9d832213c75e6219992683e7242ef9ec65568db925adbb9a209ef9f9daca1281",
	}
	entries := append([]censusEntry(nil), consolePagesWriteCensusInventory()...)
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("console-app-icons re-pins an unlisted unit")
	}
	return entries
}
