package provision

// statelessReplicas4Task3WriteCensusInventory is stateless replicas Plan 4
// Task 3's review of the record-write census, layered on Task 2's.
// Self-review only; the independent #280 verdict is the controller's.
//
//   - Server.handleAPIInstanceList: joins the hub's live copy table
//     (replicaViews, a local socket read) to the records it already listed,
//     and overrides a replicated record's health word from it. It reads no
//     new record and writes none; its only record reference is the
//     unchanged instances literal.
//   - Server.handleBrowserRestart: the app-wide restart first asks
//     restartCopies, which reads the copies setting and, for an app that
//     set one, lists the app's records (listRecordsComplete, a read) and
//     refuses while any holds more than one box. No record write; the
//     reference is the unchanged instances literal of its redirects.
//   - Fix round 1, self-review: Server.handleBrowserRestart now takes the
//     copies exclusion (lockRestartCopies: the app lock and app-name lock
//     that copies changes take) across the check and the restart
//     publication. Same reads, still no record write; the reference is
//     unchanged.
//   - No new record writer. The deferred run and session target writes are
//     not part of the trimmed task.
func statelessReplicas4Task3WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessReplicas4Task2WriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "5fc085b0bf1ff6fed54ceb3efd04c2ed1b819b937324a487fdd54c06d8e14f96"},
		{"internal/console/browserrestart.go", "Server.handleBrowserRestart", "key-site", "lit:instances", "cbfc195e4c2bd73142ce48c361dbb9bbc01b0f76a22632e1ed8d7da170f7d000"},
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
