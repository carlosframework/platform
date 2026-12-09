package provision

// logshipHourCutWriteCensusInventory is the record-write census for branch
// feat/logship-hour-cut (discussion #1830 slice B1, spec
// 2026-12-09-logship-hour-cut-design.md), layered on
// processFormation1743WriteCensusInventory (main's newest layer at
// 6efbcfc65, the branch's base), keeping every repin of that layer and the
// ones under it. Reviewed by the branch author against the source. No
// record write is added or reclassified; one digest moves.
//
// Re-pinned, kinds and class unchanged:
//
//   - shipChunk (host, logship.go): the create-only PUT of one log or
//     errors chunk, and the read-back after a conflict. It now reports
//     what it established (created, found, collided, or unknown) instead
//     of a bare error: a failed read-back is unknown, not a conflict, and
//     the log line says which. The read-back (sameObject) reads at most
//     one byte past the body. The PUT, its key and its create-only
//     condition are unchanged. nonrecord / sel:Put, as before.
func logshipHourCutWriteCensusInventory() []censusEntry {
	repins := map[[2]string]string{
		{"internal/host/logship.go", "shipChunk"}: "154af016de3c353cd53ac0fe13789fcdf83a1e374d5f8e2c26843ba5af020a53",
	}
	classes := map[[2]string]string{
		{"internal/host/logship.go", "shipChunk"}: "nonrecord",
	}
	base := processFormation1743WriteCensusInventory()
	entries := make([]censusEntry, 0, len(base))
	for _, e := range base {
		id := [2]string{e.File, e.Unit}
		if d, ok := repins[id]; ok {
			if e.Class != classes[id] {
				panic("logship-hour-cut re-pin changes the class of " + e.File + ":" + e.Unit)
			}
			e.Digest = d
			delete(repins, id)
		}
		entries = append(entries, e)
	}
	if len(repins) != 0 {
		panic("logship-hour-cut re-pins an unlisted unit")
	}
	return entries
}
