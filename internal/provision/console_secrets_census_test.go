package provision

// Record-write census entry for console secrets slice 2 (branch
// design-console-secrets), layered on instanceRestore658WriteCensusInventory
// (the inventory TestPlan9B8RecordWriteCensus used before this branch).
// Reviewed by the branch's CI-fix implementer against git diff
// origin/main...HEAD -- internal/console/server.go. No record write is
// added, moved or reclassified:
//   - NewServer: the only change is one registration,
//     POST /a/{sqid}/apps/{app}/settings/environments (handleEnvForm,
//     internal/console/envform.go and envsave.go), and its comment. The
//     handler's Save writes the app's config bundle through writeConfig
//     and appconfig.ApplyAtVersion under release.WithAppMutation, the
//     config PUT's path; it writes no instance or sidecar record. Kinds are
//     unchanged: the existing "instances" literal keeps it a key-site.
func consoleSecretsWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), managedFleets2b1WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "2b425a0f5b2694ff5e13dcef7c13795c4832a5407bcbd0c1a5f3ac119dd8043e"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("console secrets re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("console secrets re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
