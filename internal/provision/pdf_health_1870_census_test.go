package provision

// pdfHealth1870WriteCensusInventory is the record-write census for branch
// pdf-health-1870 (discussion #1870: the PDF door's health check and
// refusal reasons), layered on attachNoSilentStaticWriteCensusInventory
// (main's newest layer at 51153c90e, merged into the branch), keeping every
// repin of that layer and the ones under it. Reviewed by the branch author against
// the source. No record write is added or reclassified; two digests move.
//
// Re-pinned, kinds and class unchanged:
//
//   - routeDecls (console, routedecls.go): two declarations added,
//     GET and POST /api/cli/apps/{account}/{app}/pdf/health, both Service
//     role, both handled by handleAPIPDFHealth, which writes no record,
//     no bucket object and no pdf_renders row. The "instances" and
//     "sidecars" literals the kinds name are other declarations',
//     unchanged. key-site / lit:instances,lit:sidecars, as before.
//   - linkedPolicies (console, linkedpolicy.go): the same two patterns
//     added as linkedRefuse, as the PDF door's own pattern already is. No
//     other policy changes. key-site / lit:instances,lit:sidecars, as
//     before.
func pdfHealth1870WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/routedecls.go", "var routeDecls"}:       "7f9f2f7a1c5734fb8523b24159848b0db2c4e04799d5a14cac08f0a1fb54adfa",
		{"internal/console/linkedpolicy.go", "var linkedPolicies"}: "192f17de92c59390759b0ead93944c4ac919b76cf372443e2c5a50b742ddb36f",
	}
	classes := map[[2]string]string{
		{"internal/console/routedecls.go", "var routeDecls"}:       "key-site",
		{"internal/console/linkedpolicy.go", "var linkedPolicies"}: "key-site",
	}
	base := attachNoSilentStaticWriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			if e.Class != classes[id] {
				panic("pdf-health-1870 re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("pdf-health-1870 re-pins an unlisted unit")
	}
	return entries
}
