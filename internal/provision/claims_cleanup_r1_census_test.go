package provision

// Record-write census entries for claims cleanup R1 (branch
// claims-cleanup-r1: the live slices move out of the claim packages),
// layered on edgeProtection2WriteCensusInventory (main's newest at
// 96564cf3). Reviewed by the branch author; the census owner rules on #280
// with the root-read card.
//   - admitDBRead computes the request's incarnation with
//     provision.Incarnation instead of hostclaim.Incarnation, the same
//     function moved (its golden vectors are incarnation_golden_test.go).
//     Its writes are the same conditional creates under db-reads/ in the
//     deployment bucket: still nonrecord. No write site is added.
func claimsCleanupR1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), edgeProtection2WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apidbforward.go", "Server.admitDBRead", "nonrecord", "sel:Put", "cbdbd19a26552c186e582c80342321d7f74fc9719cd78644e6a3f42f4a41b9cd"},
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
