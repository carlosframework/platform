package provision

// Hunt H3-M6 rounds 2 and 3 re-pin two console writers on the existing
// chain. Classes and key sites stay unchanged. Both now ask the shared
// data-transfer rule (dataTransferRefusal: a bucket read in sight, the held
// hostname-history state and the edges or fleet roster out of sight)
// before any write, and can only refuse earlier:
//   - handleAPIInstanceMoveRequest (Phase 1 branch), via moveTransferRefusal,
//     right after the "already in" refusal and before any policy read,
//     claim CAS or SetRecordMove;
//   - placeAppTarget, for the app's changed data-kind records (with its own
//     out-of-sight sentence, msgPlaceUnchecked), after the
//     sealed-values check and before the claim placement start, the
//     placement column write and every SetRecordRegion.
func h3m6LeftoverWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), secH3M2ScopedKeyWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/apiinstancemove.go", "Server.handleAPIInstanceMoveRequest", "record-writer", "key:SetRecordMove,lit:instances", "e5bfd15a685799b31cb36b9f1c4692a383bb79add3c051dfcddd117602f65720"},
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "1ea3d4cd38bbb58a30828f0e122cdd76783c4eebb04a15cf6138b232a2370eb0"},
	} {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("h3-m6 re-pin changes class or kinds: " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("h3-m6 re-pin of an unlisted unit: " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
