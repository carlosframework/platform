package provision

// Record-write census entries for db region forward plan 3 (carlos db
// pull), layered on plans3aWriteCensusInventory (main's last at 0d9e81dc).
// census-ruling-db-region-forward-3, accepted in full by the census owner on
// #280, 2026-10-23 (docs/superpowers/notes/census-proposal-db-region-forward-3.md).
// admitDBRead now admits a pull beside a query and audits it with its own
// detail; its writes are the same conditional creates under db-reads/ in
// the deployment bucket (the request, the queue entry), never an instance
// or sidecar record: still nonrecord. No write site is added.
func dbRegionForward3WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), plans3aWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apidbforward.go", "Server.admitDBRead", "nonrecord", "sel:Put", "3f657a9ad3b11512944ad557573bd59adf257e3fd3fe9cad9fc10a974658328b"},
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
