package provision

// gvisorSlice2WriteCensusInventory is the record-write census for the
// gVisor flagship plan's slice 2 (branch gvisor-slice2-explicit-mode),
// layered on s3Polling3WriteCensusInventory (main's newest at the merge of
// origin/main e210550b; the branch was first written on
// fleetUpdateHoldWriteCensusInventory, and s3-polling-3 does not touch
// var routeDecls). Reviewed by the branch author against the
// source. No record is written:
//
//   - var routeDecls (re-pinned, key-site): one new door,
//     PUT /api/cli/system/demos/sandbox-intent (kindCLI, no service role),
//     which writes one column of the console's own demo_settings row. No
//     key site moves; class and kinds as before.
func gvisorSlice2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), huntReleaseChainWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "d583c0485232784932f057a7038ff93656b633cb16dd745fcfb733cdf6de24a5"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("gvisor-slice2 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("gvisor-slice2 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
