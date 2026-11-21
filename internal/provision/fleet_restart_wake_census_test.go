package provision

// fleetRestartWakeWriteCensusInventory is the record-write census for the
// fleet box restart wake (branch fleet-restart-wake, plan
// 2026-11-21-fleet-restart-wake), layered on
// fleetSeededCreate3WriteCensusInventory (main's newest at fe854a4e).
// Reviewed by the branch author against the source. No class or site kind
// changes; one unit is re-pinned:
//
//   - Service.statelessObservation (internal/activator/stateless.go):
//     passes the wake's ctx to cfg.ReplicaRecord, whose signature now
//     takes one so the agent can read the record live on a lifetime index
//     miss (internal/host replicaRecordObservation). It writes no record;
//     its reference to statelessRecordKey (a context key) is unchanged.
func fleetRestartWakeWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetSeededCreate3WriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/activator/stateless.go", "Service.statelessObservation", "reference", "key:statelessRecordKey", "54934202bd46b45496ee4aa7ed1e401d39f636411356f3567e4ac5613fdc18a5"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fleet-restart-wake census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("fleet-restart-wake census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
