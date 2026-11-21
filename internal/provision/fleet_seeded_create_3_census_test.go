package provision

// fleetSeededCreate3WriteCensusInventory is the record-write census for
// slice 3 of seeded instances on a customer fleet (#1139, branch
// fleet-seeded-create-3: the console's fleet path), layered on
// fleetSeededCreate2WriteCensusInventory (main's newest at origin/main
// 772aabbb0, the slice 2 merge).
// Reviewed by the branch author against the source. No class or site kind
// changes; two units are new, two tables, four seed units and one
// retirement primitive are re-pinned.
//
// New (Task 15, the fleet seeds door):
//
//   - Server.fleetSeedTransition (internal/console/apifleetseeds.go): the
//     one record write behind the door's three handlers
//     (handleFleetSeedPlaced, handleFleetSeedFailed,
//     handleFleetSeedRolledBack, through fleetSeedDoor, which hold no site
//     of their own). Under the app's record lock, after the caller's
//     ownership is checked again there, it moves the record's own file seed
//     by provision.SetRecordSeed: SeedPlace, SeedFail (with the reason the
//     code maps to and held) or SeedRolledBack, each bound to the record's
//     region and box as read under the lock. A record already where the op
//     would put it is not written; an aborted seed takes only
//     copy-in-storage, over any reason, recording where the copy is held
//     and keeping the reason it has (FS-30 only over none; Task 16 review
//     round 2, P2-B). It then
//     deletes the seed's fleet snapshot on placed (a rolled-back seed's
//     goes with its finish) and bumps the serial. The finish that
//     follows rolled-back runs after the lock is released, through
//     finishSeed, whose own entry (finishSeedOnce) is unchanged.
//     record-writer / key:SetRecordSeed, as the other seed doors' writers.
//
// Re-pinned (route tables, no record write):
//   - var routeDecls: the door's three POST routes beside the replica doors.
//   - var linkedPolicies: the same three as linkedRefuse, beside the replica
//     doors' rows.
//
// Re-pinned (Task 16, file seeds on a customer fleet):
//   - Server.runImportUpload (console): the snapshot's store and key come
//     from the record (seedSnapshotTarget, decided before the hand-over): a
//     fleet file seed's to the deployment bucket at
//     seeds.FleetSnapshotKey, create-only, every other to the data bucket
//     as before. The same SetRecordSeed abort and publish writes.
//   - Server.importDeleteRule (console): fileSeedUnreadied now takes the
//     record, so a fleet file seed that is ready also reaches
//     fileSeedDeleteRule. Its own writes are unchanged.
//   - Server.fileSeedDeleteRule (console, plan D9, R1-5): a fleet file seed
//     reserving or ready is aborted by SetRecordSeed with SeedAbort (from
//     either state), a region one as before with SeedAbortFileUploadBecause;
//     an aborted fleet one is refused 409 (FS-33, or FS-34 from its held
//     place) with no write. Rolled-back still finishes.
//   - Server.finishSeedOnce (console): a fleet file seed's snapshot is
//     deleted from the deployment bucket at its fleet key (no data bucket
//     needed), and its replica is never touched (the fleet's own, proved
//     gone by its box). The record delete, by CAS or retirement, as before.
//
// The fleet seed hold in one place (Task 16 review P1-1):
//   - Server.retireRecordWithLifetimeLocked (console, re-pinned): before
//     any retirement step, under the app and hostname locks, a record that
//     is a fleet file seed neither placed nor rolled-back is refused with
//     fleetSeedHoldError (fleetSeedHold). Its record-key sites are
//     unchanged. key-site / key:RecordKey, as before.
//   - Server.retireLegacyInstanceRecord (console, new): retireHostRecord's
//     claims-off, lifetimes-off instance branch. It reads the record's body
//     (a Get of RecordKey), asks the same hold of its region and seed, and
//     deletes by release.DeleteIfMatch on the etag of that read (review
//     round 2, P2-A): a record written since answers ErrCASConflict, an
//     absent key is done. key-site / key:RecordKey, as deleteRead, its
//     sibling delete bound to a read.
//   - Slice 3 review P3-1, both re-pinned again: the hold is asked of the
//     stored body (fleetSeedHoldRaw: its region and seed alone), so a body
//     the full decode rejects is still held, and one carrying a seed the
//     hold cannot read is refused. No site changes.
//   - Slice 3 CI: retireLegacyInstanceRecord reads through the judged
//     reader (observeRecord) the lifetimes audit requires, in place of a
//     raw Get of RecordKey; the bound delete is unchanged.
//
// Not in the inventory, because they write no record: seedFleetReady,
// fleetSeedSnapshots (the sweep's fleet listing; the sweep's own record
// write stays in abandonSeed), unfinishedFleetFileSeeds and
// fleetSeedPurgeRefusal (a read and a refusal ahead of every purge
// entrance), and beginFileSeed's fleet branch (its record write is
// createSeedRecord's, as in slice 1).
//
// provision.SeedFail gains held (decision D12); it is a transition passed
// to SetRecordSeed, not a census unit, and SetRecordSeed's digest stands.
func fleetSeededCreate3WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetSeededCreate2WriteCensusInventory()...)
	for _, r := range []censusEntry{
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "e25fb0d3dbac6d7886d05636ae0a3fc09180e3ed699e1a9b2a7dc7b1c8e8d328"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "c4139a1a2795e47d76f3c49bb761c15a849035942a4dcfa5a9ea631be61708b9"},
		{"internal/console/apiinstanceimport.go", "Server.importDeleteRule", "record-writer", "key:SetRecordSeed", "da79f5bcda6ded08d92693d997fa6c8dbe2fe0eedfdd52dbd083f18a184768fe"},
		{"internal/console/apiinstanceimport.go", "Server.runImportUpload", "record-writer", "key:SetRecordSeed", "051483202bca1a0af137b0181cf5c7e59c71c0c79511ef501e0f35ea1428e805"},
		{"internal/console/seedfile.go", "Server.fileSeedDeleteRule", "record-writer", "key:SetRecordSeed", "c3872951d6f0f0a469eb93828843153c023a408df8672a7e11c08cb1c8937d6b"},
		{"internal/console/seedfinish.go", "Server.finishSeedOnce", "key-site", "key:RecordKey", "f5da4e619ec229aef9ae9559cf347b62dbd6e0556b325d5ca6ad8f56c09f859d"},
		{"internal/console/lifetimes_retire.go", "Server.retireRecordWithLifetimeLocked", "key-site", "key:RecordKey", "c3e439af5d9b34811cba7b3576f86f734e6741e4e3aad20ec0665f893e84b1d4"},
	} {
		replaced := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("fleet-seeded-create-3 census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], replaced = r, true
				break
			}
		}
		if !replaced {
			panic("fleet-seeded-create-3 census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries,
		censusEntry{"internal/console/hostclaimops.go", "Server.retireLegacyInstanceRecord", "key-site", "key:RecordKey", "c6a7984498ee546052b3220e766cbb1a75ca7df69c60fd73cbf3b7f3baf21e3c"},
		censusEntry{"internal/console/apifleetseeds.go", "Server.fleetSeedTransition", "record-writer", "key:SetRecordSeed", "44b66548aa5c3cafd85d240edbd4bd48e7f3ccd66dfce76facd5d20561738265"},
	)
}
