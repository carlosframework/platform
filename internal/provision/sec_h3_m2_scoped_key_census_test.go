package provision

// secH3M2ScopedKeyWriteCensusInventory is the record-write census for branch
// sec-h3-m2-scoped-key (hunt H3-M2: a scoped release key signs only for the
// account its grant names), layered on instanceUsageWriteCensusInventory.
// Reviewed by the branch author against the source. No record write is
// added, moved or reclassified; four units are re-pinned:
//
//   - Signer.WritePromotionRecord (promotion.go): the scope check passes the
//     record's account to sg.allows, so a scoped key refuses a record for
//     another account before its one Put of the same PromotionRecordKey.
//   - ReadPromotionRecord (promotion.go): a comment and the record's account
//     passed to the grant's scope check; in fix round 2, a store error on
//     the one Get is wrapped in ErrRecordUnread so the repair listing tells
//     an unread record from a refused one. The read of PromotionRecordKey is
//     unchanged.
//   - Signer.claimRawPromote and Signer.claimRawRollbackAuthorized
//     (release.go): the early scope check names the account; each is still
//     one conditional Put of the same signed channel pointer key.
func secH3M2ScopedKeyWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), instanceUsageWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/release/promotion.go", "ReadPromotionRecord", "key-site", "key:PromotionRecordKey", "7cfc50ec38b44db87f22299b1fc2e00e2c0b084684c600c2ba9d41f68bccb2f9"},
		{"internal/release/promotion.go", "Signer.WritePromotionRecord", "foreign-recordkey", "key:PromotionRecordKey,sel:Put", "23af3631344974377e4c3f2d64b93908f56a2c7a5949511da28a745e085a567c"},
		{"internal/release/release.go", "Signer.claimRawPromote", "nonrecord", "sel:Put", "0c1481d9b6bb26ba3524c2fb3c9e7a5676a0bfec8225d7598ea17769379e7b52"},
		{"internal/release/release.go", "Signer.claimRawRollbackAuthorized", "nonrecord", "sel:Put", "3b658b62eae3e919d801137992b96d66a818df655f2fc1e8dcf25c4d7d6b05d1"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("sec-h3-m2-scoped-key re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("sec-h3-m2-scoped-key re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
