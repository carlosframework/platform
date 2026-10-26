package provision

// Record-write census entries for the console navigation plan (branch
// console-ux-nav), layered on consoleRemoteInstancesWriteCensusInventory (main's
// newest at the merge of origin/main 93425891). Reviewed by the branch
// author; the census owner rules on #280 with the root-read card
// (docs/superpowers/notes/census-proposal-console-ux-nav.md).
//   - NewServer, re-pinned: GET /deployments registers
//     handleAppDeploymentsRedirect (a 303 to /releases) and GET /pipeline
//     handleAppPipelineRedirect (a 303 to /settings/pipeline) in place of
//     their handlers. Its one site is the same "instances" route literal:
//     still key-site. No write site is added.
//   - Server.handleAppActivity, re-pinned: a release event links the
//     Releases tab (/releases) instead of /deployments. Same "instances"
//     literal: still key-site.
//   - Server.handleAppInstances, re-pinned: the placement section moved to
//     the Settings Placement section, so the handler no longer builds it.
//     Same "instances" literal: still key-site.
func consoleUXNavWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), consoleRemoteInstancesWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "ec6fda7f7adaa1b27a8394fa6982e1ed2835a6dfcf3065d628c9014c4877f25f"},
		{"internal/console/server.go", "Server.handleAppActivity", "key-site", "lit:instances", "86e4b4b0efb46be03759d84c43bb7d026f4d2ac5f39c0fcaefe4ca7d0ee55db5"},
		{"internal/console/server.go", "Server.handleAppInstances", "key-site", "lit:instances", "59c03b9a1bbb5b84aa31caeae99e3f8064ad28a6dbe612b6c3ce606ea776fbd7"},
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
