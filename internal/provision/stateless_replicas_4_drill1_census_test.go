package provision

// statelessReplicas4Drill1WriteCensusInventory is stateless replicas Plan
// 4's drill 1 fixes (#511, R18-R21) review of the record-write census,
// layered on the final wave's. Self-review only; the independent #280
// verdict is the controller's.
//
//   - SetRecordReplicaRelease (R18): a "released" transition on a record
//     with no copy assignment also records the coordinator box, the one
//     copy that ran the release, in Swap.Completed. Same CAS, field key,
//     F8 proof, term, lock and refusals; the writer already owned the
//     swap; no new write path.
//   - Reconcile (F4): the stateless binding callback is handed the row as
//     the pass's convergeOwned left it (one local registry Get for a set
//     row) instead of the row as first read; round 1 logs that read's
//     error. No record write; same record keys.
//   - Server.replicaNext (R19; round 1, Astra A2): returns a blocked
//     error, writing nothing, when placement would retire a box that is up
//     and not draining while the result falls short of the count, or at
//     all unless the count is lowered. It writes less, never more; same
//     record key reads.
//   - No new record writer. The copies-1 instance retry (R20) arms the
//     retry through the existing RequestReplicaRetries; the joining copy's
//     kept answer (R21) is the existing ack through SetRecordReplicaDeploy.
//   - Merge of main af871da0 (v0.34.49; member backups 2a, #898) re-pins
//     two units both sides changed: var routeDecls carries main's backups
//     door (GET /api/cli/apps/{account}/{app}/instances/{host}/backups,
//     kindCLI) beside this branch's replica deploy door, and var
//     linkedPolicies carries main's linkedRefuse for that door beside this
//     branch's. Both sides' changes are kept; neither adds a record write.
//     key-site / lit:instances,lit:sidecars, as before.
//   - Merge of main 3eff9a80 (account subdomains, b997d89b) re-pins two
//     units both sides changed: var routeDecls carries main's four
//     subdomain routes (kindCLI, no service role) beside this branch's
//     doors, and Server.handleAPIInstanceList takes this branch's live
//     copy health first, then main's one namespace listing (canon) for
//     each row's public_host and the q filter. Both sides' changes are
//     kept; neither adds a record write. key-site, kinds as before.
func statelessReplicas4Drill1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), statelessReplicas4FinalWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/provision/replicadeploy.go", "SetRecordReplicaRelease", "record-writer", "key:SetRecordReplicaRelease,key:updateRecord", "27fdb1461f1214b2c71e4ac6e082a555212c13088ffdc73ee30811f67d536b09"},
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:RecordKey", "501636166226e3dd01de71a663f33fca6d12fee397f298a66338eda6bfda12ca"},
		{"internal/console/replicaplacement.go", "Server.replicaNext", "key-site", "key:replicaRecordKey", "5ab099447495c1f9c5280a2123fe268334bdb414a1f18c7cbbdb21ea9d6f3c4f"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "a77f0a5631d899f4fbe15db88fe470446a63eafef2a42d111898a4c01d8843b5"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "b26bfaca5a4be2a64a8c0a9be9889d57ca91da53b1046b2711ce0bcc6baf64a5"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "363815c5c9061ab2c389edc6342948c51b8e60bae2f3d9825628d7b7cbd72a9b"},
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
