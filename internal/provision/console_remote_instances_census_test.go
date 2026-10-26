package provision

// Record-write census entries for console-remote-instances (the console's
// app pages show instances on other boxes), layered on
// consolePerf1WriteCensusInventory (main's newest at ddf3b929).
// Reviewed by the branch author; the census owner rules on #280
// (census-ruling-console-remote-instances, with the root-read card
// docs/superpowers/notes/census-proposal-console-remote-instances.md).
// No record write is added anywhere.
//   - Server.handleAppInstance: a remote row (an instance record with no
//     row in the console box's registry) runs none of the hostname-keyed
//     box joins and takes its aliases from its row (remoteFacts) instead of
//     the local ListAliases; its instances literal (the
//     list URL it links back to) is unchanged and it writes nothing:
//     key-site.
//   - Server.channelHosts (the canary-retire guard) now also lists the
//     app's sidecar records under SidecarsPrefix and reads each with
//     GetSidecarRecord, refusing on any read error, to count followers on
//     other boxes; it reads, never writes: key-site, like
//     Server.checkSidecars.
//   - Round 3 review: Server.channelHosts builds RecordKey for each of the
//     app's records, to match them against their listed modification
//     times; Server.retireUnsettled (replacing round 2's
//     unsettledFollowers) lists RecordsPrefix and SidecarsPrefix with
//     modification times (ListMod) and reads the console audit log and the
//     box reports. Neither writes anything: key-site.
//   - Server.deleteRead, Server.finishSeedOnce and
//     Server.retireClaimHostRecord, three of the console's record
//     deletions, each note the app in the canary-retire guard's in-memory
//     deletion log before deleting (noteRecordDeletion); their deletes and
//     classes are unchanged. Merging main (a912a342) brought the lifetimes
//     retirement: Server.allocCleanLocked's stale-record delete notes the
//     app too (class unchanged), as do retireRecordWithLifetime and
//     purgeAppWithLifetimes, which are not write sites of their own.
//   - Round 4 review: Server.recordStamps is new, listing RecordsPrefix and
//     SidecarsPrefix with modification times for the canary retire's
//     before/after comparison; Server.retireUnsettled refuses a key the
//     follower read did not see; Server.pageRecords reads the bucket, not
//     the record view, for an app the console just deleted a record of.
//     None writes anything: key-site.
//   - Server.handleRetireCanary's pointer delete is conditional on the etag
//     its check read; it writes no record and no other object.
//   - Server.pageRecords is new (round 1 review): the app pages' record
//     reader. It lists RecordsPrefix for the viewed account's app and reads
//     each record not already a local row with GetRecord, through the
//     record view's snapshot when armed; it writes nothing: key-site, like
//     Server.appInstanceCount.
//   - Round 6 review: Server.pageRecords holds each app's judged record
//     read in the box-report cache for a minute (dropped by every deletion
//     note) and no longer takes a skip set. Reads only: key-site.
func consoleRemoteInstancesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), consolePerf1WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/instancepage.go", "Server.handleAppInstance", "key-site", "lit:instances", "5208ae08d92c1022d7849e4ad50578460bb01b521983e09ee2f39af528a1dc55"},
		{"internal/console/server.go", "Server.channelHosts", "key-site", "key:RecordKey,key:SidecarsPrefix", "05c81080b1bd975c844e031830246881397e2b1864e1dc4a27bd425c77535d99"},
		{"internal/console/apiinstanceimport.go", "Server.deleteRead", "key-site", "key:RecordKey", "b0c92beff1fa7a4f7bbd86ac5c85d675ad4253801bd0bc39cea09c29e34733d3"},
		{"internal/console/seedfinish.go", "Server.finishSeedOnce", "key-site", "key:RecordKey", "940dcce4011bc7eaee0884338166ef04f347a82f576dbaf858c9e8879a32911f"},
		{"internal/console/lifetimes_create.go", "Server.allocCleanLocked", "key-site", "key:RecordKey", "a6f1a6c5f15fec828ab9ff64ca153d6a6b032716d628924caa925640a44f7856"},
		{"internal/console/claim_retire.go", "Server.retireClaimHostRecord", "key-site", "key:claimRetireRecordKey", "3c30cfcad8f2edb3c38b7dd9e56697cd3e17ce3a7fa0e76eb815adf3dad7bd4d"},
		{"internal/console/remoteinstances.go", "Server.retireUnsettled", "key-site", "key:RecordsPrefix,key:SidecarsPrefix", "c1c706feafbb7769a6b3d04e2010cd330d6196a08a4f0068dfd8c530cce8541b"},
		{"internal/console/remoteinstances.go", "Server.pageRecords", "key-site", "key:RecordsPrefix", "6411bbf313cfbb77faeccf6514c907ca339ddd42ccbb90ef93cefa69f6825397"},
		{"internal/console/remoteinstances.go", "Server.recordStamps", "key-site", "key:RecordsPrefix,key:SidecarsPrefix", "c38f120e5be0e8c883b6da7d86df23a5b6b495a31732732e6cbe6efe5821ff43"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			entries = append(entries, r)
		}
	}
	return entries
}
