package provision

// statelessReplicas4FinalWriteCensusInventory is stateless replicas Plan 4's
// final fix wave review of the record-write census, layered on Task 5's.
// Self-review only; the independent #280 verdict is the controller's.
//
//   - SetRecordReplicaRelease (item 1): a new attempt's baseline is now
//     per box: the writer sets Previous and Baselines together from
//     replicas.CarryBaselines (old Swap.Completed keep the old target,
//     every other box keeps the old baseline; a record with no assignment
//     keeps CarryLastGood), and a same-ID transition carries both from the
//     record, ignoring a box's copy. Same CAS, field key, F8 proof, term,
//     lock and refusals; no new write path. Micro-fix P1a: a new attempt
//     also sets BaselineSet (its baselines are explicit, so an empty one
//     is never read as LastGood), and a same-ID transition carries it
//     from the record, ignoring a box's copy; same write path.
//   - drill.untilView (item 9): the drill's view parser reads the CLI's
//     capitalised State and Health cells by column, and the failing-release
//     and hub-minute checks moved beside it. "instances" is still the
//     carlos CLI verb it runs; the drill holds no store and writes nothing.
//   - No new record writer. The coordinator's tick drive (item 2) goes
//     through the activator's existing release path and its typed writer;
//     the instance retry door (item 8) arms the retry through the existing
//     RequestReplicaRetries; the web-failed ack (item 3) is one more field
//     on the /deploy ack through the unchanged SetRecordReplicaDeploy.
func statelessReplicas4FinalWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessReplicas4Task5WriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/provision/replicadeploy.go", "SetRecordReplicaRelease", "record-writer", "key:SetRecordReplicaRelease,key:updateRecord", "7b001dfe233a2343515aa3f448bb9004906c5891d0a3045e518aebeeacae28b5"},
		{"scripts/stateless-replicas-drill/main.go", "drill.untilView", "key-site", "lit:instances", "c405d0fb1fdd66705cde240d50ced826b83f6b6f7af5392ab2e07d2e0d457531"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			entries = append(entries, r)
		}
	}
	return entries
}
