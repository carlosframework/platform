package provision

// Record-write census entries for region HA P1a first slice (branch
// design-region-ha-no-claims, plan
// docs/superpowers/plans/2026-10-26-region-ha-p1a-first-slice.md), layered
// on retireWindow415WriteCensusInventory (main's newest at d7ae1d76, merged
// into the branch; first layered on nearestRegionAWriteCensusInventory at
// f7644a9c).
// Reviewed by the branch author against the source; the census approval is
// recorded on #280 with the root-read card
// (docs/superpowers/notes/census-proposal-region-ha-p1a.md). Every entry
// below is a re-pin: the class and the site kinds are unchanged, only the
// source moved. No unit joins or leaves the inventory.
//   - Server.attachDomainAs (console), re-pinned: before its one
//     CreateRecord it sets rec.HA = s.shouldStampHA(rec), true only for an
//     instance-kind record with no role in a CONSOLE_HA_REGIONS region (a
//     static record never is). The same create-only CreateRecord:
//     record-writer.
//   - Server.handleAPIImportStopped (console), re-pinned: refuses an import
//     into an HA region (refuseHAImport, RHA-P1a-C2) before its
//     SetRecordSeed write. It only adds a refusal: record-writer.
//   - Server.handleAPIInstanceMoveRequest (console), re-pinned: refuses a
//     move of a host whose record is HA (refuseHAMove, RHA-P1a-C1) beside
//     the seed refusal, before its SetRecordMove write. It only adds a
//     refusal: record-writer.
//   - Server.placeAppTarget (console), re-pinned: its preflight read is
//     placeMoveBlock, which also answers an HA record (409, RHA-P1a-C1,
//     before any write), and a SetRecordRegion refused under its CAS with
//     *provision.HAMoveError answers the same 409 (haMoveConflict). The same
//     RecordsPrefix read and SetRecordRegion writes: record-writer.
//   - SetRecordRegion, re-pinned (final review F3): inside the
//     updateRecord mutation, a region change of a record with HA set fails
//     with *HAMoveError (an ErrMoveConflict) after the existing seed
//     refusal, so the CAS write never re-homes an HA record. The same
//     updateRecord path: record-writer.
//   - Reconcile, re-pinned: after its scan it hands the in-scope records to
//     cfg.Lifetimes (Merge after a partial or failed read, Replace after a
//     complete one, nothing on a dry run). No new write; the same RecordKey,
//     ParseRecordKey and "instances" sites: key-site.
//   - bootstrapWith (host), re-pinned: calls retireUnits after the units
//     are written. The same "instances" literal (a directory name, not a
//     record): key-site.
//   - Publisher.Commit (hostfiles), re-pinned: also records the committed
//     manifest body and its SHA-256 (committed, committedBody) for Gen and
//     Baseline. The same one Put of the files manifest under the host's
//     files prefix, no record key: nonrecord.
func regionHAP1aWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), retireWindow415WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/console/apiinstanceimport.go", "Server.handleAPIImportStopped", "record-writer", "key:SetRecordSeed", "a30bc892d5619ce8ae71e7e22d4e23ef122e621faf6c72df633414f634c1f325"},
		{"internal/console/apiinstancemove.go", "Server.handleAPIInstanceMoveRequest", "record-writer", "key:SetRecordMove,lit:instances", "44507cc55a69ee0e9769035a4ebade11800bfe83581f0b74ebc84430facc8988"},
		{"internal/console/domainattach.go", "Server.attachDomainAs", "record-writer", "key:CreateRecord", "4950b4384ae6be9b617b538e5829222952df84ad6c5f02fb27c99c758ada2226"},
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "e4f7db36f6ac5d80d721d5f1698edfac8ac63a71489a88b0939b5e43f404ecb6"},
		{"internal/host/bootstrap.go", "bootstrapWith", "key-site", "lit:instances", "b16f0969ff5d5c394ab5ebceea5fa7236342799ac2c620508b1d7bd20fbcd257"},
		{"internal/hostfiles/publisher.go", "Publisher.Commit", "nonrecord", "sel:Put", "9c30c7db794342c491143ce079caa94a3483e6c1a9acf08edab5f0d744b9ca9e"},
		{"internal/provision/provision.go", "SetRecordRegion", "record-writer", "key:SetRecordRegion,key:updateRecord", "2bd679a6fedc0746064ad81be6c95c7b09e4a23b66407aae84610f6f06d22a1b"},
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "7a88f0f945c1f60996e5b2a61b7a4a7b3073b147dd267775a8269e1708b8d612"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("region-ha-p1a re-pin changes the class or kinds of " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("region-ha-p1a re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
