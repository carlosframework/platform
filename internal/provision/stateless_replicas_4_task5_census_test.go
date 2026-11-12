package provision

// statelessReplicas4Task5WriteCensusInventory is stateless replicas Plan 4
// Task 5's review of the record-write census, layered on Task 3F's.
// Self-review only; the independent #280 verdict is the controller's.
//
//   - prepareStateless (first commit, #511 F11 log dedupe): a failed
//     release preparation's error is wrapped with the attempt ID it acted
//     on (withAttempt). It writes no record; its record reference is still
//     the statelessRecordKey observation.
//   - drill.untilView (scripts/stateless-replicas-drill; drill.untilCopies
//     before fix round 1): "instances" is the carlos CLI verb it runs
//     (carlos instances list), not a record key. The drill holds no store and writes nothing; it reads through
//     the operator's logged-in CLI.
//   - No new record writer. The console's copies-door barrier and the
//     system publication judge read records (placeRecords) and write only
//     what they wrote before (the app's copies config, the system pointer).
//   - Merge of main (linked deployments slice 1) re-pins three units both
//     sides changed: Server.handleBrowserRestart and Server.handleInstanceRetry
//     gain main's refuseLinkedPage refusal beside this branch's changes, and
//     var routeDecls carries main's link and unlink routes beside this
//     branch's. Both sides' changes are kept; neither adds a record write.
//     key-site / lit:instances (and lit:sidecars for routeDecls), as before.
//   - var linkedPolicies (main's linked deployments policy) gains this
//     branch's box door POST /api/fleet/replicas/{account}/{app}/{host}/deploy
//     as linkedRefuse, beside its coordinator and release siblings. A
//     policy table entry; no record write. key-site /
//     lit:instances,lit:sidecars, as main reviewed it.
func statelessReplicas4Task5WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessReplicas4Task3FWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/activator/stateless.go", "Service.prepareStateless", "reference", "key:statelessRecordKey", "02cc71302cf90444ce289154bef79663690d7fa9da83793b1640e79c61faba22"},
		{"scripts/stateless-replicas-drill/main.go", "drill.untilView", "key-site", "lit:instances", "94467066c6aa2e0fff809e4a68a6fa5663ecd216ebfbae77cf09d0f6d80e07c1"},
		{"internal/console/browserrestart.go", "Server.handleBrowserRestart", "key-site", "lit:instances", "7bde1a7869d855e0eb1ec3a95ae001b4c5351d803885eb0ac1a7d48eb58b58e1"},
		{"internal/console/browserretry.go", "Server.handleInstanceRetry", "key-site", "lit:instances", "b1630a39397e90a072f23fa6d57c55041f42bbc97912d114f4d5289741ce2cd4"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "defeb284eba2fc4b80a1438b4671f418f288796e40fa2cf064b58ecea25384d5"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "48e56512a64a23383bebc4227707db8ba799c142d3b5371278279154088c5e33"},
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
