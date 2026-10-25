package provision

// Record-write census entries for plans 3b (plans-3b-never-sleep), layered
// on wakeLatency3WriteCensusInventory (main's last at the branch's merge).
// handleAPISidecarCreate gains one early return after the sidecar-count cap:
// under a plan, an app whose sidecar manifest says hibernate:false is refused
// a new sidecar on shared boxes (Astra plans-3b finding 3). Its write is
// unchanged: the same CreateSidecarRecord create-only write, or the
// host-claim create. No write site is added; the refusal writes nothing.
// ListSidecarRecordsStrict is a new key site, not a writer: it lists the
// app's sidecar records under SidecarsPrefix, as ListSidecarRecords does,
// with no cap and failing on any unreadable record (round 2 finding 1).
func plans3bWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), wakeLatency3WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apisidecars.go", "Server.handleAPISidecarCreate", "record-writer", "key:CreateSidecarRecord", "77b9512efbfee3839265e83e671c00dbd97921460b115ef936eed810fcc409a7"},
		{"internal/provision/sidecar.go", "ListSidecarRecordsStrict", "key-site", "key:SidecarsPrefix", "6f4990138a11b6c45ffce4cb44aa944403b609c672bc74b28a2188ecffabbe46"},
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
