package provision

// Record-write census entries for rootfs apps Plan 1 (Task 3: an app's kind
// fixed at its first ship, and a ship that streams its image from disk;
// Task 8: the kind check's errors; Task 11: carlos ship --check), layered
// on plans3bWriteCensusInventory (main's newest at the merge of origin/main). Reviewed by the
// branch author; PROPOSED, the census owner rules on #280
// (census-ruling-rootfs-apps-1).
//
// New:
//   - rootfs_ship.go putImmutableFrom (nonrecord): the create-only streamed
//     put of a release artifact
//     (apps/<acct>/<app>/releases/<version>/<file>), the streaming twin of
//     putImmutable.
//   - rootfs_ship.go establishShipKind (nonrecord): the create-only put of
//     an app's kind marker (apps/<acct>/<app>/kind.json), written once by
//     the app's first ship and never rewritten. Task 8 wraps its errors in
//     release.ErrAppKindCheck; the same put.
//   - ship_check.go const#2 (key-site): the instance's paths inside a
//     carlos ship --check container (/data/instances/check and
//     /run/carlos/instances/check), as a box lays them out, on volumes the
//     check made on the person's machine; it writes no record and names no
//     bucket key.
//
// Re-pinned, class and kinds unchanged:
//   - mutationBoundary.PutFrom: a create-only put of an exact release rootfs
//     image key now streams to the raw store after the boundary decides it,
//     bounded by release.MaxRootfsBytes, as a GeoIP blob already did.
//   - conditionalRecordStore.PutFrom: the same key streams past the record
//     checks, beside the GeoIP blob key; a rootfs image is never a record
//     body.
//   - main.go main (key-site): dispatches __rootfs-check-probe, the --check
//     health probe run inside the web container, before the command
//     switch; its instances and sidecars literals are unchanged.
//
// None of these writes an instance or sidecar record.
func rootfsApps1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), plans3bWriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/hostops/mutation_boundary_putfrom.go", "mutationBoundary.PutFrom", "record-transport", "def:PutFrom,sel:Put,sel:PutObjectFrom,str:Put", "e04f3976e679699e57cb69b4ada1e3af92cdd7ed99ee7a52b0c12252b4473866"},
		{"internal/hostops/mutation_boundary_putfrom.go", "conditionalRecordStore.PutFrom", "record-transport", "def:PutFrom,sel:Put,sel:PutObjectFrom", "50fef94769c4e4d4c49d72c657ff96b0d49a8fd5f03bca4cedce19f6e5fd0067"},
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "9e7ce53e2036cb300d9fd07e4cb173944633414483f9c4b59cfb72c29ceea6bb"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("rootfs-apps-1 re-pin changes the class or kinds of " + e.File + ":" + e.Unit)
				}
				entries[i], found = r, true
				break
			}
		}
		if !found {
			panic("rootfs-apps-1 re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries,
		censusEntry{"internal/release/rootfs_ship.go", "putImmutableFrom", "nonrecord", "id:PutObjectFrom", "a60dc283fe607f89671b55ff706fd3b656b303e356ac0060261c5cdbfd6855c6"},
		censusEntry{"internal/release/rootfs_ship.go", "establishShipKind", "nonrecord", "sel:Put", "75ce5741858ffe4990f1b638c82f86d0a38ba928c6a3cd6d68ab2333d246f237"},
		censusEntry{"ship_check.go", "const#2", "key-site", "lit:instances", "74baca97cbc13497d790d98c2ed43ce2123c27ccd9c40d6fc98b857d155aceb8"},
	)
}
