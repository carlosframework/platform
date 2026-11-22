package provision

// storeVersioningWriteCensusInventory is the record-write census for store
// versioning (branch store-versioning, spec
// 2026-11-22-store-versioning-design), layered on
// statelessScale2FleetSizesWriteCensusInventory (main's newest after the
// merge of origin/main into this branch).
// Reviewed by the branch author against the source. No class or site kind
// changes; two units are re-pinned:
//
//   - var routeDecls (internal/console/routedecls.go): four declarations
//     added, POST and GET .../store/versioning, GET .../store/versions and
//     POST .../store/restore, beside the store uploads doors (re-pinned
//     after Astra round 1 for the comment above them: there is no off).
//     Their handlers
//     write the store record (objstore.PutIn) and the store's bucket; none
//     writes an instance or sidecar record.
//   - var linkedPolicies (internal/console/linkedpolicy.go): the same four
//     patterns as linkedRefuse, beside the store uploads ones.
func storeVersioningWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessScale2FleetSizesWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "7cddf4239f5ab4fffc0ba5602973501b3c9e830a20ab94f675b9a194d8f244bd"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "864a5e5962ec7b3555338b5ebd4eeeafcc53e702357d7f6bac3a432c2e904daa"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("store-versioning census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("store-versioning census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
