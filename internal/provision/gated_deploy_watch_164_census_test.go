package provision

// Record-write census entries for gated-deploy-watch-164 (discussion #164,
// carlos deploy through a password gate), layered on
// edgeAssetCache1WriteCensusInventory (main's newest at the merge of
// origin/main, e16095cc). Reviewed by the branch author; the root-read half
// is the card docs/superpowers/notes/census-proposal-gated-deploy-watch-164.md.
// No record write is added.
//   - Server.registerCLIRoutes gains POST .../instances/{host}/gate-pass
//     (handleAPIInstanceGatePass, svcrole Instance and Deploy). The handler
//     reads the record (provision.GetRecord), mints a gate cookie and writes
//     an audit row; it never writes the record. Its instance and sidecar
//     literals are unchanged: key-site. Digested on main's body as of
//     edge-asset-cache-1 plus this branch's one route line.
//   - apiSession.instanceGatePass is a new CLI client: it builds the
//     console's .../instances/<host>/gate-pass path and POSTs an empty body;
//     it writes nothing itself and the door writes no record. key-site, like
//     instanceGet.
func gatedDeployWatch164WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), edgeAssetCache1WriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "36562c042cff640c996262f115a5cb26228221775f98f627a42644f326258a09"},
		{"apimode.go", "apiSession.instanceGatePass", "key-site", "lit:instances", "45e15cfda268dea92168fa6bd861859cda9eb0b54d6bf2bfcf3175a948b7b179"},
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
