package provision

// platformPushSubmissionWriteCensusInventory is the record-write census for
// branch feat/push-submission (platform push submission, plan
// docs/superpowers/plans/2026-11-20-platform-push-submission.md), layered on
// managedFleets2cWriteCensusInventory (the inventory
// TestPlan9B8RecordWriteCensus used on main when this branch last merged it,
// at b0057e978), keeping every repin of that layer and the ones under it.
// No record write is added, moved or reclassified.
//
//   - const tmpfilesConf (internal/host/bootstrap.go), re-pinned: the
//     pusher's two directory lines, "d /run/carlos-pusher 0750 root carlos -"
//     and "d /etc/carlos-pusher 0750 root carlos-pusher -", beside the
//     mailer's. key-site / lit:instances, as before.
//   - const claimBoundTemplate (internal/host/claimunit_template.go),
//     re-pinned: its InaccessiblePaths= line gains -/run/carlos-pusher
//     -/etc/carlos-pusher. key-site / lit:instances, as before.
//   - var routeDecls and var linkedPolicies (console), re-pinned: two new
//     declarations each, GET /api/cli/apps/{account}/{app}/push and POST
//     .../push/pause. The instances and sidecars literals are unchanged:
//     still key-site.
//   - Server.putPushPause (internal/console/apipush.go), new: the pause
//     door's one Put, of apps/<acct>/<app>/push/pause.json (a read of the
//     etag, then a compare-and-swap). A pause object under the app's push
//     prefix, never a record key: nonrecord / sel:Put.
func platformPushSubmissionWriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/host/bootstrap.go", "const tmpfilesConf"}:                "e4ea2459ebdf831533313216bfcaede2ec76ecaff2f7d7d1a915396e70402c6d",
		{"internal/host/claimunit_template.go", "const claimBoundTemplate"}: "61f000eafbdf36b751c2331c5b1af8ce8c360d395c4e95a7f3c4bf1655b60548",
		{"internal/console/routedecls.go", "var routeDecls"}:                "e2a049eae656c0bb6bd6ad6830af64418fddc42b9306c715a47d32dbf949e6bb",
		{"internal/console/linkedpolicy.go", "var linkedPolicies"}:          "faaf9e894174335cb689fe50c13c38322552c2d30557b8227894682ea9898efd",
	}
	base := managedFleets2cWriteCensusInventory()
	entries := make([]censusEntry, 0, len(base)+1)
	for _, e := range base {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			if e.Class != "key-site" {
				panic("platform-push-submission re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("platform-push-submission re-pins an unlisted unit")
	}
	return append(entries, censusEntry{"internal/console/apipush.go", "Server.putPushPause", "nonrecord", "sel:Put", "afefd45334d353bdb2a27b30e5be656b119054cc3f527c671ff496eb105c2d3a"})
}
