package provision

// Record-write census entries for domain registration Plan 2a (branch
// plan-domains-2a), layered on platformAccounts1WriteCensusInventory
// (main's tip when main was merged in; namedUnitsParamWriteCensusInventory
// before). No deployment-bucket record write is added, moved or
// reclassified; each entry keeps its class and kinds.
//   - var linkedPolicies (internal/console/linkedpolicy.go) and var
//     routeDecls (internal/console/routedecls.go): re-digested. Plan 2a's
//     account Domains routes (the domains page, a domain's page, the
//     account buy steps, saved contacts, the purchase card and its poll,
//     the point doors) are new declarations and linked-policy rows. Their
//     lit:instances and lit:sidecars sites are the existing route patterns,
//     unchanged.
//   - Host.SetManaged (internal/zonehost/route53zones/route53.go):
//     re-digested. It now orders the batch's deletes alias first
//     (aliasesFirst). key:recordKey is the DNS record-set identity type,
//     not a provision record key.
//   - runDomainsList -> printDomainClaims (domains_cli.go): the claims table
//     moved out of runDomainsList into printDomainClaims unchanged; its
//     lit:instances site is the CATCHALL column's display word "instances",
//     not a record key or prefix. runDomainsList no longer has a site.
//
// The linkedPolicies and routeDecls digests are of the merge with main's
// platform accounts slice 1 (3f3ef7b0) and media conversion (f359ec13),
// whose own rows sit beside this branch's unchanged.
func domainsPlan2aWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), platformAccounts1WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "5f0cf054ea37dcbf9a04ca9fb1645b030faf5a21b07762475db2c49a280994dd"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "27cd9a8d7d92e4ea1c3b67b6f6cc23cddce5ee7085e1990376136568e07dd9f3"},
		{"internal/zonehost/route53zones/route53.go", "Host.SetManaged", "key-site", "key:recordKey", "2f3ccff278d00edb3a544c0f9585cd5179a905076692ff5d8b38b9f9d3543198"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("domains-plan-2a re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("domains-plan-2a re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	removed := map[string]bool{"domains_cli.go:runDomainsList": true}
	kept := entries[:0]
	for _, e := range entries {
		if removed[e.File+":"+e.Unit] {
			delete(removed, e.File+":"+e.Unit)
			continue
		}
		kept = append(kept, e)
	}
	if len(removed) != 0 {
		panic("domains-plan-2a removal of an unlisted unit")
	}
	added := []censusEntry{
		// The claims table runDomainsList printed, moved; "instances" is the CATCHALL column's word.
		{"domains_cli.go", "printDomainClaims", "key-site", "lit:instances", "dd19f0d579a5121450af11e0bafd694cd803906542139c5a6f15156958fc5d9a"},
	}
	for _, a := range added {
		for _, e := range kept {
			if e.File == a.File && e.Unit == a.Unit {
				panic("domains-plan-2a addition of a listed unit " + a.File + ":" + a.Unit)
			}
		}
	}
	return append(kept, added...)
}
