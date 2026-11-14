package provision

// flatPlansWriteCensusInventory is the flat-plans branch's (#1033) review
// of the record-write census, layered on platform mail submission's inventory (main's newest at the
// merge of 9eec02360).
// Self-review only; the independent #280 verdict is the reviewer's.
//
//   - var routeDecls (internal/console/routedecls.go): one declaration
//     removed, "POST /a/{sqid}/billing/seats" (Match seats), whose handler
//     went with per-member billing. No declaration is added or changed, so
//     no record key or bucket object is newly reachable from a door.
//     key-site, kinds as before.
//   - No other unit: at the branch tip the census rejects routeDecls alone.
func flatPlansWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), platformMailSubmissionWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "37faf83c327d6540704d0d2eb864a38d1436d7ab31435e28ee41ba0cd32af722"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			entries = append(entries, r)
		}
	}
	return entries
}
