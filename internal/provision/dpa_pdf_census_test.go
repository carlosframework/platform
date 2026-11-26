package provision

// dpaPDFWriteCensusInventory is the record-write census for branch dpa-pdf
// (the DPA as a PDF, DPA and retention spec §3.8), layered on
// certImport1429WriteCensusInventory (the inventory
// TestPlan9B8RecordWriteCensus used before this branch). Reviewed by the
// branch author against the source. No record write is added, moved or
// reclassified; one key-site table is re-pinned:
//
//   - var routeDecls (console): one new declaration, GET
//     /a/{sqid}/settings/dpa.pdf (handleDPAPDF, dpapdfroute.go), for
//     account members. It reads the console database's legal tables and
//     posts HTML to the PDF engine. It writes no app records, sidecars or
//     bucket objects; the 502 path's page render updates the last-account
//     pointer as the record page does. The instances and sidecars literals
//     are unchanged: still key-site.
func dpaPDFWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), certImport1429WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "185c96c2315a3653c11521806e97df2a07bb2c6c2948a358983a30948b2a39ff"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("dpa-pdf re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("dpa-pdf re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
