package provision

// regionSecretsKeyWriteCensusInventory is the record-write census for branch
// one-platform-p9-region-secrets-key (a secrets key per region, platform
// #202 R2), layered on onePlatformP15DoorCacheWriteCensusInventory (the inventory
// TestPlan9B8RecordWriteCensus used before this branch). No record write is
// added, and no write's key or body shape changes except the console record
// below. Astra 6.3 approved all five sites at 471977a8a. The round 3
// fix re-pins fleetOwnerHistory for a duplicate-field check on the same
// bytes before accepting the history. Its reference classification stands.
//
// New:
//   - fleetOwnerHistory (internal/console/regionsecrets.go): reads one fleet
//     owner record at console start (st.Get, never a write) and hands its
//     body to hostops.ClassifyMutation for judgement as a create. "Put" is
//     the Method of that hostops.MutationTarget, a value the classifier
//     compares; nothing is put. reference, like classifyFleetOwner, whose
//     rule it reuses.
//
// Re-pinned (classes and kinds unchanged):
//   - putManifestAt (internal/appconfig/store.go): refuses a manifest whose
//     further envelopes (Var.SealedAlso) are malformed, before the same Put
//     of the same config manifest. nonrecord, as before.
//   - Server.handleAPIInstanceMoveRequest (internal/console/apiinstancemove.go):
//     refuses a move into or out of a region with a secrets key of its own,
//     before any box is chosen or anything is staged. The SetRecordMove
//     site is unchanged. record-writer, as before.
//   - Server.handleAPIInstanceUpdate (internal/console/apiinstances.go): a
//     rebind's environment is asked the region key check
//     (regionKeyCreateRefusal) beside the owned-environment binding check,
//     before the same UpdateRecord. record-writer, as before.
//   - Server.PublishMovesConsole (internal/console/server.go): the console
//     record (control/moves-console.json) also carries
//     region_secrets_key_fps, the fingerprints of the region public keys
//     the console holds; public halves only. The same PutReplace of the same
//     key. nonrecord, as before.
func regionSecretsKeyWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), onePlatformP15DoorCacheWriteCensusInventory()...)
	repins := map[[2]string]string{
		{"internal/appconfig/store.go", "putManifestAt"}:                               "690892bee0f047c4c3e99bb73828e93860a1ddf8a9934e13f06d0c6ef32c3da0",
		{"internal/console/apiinstancemove.go", "Server.handleAPIInstanceMoveRequest"}: "90dcb7e119b2da8f599a4b8ef8dca5ecba960ab737c243c4264543dccf2cac51",
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate"}:         "fa9bb3a64c74366284611a04945cdc167b90b5baa2f87782a9e9166179007237",
		{"internal/console/server.go", "Server.PublishMovesConsole"}:                   "0a1df9c182fa4b2e974a9e85646d5e947bd72d97553cc462dd60d4fcc0e82c72",
	}
	for i, e := range entries {
		if d, ok := repins[[2]string{e.File, e.Unit}]; ok {
			entries[i].Digest = d
			delete(repins, [2]string{e.File, e.Unit})
		}
	}
	if len(repins) != 0 {
		panic("region-secrets-key re-pins an unlisted unit")
	}
	return append(entries,
		censusEntry{"internal/console/regionsecrets.go", "fleetOwnerHistory", "reference", "str:Put", "447c892fe78b25e12447b2810683e236d38372c2b44b1e17e589bdacf0a4561b"},
	)
}
