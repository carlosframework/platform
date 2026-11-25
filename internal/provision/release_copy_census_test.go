package provision

// releaseCopyWriteCensusInventory is the record-write census for branch
// release-copy-across-consoles (#1389), layered on
// mediaResultsCleanupWriteCensusInventory. Reviewed by the branch author
// against the source. No record write is added, moved or reclassified; two
// key-site tables are re-pinned:
//
//   - var routeDecls (console): two new read-only declarations, GET
//     .../releases/{version}/manifest (handleAPIReleaseManifest) and GET
//     .../releases/{version}/artifacts/{file} (handleAPIReleaseArtifact),
//     both in apirelease_read.go, kindCLI with Publish and Deploy like GET
//     .../releases. They read the release store's manifest and one artifact
//     it names, and write nothing. The instances and sidecars literals are
//     unchanged: still key-site.
//   - var linkedPolicies (console): the same two routes classified
//     linkedRefuse, as GET .../releases and GET .../releases/{version}/
//     authorize are. Literals unchanged: still key-site.
func releaseCopyWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), mediaResultsCleanupWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "b018a1346a71e0a7dc11b8a6824a5bee78b2706bad3a8968cd080022c6e76761"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "dc4e5bc8c8897a94fe75cbddc6efb0ff5aaaa4f96c6c5f552aefe66df2927c39"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("release-copy re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("release-copy re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
