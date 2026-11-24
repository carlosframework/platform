package provision

// domainTransfersWriteCensusInventory is the record-write census for
// domain transfers in (branch design-domain-transfers, plan
// 2026-11-21-domain-registration-transfers-in), layered on
// storeVersioningWriteCensusInventory (main's newest at 79075f0c, merged
// into the branch). No deployment-bucket record write is added, moved
// or reclassified; one unit is re-pinned with its class and kinds:
//
//   - var routeDecls (internal/console/routedecls.go): re-digested. The
//     branch adds five declarations, all gateNoHostClaim: the account
//     transfer form and its start (GET and POST
//     /a/{sqid}/domains/transfer/{domain}, Task 9), the CLI transfer check
//     and start (POST /api/cli/accounts/{account}/domains/transfers/check
//     and .../transfers, Task 10) and the operator's resolve door (POST
//     /api/cli/system/domains/purchases/{id}/resolve, Task 6). None names
//     instances or sidecars; the lit:instances and lit:sidecars sites are
//     the existing route patterns, unchanged.
//
// var linkedPolicies (internal/console/linkedpolicy.go) keeps its digest:
// the new routes are account and system doors, not {app} routes, so the
// linked-app table needs no row for them.
func domainTransfersWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), storeVersioningWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "ee310a40c7fe0b97a0adfd69da7822aa68b52c897555d332b68a5a503a2a344c"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("domain-transfers census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("domain-transfers census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
