package provision

// billingDashboard2WriteCensusInventory is the billing dashboard plan 2
// review of the record-write census, layered on Plan 1's
// billingDashboard1WriteCensusInventory. The console's route table (var
// routeDecls, which took the registrations out of NewServer on main) gains
// three methodless declarations for the operator Billing pages
// (/fleet/billing and its accounts and payments lists), whose handlers
// (opbilling.go) write no record. Its kinds and class are unchanged; only
// the digest moves.
func billingDashboard2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), billingDashboard1WriteCensusInventory()...)
	reviewed := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "149e4317a0be6a6a2161f39e0f7b43989013dcd00ef058c16c9d275d47721e3c"},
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
