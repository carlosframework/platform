package provision

// Record-write census re-pins for config versions, digests, conditional
// writes and receipts (#522 plan 1, branch config-receipts-1), layered on
// ffrWriteCensusInventory (main's newest at the 2026-11-16 merge of
// origin/main 1e2958cd). Census approval on #280. No record write is
// added, moved or reclassified, and no unit writes anything new:
//   - putManifestAt (appconfig): still the ONE write of a config manifest,
//     to the same key, through the same s.Put at the caller's etag (the same
//     CAS; "" still create-only). It now also returns the bytes it wrote, so
//     a receipt's version is the hash of exactly those bytes rather than of
//     a second read. Same kind, sel:Put: nonrecord. Digest unchanged by the
//     merge.
//   - var routeDecls (console): one new read-only route declaration, GET
//     /api/cli/apps/{account}/{app}/config/effective
//     (handleAPIConfigEffective, apiconfigeffective.go), kindCLI so a team
//     credential is refused. It reads the app's instance record and config
//     layers and writes nothing. Before the merge this route was a line in
//     Server.registerCLIRoutes, which main replaced with this table. The
//     instances and sidecars literals are unchanged: still key-site.
//   - var linkedPolicies (console): the same route classified linkedRefuse,
//     as GET .../config is; a linked app's config lives at home. Literals
//     unchanged: still key-site.
func configReceiptsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), ffrWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/appconfig/store.go", "putManifestAt", "nonrecord", "sel:Put", "af054838199c3095672e6d04d779341e64e4a01673be2d85b5a046a9ab95eacb"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "948c0eacf1d91a0d16ac1464a81b3e4ec47d83e96ca7ca3df4eb9735e24e4d81"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "224bb5ca937bf79d15d18712484fb69c2ab0ee6582fb73850cb6f0d967434484"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("config-receipts re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("config-receipts re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
