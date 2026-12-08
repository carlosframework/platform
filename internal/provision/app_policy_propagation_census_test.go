package provision

// Record-write census entries for app-policy propagation (#1357), layered
// on appAlerts1WriteCensusInventory (main's newest layer at 4b5be69ef,
// #1790, itself on fix1789WriteCensusInventory). One
// unit moves; no record write is added and no class or kind changes:
//   - BumpSerial (internal/release/serial.go) no longer holds the Put: its
//     CAS loop moved, unchanged, into the unexported bumpSerial, which
//     BumpSerial and the new BumpSerialAppPolicy share, each passing a
//     function that builds the next doc. bumpSerial still checks its context
//     before every write (Astra round 1, P2) and is still a nonrecord Put of
//     control/serial, now optionally carrying the opaque app_policy_rev
//     token. BumpSerial and BumpSerialAppPolicy hold no write site of their
//     own. Reviewed by the branch author; independent approval is the
//     controller's.
func appPolicyPropagationWriteCensusInventory() []censusEntry {
	removed := []struct{ file, unit string }{
		{"internal/release/serial.go", "BumpSerial"},
	}
	entries := append([]censusEntry(nil), appAlerts1WriteCensusInventory()...)
	for _, r := range removed {
		found := false
		for i, entry := range entries {
			if entry.File == r.file && entry.Unit == r.unit {
				entries = append(entries[:i], entries[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			panic("app-policy propagation removal of an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	added := []censusEntry{
		// The shared serial CAS loop: checks its context before every write;
		// a nonrecord Put of control/serial.
		{"internal/release/serial.go", "bumpSerial", "nonrecord", "sel:Put", "b704aecf67037113508765bdc179196fff3e238d89858a1c7324fbb11de14705"},
	}
	for _, a := range added {
		for _, e := range entries {
			if e.File == a.File && e.Unit == a.Unit {
				panic("app-policy propagation addition of a listed unit " + a.File + ":" + a.Unit)
			}
		}
	}
	return append(entries, added...)
}
