package provision

// billingOverviewSpeedWriteCensusInventory is the billing-overview-speed
// review of the record-write census, layered on
// groupRollVerbWriteCensusInventory. The console's route table (var
// routeDecls) gains two methodless declarations for the Billing pages'
// background sync: /fleet/billing/sync (start, operator + CSRF) and
// /fleet/billing/sync/status (JSON status). Their handlers
// (opbilling_sync.go) write no record: the sync runs the existing billing
// money pass and reads Economics and the bills. Its kinds and class are
// unchanged; only the digest moves.
func billingOverviewSpeedWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), groupRollVerbWriteCensusInventory()...)
	r := censusEntry{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "d2fb2693d88d5c4701a900f646d6a8bfb6ad0852a58cb170d96463345a0e01c6"}
	for i, e := range entries {
		if e.File == r.File && e.Unit == r.Unit {
			entries[i] = r
			return entries
		}
	}
	return append(entries, r)
}
