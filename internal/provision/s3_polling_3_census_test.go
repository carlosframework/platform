package provision

// s3Polling3WriteCensusInventory is the record-write census for branch
// s3-polling-3 (S3 polling part 3, #336), layered on
// fleetUpdateHoldWriteCensusInventory (main's newest at the third merge of
// origin/main; the branch was first written on
// dpaPDFWriteCensusInventory, and no inventory main layered since touches a
// unit this one does). Reviewed by the branch author against the source;
// the independent review is the controller's (Astra). No record write is
// added or reclassified, and every class and kind set below is the one the
// unit had:
//
//   - DirStore.Put, DirStore.PutFrom (release, record-transport): each counts
//     one PutObject on the store's optional in-memory RequestCounter (nil
//     counts nothing). Put's write and the change-index CAS now go through
//     putObject, which counts and calls the same putRaw; the bump still
//     writes only control/changes.json after a successful write.
//   - Server.placeAppTarget (console, record-writer): defers
//     relayInputsMoved (the relay epoch and a change-index bump of the
//     control/relay-inputs scope) to every return after the placement
//     check, and runs the test-only placeColumnWritten hook (nil in
//     production) after the column write. Its record writes are the same
//     SetRecordRegion through the typed API.
//   - Server.relayAcquire (console, nonrecord): the lease Put to
//     relayWriterKey is unchanged; an acquire that is not an uninterrupted
//     renewal (the flag was clear, or the record read before the CAS named
//     another holder or had expired) moves the in-process relay epoch.
//   - Server.relayRotate (console, nonrecord): the issuer pointer Put to
//     relayIssuerKey is unchanged; relayInputsMoved now follows it whatever
//     it answered, before the error check.
//   - Server.relayPublishOnce (console): no longer a write site. It is
//     relayPublishOnceIf(ctx, etag, nil, true), so its entry goes.
//   - Server.relayPublishOnceIf (console, nonrecord, new): the publication
//     that was relayPublishOnce's, with the same record listing and the same
//     single CAS Put of control/relay.json (relay.AuthorityKey) at the
//     caller's etag; unless forced it declines to write an aggregate whose
//     apps are unchanged (relayAuthorityUnchanged).
//   - BumpChangeIndexScope (release, nonrecord, new): BumpChangeIndex for a
//     named scope no key maps to; it passes Put to the same CAS loop, whose
//     sole write is control/changes.json. It refuses an empty scope.
func s3Polling3WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetUpdateHoldWriteCensusInventory()...)
	removed := []struct{ file, unit string }{
		{"internal/console/relayops.go", "Server.relayPublishOnce"},
	}
	for _, r := range removed {
		found := false
		for i, e := range entries {
			if e.File == r.file && e.Unit == r.unit {
				entries = append(entries[:i], entries[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			panic("s3-polling-3 removes an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	repins := []censusEntry{
		{"internal/release/store.go", "DirStore.Put", "record-transport", "def:Put", "6415c2a35491fc8c6b3767579cd804e0851ea0637f333abcb18e5179b622110a"},
		{"internal/release/store.go", "DirStore.PutFrom", "record-transport", "def:PutFrom", "a7a35006339995302515a6502d14ddac12eee8b095e3e18ef665a91320142769"},
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "1ff820a4cd7e7804e961cacddf5e5d9395ce46689a10a9b68f13aa7d1a4cda24"},
		{"internal/console/relayops.go", "Server.relayAcquire", "nonrecord", "sel:Put", "08114a32f0096748129b08de2d32c37b192238dee6fd6ef8cae0f5150081bc16"},
		{"internal/console/relayops.go", "Server.relayRotate", "nonrecord", "sel:Put", "fa0f546cbfb32c8912d8b985b5cf8d5e986274a1eb4a3fd7948157551c71d883"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("s3-polling-3 re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("s3-polling-3 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries,
		censusEntry{"internal/console/relayops.go", "Server.relayPublishOnceIf", "nonrecord", "sel:Put", "4ae6f6f2b0c621ed4f0e651192674fb34382039413dab371bcf4610585c06294"},
		censusEntry{"internal/release/changeindex.go", "BumpChangeIndexScope", "nonrecord", "sel:Put", "dd7b4da4f7c6d0d4c457ad3e378bb228ea3b8f875682560b634bc5a952314d9f"},
	)
}
