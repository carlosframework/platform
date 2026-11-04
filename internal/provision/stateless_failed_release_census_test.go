package provision

// F10 self-review: statelessRecordKey still carries an in-memory route;
// it is not a bucket key. Recovery reads the committed good build and
// skips deploy selection. New deploys retain the existing coordinator
// writer. Independent review remains with the controller.
func statelessFailedReleaseWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), oneBoxCoordinatorWriteCensusInventory()...)
	for i, entry := range entries {
		if entry.File == "internal/activator/stateless.go" && entry.Unit == "Service.prepareStateless" {
			entries[i] = censusEntry{"internal/activator/stateless.go", "Service.prepareStateless", "reference", "key:statelessRecordKey", "e0fbea336ffbbc8522dc7b418c29b6ff9bc1a21374ca2f130a385b9df9837c3f"}
			return entries
		}
	}
	panic("missing prior prepareStateless census entry")
}
