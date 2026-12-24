package provision

// quickMoves1WriteCensusInventory is the record-write census for quick moves
// slice 1 (branch region-move-simplify-ha), layered on
// consoleBackupWriteCensusInventory. No record write is added, and none changes
// its key, its fields or its guard. The branch author's reading of the source,
// for the branch's reviewer to check:
//
//   - Server.handleAPIInstanceMoveRequest (internal/console/apiinstancemove.go),
//     re-pinned: with Phase 1 off it answers that moves are not enabled, past
//     moveGate, and hands nothing to the legacy request handler, which is
//     deleted with its record write. The Phase 1 path, which holds this unit's
//     own write, is unchanged. record-writer, as before.
//   - Server.offlineTakeLock (internal/console/apiinstancemove_offline.go),
//     re-pinned: reading who holds the lock moved to offlineLockHeld. The same
//     two Puts of control/offline-moves/active.json, create-only and then under
//     the ETag read; the second is now also create-only when the lock went away
//     in between (an empty ETag). nonrecord, as before.
//   - movesWorker.offlineLand (internal/host/movesoffline_land.go), re-pinned:
//     one result more of landReport is dropped. The transition to landed is
//     unchanged. record-writer, as before.
//   - movesWorker.offlineArchive (internal/host/movesoffline_seal.go),
//     re-pinned: one comment. nonrecord, as before.
//   - movesWorker.offlineTakeSeal (internal/host/movesoffline_seal.go),
//     re-pinned: three refusals before the tombstone or the checkpoint, the
//     staged replica under the move's own prefix, and the target's bucket and
//     region in the seal. Its Puts are the ones it had. nonrecord, as before.
//   - var OfflineManifest (internal/moves/offline.go), re-pinned: the db row's
//     description. Text in a table. reference, as before.
//   - Reconcile (internal/provision/reconcile.go), re-pinned: asks heldFor
//     whether a move holds a row, one it has or one it would mint. No record
//     is written there. key-site, as before.
//   - moveMain (move.go), re-pinned: the offline door's path comes from
//     offlineMovePath. key-site, as before.
//   - offlineMovePath (move.go), new: that path, a console URL with
//     "/instances/" in it. It names no record key. key-site, as moveMain is for
//     the same literal.
func quickMoves1WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/console/apiinstancemove.go", "Server.handleAPIInstanceMoveRequest"}: "7a5c1ad07fc86ced6eca4b1608bfe04ff2110c9ae4f3f66512ab999c75b3b9bd",
		{"internal/console/apiinstancemove_offline.go", "Server.offlineTakeLock"}:      "165b265fa425b88eef5c2c546c914c3cb93c777cfd395b7ce669d4bfd8028dbe",
		{"internal/host/movesoffline_land.go", "movesWorker.offlineLand"}:              "a0da08d62022c0a31ff54e3f4c96360ccc1d910cae059df93887c5fcc025f30b",
		{"internal/host/movesoffline_seal.go", "movesWorker.offlineArchive"}:           "fd6951ff161e6cfe7bc01a32e6475ad935fa03f8ebb0a9edd12f82079b73cc7f",
		{"internal/host/movesoffline_seal.go", "movesWorker.offlineTakeSeal"}:          "3a78dd8c96503a5b2cb1006e248ffc71d8af0d5f3fac3f37176217ba4662515e",
		{"internal/moves/offline.go", "var OfflineManifest"}:                           "ebf822a55c1a89bf726ee8a1800ad4725e33b3962b0da2bbbca3764c0b2f877d",
		{"internal/provision/reconcile.go", "Reconcile"}:                               "6681913139d59ff0228ca09aa7d36cc189a158a6ce74b2beba72692e81b0286e",
		{"move.go", "moveMain"}: "30bf55f4d2da4a2f69b839b57221f396e50403250909a8bd611d716062b581d1",
	}
	entries := append([]censusEntry(nil), consoleBackupWriteCensusInventory()...)
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("quick-moves-1 re-pins an unlisted unit")
	}
	return append(entries, censusEntry{"move.go", "offlineMovePath", "key-site", "lit:instances",
		"5989d2d21178a2f48bc6622be78e31d4aa90b117288377cb0dc08b22e0b81c62"})
}
