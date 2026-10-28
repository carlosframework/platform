package provision

// Record-write census entries for console-slow-writes (the console's slow
// CLI writes), layered on teamScopedCredentialsWriteCensusInventory (main's
// newest at 9bcbab0f). Reviewed by the branch author; no record write is
// added, removed or reclassified, and no write call, key, body or CAS
// changes.
//
// Re-pinned:
//   - Server.runningThings (plan caps): the instance records it counts are
//     listed under each counted app's own records prefix
//     (provision.RecordsPrefix(acct, app), apps/<acct>/<app>/instances/),
//     all at once, instead of under the account's whole prefix
//     (apps/<acct>/). Each listed key passes the same ParseRecordKey, and
//     is counted only when it names the listed app, so the count is the
//     same set of keys. It reads; it writes nothing: key-site, as before,
//     now naming RecordsPrefix beside ParseRecordKey.
func consoleSlowWritesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), teamScopedCredentialsWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/plancaps.go", "Server.runningThings", "key-site", "key:ParseRecordKey,key:RecordsPrefix", "dbbc39ec3c46b538f445a5a2920bef22dab3b25eaec51dd1c7f83b0afa75922f"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class {
					panic("console-slow-writes reclassifies " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("console-slow-writes re-pins an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
