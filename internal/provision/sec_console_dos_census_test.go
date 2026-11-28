package provision

// secConsoleDosWriteCensusInventory is the record-write census for branch
// sec-console-dos, layered on fleetUpdateHoldWriteCensusInventory (the inventory
// TestPlan9B8RecordWriteCensus used before this branch). No record write is
// added, moved or reclassified:
//
//   - var routeDecls (console, re-pinned on fleetUpdateHold's digest): one new declaration, POST
//     /api/ses/events/{token} (the SES events door behind a secret path).
//     It records bounce and complaint suppressions in the console database;
//     it writes no app records, sidecars or bucket objects. The instances
//     and sidecars literals are unchanged: still key-site.
//   - internal/host errshipFlush and logshipFlush: the batch is cut into
//     chunks (applog.EncodeChunks) and each chunk's single create-only Put
//     moved into the shared shipChunk, which on a conflict reads the
//     existing object and treats an identical body as delivered. The Put is
//     still of one log or error chunk under the app's logs or errors
//     prefix; no record key. The two flush units no longer hold a write
//     site; shipChunk is the one nonrecord Put site for both.
func secConsoleDosWriteCensusInventory() []censusEntry {
	base := secH4MemberDoorsWriteCensusInventory()
	entries := make([]censusEntry, 0, len(base)+1)
	for _, e := range base {
		switch {
		case e.File == "internal/host/errship.go" && e.Unit == "errshipFlush",
			e.File == "internal/host/logship.go" && e.Unit == "logshipFlush":
			continue
		case e.File == "internal/console/routedecls.go" && e.Unit == "var routeDecls":
			if e.Class != "key-site" || e.Kinds != "lit:instances,lit:sidecars" {
				panic("sec-console-dos re-pin changes the class or kinds of var routeDecls")
			}
			e.Digest = "3e9ed52ed0a7048c8f9f1df49e48c2090d959bfa2b886df346532a250e202eab"
		}
		entries = append(entries, e)
	}
	return append(entries, censusEntry{"internal/host/logship.go", "shipChunk", "nonrecord", "sel:Put", "f65e1bbd868803a1759e9ebe12235ac7f776c2fe33583817c1806a37eba0c70c"})
}
