package provision

// Record-write census re-pin for bounded systemctl (code-health batch 3,
// branch bounded-systemctl), layered on consoleRequestCtxWriteCensusInventory.
// No record write is added, moved or reclassified, and no unit writes
// anything new. One unit changed only in a systemctl runner it wires:
//   - claimLaunchFor (host): the instancectl.ClaimUnits Systemctl closure
//     runs systemd.Command(systemd.Systemctl, args...).CombinedOutput(ctx)
//     instead of exec.CommandContext(ctx, "systemctl", args...)
//     .CombinedOutput(): the same program, arguments, context and output,
//     plus internal/systemd's 30 s bound on a query verb (a mutating verb
//     keeps the caller's context alone). Every other line of the body, the
//     instances literal and the guards ahead of it, is unchanged. Kinds
//     unchanged: lit:instances.
func boundedSystemctlWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), consoleRequestCtxWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/host/claimlaunch_production.go", "claimLaunchFor", "key-site", "lit:instances", "d3bf3b9fe12a445ecef2dfc73b2ac9533cd661c538dfee3ebe8c821481cde601"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("bounded-systemctl re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("bounded-systemctl re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
