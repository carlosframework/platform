package provision

// inferenceConsoleWriteCensusInventory is the record-write census after
// the inference gateway's console plan (plan 4, platform inference design
// §7), layered on inferenceBoxWriteCensusInventory.
//
// Two key-sites are re-digested, class and kinds unchanged
// (lit:instances,lit:sidecars, the same literals each already named):
//   - var routeDecls gains ten inference doors: five operator doors under
//     /api/cli/system/inference/ (credit, credit wait, alias set, price
//     set, authority recover) and five customer doors (app enable, app
//     disable, app status, account status, models). None is a record key.
//   - var linkedPolicies gains linkedRefuse rows for the three app-scoped
//     doors (enable, disable, app status): a link token is refused there.
//
// One site is new, nonrecord. The console's fenced publisher writes the
// release-key-signed inference authority object to the deployment bucket
// at control/inference/authority.json (authority.Key, spec §7.1), with
// the etag it read, under the policy writer lease: never a record key and
// never under instances/ or sidecars/.
func inferenceConsoleWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), inferenceBoxWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "df0f793f5a8a99a40b2e1251f2d0ff5474172250465fef5ae815fbc1104cfbc7"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "4d4cf268fb7867b1aa03d8b08a030e4bf2b34e352811a80fdb06bd2ddb3ae29e"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("inference-console census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("inference-console census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries,
		censusEntry{"internal/console/inference_publish.go", "Server.inferencePublishAttempt", "nonrecord", "sel:Put", "c92f75f0b4c52cdbc6e892c1c5bb30377faf54a9e71c6a8bbb95225324f48935"},
	)
}
