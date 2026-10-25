package provision

// Record-write census entries for edge protection Plan 2 (branch
// edge-protection-2: the hard and probe tiers, watch by default; Plan 2 of
// docs/superpowers/specs/2026-10-24-edge-request-protection-design.md),
// layered on rootfsApps2WriteCensusInventory (main's newest at the merge
// of origin/main, d34c0a72). Reviewed by the branch author; the census
// owner rules on #280 (census-ruling-edge-protection-2, with the root-read
// card docs/superpowers/notes/census-proposal-edge-protection-2.md).
//   - main dispatches the new `carlos explain` verb (runExplain), which reads
//     what a block page's reference code says; the change is that dispatch
//     case and one help line. Its instance and sidecar literals are
//     unchanged: key-site. Re-digested at the merge of origin/main on main's
//     body as of edge-asset-cache-1 (its `carlos assets` dispatch and help
//     lines) plus this branch's case and help line.
//
// The edge's guard matches requests in memory, and its matches go into the
// box's in-memory applog.Sink beside the other request records. Nothing in
// this plan writes an instance or sidecar record, and no write site is added.
func edgeProtection2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), rootfsApps2WriteCensusInventory()...)
	replacements := []censusEntry{
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "fe41f258356c289551f1411386170a7d3fdbab6994e1ab861edbfe3f4ad1f14b"},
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
