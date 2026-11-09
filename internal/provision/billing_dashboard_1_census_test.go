package provision

// billingDashboard1WriteCensusInventory is the billing dashboard plan 1
// review of the record-write census: the console's route table (var
// routeDecls, which replaced Server.registerCLIRoutes on main) gains the two
// operator read doors GET /api/cli/billing/revenue and GET
// /api/cli/billing/payments, which read the console DB only and write no
// record. Its kinds and class are unchanged; only the digest moves.
func billingDashboard1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), cliRegistryWordsWriteCensusInventory()...)
	reviewed := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "8a976d15cef2f798bd87c6ba14a69feeeabb26a5883fba539683376c352001ac"},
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
