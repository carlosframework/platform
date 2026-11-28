package provision

// huntReleaseChainWriteCensusInventory is the record-write census for branch
// fix/hunt-release-chain-integrity (hunt H3-M1, H3-M5, H3-M8, H6-M2, H6-M3,
// H6-M4, H6-M11, H6-M12), layered on s3Polling3WriteCensusInventory (the
// inventory TestPlan9B8RecordWriteCensus used before this branch). Reviewed
// by the branch author against the source. No record write is added, moved
// or reclassified; seven pointer writers are re-pinned, each still one Put
// of the same signed channel or system pointer key:
//
//   - Signer.claimRawPromote, Signer.claimRawRollbackAuthorized,
//     claimRawFastTrack (release.go) and Signer.claimRawResign (resign.go):
//     each reads the head it replaces with verifyPredecessor (the account
//     binding optional, so an account-less head can be re-signed bound) and
//     waits past its promoted_at before signing (waitPastPromotedAt), so a
//     box's floor sees strictly ordered stamps. A repeat promote of an
//     account-less head re-signs it without a retry audit entry.
//   - CancelSystemPublication (systempublication.go): the fence it writes is
//     derived by systemFence, Before marked with the activation id and
//     stamped with the publication's After stamp, strictly after Before's;
//     the CAS, the key and the exact-bytes completion check are unchanged.
//   - SetSystemHolds (systemhold.go, #1442 meeting this branch's floor):
//     waits past the replaced pointer's promoted_at and signs a strictly
//     later one, keeping the promote's stamp as moved_at, and writes nothing
//     when the holds are unchanged; still one CAS Put of the same key.
//   - PublishSystemPublication (systempublication.go): a comment only; the
//     holds-only proof now compares the promote's stamp (Moved), and the
//     Put is unchanged.
func huntReleaseChainWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), secConsoleDosWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/release/release.go", "Signer.claimRawPromote", "nonrecord", "sel:Put", "0975301e166291f35f96fc1c5bb5d1d6ba75d20457cf855cc4ee9f408fbecfd9"},
		{"internal/release/release.go", "Signer.claimRawRollbackAuthorized", "nonrecord", "sel:Put", "ec33dd47c8ecf118f77f110c848263ad847760dafcc6d1cff5317ad9349ac29d"},
		{"internal/release/release.go", "claimRawFastTrack", "nonrecord", "sel:Put", "0a86411891524b4678e5ccbb8b5b78055cca7c83dc6f012a8c5eec903b4bcae8"},
		{"internal/release/resign.go", "Signer.claimRawResign", "nonrecord", "sel:Put", "30ca7144c0c7201277c1500e40f31fd6d3d04b326ca533f697f384379445a29b"},
		{"internal/release/systempublication.go", "CancelSystemPublication", "nonrecord", "sel:Put", "81622f226f06024408d0ba61507082b9c9cbbddd48d76da055c2d09fee0719bf"},
		{"internal/release/systemhold.go", "SetSystemHolds", "nonrecord", "sel:Put", "f52c0357b8a875854b78656f1917258af13b6dc6e1fbc857e6f015df17ec6aa3"},
		{"internal/release/systempublication.go", "PublishSystemPublication", "nonrecord", "sel:Put", "e33bcb3f447629d6dbcd3efa256e6a85dc1b7bc8087d75f4c8ad08b5a3b9332d"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("hunt-release-chain re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("hunt-release-chain re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
