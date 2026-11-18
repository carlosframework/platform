package provision

// Record-write census re-pin for staticcheck SA4006 (code-health batch 3,
// branch staticcheck-sa4006), layered on boundedSystemctlWriteCensusInventory.
// No record write is added, moved or reclassified, and no unit writes
// anything new. One unit changed only in a value it discarded:
//   - ControlWriter.ReconcileMailGate (hostops): the fence's Put of the
//     mail gate is the same call with the same key, body and tag; only the
//     new tag it returns is discarded (_, err =) instead of assigned to
//     tag, which nothing read: step 4 re-reads the gate and its tag before
//     its own Put. A two-line comment says so. Kinds unchanged: sel:Put.
func staticcheckSA4006WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), boundedSystemctlWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/hostops/mail_reconcile.go", "ControlWriter.ReconcileMailGate", "nonrecord", "sel:Put", "6e11c8d7e2e7214a2470f96c8722aacf466b99ae5406622972d77c01aa3c6740"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("staticcheck-sa4006 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("staticcheck-sa4006 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
