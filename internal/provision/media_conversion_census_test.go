package provision

// Record-write census re-pin for media conversion, plan 2 (console side,
// branch media-conversion), layered on namedUnitsParamWriteCensusInventory
// (main's newest at c0df6a51). Reviewed by the branch author and, with the
// branch, the cross-model reviewer. No record write is added, moved or
// reclassified; each unit's kinds are unchanged and only its source moved:
//   - Server.finishDemoClaimAbort (demo_claim_transfer.go): after TrashApp
//     and before the existing PurgeAppExcept, it asks release.PurgeAppGuards
//     (the purge's own guards, read only) and then s.mediaPurgeRetire, which
//     retires the target app's media jobs in the console's job table (SQLite,
//     not the record store) under the store-walk lock; a refusal or error
//     stops the abort before anything is swept. The PurgeAppExcept call and
//     its provision.IsRecordKey keep are unchanged. Kinds: key:IsRecordKey.
//   - var linkedPolicies (linkedpolicy.go): four more linkedRefuse entries
//     for the new doors (store/uploads GET and POST, media/conversions POST
//     and GET). Kinds: lit:instances,lit:sidecars, unchanged.
//   - const#1 (plangrace.go): a new capMedia capID ("media") in the same
//     const block. Kinds: lit:sidecars, unchanged.
//   - var routeDecls (routedecls.go): five more route declarations
//     (store/uploads GET and POST, media/conversions POST and
//     media/conversions/{id} GET, system/media GET) with their roles and
//     handlers. Kinds: lit:instances,lit:sidecars, unchanged.
func mediaConversionWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), namedUnitsParamWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/demo_claim_transfer.go", "Server.finishDemoClaimAbort", "key-site", "key:IsRecordKey", "5a97f8cbaf1aa25da0d8c2c68b7c53848a1c9346ba7913faab1cfcca55ca2c7b"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "df97ea6dcc53b7c9d9cbcc3c1a344eaa188f43f3a14238a138b0b792aba037fe"},
		{"internal/console/plangrace.go", "const#1", "key-site", "lit:sidecars", "e5a2eb9f92bc5ca798758d3a620343dc645bb19837d8d035ac2b749a99abb5de"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "933b4c0243009d914eb9f39d5f0301111ef9736dc4bbb7cb259ad7bb09987a11"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("media-conversion re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("media-conversion re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
