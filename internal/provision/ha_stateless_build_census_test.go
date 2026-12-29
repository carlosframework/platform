package provision

// The HA stateless-build record-write census overlay (#2202). No record
// write is added.
//   - SetRecordReplicaRelease (re-pinned): refuses a new release attempt on
//     an HA instance's record with ErrFenced, before the update it guards.
//     An HA instance runs every build, and its release command, under its
//     lease. The write itself is unchanged.
//   - Service.statelessObservation (re-pinned): refuses a start beside the
//     lock when the record it has just read says HA. It writes nothing.
func haStatelessBuildWriteCensusInventory() []censusEntry {
	pins := map[string]string{
		"internal/activator/stateless.go:Service.statelessObservation": "f43698b38f7c97fdb655eefe64f3d5de7bfe14b6d89975009e762798b4c5a154",
		"internal/provision/replicadeploy.go:SetRecordReplicaRelease":  "f3b696e18ae71fc0798699705be31a2bb50ecdc9eead256d10f517e9ce88d5d2",
	}
	entries := append([]censusEntry(nil), offlineFinishTargetWriteCensusInventory()...)
	for i, e := range entries {
		if d, ok := pins[e.File+":"+e.Unit]; ok {
			entries[i].Digest = d
			delete(pins, e.File+":"+e.Unit)
		}
	}
	if len(pins) != 0 {
		panic("ha-stateless-build re-pins an unlisted unit")
	}
	return entries
}
