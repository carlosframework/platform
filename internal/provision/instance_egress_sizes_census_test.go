package provision

// Record-write census entries for instance-egress-sizes-328-329 (#328 per-app
// egress allow, #329 operator-set instance sizes; spec
// docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md),
// layered on consoleUXNavWriteCensusInventory (main's newest at the merge of
// origin/main e49282b9). None of these gains a record write: the policy is
// its own object, control/app-policy/<sqid>/<app>.json, and its columns live
// in the box's registry, not in an instance record.
//
// Seven units change body only, their kinds unchanged:
//   - Server.handleAPIInstanceList adds each host's egress read-back from the
//     fresh boxes' status (memberEgressView, only for the account and app the
//     box stamped on it); its instances literal is unchanged;
//   - Server.registerCLIRoutes registers the operator's policy doors, GET and
//     PUT /api/cli/apps/{account}/{app}/policy (the zero service-role Set; the
//     operator gate is apiSystemRoller in the handlers); its literals are
//     unchanged;
//   - storeDoor.serveObject marks the 404 of a policy key the box may read
//     (appPolicyRead) with Carlos-Store-Absent, so a box can tell "no policy"
//     from a refusal; its Put transport is unchanged;
//   - ClassifyMutation routes keys under control/app-policy/ to
//     classifyAppPolicy; its "Put" method-name string is unchanged;
//   - Reconcile reads the apps' policies through the agent's PolicyCache and
//     carries their columns (egress allow, size, expiry) onto minted rows and
//     into convergeOwned's SetPolicy; its record keys are read, never written;
//   - mintHeld and swapImport set the same three columns on the row they
//     mint; their record-key and SetRecordSeed sites are unchanged.
//
// Two units are new:
//   - apppolicy.PutWire is the one Put of a policy object: the bytes the
//     console has already signed and recorded, at apppolicy.Key(sqid, app),
//     a control/ key, never a record key. Its production callers
//     (apipolicy.go) are the console's policy door and re-sign pass, each
//     write one attempt of the policy writer holding, under the app's policy
//     lock.
//   - classifyAppPolicy names "Put" only as the mutation method it admits for
//     exactly release.AppPolicyKey(account, app) (Put or Delete), as an
//     app-scoped "app-policy" mutation; anything else under the prefix stays
//     unclassified.
func instanceEgressSizesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), consoleUXNavWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "0e4720ae3420f8a20e07ac5c3e0b2a2aa929050826dd8103195875f1cd6b0691"},
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "bfbc8c69caa3f5c3b0e6bef1dea0cac50ac72081ca33d78cc14e452780e369f1"},
		// Re-digested for storedoor-stream-get: GET streams through openGET with concurrency limits; the same ACL- and precondition-gated Put and bounded PUT body read are unchanged.
		{"internal/edge/storedoor.go", "storeDoor.serveObject", "record-transport", "sel:Put", "d328982ab92ad428797b02bab5c285721d4d346e25b9e5e1640ab29ae362c402"},
		{"internal/hostops/mutation_classifier.go", "ClassifyMutation", "reference", "str:Put", "d6c092d22943d0db17abed14cb73dda8a90e2753f2c9e790ddde9dd5dd36614c"},
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "be424187c00d65935209ce8146aa7e24832ccf24af129075f7e94550e99683d0"},
		{"internal/provision/reconcile.go", "mintHeld", "key-site", "key:RecordKey", "c1334db2723716381f2fe57c60ccba3bd4953fcf57a155808ef3f14bb89f9c4a"},
		{"internal/provision/seedswap.go", "swapImport", "record-writer", "key:RecordKey,key:SetRecordSeed", "54e8661f1749d8c2aea0276fad4212a223f153ba15b5d0a16779ec6f9dd678cf"},
		{"internal/apppolicy/apppolicy.go", "PutWire", "nonrecord", "sel:Put", "5b6956ea0a2c3c60db8adcf973fd18459f5d533e766aa6e5df7b3671a0605729"},
		{"internal/hostops/mutation_classifier.go", "classifyAppPolicy", "reference", "str:Put", "75241e81b7b7b2338212b266fb8becae4ce835ced8823656368a8486a58cdc0d"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			entries = append(entries, r)
		}
	}
	return entries
}
