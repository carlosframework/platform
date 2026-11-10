package provision

// groupRollVerbWriteCensusInventory is the group roll verb's review of the
// record-write census: the AWS adapter's object store for carlos system
// group (internal/grouprollaws/objects.go) is read-only. Its Put defines
// the release.Store method only to refuse it, sends nothing and writes no
// record. The floor's router pointer stores (internal/grouproll/floor.go
// pointerStore, internal/release/systemlookup.go oneObject) are the same:
// a Put that only refuses.
func groupRollVerbWriteCensusInventory() []censusEntry {
	return append(append([]censusEntry(nil), billingDashboard2WriteCensusInventory()...),
		censusEntry{"internal/grouprollaws/objects.go", "readStore.Put", "nonrecord", "def:Put", "eca4ac5bfc69da9215d6274d226b615fa0757ce051783db6694e6b1c0f4be47b"},
		censusEntry{"internal/grouproll/floor.go", "pointerStore.Put", "nonrecord", "def:Put", "2f932311032049669f2eb169d55b5502cc4e2f27d274fb0356fbdd09dc47b000"},
		censusEntry{"internal/release/systemlookup.go", "oneObject.Put", "nonrecord", "def:Put", "ab8da9562c84b52edb60a8c23628d8c70d40ce3e6f7e9b4add2facd3a362f5b4"})
}
