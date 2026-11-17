package provision

// Record-write census re-pins for console request contexts (code-health
// batch 3, branch console-request-ctx), layered on
// configReceiptsWriteCensusInventory. No record write is added, moved or
// reclassified, and no unit writes anything new. Two units changed only in
// the guard calls ahead of their writes, which now take the caller's
// context:
//   - Server.attachDomainAs (console): linkedRefusalFor(ctx, ...), so the
//     linked-app guard's store reads run under the attach's own context.
//     The CreateRecord write after it is unchanged. Kinds unchanged:
//     record-writer, key:CreateRecord.
//   - Server.placeAppTarget (console): demoMutationRefusal(ctx, ...) and
//     linkedRefusalFor(ctx, ...), the same two guards under the same
//     context; the demo guard used to build context.Background() itself.
//     The record listing and SetRecordRegion writes after them are
//     unchanged. Kinds unchanged: record-writer,
//     key:RecordsPrefix,key:SetRecordRegion.
func consoleRequestCtxWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), configReceiptsWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/domainattach.go", "Server.attachDomainAs", "record-writer", "key:CreateRecord", "73e9cac53c477550b622238e1da7b9f3907202fc22f12a07de728199b2db552d"},
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "2315a4338ed343f7fedb9eea9ef8f6de6c56bdc3d2b4c6ddeb109eafde2d0a36"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("console-request-ctx re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("console-request-ctx re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
