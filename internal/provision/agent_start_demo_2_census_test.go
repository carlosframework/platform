package provision

// Branch review R1 approved both classifications. registerCLIRoutes only
// adds demo operator route registration; its record-key literals are unchanged.
// serveDemoTraffic returns a gzip writer to sync.Pool, not a record store.
func agentStartDemo2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessFailedReleaseWriteCensusInventory()...)
	found := false
	for i, entry := range entries {
		if entry.File == "internal/console/authcli.go" && entry.Unit == "Server.registerCLIRoutes" {
			entries[i] = censusEntry{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "ed1ee587a5ea0bd31ac70972e9a72e61402bb709f37699473e217f007ad5e28d"}
			found = true
			break
		}
	}
	if !found {
		panic("missing prior registerCLIRoutes census entry")
	}
	return append(entries, censusEntry{"internal/edge/demo_traffic.go", "Edge.serveDemoTraffic", "nonrecord", "sel:Put", "edae18eed837b95f5e416950bfd5eabfe222ebf60ba1a26f65a1593b64077e44"})
}
