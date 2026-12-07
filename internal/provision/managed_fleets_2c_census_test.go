package provision

// Record-write census entries for managed fleets 2c-lite (#457), layered on
// publicShareWriteCensusInventory (main's newest layer at d64ee012). Two
// reviewed units are re-pinned, class and kinds unchanged; the branch adds
// no record-write unit the census sees. Reviewed by the branch author;
// independent approval is the controller's, with the branch census card
// (census-proposal-managed-fleets-2c.md).
//
//   - Server.placeAppTarget (internal/console/fleets.go): when its gated
//     placement UPDATE writes no row (!ok) and the target is a fleet, it
//     makes one read of that fleet's removal gate
//     (Store.ManagedFleetRemoving, managed_fleet_storage.removing) and
//     answers 409 C53 when it is set, 500 when the read fails, else the
//     existing incarnation-changed copy (Task 6, ruling F5). The record
//     stamp is still SetRecordRegion, reached only after the column write
//     succeeded; no record key or write added. Witnessed by
//     TestManagedFleetRemoveGate and TestPlaceGateReadFails.
//   - var routeDecls (internal/console/routedecls.go): three declarations,
//     POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/remove (Task 5),
//     POST /api/cli/fleets/{account}/{fleet}/remove (Task 6) and
//     POST /api/cli/system/managed-fleets/confirm-gone (Task 7), each
//     kindCLI with the zero svcrole.Set. Their handlers write records only
//     through the reviewed relabel path (drainBoxHeld's writeRelabels,
//     SetRecordFleetBox); the instances and sidecars literals are the
//     table's own; no record key is built or written here.
func managedFleets2cWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), pathMapsFollowups1733WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "d0b99f82bee7be1fc7c6602e00140e505ac4142dabca9f928b22dee4168ca382"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "36eebfee6fa4d840b80650d4e7c49681568036ebfdd5c861f01c7c5d5d01ca8e"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("managed-fleets-2c re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("managed-fleets-2c re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
