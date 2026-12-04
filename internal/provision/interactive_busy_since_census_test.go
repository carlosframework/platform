package provision

// interactiveBusySinceWriteCensusInventory is #1678's interim review of the
// record-write census (feat/interactive-busy-since): the busy refusal says
// who holds the instance and since when. No unit gains a record write:
// kinds and class unchanged, only one digest moves.
//
//   - Server.admitSession (internal/console/apiinteractive.go): the same one
//     SetRecordInteractive(InteractiveAdmit) CAS. Only the refusal built
//     after it returns changes: admissionRefusal now takes the hub's
//     busyMsg, which reads the hub's in-memory since for the holding
//     session (h.mu, never held across the CAS). Nothing written.
func interactiveBusySinceWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), interactivePasskeyGateWriteCensusInventory()...)
	reviewed := []censusEntry{
		{"internal/console/apiinteractive.go", "Server.admitSession", "record-writer", "key:SetRecordInteractive", "f3200f4cb219d09a8eb8b1e44618a0718bc2f83ce1e0d71e6398d11109c7ef92"},
	}
	for _, r := range reviewed {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			entries = append(entries, r)
		}
	}
	return entries
}
