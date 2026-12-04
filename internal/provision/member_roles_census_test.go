package provision

// memberRolesWriteCensusInventory is the member-roles review of the
// record-write census: the console's route table (var routeDecls) gains
// POST /a/{sqid}/members/role, the Team page's owner door that changes a
// membership role in the console DB and writes no record. Its kinds and
// class are unchanged; only the digest moves.
func memberRolesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), privateStoreScan1653WriteCensusInventory()...)
	reviewed := censusEntry{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "2af0d7b9e164b05dfe04c9e5986276dddc724e0cfd0b968437f4592b648dfaa0"}
	for i, e := range entries {
		if e.File == reviewed.File && e.Unit == reviewed.Unit {
			entries[i] = reviewed
			return entries
		}
	}
	return append(entries, reviewed)
}
