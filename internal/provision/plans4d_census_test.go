package provision

// Record-write census entries for plans 4d-1 (plans-4d-lapse), layered on
// plan14SelfServeMoves1WriteCensusInventory (main's newest at the merge of
// origin/main 953b9fda).
// No record writer is added: the lapse writes only console SQL and the
// account's limits record through plans.PutLimits, which is not a
// provision record.
//   - NewServer registers the keep page's two routes (GET and POST
//     /a/{sqid}/plan/keep); its one "instances" literal is the existing
//     logs/data route pattern, unchanged. Re-digested.
//   - plangrace.go's capID const block gains capSidecars = "sidecars" and
//     capCustomDomains: the stored name of the lapse-only workers cap, a
//     plan_cap_state key, not a bucket key. key-site, like
//     registerCLIRoutes' "sidecars" route literal.
func plans4dWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), plan14SelfServeMoves1WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "dd9a548e78d5b4d7e2fea07a0201e872b8e5ef1c3f6b3b0191e315f5af5b800c"},
		{"internal/console/plangrace.go", "const#1", "key-site", "lit:sidecars", "77ae90530cb1571fcd224c2aa5a935d7a85dac476775bdb8d0ffe4c2e6afd289"},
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
