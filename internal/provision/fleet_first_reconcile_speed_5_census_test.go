package provision

// fleetFirstReconcileSpeed5WriteCensusInventory is the record-write census
// for the shared record walk (fleet first reconcile plan, Task 5; branch
// fleet-shared-walk), layered on dpaPDFWriteCensusInventory
// (main's newest at the second merge of origin/main). Reviewed by the
// branch author against the source. No class or site kind changes, no
// unit added; five units are re-pinned, each because its record listing
// now goes through a WalkShare (walkshare.go):
//
//   - readAllRecordsJudged, readAllRecords: the account set and the apps/
//     key listing come from w.accounts and w.subtree (knownAccountsNaming
//     and listAppSubtree when w is nil, every existing caller). Every
//     record key is still parsed and every body read here.
//   - scanInstanceRecords: the same through its new walk argument.
//   - Reconcile: its own scan passes cfg.liveWalk(s); the snapshot pass's
//     live re-walk passes nil.
//   - ReconcileSidecars: the scan closure takes the walk; its own scan
//     passes cfg.liveWalk(s), the freshStore re-walk nil.
//
// None writes a record it did not write before, and no key site moves.
// Reconcile and ReconcileSidecars are re-pinned over main's own changes to
// them (the Joining guard and the passStart split), which this branch
// leaves as main has them.
func fleetFirstReconcileSpeed5WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), dpaPDFWriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/provision/lifetime_judge.go", "readAllRecordsJudged", "key-site", "key:ParseRecordKey,lit:instances", "4701b49ad00a12ee41b5cbaa6615ef4d4759ad9587f2cc5e0253c9f487055813"},
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:RecordKey", "d717fa00a4f472487b004b6fdc5455aa574b364a352597a8bb41373cfde082bf"},
		{"internal/provision/reconcile.go", "readAllRecords", "key-site", "key:ParseRecordKey,lit:instances", "dc7c5eabf6b2dbe32b6bf3fd38d67e3f481c480f64e672d5afb3933ac79fa72a"},
		{"internal/provision/reconcile.go", "scanInstanceRecords", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "c207a52d6b6faff169c3eb0e10aa170fda26f0d0d7f5dc718ef69856468f66a8"},
		{"internal/provision/sidecar_reconcile.go", "ReconcileSidecars", "key-site", "key:ParseSidecarKey,key:SidecarRecordKey,lit:sidecars", "5be1b18b60a0c636283e9b8a8ab5ad32fc3c9b417472647157aa76a1bf5b853d"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fleet-first-reconcile-speed-5 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("fleet-first-reconcile-speed-5 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
