package provision

// plainBackup1663WriteCensusInventory is the record-write census for branch
// plain-backup-1663 (discussion #1663: the restore drill's daily plain
// copy, slice 1, Task 1 and its review fixes), layered on
// egressNames1732WriteCensusInventory (main's newest layer after merging main
// on 2026-12-13), keeping every repin of that layer and the ones under it.
// Reviewed by the branch author against the source. No record write is
// added or reclassified; one digest moves.
//
// Re-pinned, kinds and class unchanged:
//
//   - dbverify.PublishOver: the same Get-then-CAS Put of
//     dbverify.KeyFor(rec.Box), three attempts, the same ErrInvalidRef
//     refusal and the same removal of hosts someone else removed. Inside
//     each attempt, after the removals, the body is now fitted to
//     dbverify.RecordMax (FitPlain): a record over it only with its plain
//     outcomes is marshalled without them (the caller's rec keeps them).
//     It writes nothing else and no record path. nonrecord / sel:Put, as
//     before.
func plainBackup1663WriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/dbverify/dbverify.go", "PublishOver"}: "7d0276f8a759a931fc3674dc950a198d1cbc77702f0a854831e25d1256d8b1c5",
	}
	classes := map[[2]string]string{
		{"internal/dbverify/dbverify.go", "PublishOver"}: "nonrecord",
	}
	base := egressNames1732WriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			if e.Class != classes[id] {
				panic("plain-backup-1663 re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("plain-backup-1663 re-pins an unlisted unit")
	}
	return entries
}
