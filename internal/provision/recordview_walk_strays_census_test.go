package provision

// recordviewWalkStraysWriteCensusInventory is the record-view walk fix's
// review of the record-write census (discussion #1652). RecordView.walk now
// skips any apps/ prefix that does not parse as apps/<a>/<b>/ (an empty
// segment), records it in the snapshot's appStrays and logs it once per
// walk, and fails only one scope when reading an app panics (readScope
// likewise), holding it as unknown through failedApp. It reads
// listings and record bodies exactly as before and writes nothing: kinds and
// class unchanged, only the digest moves.
func recordviewWalkStraysWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), canaryRetire1634WriteCensusInventory()...)
	reviewed := []censusEntry{
		// readScope gains the per-scope net; failedApp names the three per-app
		// keys only to cache a failure under them in memory. Neither writes.
		{"internal/provision/recordview.go", "RecordView.readScope", "key-site", "lit:instances,lit:sidecars", "f314650a8244afeec4999ae438fceeb996f046e50e2e1bbfc553e9c711fb1702"},
		{"internal/provision/recordview.go", "failedApp", "key-site", "key:SidecarManifestKey", "074739a9461953690506bfea1f0d37a33fb70fcee21702b60d82836b6a7e276a"},
		{"internal/provision/recordview.go", "RecordView.walk", "key-site", "lit:instances,lit:sidecars", "18c4fb4f6d17ac03b3dd9d8f1c4b444163adaf87a9cc57937242e5caf0c26b6d"},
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
