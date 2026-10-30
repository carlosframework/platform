package provision

// Record-write census entries for fleet public routes (branch
// design-fleet-public-routes; spec docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md
// §7, preflight 1.20 and 4.3), layered on
// analyticsLiveWriteCensusInventory (main's newest at 4029ac56, merged into
// the branch; it was rootfsFleetFollowupsWriteCensusInventory before that
// merge). Reviewed by the task author against the source; the census
// approval is recorded on #280 with the root-read card. Tasks 10 and 11
// append their re-pins to this same function.
//
// Task 3, one re-pin, no new unit:
//   - internal/registry/importjournal.go Registry.SwapForImport (key-site):
//     the writer rule (spec §4.2). A forward next or original is
//     ErrForwardRow before anything; inside the transaction a forward row at
//     the host is ErrForwardRow before the journal row is written; the
//     route DELETE carries kind <> 'forward'. The journal row and its record
//     key are written exactly as before.
//
// Task 3's FPR-C01 step, one re-pin, no new unit:
//   - cli.go runRoute (key-site): a forward row is refused with FPR-C01 first,
//     before every rail, on the --host axes and for an --app batch that
//     holds one (the whole batch, before any write); a write the registry
//     refuses with ErrForwardRow is answered with FPR-C01 too. The instance
//     record path it names (lit:instances) is unchanged.
//
// Task 3's C01 fix round 1, two re-pins, no new unit:
//   - cli.go runRoute (key-site): the forward check moves to the moment the
//     selector resolves (refuseForwardTargets), before every flag and value
//     check and before the --app batch's collection; the account filter is
//     one closure (appAccount) the check and the batch share. The record path
//     literal is unchanged.
//   - cli.go runRouteHibernate (key-site, key:SidecarManifestKey): its write
//     error goes through refuseForwardWrite (FPR-C01 when a forward row took
//     the host after the read). The sidecar manifest key it names is
//     unchanged.
//
// Task 10, one re-pin, no new unit:
//   - internal/provision/reconcile.go Reconcile (key-site): the forward
//     phase (forward.go). On the hub (FleetOwners set) the scan keeps the
//     fleet-placed records it skips at the fleet boundary and counts the
//     records naming each host; a trash-only prefetch reads those apps'
//     markers into the same tombs map; the phase runs before the instance
//     phase lists and mints, and over a record view snapshot re-walks the
//     bucket through the same scan (freshStore) before it retires. The
//     instance loop leaves a host a forward row holds; retirable excludes
//     forward rows. No new bucket write and no new record key: the same
//     ParseRecordKey, RecordKey and instances literal, read as before; the
//     phase writes only the registry (PutForward, DeleteForward).
//     Fix round 1: the scan also notes the hosts of listed records whose
//     GET failed (disputed for the forward phase), and, armed, the mint
//     loop skips a host an in-scope record and a fleet record both name
//     (given neither). Same keys, no bucket write.
//     Fix round 2: armed, the colliding hosts are also handed to
//     journalPass and kept from the removal phase. Same keys, no bucket
//     write.
//
// Task 10 fix round 2, one more re-pin, no new unit:
//   - internal/provision/seedreconcile.go journalPass (key-site): a new
//     parameter, the hosts given neither; such a host's journal is neither
//     finished nor rolled back (no record CAS, no gate cleared, no
//     rollback), and the host stays handled and journaled. The record key
//     it compares is unchanged; it writes less, never more.
//
// Task 11, two re-pins, no new unit:
//   - internal/console/fleets.go Server.placeAppTarget (record-writer): the
//     loop that stamped the app's registry rows (reg.SetPlacement, and its
//     ErrRuntimePlacement arm) is gone (spec §4.7, ruling Q5). The record
//     walk is unchanged: the same RecordsPrefix listing and the same
//     SetRecordRegion per record, under the same locks and refusals.
//     Fix round 1 (controller ruling 1): an unplace calls
//     clearLegacyPlacement before the record walk, which clears a fleet
//     placement from the app's non-forward rows (registry only). Same
//     keys, no new bucket write.
//   - internal/console/apiinstances.go Server.handleAPIInstanceList
//     (key-site): it takes the registry listing instanceHealth already read
//     and sets route_held (FPR-C08, forwardHeldReason) on each of the
//     caller's own records. No new bucket read or write; the record listing
//     and its instances literal are unchanged. Since review R1 finding 2 the
//     listing comes with the edge's Served answer over it (hubRouting, built
//     in instanceHealth from the same registry's fleets table); a rename at
//     this site, no new key.
func fleetPublicRoutesWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), analyticsLiveWriteCensusInventory()...)
	repins := []censusEntry{
		// Task 3: the forward-row refusals; the same journal row and record key.
		{"internal/registry/importjournal.go", "Registry.SwapForImport", "key-site", "key:RecordKey", "ce455c5e25b3534423b4a7113c8429ce8f57057b04a298abe8f8ca839ccd0162"},
		// Task 3, FPR-C01 (C01 fix round 1: at the selector, before every check); the same record path literal.
		{"cli.go", "runRoute", "key-site", "lit:instances", "1dbcc1f1b43bb4b38d5095de12b72f65e07e1d1ac2cc5035291bced93807c910"},
		// Task 3, C01 fix round 1: the write-race mapping; the same manifest key.
		{"cli.go", "runRouteHibernate", "key-site", "key:SidecarManifestKey", "51c9d6fada4fccba3ea62e8df01444cc2945442f298dccb3e805557567b6c820"},
		// Task 10: the forward phase; the same record keys, no bucket write.
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "7944b6b6dccd5c1cf621d09ed168608d941a9bcdeeedbcff6ad3e202ac00087f"},
		// Task 10 fix round 2: a colliding host's journal waits; the same record key.
		{"internal/provision/seedreconcile.go", "journalPass", "key-site", "key:RecordKey", "1df98e12c38c3913318c4f0d6ac6b6219b484c86cd2f307588e5a2c8dce9acd4"},
		// Task 11 (fix round 1: an unplace clears legacy rows first): the same record walk.
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "122d7b01f3d7cd1e9e6a61fee4f46f7b7d9f88b95d9af8831031e2a31da04551"},
		// Task 11: route_held from the registry listing; the same record listing.
		// Review R1 finding 2: it passes instanceHealth's hubRouting (the listing
		// and the edge's Served answer over it) to forwardHeldReason.
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "20119033ae57593fd3cb000c231c6137e99ae0edcf8f3268b44a3f932b85489f"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fleet-public-routes re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("fleet-public-routes re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
