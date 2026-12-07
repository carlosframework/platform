package provision

// Record-write census entries for #1789 (the hostname history's start-up
// check outlasting the start's deadline), layered on
// platformPushSubmissionWriteCensusInventory (main's newest layer at
// d63cd69bd). One reviewed unit is re-pinned, class and kinds unchanged;
// the branch adds no record-write unit. Reviewed by the branch author;
// independent approval is the controller's.
//
//   - Server.hostsTripwire (internal/console/hostsused_tripwire.go) now
//     reads and writes only the store it is handed (StartHostsCheck's,
//     taken after ConfigureClaimRuntime) instead of cfg.Releases. Each
//     listing is still one whole-prefix List (the S3 paginator, complete),
//     now under its own 90 s deadline; the mode GET and each record GET
//     have a 30 s deadline. A listing that fails fails the attempt,
//     whatever keys came with the error, and a cancelled check starts no
//     apps/ listing. It returns the counts its pass log line reports
//     (hostname marks only, not @mode or @floor). It still writes nothing itself: the only write it
//     can lead to is the mode's invalidation, now through the same store
//     (invalidateHostsIn), as before through cfg.Releases. Its IsRecordKey
//     filter and instances/sidecars literals are unchanged. Witnessed by
//     TestTripwireInvalidatesOnUnmarkedRecord,
//     TestTripwireIgnoresExemptUnmarked,
//     TestStartupCheckPartialListingStaysClosed,
//     TestStartupCheckLateBreachUsesItsOwnStore and
//     TestStartupCheckStopDuringMarksListsNoApps.
func fix1789WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), platformPushSubmissionWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/hostsused_tripwire.go", "Server.hostsTripwire", "key-site", "key:IsRecordKey,lit:instances,lit:sidecars", "78fcc7b8f8c4394f90bf7bd027b92fd57598c6bb3c887f7f08d7093dc3cf8854"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fix-1789 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i].Digest = r.Digest
				found = true
				break
			}
		}
		if !found {
			panic("fix-1789 re-pins an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
