package provision

// platformPushSubmissionWriteCensusInventory is the record-write census for
// branch feat/push-submission (platform push submission, plan
// docs/superpowers/plans/2026-11-20-platform-push-submission.md), layered on
// secConsoleDosWriteCensusInventory (the inventory TestPlan9B8RecordWriteCensus
// used before this branch). No record write is added, moved or
// reclassified.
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
		{"internal/console/routedecls.go", "var routeDecls"}:                "f2106a86fbdf3ca2ab8d851b5e132a0a2a9e339e69a9a3dfb921f2294bf2152c",
		{"internal/console/linkedpolicy.go", "var linkedPolicies"}:          "3369e5734b1b1751b160fea7349ab21183a16eed7cd8ca85b6d9131e12498cf2",
	}
	base := secConsoleDosWriteCensusInventory()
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
