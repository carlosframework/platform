package provision

// edgeRules1689WriteCensusInventory is the record-write census for branch
// edge-reserved-rules-1689 (app-reserved request headers and private paths,
// spec 2026-12-04-edge-reserved-rules-design.md), layered on
// s3Polling5WriteCensusInventory (the inventory TestPlan9B8RecordWriteCensus
// used before this branch). Reviewed by the branch author against the
// source. One unit is added and four re-pinned; no record write is added
// and no class or kinds change:
//
//   - Server.handleAPIEdgeRulesPut (Task 6, new): the console's
//     PUT /api/cli/apps/{account}/{app}/edge-rules. Its one Put is the app's
//     edgerules.Key object (apps/<a>/<b>/edge-rules.json), a CAS write under
//     If-Match or If-None-Match: *, inside one app mutation. Not an instance
//     or sidecar record: nonrecord / sel:Put. Re-pinned for Astra R1 P1-10
//     and P1-11: the body is read whole under its cap before anything is
//     decided (readEdgeRulesBody), and the same Put now runs inside
//     appSettingMutation (the app lock and the admitted lifetime and link,
//     as the other setting writers), with a gone app answering 404. The
//     Put, its key and its CAS are unchanged. Re-pinned for Astra R2
//     P1-4: the app's lifetime and link are taken at admission (admitApp),
//     before the body is read, and the Put runs inside appSettingMutationAs
//     on that admitted identity. Same Put, key and CAS. Re-pinned for the
//     R2 cut C2: before the Put, a non-empty setting reads the app's
//     instance records (edgeRulesOnFleet, placeRecords: reads only) and an
//     app with a live record on a fleet is refused with 409 and no write.
//     Same Put, key and CAS. Re-pinned for Astra R3 P1-5: edgeRulesOnFleet
//     takes the account and also reads the app's placement as appPlacement
//     does (the column, else its own non-forward registry rows: reads
//     only), so a legacy fleet instance is refused too. Same Put, key and
//     CAS. Re-pinned for Astra R3 P1-6: the lifetime and link come from the
//     gate's own admitting read (withAppAdmission, admitAppIdentity), which
//     applies the linked policy to that link; the separate admitApp read is
//     gone, and a test hook follows the gate. Same Put, key and CAS.
//   - var routeDecls (key-site): declares the edge-rules GET and PUT rows
//     beside the telemetry pair. Its instances and sidecars literals are
//     unchanged.
//   - var linkedPolicies (key-site): classifies both rows linkedRefuse, as
//     the telemetry pair is. The same literals.
//   - storeDoor.serveObject (Task 3, record-transport): an absent
//     edgerules.Key of the box's own account now carries storeAbsentHeader,
//     as an absent app policy key does (edgeRulesRead). Its Put and its
//     transport of records are unchanged. Re-pinned for round 1: every 2xx
//     object reply also carries Carlos-Store-Marks: edge-rules
//     (markCapable). A response header only; no write, key or class moves.
//   - store.Put (fleetapi, record-transport): sends through s.do, which
//     records that capability header from the reply. The request, its key
//     and its CAS are unchanged.
func edgeRules1689WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), s3Polling5WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "9d0a0b6b43da15491445df7af19295c78040fd0566d54753fc1f643b0353c0ea"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "37916aa3ac595e82448a504cd1d935ffd038198d4d36987305c61eef76f26c6f"},
		{"internal/edge/storedoor.go", "storeDoor.serveObject", "record-transport", "sel:Put", "cd62360ecbe9556a8dd34d7c6d816a0affd4dd0d7b55a1161742eff29f222231"},
		{"internal/fleetapi/fleetapi.go", "store.Put", "record-transport", "def:Put", "5363f591c6e7f364353f41735e1d2a736bc9dedbf5e3843ffe05710738a5ab4c"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("edge-rules-1689 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("edge-rules-1689 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries, censusEntry{"internal/console/apiedgerules.go", "Server.handleAPIEdgeRulesPut", "nonrecord", "sel:Put", "c877d8e59a36fd1b27f1df2bf68704e5ca4d47b22f458b851472b971f7889afe"})
}
