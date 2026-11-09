package provision

// The CI fix report lists the source inspection for each site. These entries
// await the branch census review; local paths remain key-site conservatively.
func gvisorDemosWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), edgePageCache1WriteCensusInventory()...)
	for i, e := range entries {
		if e.File == "internal/instanceexec/exit.go" && e.Unit == "writeExitRecord" {
			entries = append(entries[:i], entries[i+1:]...)
			break
		}
	}
	reviewed := []censusEntry{
		{"internal/host/bootstrap.go", "bootstrapWithGroup", "key-site", "lit:instances", "2710b4ae0c444e7742e91dfffc6c136a698927eb62c42eae7cfc4eb1b06d2453"},
		{"internal/instanceexec/exit.go", "parseExitArgs", "key-site", "lit:instances", "f0165516b464c4a94341589cda8ca51c089fc82e566476d807447b9532a951d2"},
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "e0e9bc7de9306a9850d01bb106b8c2e4cc2500c825760da10e7c8c250107361d"},
		{"internal/console/runscmirror.go", "Server.mirrorRunscArtifact", "nonrecord", "sel:Put", "93cf24ac005a1fab498cbaff369f4e6cf7ac0fcf3ffc5d84b7b7d0e1a93a0ee2"},
		{"internal/instancectl/gvisorprobe.go", "GVisorProbePaths", "key-site", "lit:instances", "17fb6b8b053d4c443e1c64a6b0dfb08a6464a04c3e4b083fdb9fedc969d3c7b3"},
		{"internal/instancectl/ocibundle.go", "gvisorBundlePlan", "key-site", "lit:instances", "064e8089b8b53b09eed7ebb8d2c050084a7beb091043a8c5667f3266f3cb0977"},
		{"internal/instanceexec/exit.go", "writeExitRecordAs", "key-site", "lit:instances", "6bc0d469d567016be8dce30ebb60fc757b13815a2a533c63fe557e8d086bc8c1"},
		{"internal/instanceexec/probe_gvisor_linux.go", "runGVisorProbeChecks", "key-site", "lit:instances", "9070fe8dfa3997812f4d2e370314fe667d54560a189a466caad1ae0a2d88af42"},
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
