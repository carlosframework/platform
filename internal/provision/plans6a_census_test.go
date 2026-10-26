package provision

// Record-write census entries for plans 6a (billing sync), layered on
// claimsCleanupR2WriteCensusInventory (main's newest at the merge of origin/main a912a342).
// Three key sites change body only; none gains a record write:
//   - Server.registerCLIRoutes (with main's #164 gate-pass route) registers
//     two operator billing doors
//     (GET /api/cli/billing/problems, POST
//     /api/cli/billing/problems/{id}/close), which read and close rows of
//     the console's own billing_problems table;
//   - NewServer refuses billing without a plan catalog, sets the billing
//     runtime and registers POST /billing/webhook, which writes the
//     account's plan row through the existing limits publish;
//   - main dispatches the new `carlos billing` command.
//
// Their literals are unchanged (lit:instances, lit:sidecars).
func plans6aWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), claimsCleanupR2WriteCensusInventory()...)
	replacements := []censusEntry{
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "e639a4e3d3120c901661d4bcd2da4c956a5aaf0f7f6058d67e4ce7636edf7f89"},
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "6dfc9d7a9383d6505fb0532daef0378d28e59c16be59245b4b22181b490545f4"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "99c6a60c195e4b53ca217a276d887019ca34f043932123f70c2a14654f202f98"},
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
