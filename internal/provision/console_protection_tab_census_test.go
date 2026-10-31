package provision

// Record-write census entries for the console Protection tab (branch
// design-console-protection-tab; spec
// docs/superpowers/specs/2026-10-30-console-protection-tab-design.md),
// layered on fleetPublicRoutesWriteCensusInventory (main's newest at
// 65fd8060). Reviewed by the branch author against the source; the census
// approval is recorded on #280 with the root-read card. No record write is
// added, moved or reclassified:
//   - internal/usage/edge.go UpsertEdgeDay (nonrecord): it takes a
//     usage.EdgeFlush (the traffic rows by host, as before, and the
//     protection counts by host and owner) and folds both into the box's
//     own usage/edge/<box>/days/<date>.json through AddFlush. Same key, same
//     read (etag), same conditional put and three-attempt retry; a flush
//     with no rows and no counts still writes nothing. Not a record.
//   - internal/console/server.go NewServer (key-site): registers the
//     Protection tab and its JSON door (GET /a/{sqid}/apps/{app}/protection
//     and .../protection/data) and the operator page (GET /fleet/protection
//     and /fleet/protection/data). Those handlers read edge days and app
//     logs and render; they write nothing. Same "instances" literal: still
//     key-site.
func consoleProtectionTabWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetPublicRoutesWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/usage/edge.go", "UpsertEdgeDay", "nonrecord", "sel:Put", "5664888dfdf78bc578926d7972c775f6e75cec3d23149398c41bfbca44befb5b"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "061a6467bbdee76458ac44de61acd63e36a9ed97b3a786df9fd9612dc992356e"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("console-protection-tab re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("console-protection-tab re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
