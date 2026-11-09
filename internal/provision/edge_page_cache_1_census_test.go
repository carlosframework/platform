package provision

// Record-write census entries for the edge page cache slice 1, layered on
// consoleSecretsWriteCensusInventory (main's newest at the merge of
// 04dc1dc0; the branch first layered on instanceRestore658WriteCensusInventory,
// which main's managed fleets 2b-1 and console secrets layers wrap). Neither
// main layer touches a unit listed here. No record write is
// added and no class or kind changes; both units only re-digest:
//   - Edge.serveDemoTraffic: a demo's proxied request to an instance route
//     now carries a page mark holder (withPageMarkHolder, a request context
//     value), as ServeHTTP attaches it on the ordinary path. Its one Put is
//     still gzipPool.Put, a gzip writer back to sync.Pool. nonrecord /
//     sel:Put, as before. The final fix wave also wraps the app's writer
//     in the page diagnostics writer (pageDiagnostics(...).wrap), which
//     only sets a response header; still no record write.
//   - Edge.maybeStore: returns early, storing nothing, when the response
//     carried the app's page cache opt-in (pageMarkOf(rec.request).Marked),
//     so a page cache response never enters the LRU. Its one Put is still
//     e.cache.Put, the edge's in-memory response cache. nonrecord /
//     sel:Put, as before.
//
// Task 12 (carlos instances set-pages) adds one CLI client and changes two
// units; the only record write is the PATCH door's existing UpdateRecord:
//   - apiSession.instanceSetPages (new): PATCHes
//     .../instances/<host> with only {"pages":"on"|"off"} and an optional
//     message, as instanceSetAssets does; the console's door writes.
//     key-site / lit:instances (the path literal).
//   - runInstances: the set-pages arm, dispatching to runInstancesSetPages;
//     literal unchanged. key-site / lit:instances, as before.
//   - Server.handleAPIInstanceUpdate: the PATCH body gains pages, read by
//     pagesSwitch before the record is read ("on" leaves Pages nil, "off"
//     sets it false, anything else is refused and nothing is written), and
//     set on the record beside assets; the same UpdateRecord under the
//     etag. record-writer / key:UpdateRecord, as before.
func edgePageCache1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), consoleSecretsWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/edge/demo_traffic.go", "Edge.serveDemoTraffic", "nonrecord", "sel:Put", "0bf14e3f377fe657b3a95be545c7dcb6aa2746e26ea40ff77c26143ba60c84e3"},
		{"internal/edge/edge.go", "Edge.maybeStore", "nonrecord", "sel:Put", "0a03abb57ec4cf01239d84bcaa03b21f0b9b2115e0cc31f1f4cbc9dcbf5ab5a8"},
		{"cli.go", "runInstances", "key-site", "lit:instances", "d2f6ea17746702eb637fb0d72c215754739a68118338cb001c7b437436e84794"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "b5c47cac78a8c40d6c08f05600b811dc9efd0511d5be7d6e4badff3540a55398"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("edge-page-cache-1 replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries, censusEntry{"apimode.go", "apiSession.instanceSetPages", "key-site", "lit:instances", "61d608e012bebb89cc4d5eca7ad7b72227fccb4a0ed7596085d74e8cb449332b"})
}
