package provision

// Record-write census entries for managed fleets 1b (branch managed-fleets-1b;
// spec docs/superpowers/specs/2026-10-28-managed-fleets-design.md, 1b
// addendum rule 6), layered on devboxModeWriteCensusInventory (main's
// newest at e89bcf6a).
// Reviewed by the task author against the source.
//
// Task 1, one re-pin and one new unit:
//   - internal/provision/provision.go SetRecordRegion (record-writer): when
//     the region changes it also clears the record's FleetBox and
//     FleetBoxAt (a box is a place inside a region) and leaves
//     FleetBoxMoved as it is. Same updateRecord scaffold, same refusals.
//   - internal/provision/fleetbox.go SetRecordFleetBox (record-writer, new):
//     writes FleetBox and FleetBoxAt, and sets FleetBoxMoved on a relabel
//     from one non-empty label to another, only while the record's Region,
//     FleetBox and CreatedAt equal the caller's expectation (checked inside
//     the updateRecord mutation, so inside each retry); otherwise
//     ErrFleetBoxMoved. It reaches the store through updateRecord only.
//
// Task 2, two new units the Task 2 commits left unlisted (classified in
// Task 3, read against the source at 45f8ff5a):
//   - internal/console/fleetbox.go fleetInventory.readRecords (key-site): lists
//     RecordsPrefix with ETags and reads each changed record through the
//     lifetime judge (Observe / ObserveWith). No Put, no Delete.
//   - internal/console/fleetbox.go fleetInventory.readSidecars (key-site):
//     lists SidecarsPrefix with ETags and reads each changed record through
//     GetSidecarRecord. No Put, no Delete.
//
// Task 3, one re-pin:
//   - internal/provision/reconcile.go Reconcile (key-site): the record scan
//     skips a record labelled for another fleet box (ownsRecord) after the
//     scope check, and the removal phase's judged observation keeps a row
//     only when its record is in scope AND this box's. Same keys, no new
//     write: fewer records admitted, and a row of another box's record goes
//     through the existing removal (claimRetire / DeleteIfHold).
//
// Task 3 fix round 1, one re-pin:
//   - internal/provision/fleetbox.go SetRecordFleetBox (record-writer): after
//     the expectation check, a label change returns ErrFleetBoxImportInFlight
//     (wrapping a *SeedMoveError from SeedSource.MoveBlock) while the record's seed
//     blocks a move, the test SetRecordRegion applies. It writes less, never
//     more; same updateRecord scaffold.
//
// Task 6b, one re-pin and one new unit (classified in Task 8, read against
// the source at the merge of origin/main c24e7a04):
//   - internal/console/authcli.go Server.registerCLIRoutes (key-site): one
//     more CLI route, POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/drain
//     to handleAPIFleetDrainBox, with the same zero svcrole.Set as its
//     detach and rotate neighbours. Same literals, no record write here.
//   - internal/console/fleetrelabel.go Server.writeRelabels (record-writer,
//     new): for each planned relabel, marks the destination box labelled
//     (MarkFleetBoxLabelled, a registry write) and then writes the record's
//     box through provision.SetRecordFleetBox with the record's Region,
//     FleetBox and CreatedAt as read, so a record that changed since is
//     left (ErrFleetBoxMoved) and one with an import in flight is left
//     (ErrFleetBoxImportInFlight). It reaches the store only through the
//     typed provision API.
func managedFleets1bWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetAlertsWriteCensusInventory()...)
	replacements := []censusEntry{
		// Task 1: a region change clears the box; the same scaffold.
		{"internal/provision/provision.go", "SetRecordRegion", "record-writer", "key:SetRecordRegion,key:updateRecord", "f9daa5f51657cedf65d654f2c9386c240e6cd4ef1f5072a0a854da3bf437efad"},
		// Task 1: the conditional box setter. Re-pinned in Task 3 (fix
		// round 1): a label change refuses while the seed blocks a move.
		{"internal/provision/fleetbox.go", "SetRecordFleetBox", "record-writer", "key:SetRecordFleetBox,key:updateRecord", "ff30a14c034dd49569ac265808be7681d3dcee2020374e8357f2cc9234da3575"},
		// Task 2: the console's fleet inventory reads (classified in Task 3).
		{"internal/console/fleetbox.go", "fleetInventory.readRecords", "key-site", "key:RecordsPrefix", "708adbede017825865e2306f0380d5d6494f7e7c88dbf4f18627caf46356b8ed"},
		{"internal/console/fleetbox.go", "fleetInventory.readSidecars", "key-site", "key:SidecarsPrefix", "45585354225333e57e9e8bdea495528000bbfed60758fe54a78ac0d63f7cd90c"},
		// Task 3: a fleet box admits only its own records.
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "ae12f8f6b360ea5015ea05fcffad003a8f01ec8939f5df6c6b0548e17a558325"},
		// Task 6b: the drain door's CLI route.
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "1d85e0a661e5bd425c425b2117170c4e4a0d519ebb6d6e79e18067ffbf510759"},
		// Task 6b: the relabel pass's record writes, through the typed API.
		{"internal/console/fleetrelabel.go", "Server.writeRelabels", "record-writer", "key:SetRecordFleetBox", "14edf982b960a36af4a0ae48634499011bf4498aca9f58fda45cce89b07769e3"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class {
					panic("managed-fleets-1b re-pin changes the class of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			entries = append(entries, r)
		}
	}
	return entries
}
