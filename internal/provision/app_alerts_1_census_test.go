package provision

// appAlerts1WriteCensusInventory is the record-write census for branch
// app-alerts-1790 (app alerts slice 1, copy unhealthy alerts, #1790),
// layered on fix1789WriteCensusInventory (main's newest layer when this
// branch merged origin/main at 3161d9cba), keeping every repin of that
// layer and the ones under it.
// No record write is added, moved or reclassified; kinds and classes are
// unchanged, only three digests move.
//
//   - WriteBox (internal/status/snapshot.go), re-pinned: it now marshals
//     the first of three bodies that fits AdditiveHeartbeatLimit (768 KiB):
//     the whole heartbeat, the heartbeat without the copy sample marked
//     copy_fields_dropped, or today's heartbeat, written whatever its size
//     (heartbeatTiers). The key (status/boxes/<label>.json) and the
//     etag compare-and-swap write path with its one retry are unchanged.
//     nonrecord / sel:Put, as before.
//   - Server.finishDemoClaimAbort (internal/console/demo_claim_transfer.go),
//     re-pinned: in the same transaction, after the target's apps row is
//     deleted, forgetAppAlertRulesTx deletes that app's alert_app_rules
//     rows (console SQLite, the per-app alert settings). No bucket write is
//     added; the IsRecordKey check is unchanged. key-site / key:IsRecordKey,
//     as before.
//   - var routeDecls (console), re-pinned: two new declarations,
//     POST /fleet/alerts/rules/copy_unhealthy/apps and .../apps/delete,
//     the copy rule's per-app settings (operator pages, gateNoHostClaim).
//     The instances and sidecars literals are unchanged: still key-site.
func appAlerts1WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/status/snapshot.go", "WriteBox"}:                                "6c51831bf953c302b38a6792a8b0604bd8cd7c6a67a0526c94838fea15a0c147",
		{"internal/console/demo_claim_transfer.go", "Server.finishDemoClaimAbort"}: "8553ec0eb8943232364ab0633b9c8ea507ef01578a435f13e8f3f3b342cd4dd2",
		{"internal/console/routedecls.go", "var routeDecls"}:                       "fe2a0262d18fc689515666538dbe5b9d2d6f8074fe0ca860a7fa83206e260637",
	}
	classes := map[[2]string]string{
		{"internal/status/snapshot.go", "WriteBox"}:                                "nonrecord",
		{"internal/console/demo_claim_transfer.go", "Server.finishDemoClaimAbort"}: "key-site",
		{"internal/console/routedecls.go", "var routeDecls"}:                       "key-site",
	}
	base := fix1789WriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			if e.Class != classes[id] {
				panic("app-alerts-1 re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("app-alerts-1 re-pins an unlisted unit")
	}
	return entries
}
