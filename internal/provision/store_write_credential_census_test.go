package provision

// storeWriteCredentialWriteCensusInventory is the record-write census for
// branch store-write-credential (spec
// 2026-11-25-store-write-credential-design), layered on
// managedFleets2b2WriteCensusInventory (main's newest after merging
// origin/main into this branch). Reviewed by the branch author against
// the source. No record write is added, moved or reclassified; two key-site
// tables are re-pinned:
//
//   - var routeDecls (console): two new declarations, POST
//     .../store/credentials (handleAPIStoreCredentials) and POST
//     .../store/credentials/revoke (handleAPIStoreCredentialsRevoke), in
//     apistorecredentials.go, kindCLI with Service (and so Admin). They
//     write the store's write-credentials state object and the console
//     floor in the deployment bucket, and IAM; neither writes an instance
//     or sidecar record. The instances and sidecars literals are
//     unchanged: still key-site.
//   - var linkedPolicies (console): the same two routes classified
//     linkedRefuse, as the other store doors are. Literals unchanged.
//
// Two new nonrecord write sites, neither a provision record:
//
//   - objstore claimRawPutWriteCredentialsIn: the store's write-credentials
//     state object, apps/<acct>/<app>/write-credentials[/<env>].json.
//   - release PutConsoleStoreWritersFloor: the console floor,
//     control/console-floors/store-writers.json, create-only.
func storeWriteCredentialWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), managedFleets2b2WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "960454cc281624e807f5e21974f942683935e13317c79dfa0deb2497d3e17a2e"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "47cfdf2c276fefbcd1286fb107f2597d21154a58acc41b64cf48d79850d8e03a"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("store-write-credential re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("store-write-credential re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries,
		censusEntry{"internal/objstore/writecred.go", "claimRawPutWriteCredentialsIn", "nonrecord", "sel:Put", "e307f507e240180f59f25449017f1a5e18ea3a2ede486ea4dc0da44ffa738f57"},
		censusEntry{"internal/release/consolefloor.go", "PutConsoleStoreWritersFloor", "nonrecord", "sel:Put", "0d012135862cfa72e00834958bc3372b0077726486a6249849b44f27a905150a"},
	)
}
