package provision

// processFormation1743WriteCensusInventory is the record-write census for
// branch process-formation-1743 (process sizes, a memory cap per worker
// type, #1743), layered on haFirstRequest1815WriteCensusInventory (main's
// newest layer when this branch last merged origin/main, at f59240ffb),
// keeping every repin of that layer and the ones under it. Reviewed by
// the branch author against the source. No record write is added or reclassified; nine
// digests move, one literal moves to a new unit, and one nonrecord write
// is new.
//
// Re-pinned, kinds and classes unchanged:
//
//   - Server.handleAPIInstanceList (console, apiinstances.go): reads the
//     app's process sizes once (listProcessSizes) and, for a
//     process-capable record, adds the sizes and their in-force view to
//     the row it answers. It writes nothing. key-site / lit:instances, as
//     before.
//   - Server.placeAppTarget (console, fleets.go): the floor lock and
//     barrier now apply to an app with any fleet-size requirement (web's
//     fleet size or a process size, appFleetRequirement), not only a web
//     size; re-pinned again over #892's move of the name lock and checks
//     ahead of the host-claim branch. The SetRecordRegion walk is
//     unchanged. record-writer, as before.
//   - Server.createRecordMarkedLocked (console, hostsused.go) and
//     Server.createRecordWithLifetimeLocked (console, lifetimes_create.go):
//     before the record is created, a sized app's create goes through
//     sizedCreateRecord or sizedCreate, which refuses or labels the record
//     in memory through the ordinary create labeller (fleetCreateLabelIn).
//     The record write (CreateRecord) is unchanged. record-writer and
//     key-site, as before.
//   - var routeDecls and var linkedPolicies (console): one new
//     declaration, PUT /api/cli/apps/{account}/{app}/policy/process-size
//     (handleAPIProcessSizePut, kindCLI, the zero Set), classified
//     linkedRefuse. It writes the console's process-size tables and the
//     app policy object, never an instance or sidecar record. The
//     instances and sidecars literals are unchanged: still key-site.
//   - Reconcile and mintHeld (provision, reconcile.go): the three policy
//     columns stamped on a converged row are now stamped by
//     appPolicyCols.stamp, which also stamps ProcessSizes. The record key
//     use is unchanged. key-site, as before.
//   - swapImport (provision, seedswap.go): the imported row also carries
//     the policy's ProcessSizes. record-writer, as before.
//
// Moved (the unit that held the literal no longer has a write site):
//
//   - gen.go hostMountLines -> sliceMountLines: the Slice=, BindPaths=,
//     ReadWritePaths= and WorkingDirectory= lines of a per-start drop-in
//     (/data/instances/<iid>, /run/carlos/instances/<iid>), unchanged but
//     for the Slice= line, which names the slice it is given: the copy's
//     (hostMountLines still passes SliceName(host)) or a capped worker's
//     own (CappedWorkerDropIn). key-site / lit:instances, as before.
//
// New nonrecord write, not a provision record:
//
//   - release PutConsoleProcessSizesFloor: the process sizes console
//     floor, control/console-floors/process-sizes.json, create-only (Put
//     with an empty if-match; ErrCASConflict is success), the same shape
//     and class as PutConsoleStoreWritersFloor.
func processFormation1743WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList"}:              "fa6cbd38fc7d63e71e327431ecb88860b2eba4ad622a0d190b3dab927feb8652",
		{"internal/console/fleets.go", "Server.placeAppTarget"}:                           "a70cd8771f6092a505b0aa82585e16690d92adae703d4e1c17cbe08702537a3e",
		{"internal/console/hostsused.go", "Server.createRecordMarkedLocked"}:              "c933a08ac6daad1c15400cf72082dca7fcde3ff2851c6c1f0925c26c162a0a8c",
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked"}: "732cd5f6aa20f0be5ce64d941e5bdbad1d2a9394ab048955db05bf43678423c5",
		{"internal/console/linkedpolicy.go", "var linkedPolicies"}:                        "8982ad64336e7c9bcd2a08033e182062b165f5caa3214e53631cba9c425b540d",
		{"internal/console/routedecls.go", "var routeDecls"}:                              "de5d446cb6e68b23ee1772aa5cdd980270685c661ff9184019b501fb15e037df",
		{"internal/provision/reconcile.go", "Reconcile"}:                                  "7b0ffe1633d4066ce6cfb4eb98cebcea4d43b04b3d3d02eebc0bb8afe49179d8",
		{"internal/provision/reconcile.go", "mintHeld"}:                                   "aa1fc653ba4a74f18fa7c787acf446b48bccc226646e24ba1ea06d4327ac74a0",
		{"internal/provision/seedswap.go", "swapImport"}:                                  "ca3f0b38782c27cf9d42944fdf7277fe5a89791320a02c4217c7093f40625275",
	}
	classes := map[[2]string]string{
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList"}:              "key-site",
		{"internal/console/fleets.go", "Server.placeAppTarget"}:                           "record-writer",
		{"internal/console/hostsused.go", "Server.createRecordMarkedLocked"}:              "record-writer",
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked"}: "key-site",
		{"internal/console/linkedpolicy.go", "var linkedPolicies"}:                        "key-site",
		{"internal/console/routedecls.go", "var routeDecls"}:                              "key-site",
		{"internal/provision/reconcile.go", "Reconcile"}:                                  "key-site",
		{"internal/provision/reconcile.go", "mintHeld"}:                                   "key-site",
		{"internal/provision/seedswap.go", "swapImport"}:                                  "record-writer",
	}
	moved := map[string]bool{
		"internal/instancectl/gen.go:hostMountLines": true,
	}
	base := haFirstRequest1815WriteCensusInventory()
	entries := make([]censusEntry, 0, len(base)+1)
	for _, e := range base {
		if moved[e.File+":"+e.Unit] {
			delete(moved, e.File+":"+e.Unit)
			continue
		}
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			if e.Class != classes[id] {
				panic("process-formation-1743 re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("process-formation-1743 re-pins an unlisted unit")
	}
	if len(moved) != 0 {
		panic("process-formation-1743 moves an unlisted record-write unit")
	}
	return append(entries,
		censusEntry{"internal/instancectl/gen.go", "sliceMountLines", "key-site", "lit:instances", "26d504e48a62ab4fce7b6eb0a5b94bc3d6bc261896b502933bd61495fd53370a"},
		censusEntry{"internal/release/consolefloor.go", "PutConsoleProcessSizesFloor", "nonrecord", "sel:Put", "c7253a181f5f9dbcf6658ef50a4770ca890da966b89b3b9d39bc7fdad3f94dd2"},
	)
}
