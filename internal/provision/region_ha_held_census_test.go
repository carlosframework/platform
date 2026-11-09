package provision

// Record-write census entry for the region HA held-requests branch (branch
// review r1, 2026-11-09), layered on parityGuardWriteCensusInventory (main's newest at the merge of fd68e4ee).
// No record write is added and no class or kind changes; one unit
// re-digests:
//   - main: one more plumbing verb, __drain-call, dispatched before the
//     public verbs; it exits with host.RunDrainCall's code (the drain
//     verbs' agent call, run as the agent's user). It writes no record.
//     The instances/sidecars literals and their calls are unchanged.
//     key-site / lit:instances,lit:sidecars, as before. Merged with main's
//     gVisor demos dispatch (f3a9531e merge), kept as main has it.
func regionHAHeldWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), parityGuardWriteCensusInventory()...)
	replacements := []censusEntry{
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "d1d50646290d6b71b30f05777375620e82018a49b14a9a8c8e9a934c0e3a8a0a"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("region HA held census: no entry to replace for " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
