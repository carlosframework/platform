package provision

// ffrWriteCensusInventory is the fleet-first-reconcile-speed branch's review
// of the record-write census (plan 2026-11-15-fleet-first-reconcile), layered
// on omrRunWriteCensusInventory. Self-review; the independent #280 verdict is
// the reviewer's.
//
// No record write is added and no class or kind changes elsewhere. Two new
// units, both in the agent's startup timing wrapper (internal/host
// startuptiming.go), which counts and times deployment store calls for the
// first pass after an agent start:
//   - opCountingStore.Put and dirCountingStore.PutFrom: pure pass-through
//     forwarders to the store they wrap, with the caller's own key, body and
//     condition, unchanged. They write exactly what their caller writes and
//     nothing else, so they are record-transport, like prefixStore.Put and
//     snapStore.PutFrom.
func ffrWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), omrRunWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/host/startuptiming.go", "opCountingStore.Put", "record-transport", "def:Put,sel:Put", "3c40a2e5877b6d0bc189d8d5bf1229d7eafd08dd70655773f1ea9ff75c62ebc5"},
		{"internal/host/startuptiming.go", "dirCountingStore.PutFrom", "record-transport", "def:PutFrom,sel:PutFrom", "90b82a86936f37c9dd53d3afd6c5d9ebbaab9df6e8d2b883a69dcf52a125b2fc"},
	} {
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
