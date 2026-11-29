package provision

// publicShareWriteCensusInventory is the public shares slice 1 review of the
// record-write census (#1464): the console's route table (var routeDecls)
// gains two person-only doors, POST /api/cli/shares/{account} (a person mints
// a share link: console DB rows only) and POST /api/cli/system/shares/stop
// (an operator ends one: the console DB and the hub registry's link channel
// and forward row, through unlink). Neither writes or names a record; the
// table's kinds and class are unchanged and only the digest moves.
func publicShareWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), gvisorSlice2WriteCensusInventory()...)
	reviewed := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "bea9abeed9dceac72cc691f254b4cd2558aaae3365361e7a4034138a28621092"},
	}
	for _, r := range reviewed {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			entries = append(entries, r)
		}
	}
	return entries
}
