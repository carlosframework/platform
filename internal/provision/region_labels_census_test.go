package provision

// Record-write census entries for the region labels (branch region-labels,
// plans docs/superpowers/plans/2026-10-25-region-labels-1-console.md and
// -2-cli.md), layered on instanceEgressSizesWriteCensusInventory (main's newest at
// the merge of origin/main b85bbf8d). Reviewed by the branch author; the
// census owner rules on #280 with the root-read card
// (docs/superpowers/notes/census-proposal-region-labels.md). No record write
// is added anywhere, and no class or site kind changes: each unit below is
// re-pinned because its body now names a region label from the console's
// cached name map.
//   - Server.admitDBRead: the moving refusal (DBF-10) adds from_name and
//     to_name from the record's move when it is not a legacy journal. Its
//     one site, the read lease's Put, is unchanged: still nonrecord.
//   - Server.handleAPIInstanceCreate: the create answer adds region_label.
//     Its one CreateRecord site is unchanged: still record-writer.
//   - Server.handleAPIInstanceList: each row adds region_name and
//     move_phrase. Same "instances" literal: still key-site.
//   - Server.handleAPISidecarList: each row adds region_name. Same
//     "sidecars" literal: still key-site.
//   - Server.handleAPIStatusInstances: each row adds region and
//     region_name from the name map's box placement. Same "instances"
//     literal: still key-site.
//   - Server.handleAppInstances: the region line is shown whenever the app
//     default was read, with the label, and pooled apps get their line; the
//     second liveEdges read in the old home branch goes. Same "instances"
//     literal: still key-site.
func regionLabelsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), instanceEgressSizesWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/apidbforward.go", "Server.admitDBRead", "nonrecord", "sel:Put", "a5e4d9463d54249549e83381023d0405940d8f74e9b18ec770f2a7ac933b18bf"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceCreate", "record-writer", "key:CreateRecord", "0bd50a5cfc5705878d11dcc0f20af8d7ae536d036124b42dbc5f865654fcd7ec"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "c03b30ed7d3028af350ebf55ab481e21fdd05fee46784d7db33c8c5e5ae2e07c"},
		{"internal/console/apisidecars.go", "Server.handleAPISidecarList", "key-site", "lit:sidecars", "dc48d645546812cb89ea7494cfb36f5cc17fdeef73a0069de10a930cee0e2338"},
		{"internal/console/apistatusinstances.go", "Server.handleAPIStatusInstances", "key-site", "lit:instances", "4ca854e56d626082825499408cb8841722719445d5ae493234a45b9809f241e4"},
		{"internal/console/server.go", "Server.handleAppInstances", "key-site", "lit:instances", "ef97e9b32bef3310dd578c3f9203498ff4f0ff2108ad6fd37ec9ac1d31e8b948"},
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
