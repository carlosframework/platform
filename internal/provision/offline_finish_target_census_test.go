package provision

// The offline-finish-target record-write census overlay (#2197). No record
// write is added.
//   - Server.handleAPIInstanceList (re-pinned): each row's record goes through
//     recordForAccount, which leaves out what a box may still hold after an
//     aborted move. It changes the reply's own copy only.
//   - movesWorker.offlineLand (re-pinned): stops when landReport finds that
//     the move went back before it landed anything. The target's report is
//     written by then; nothing lands and no instance record is written.
func offlineFinishTargetWriteCensusInventory() []censusEntry {
	pins := map[string]string{
		"internal/console/apiinstances.go:Server.handleAPIInstanceList": "ef48b97cbace468f807c27e476febd365d48af270aefa592f7132ef9734fb29d",
		"internal/host/movesoffline_land.go:movesWorker.offlineLand":    "d5a0bcec23c84b490611174316d1f2aa209520892e35a5afafc241399d995f38",
	}
	entries := append([]censusEntry(nil), managedBoxLapseWriteCensusInventory()...)
	for i, e := range entries {
		if d, ok := pins[e.File+":"+e.Unit]; ok {
			entries[i].Digest = d
			delete(pins, e.File+":"+e.Unit)
		}
	}
	if len(pins) != 0 {
		panic("offline-finish-target re-pins an unlisted unit")
	}
	return entries
}
