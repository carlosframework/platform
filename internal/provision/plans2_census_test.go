package provision

// Record-write census entry for plans-2-box-limits, layered on
// movesOfflinePrecopyWriteCensusInventory. Reviewed by the branch author; the
// census owner rules on #280 (PROPOSED-plans-2-box-limits).
//   - plans.PutMarker writes control/plans.json, the deployment's plans
//     marker, never an instance or sidecar record: nonrecord.
func plans2WriteCensusInventory() []censusEntry {
	return append(append([]censusEntry(nil), plan14ClaimRosterBindingWriteCensusInventory()...),
		censusEntry{"internal/plans/marker.go", "PutMarker", "nonrecord", "sel:Put", "28e544ee616f632d5ea97c3c29247d3afd37de80192413e00c69f6bf449a1eaf"},
	)
}
