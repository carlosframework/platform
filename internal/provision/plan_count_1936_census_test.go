package provision

// planCount1936WriteCensusInventory is the record-write census for branch
// plan-count-app-once (discussion #1936: an app and its first instance take
// one place under the plan's app limit), layered on
// consoleAnalyticsR1WriteCensusInventory. Reviewed by the branch author
// against the source. No record write is added or reclassified; two
// key-site units leave the census and one digest moves.
//
// Gone, both key-only readers that wrote nothing:
//
//   - Server.runningThings listed each counted app's RecordsPrefix and
//     parsed the keys itself. Its listing is now Server.runningApps through
//     Server.instanceHosts, which asks provision.RecordHosts (a listing
//     already in this census) and names no record key.
//   - Server.appInstanceCount, the same for one app, is replaced by
//     Server.instanceHosts too.
//
// Re-pinned, kinds and class unchanged:
//
//   - Server.attachDomainAs: the first-route attach passes the cap check
//     addsInstance(app, host) where it passed 1. The check runs where it
//     did, before the same record create.
func planCount1936WriteCensusInventory() []censusEntry {
	const attachDomainAs = "1d571026b29177b267878ac17e977ba07a8ad57b07fef440e1296406e295040d"
	base := consoleAnalyticsR1WriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	changed := 0
	for _, e := range base {
		switch {
		case e.File == "internal/console/plancaps.go" && (e.Unit == "Server.runningThings" || e.Unit == "Server.appInstanceCount"):
			changed++
			continue
		case e.File == "internal/console/domainattach.go" && e.Unit == "Server.attachDomainAs":
			e.Digest = attachDomainAs
			changed++
		}
		entries = append(entries, e)
	}
	if changed != 3 {
		panic("plan-count-1936 names an unlisted unit")
	}
	return entries
}
