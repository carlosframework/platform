package provision

// The reserved-endings record-write census overlay. No record write is added;
// three sites gain a refusal that returns before anything is written.
//   - Server.handleAPIInstanceMoveRequest (re-pinned): refuses a host with a
//     reserved ending, or one another published host's name extends. It reads
//     the edges files, before the claim or the record is written.
//   - Server.createRecordMarkedLocked, Server.createRecordWithLifetimeLocked
//     (re-pinned): refuse a record whose host has a reserved ending, first.
func reservedEndingsWriteCensusInventory() []censusEntry {
	pins := map[string]string{
		"internal/console/apiinstancemove.go:Server.handleAPIInstanceMoveRequest":    "27b129455ec89dae4be70b54f129a2dd349d2afec19513594e51fbbaf1cc713b",
		"internal/console/hostsused.go:Server.createRecordMarkedLocked":              "31986dcea31c453d06ba8087e37423e6bfc60613b549b9c5224b26e224984150",
		"internal/console/lifetimes_create.go:Server.createRecordWithLifetimeLocked": "e873155347f888ebc0a21ecc923d70985aef82b933deed14b05e62705dd6ad14",
	}
	entries := append([]censusEntry(nil), edgeCacheRange368WriteCensusInventory()...)
	for i, e := range entries {
		if d, ok := pins[e.File+":"+e.Unit]; ok {
			entries[i].Digest = d
			delete(pins, e.File+":"+e.Unit)
		}
	}
	if len(pins) != 0 {
		panic("reserved-endings re-pins an unlisted unit")
	}
	return entries
}
