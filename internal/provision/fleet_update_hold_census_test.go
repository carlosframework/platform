package provision

// fleetUpdateHoldWriteCensusInventory is the record-write census for the
// per-box platform update holds (#1442, B1; branch fleet-update-hold),
// layered on secH5EdgeAvailabilityWriteCensusInventory (main's newest at
// the merge of origin/main). Reviewed by the
// branch author against the source. No record is written:
//
//   - SetSystemHolds (new, nonrecord): one CAS Put of the platform's own
//     channel pointer, control/system/<component>/<channel>.json, rewritten
//     with new holds and nothing else changed.
//   - PublishSystemPublication (re-pinned, nonrecord): its lost-response
//     check also accepts the publication rewritten by holds alone, and an
//     unreserved publication refuses a hold that ended after signing,
//     before the Put; the Put is unchanged.
//   - var routeDecls (re-pinned, key-site): two new /api/cli/system/hold
//     doors; no key site moves.
func fleetUpdateHoldWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), secH5EdgeAvailabilityWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/release/systempublication.go", "PublishSystemPublication", "nonrecord", "sel:Put", "5b126ddb7f8da1cc35f9c6fc43c2e509ffb2164e87858b9afe5fa38b644d98bc"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "9ff7774738b9e468ba30363ba6e223ed2a982ffbc7124a26ce9ae67ec6bce44d"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fleet-update-hold census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("fleet-update-hold census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries, censusEntry{"internal/release/systemhold.go", "SetSystemHolds", "nonrecord", "sel:Put", "895c75e84a6fd3da334ccd61af9d11234216096bc982a36f61b4aab1fa845204"})
}
