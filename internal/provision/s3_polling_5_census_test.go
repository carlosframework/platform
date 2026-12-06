package provision

// s3Polling5WriteCensusInventory is the S3 polling part 5 (Tier 1)
// review of the record-write census (design
// 2026-11-28-s3-polling-5-tier1-design, plan
// 2026-12-01-s3-polling-5-tier1). The slice counts S3 requests by finer
// classes; it builds no record key, calls no record writer and writes no
// record.
func s3Polling5WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), s3Polling4Task9WriteCensusInventory()...)
	reviewed := []censusEntry{
		// The request meter's fine classifier: a key under
		// apps/<account>/<app>/ whose rest starts instances/ or sidecars/
		// is counted as apps-records. It reads a key it is given and
		// returns a class name for a counter; it builds no key and writes
		// nothing.
		{"internal/s3meter/meter.go", "FineClassOf", "key-site", "lit:instances,lit:sidecars", "eb478f5dc25c4d5724981c275fbb9b52190fb7455dc036c15ca18a7affb66e89"},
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
