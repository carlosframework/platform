package provision

// canaryRetire1634WriteCensusInventory is the canary retire CLI door's
// review of the record-write census (#1634). The browser door's guard and
// delete move from server.go to internal/console/canary_retire.go as a
// shared core (checkCanaryRetire, deleteRetiredCanary); the pointer delete
// stays conditional on the etag the check read and writes no record. The
// new member door is POST /api/cli/apps/{account}/{app}/canary/retire, a
// route pattern in the route table and the linked policy, never a record
// key. Neither table gains a record write: kinds and class unchanged, only
// the digests move.
func canaryRetire1634WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), instanceSenders1WriteCensusInventory()...)
	reviewed := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "17402f7727c906b51d67478ab1b66b442cb30ce4b0a6445ab7396db37e3418c0"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "b80471c6fd7a5644d8b565ae019e8c9900c59f0702c4e64fb6ff24d79006aee0"},
	}
	for _, r := range reviewed {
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
