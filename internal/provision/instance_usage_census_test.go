package provision

// instanceUsageWriteCensusInventory is the instance usage review of the
// record-write census (design 2026-11-29-instance-usage). The branch adds a
// per-instance usage family under usage/instances/ in the deployment bucket
// (outside apps/<account>/<app>/instances/, the record namespace), its box
// writer, the console's attribution start object, the usage read route and
// the `carlos usage` CLI. None of it builds a record key, calls a record
// writer or writes a record; each "instances" literal below is the usage
// family's prefix or a word of copy, not a record path.
func instanceUsageWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), publicShareWriteCensusInventory()...)
	reviewed := []censusEntry{
		// The route table gains gateInstanceUsage's door, GET
		// /api/cli/apps/{account}/{app}/usage (handleAPIUsage, a read of the
		// usage family and the console DB). No record written or named;
		// kinds and class unchanged, only the digest moves.
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "100f149a1f542ed2267b7e1fc48e3263ee57ed5bbe466dffebf5ef42db1664ee"},
		// The linked-deployment policy allows that same GET usage read.
		// One map entry; kinds and class unchanged, only the digest moves.
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "d814931b58f7769a427dcf19b5b466885afe955ac89e618d7df746fa8e12f01d"},
		// Record gains the instance argument (up.route.Host); its existing
		// Put (unchanged) is not a record write. Same kinds and class.
		{"internal/edge/demo_traffic.go", "Edge.serveDemoTraffic", "nonrecord", "sel:Put", "0fe7dc3c404bdef3c662ba0359f66e0f95fb99c9b0af5332f9d01e8a2892e412"},
		// The console writes usage/instances/@from.json (usage.InstanceFromKey),
		// the attribution start, with one conditional Put. Not a record key.
		{"internal/console/usagefrom.go", "Server.putUsageFrom", "nonrecord", "sel:Put", "d5217ebbafa75c308d87b276f30c64d1395d05580700aa7f5c5639898252d2a6"},
		// The agent's usage flush merges a batch into
		// usage/instances/<box>/<date>/<account>/<app>.json (usage.InstanceDayKey)
		// with a Put conditional on the etag it read, create-only when absent,
		// like UpsertEdgeDay. Not a record key.
		{"internal/host/instance_usage.go", "instanceFlusher.writePart", "nonrecord", "sel:Put", "e711c733b83504de3f821e79e9dd12c0207e402c90f4acd38893603070df17ec"},
		// "usage/instances/@from.json": the usage family's attribution start
		// key, not a record path. Writes nothing.
		{"internal/usage/instances.go", "const InstanceFromKey", "key-site", "lit:instances", "582b52224540f23d384177318426c95a8ff8f6c7fa9e2c1cd2bc2ca318d8ba5b"},
		// "usage/instances/": the usage family's prefix, not a record path.
		// Writes nothing.
		{"internal/usage/instances.go", "const InstancesPrefix", "key-site", "lit:instances", "1d0b783d4a353649ac56e779770fdd7a6b24d36516fa0667124a3fffecacd69f"},
		// `carlos usage` output: "instances" is the plural noun of the
		// instance count line. Prints to the terminal; writes nothing.
		{"usage_cmd.go", "printUsage", "key-site", "lit:instances", "e26e3c994d70fa9a0e61fd2d298d5bcfde3f384e9206145e4fec8baf90b00d80"},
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
