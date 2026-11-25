package provision

// dpaAcceptanceWriteCensusInventory is the record-write census for branch
// dpa-and-retention (DPA acceptance, slice 1), layered on
// storeWriteCredentialWriteCensusInventory (main's newest at the merge of
// origin/main 2cadcb43; first written on releaseCopyWriteCensusInventory).
// Reviewed by the branch author against
// the source. No record write is added, moved or reclassified; one key-site
// table is re-pinned:
//
//   - var routeDecls (console): five new declarations. POST
//     /a/{sqid}/dpa/accept (handleDPAAccept, dpapane.go) and GET
//     /a/{sqid}/settings/dpa (handleDPARecord, dparecord.go) for account
//     members; GET /fleet/legal, /fleet/legal/publish and
//     /fleet/legal/letterhead (oplegal.go) for operators. The writes go to
//     the console database's own legal tables (legal_store.go); none reads
//     or writes an app record, a sidecar or a bucket object. The instances
//     and sidecars literals are unchanged: still key-site.
//
// Merge of origin/main 2cadcb43: main's own bytes added the store
// write-credential routes and the managed seed and secrets-key doors to
// var routeDecls; the merged table is re-pinned here, superseding
// storeWriteCredentialWriteCensusInventory's pin. Class and kinds unchanged.
func dpaAcceptanceWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), storeWriteCredentialWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "2b624c80562c1672bc2dd2569c617bfea51f83c625e8ec0ace8c3605bedf8fd1"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("dpa-acceptance re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("dpa-acceptance re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
