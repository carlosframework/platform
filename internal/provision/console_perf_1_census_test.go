package provision

// Record-write census entries for console perf plan 1 (branch
// console-perf-1: measuring the console's requests), layered on
// plans6aWriteCensusInventory (main's newest at the merge of origin/main
// 6ddb3333). Reviewed by the branch author; the census owner rules on #280
// with the root-read card (docs/superpowers/notes/census-proposal-console-perf-1.md).
//   - NewServer, re-pinned: it now takes cfg.Perf (or makes a recorder),
//     builds the instance fetcher after it and wraps the mux in
//     perf.Middleware. Its one site is the same "instances" route literal:
//     still key-site. No write site is added. Re-pinned again at the merge
//     of main 6ddb3333 over plans 6a's NewServer (its billing runtime and
//     webhook route sit beside the perf wiring, unchanged).
//   - Server.handleAppActivity, re-pinned: its console-DB Events read is
//     wrapped in a perf db span. Same "instances" literal: still key-site.
//   - Server.writeTemplate, new: it renders a page into a pooled
//     bytes.Buffer before any header goes; its one Put is templateBufs.Put,
//     a sync.Pool's, returning the buffer. No store, no key: nonrecord.
//   - Server.put, new: internal/s3fake's PutObject. It stores the test
//     client's body in the test's own release.DirStore fixture under the
//     key the request names. internal/s3fake is a test-only package no
//     binary links (its only importers are _test.go files), the class of
//     leasetest.VersionedBucket and dbreadstest.Submit: testsupport.
func consolePerf1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), plans6aWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "ee1570effa62d4e41e4437964975d4a3d68447dfa63593ebcafa261cc4f43b32"},
		{"internal/console/server.go", "Server.handleAppActivity", "key-site", "lit:instances", "ce465129575429a4990e018d36b7ca3cad8893044b20b37fc090e974e6d11eba"},
		{"internal/console/server.go", "Server.writeTemplate", "nonrecord", "sel:Put", "f6cefd04e0c394c8dacc0671be4be6689c4f06e68cfc7d866f3234dd9a1561c2"},
		{"internal/s3fake/s3fake.go", "Server.put", "testsupport", "sel:Put", "21bd21c65b811521f1fd56fda1dc87f21cdf3bf627d2ae101a7234723d139c5a"},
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
