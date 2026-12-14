package provision

// hostsCheckPending1952WriteCensusInventory is the record-write census for
// branch hosts-check-pending (discussion #1952: what the console may do
// while the hostname history's start-up check runs), layered on
// planCount1936WriteCensusInventory. Reviewed by the branch author against
// the source. No record write is added, moved or reclassified; no record is
// deleted that was not before.
//
// The start-up check's rule moved out of its loop, unchanged, so a deletion
// can apply it too:
//
//   - Server.hostsTripwire leaves the census: it lists apps/ as before and
//     hands the keys on, naming no record key itself.
//   - Server.hostsUncovered, new, key-only: hostsTripwire's loop, with its
//     IsRecordKey filter and instances/sidecars literals. It reads records
//     and writes nothing.
//   - Server.checkBeforeDeletion, new, key-only: while the check has not
//     passed, it applies hostsUncovered to the record keys it is given, or,
//     given none, to one app's, listed under RecordsPrefix and
//     SidecarsPrefix. The only write it can lead to is the mode's
//     invalidation (invalidateHosts), as the check's.
//   - Server.retireHostRecord, new, key-only: it names the record it is
//     about to retire for that check. What it retires, and how, is
//     unchanged.
//
// Re-pinned, kinds and class unchanged. Each called noteRecordDeletion
// before its delete; each now calls beginRecordDeletion there, which notes
// the same and then runs checkBeforeDeletion, and deletes nothing when that
// fails:
//
//   - Server.deleteRead, Server.retireClaimHostRecord, Server.finishSeedOnce;
//   - Server.retirementStepsLocked, whose failure leaves the retirement
//     pending for recovery, as a failed delete does.
//
// Server.retireLegacyInstanceRecord is re-pinned too: its ETag-bound delete
// goes through deleteRecordIfMatch, which begins the deletion and then makes
// the same call.
//
// retirementStepsLocked's tombstone (provision.TombstoneBody) now keeps the
// record's kind when that is static or service, and no other.
func hostsCheckPending1952WriteCensusInventory() []censusEntry {
	const tripwire = "internal/console/hostsused_tripwire.go"
	repins := map[string]string{
		"internal/console/apiinstanceimport.go:Server.deleteRead":            "3a6b6ce1ea6b01d64fd65057009fe04828ac8bc57b2b9f989ab09fbfae0f4353",
		"internal/console/claim_retire.go:Server.retireClaimHostRecord":      "3465a9cfc1e8e03900b1c6c35ad34d6574a62c52eb104ba0a8198d90198408d6",
		"internal/console/hostclaimops.go:Server.retireLegacyInstanceRecord": "ca59659d449a0a3f42ca4415310edda6a4e0904d74c2b775200e9deee8217ecc",
		"internal/console/lifetimes_retire.go:Server.retirementStepsLocked":  "f8968d49040aaf5577a834733f36a2e41e8ab2a6561f03d822f71357bd75ec92",
		"internal/console/seedfinish.go:Server.finishSeedOnce":               "cbc610c9345b72652ed5f7a305a8d9e678bad0ef5f8a8094152e01e62c183830",
	}
	var entries []censusEntry
	changed := 0
	for _, e := range planCount1936WriteCensusInventory() {
		if e.File == tripwire && e.Unit == "Server.hostsTripwire" {
			changed++
			continue
		}
		if digest, ok := repins[e.File+":"+e.Unit]; ok {
			e.Digest = digest
			changed++
		}
		entries = append(entries, e)
	}
	if changed != 1+len(repins) {
		panic("hosts-check-pending: a changed unit is not in the census it is layered on")
	}
	return append(entries,
		censusEntry{tripwire, "Server.hostsUncovered", "key-site", "key:IsRecordKey,lit:instances,lit:sidecars", "481bbfd859bd7c9f94b01b009e999fc3b5267f6d42386ec07faf60d8db85976f"},
		censusEntry{"internal/console/hostclaimops.go", "Server.retireHostRecord", "key-site", "key:RecordKey,key:SidecarRecordKey", "311e5d1672af7ff8200fea254f761a4e5e256f9b5db942a5c7e632c47c0dbb65"},
		censusEntry{tripwire, "Server.checkBeforeDeletion", "key-site", "key:RecordsPrefix,key:SidecarsPrefix", "a62b364529c6a9a95f90ffe17f16987455be16444a9da839643a25bf5ea005f9"},
	)
}
