package provision

// Record-write census entries for edge request records (Plan 1 of
// docs/superpowers/specs/2026-10-24-edge-request-protection-design.md),
// layered on rootfsApps1WriteCensusInventory (main's last layer at the
// merge of 15a85ddf). registerCLIRoutes is main's body plus one route line, the
// edge reference code read (GET .../edge-refs/{code}, apiedgeref.go), on the
// logs read's gate and roles. The handler only reads: the mesh key to verify
// the code and the app's log chunks to find the record. Edge request records
// themselves go into the box's in-memory applog.Sink and ship with the app's
// log chunks through the existing logship path. Nothing in this plan writes
// an instance or sidecar record, and no write site is added.
func edgeRequestRecordsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), rootfsApps1WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "b4c66adfdd02dde0baec80d32f3961d5635ce92fd766dd6deb381700584aec17"},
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
