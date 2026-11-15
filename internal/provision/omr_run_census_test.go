package provision

// omrRunWriteCensusInventory is the offline-move-run branch's review of the
// record-write census (plan 2026-11-15-offline-move-run), layered on
// srFollowupsWriteCensusInventory. Self-review; the independent #280 verdict
// is the reviewer's.
//
// No record write is added and no class or kind changes. Three units are
// re-digested:
//   - var routeDecls (internal/console/routedecls.go) and var linkedPolicies
//     (internal/console/linkedpolicy.go): one row each for the offline move
//     nudge door (POST .../move/offline/nudge), operator-only like its
//     sibling verbs. The door bumps the serial and writes no record.
//     key-site, lit:instances,lit:sidecars, as before.
//   - moveMain (move.go): the CLI's move entry wires carlos move offline run
//     (flags, usage line OR66). A person's own CLI; key-site,
//     lit:instances, as before.
func omrRunWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), srFollowupsWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "547921f8e990e57e780ad8c7103db2d166b44206d652e706b9ef731ed3f90f03"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "d312ee7b1a02c62ae968476772be28172b479f80596875148ad8a009e13588d9"},
		{"move.go", "moveMain", "key-site", "lit:instances", "99abb602259f92a1757b654eda636644f757a8fba5704297d26eaf642a5742da"},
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
