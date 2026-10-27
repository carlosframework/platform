package provision

// Record-write census entries for rootfs apps Plan 4 Task 5a (the fleet
// owner record, D7), layered on plans6bWriteCensusInventory (main's
// newest at the Gate A merge of bf55f29e). Reviewed by the branch author;
// PROPOSED-rootfs-apps-4. Gate A's census pass carries the hostops rows
// (internal/hostops is in the root binary); the console row needs no card
// under census C2.
//
// New:
//   - Server.writeFleetOwner (console): the one Put of
//     accounts/<acct>/fleets/<fleet>.json, create-only (If-None-Match "*"),
//     after a read that turns an existing matching record into success and
//     any other record into an error. The body is release.FleetOwner, no
//     instance or sidecar record: nonrecord.
//   - classifyFleetOwner (hostops): the fleet-owner family. Admits only a
//     create-only Put of exactly that key whose body names the key's
//     account and fleet; "Put" is the method it compares. Writes nothing:
//     reference.
//
// Re-pinned:
//   - ClassifyMutation (hostops): one new arm routing accounts/<x>/fleets/<y>
//     to classifyFleetOwner. Every other arm unchanged: reference.
//
// No deleteFleetOwner: no fleet removal door exists (Plan 4 amendment 5a.3).
//
// Re-pinned at Gate A (Plan 3 Task 16), the branch's own changes to sites
// main's layers pinned; classes and kinds unchanged, each a refusal or
// guard added before or inside an existing write (table in
// docs/superpowers/notes/census-proposal-rootfs-apps-3.md, "Record-write
// re-pins"); PROPOSED-rootfs-apps-3:
//   - runRouteHibernate (cli): refuses a row with a runtime first (1da111ff).
//   - Server.handleAPIInstanceMoveRequest, Server.moveTransitionSaying,
//     SetRecordRegion: refuse a rootfs record before or inside the move and
//     placement writes (8c14abe5).
//   - Server.placeAppTarget: refuses a rootfs-kind app or any record or
//     route with a runtime under the app lock before any write (8c14abe5,
//     01f06913, 5ed99f60).
//   - Server.createRecordWithLifetimeLocked, Server.createRecordMarked: the
//     first-kind recheck under the app lock before the create (953a6494).
//   - WriteRecord: runtimeFixed on the body and on the stored bytes, and a
//     create never carries an etag (f5620882, 5773b78b).
//   - Reconcile: no seed and no runtime or rootfs hibernation converge for
//     a row with a runtime (d35af56b, 5b166658). Re-pinned again for fix
//     wave 1 (ceea6353): before minting a row for a record with no runtime,
//     the app's kind marker is read (release.ReadAppKindMarker), and a
//     rootfs app's record is left unminted; a refusal before the mint, the
//     record-key sites unchanged.
//   - FleetDBsWithSkipped: the exclusion is Route.ActivatorLeased (d1474316).
//
// New at fix wave 1 (6189a9db), moved at fix wave 2 (the r2 ruling "refuse
// interrupted init" took the local pending record out), PROPOSED-rootfs-apps-3:
//   - ExecBackend.WriteRootfsMarker (activator): the one Put of a rootfs
//     lifetime's first-boot marker, <hibernate prefix>/rootfs-initialized/
//     <incarnation>.json, create-only, through the hibernate FilesStore.
//     The body is a small JSON note (host, account, app, incarnation,
//     time), no instance or sidecar record: nonrecord.
func rootfsApps4WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), plans6bWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/hostops/mutation_classifier.go", "ClassifyMutation", "reference", "str:Put", "03f9ef0e54315c8342aea438dd350759bb6cfc603be6490d90bd3a0532c6bdc7"},
		// Gate A re-pins (PROPOSED-rootfs-apps-3).
		{"cli.go", "runRouteHibernate", "key-site", "key:SidecarManifestKey", "6b1ef36f22e6308fb6ddf3df2a704d37cc0d9c9c2d6acff55dcc49481f3874ea"},
		{"internal/console/apiinstancemove.go", "Server.moveTransitionSaying", "record-writer", "key:SetRecordMove", "711b2d4e84e72569760c9d59bcdd2ccbec461edf8ca99f572846943d2808e811"},
		{"internal/console/apiinstancemove.go", "Server.handleAPIInstanceMoveRequest", "record-writer", "key:SetRecordMove,lit:instances", "f276e3aa7a789f4dbe22be215be82b77cfaf7b7fea89910467c1292e269cfd7c"},
		{"internal/ops/litestream.go", "FleetDBsWithSkipped", "key-site", "lit:instances", "1289226caab31a729646c35ad702aaf7f3917552f7e088022080bc3f022d4c39"},
		{"internal/provision/provision.go", "SetRecordRegion", "record-writer", "key:SetRecordRegion,key:updateRecord", "70d7e6b1b39ece28c795c801f67cd019720de0b000c056a65d75bef3d1a59909"},
		{"internal/provision/record_sequence.go", "WriteRecord", "record-primitive", "key:IsRecordKey,key:WriteRecord,key:preparedRecordKey,sel:Put", "5b0f8b687e0b134117f4a82d38aca6ef067fa0bbb37c1cac922734169f56d610"},
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "d49386f8c2cc28946146f9c0be3123def5db95a649687f20e5b17e07a60edd5b"},
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "3dca2e95b42ae382c9ec3ce81fae9b61159b20275920b7128f784c3ee0eca293"},
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked", "key-site", "key:RecordKey", "27810c6055d86dea23f51f5bd352a6b714720572efc6ed589b51b7c548890742"},
		{"internal/console/hostsused.go", "Server.createRecordMarked", "record-writer", "key:CreateRecord,key:RecordKey", "9b39448ce817867c94e51d5feeff6dd24e4458cb452284ffa637b42c250b28fd"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("rootfs-apps-4 re-pins an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return append(entries,
		censusEntry{"internal/console/fleetowner.go", "Server.writeFleetOwner", "nonrecord", "sel:Put", "e955cfd3b9f4af9b216a499152971f59403aa3bbb498a9107ea38a11e97e2111"},
		censusEntry{"internal/hostops/fleetowner_classifier.go", "classifyFleetOwner", "reference", "str:Put", "79d7cac1ec85dbe45908ada0ffb7d862e594b369817958c7e23ed37d0c6af96f"},
		// Fix wave 1, moved at fix wave 2 (PROPOSED-rootfs-apps-3).
		censusEntry{"internal/activator/rootfsmarker.go", "ExecBackend.WriteRootfsMarker", "nonrecord", "sel:Put", "77c23906c61725a441c5f7f83890454d9448d22f339a7f927e1472094e936e51"},
	)
}
