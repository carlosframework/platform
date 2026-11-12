package provision

// statelessReplicas4Task2WriteCensusInventory is stateless replicas Plan 4
// Task 2's review of the record-write census, layered on Task 1's.
// Self-review only; the independent #280 verdict is the controller's.
//
//   - SetRecordReplicaRelease: the writer now owns Previous. A new attempt
//     records the LastGood it began with as Previous (the baseline copies
//     run until the target is allowed on them, replicas.Deploy.Baseline);
//     a same-ID transition keeps the record's Previous and ignores the
//     box's copy of it, and the two replay checks no longer compare it.
//     Same CAS, field key, F8 proof, term and lock; no new write path.
//   - prepareStateless: a set row's baseline is prepared from the record's
//     deploy with no release, and a build the row does not name is refused
//     before any release. It writes no record; its only record reference
//     is the unchanged statelessRecordKey observation.
//   - No new record writer. The swap worker's ACK goes through Task 1's
//     /deploy door and SetRecordReplicaDeploy, unchanged.
//
// Fix round 1, self-review:
//   - prepareStateless: a set row's build its pointer does not name starts
//     only as the record's baseline or its committed, permitted target
//     (adopted through prepareStatelessRelease's durable path, which never
//     begins an attempt); a build the pointer names, a rollback included,
//     takes the release path. It still writes no record; the reference is
//     the unchanged statelessRecordKey observation.
//
// Fix round 2, self-review:
//   - prepareStateless: the no-release shortcut is decided per box from the
//     record (this box's baseline, or its permitted target adopted through
//     the durable path), whatever the pointer says; only a build that is
//     neither, and that the pointer names, begins a new attempt. Still no
//     record write; the reference is unchanged.
//   - The worker-failure ACK is one more field on Task 1's /deploy ack,
//     through the unchanged SetRecordReplicaDeploy (replicas.NextDeploy
//     halts the deploy); no new writer.
//
// Fix round 3, self-review:
//   - prepareStateless checks this box's baseline before the adopt path,
//     so a completed box restarts on the target while a retry is
//     requested; for the passed target it calls the same escrow recovery
//     the adopt path ran. Still no record write; the reference is
//     unchanged.
func statelessReplicas4Task2WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessReplicas4Task1WriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/activator/stateless.go", "Service.prepareStateless", "reference", "key:statelessRecordKey", "3151a8c2583249a51f15e2bf596306a1e94f012ad81864e8feacaaca0628c3a1"},
		{"internal/provision/replicadeploy.go", "SetRecordReplicaRelease", "record-writer", "key:SetRecordReplicaRelease,key:updateRecord", "4cf65247d1cb0e75c0bd61aa18eefad95e877c2ab89790a718e075e091e249df"},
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
