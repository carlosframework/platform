package provision

// Record-write census entries for edge-asset-cache-1 (plan 1 of the edge
// asset cache: declare and publish), layered on
// edgeRateLimitWriteCensusInventory (main's newest at the merges of
// origin/main 4a9a47c0 and 7f876771). Reviewed by the branch author; the census owner
// rules with the root-read card
// docs/superpowers/notes/census-proposal-edge-asset-cache-1.md
// (census-ruling-edge-asset-cache-1).
// The record gains assets (the instance's opt-out) and asset_gen (its asset
// generation, 16 lowercase hex from provision.NewAssetGen). Every write of
// either goes through the typed path: provision.CreateRecord for a record
// being created, provision.UpdateRecord for the instance PATCH, and two new
// typed writers, SetRecordAssetGen and MintRecordAssetGen, each one
// updateRecord under the record's etag. No raw record write is added.
//   - SetRecordAssetGen is new: replaces an existing record's asset
//     generation through updateRecord (the purge's write). record-writer,
//     like SetRecordRegion.
//   - MintRecordAssetGen is new: gives an existing record a generation only
//     if it has none, the emptiness check inside updateRecord's mutation, so
//     a lost CAS race re-reads and keeps what another writer landed.
//     record-writer, like SetRecordRegion.
//   - Server.handleAPIAssetsPurge is new: `carlos assets purge`. It lists the
//     app's records (provision.RecordHosts) and, for each, draws a fresh generation
//     and writes it with SetRecordAssetGen; a record that vanished mid-walk
//     is skipped. record-writer through the typed API.
//   - MintMissingAssetGens is new (internal/provision/assetgen.go, moved
//     from the console's mintMissingAssetGens in the final-review fix wave so
//     direct-mode `carlos ship --assets` runs the same backfill): once a
//     release declares asset folders, MintRecordAssetGen for every record of
//     the app. Its callers are the console ship door's mintShippedAssets
//     (binary and rootfs) and the CLI's directShipAssetGens. record-writer
//     through the typed API.
//   - RecordHosts is new (internal/provision/assetgen.go, the console's
//     appRecordHosts moved beside it): lists RecordsPrefix(acct, app) and
//     returns the hosts through recordHosts, a read that writes nothing.
//     key-site, like ListRecordsComplete.
//   - Server.handleAPIAssetsStatus is new: `carlos assets status`, a read of
//     the app's records (ListRecordsComplete) and the edges files; a skipped
//     record marks the answer truncated. key-site.
//   - apiSession.instanceSetAssets is new: the CLI client that PATCHes the
//     console's .../instances/<host> with only assets; it writes nothing
//     itself. key-site, like instanceSetRateLimit.
//   - Server.handleAPIInstanceUpdate (the instance PATCH) gains an assets
//     field ("on" or "off", assetsSwitch refuses anything else) and an
//     optional change message for the audit row; the record still passes
//     ValidateShape and is written by the same UpdateRecord. Still
//     record-writer.
//   - Server.handleAPIInstanceCreate, Server.beginImport, Server.beginFrom,
//     Server.attachDomainAs and CreateRecordReplica draw the new record's
//     generation (EnsureAssetGen, which keeps one already set) before the
//     same CreateRecord. Still record-writer. hostops.PrepareInstance does
//     the same on the record it prepares and still writes nothing: key-site.
//   - Server.registerCLIRoutes gains POST .../assets/purge and GET
//     .../assets; its instance and sidecar literals are unchanged: key-site.
//   - main dispatches the new `carlos assets` verb (runAssets) and its help
//     names set-assets and assets; its literals are unchanged: key-site.
//   - runInstances dispatches set-assets (runInstancesSetAssets); its
//     instances literal is unchanged: key-site.
//   - Reconcile converges a row's asset columns from its record
//     (Registry.SetAssets), a registry write, never a record write, and
//     reports which apps it read completely; its record-key reads are
//     unchanged: key-site.

func edgeAssetCache1WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), edgeRateLimitWriteCensusInventory()...)
	replacements := []censusEntry{
		// New typed writer: one updateRecord replacing the asset generation.
		{"internal/provision/assetgen.go", "SetRecordAssetGen", "record-writer", "key:SetRecordAssetGen,key:updateRecord", "92db0f3472a4338e83beff4b554aa7a78fd1c5f75e8d58cebedceec66d943385"},
		// New typed writer: one updateRecord that mints only when the record has none.
		{"internal/provision/assetgen.go", "MintRecordAssetGen", "record-writer", "key:MintRecordAssetGen,key:updateRecord", "b8de8babb8d41698756a496064c5e5c6326318d09b7aa55b1e0217a0ef6c65b2"},
		// New door: the purge writes each record's new generation through SetRecordAssetGen.
		{"internal/console/apiassets.go", "Server.handleAPIAssetsPurge", "record-writer", "key:SetRecordAssetGen,lit:instances", "9f3a7f457ba3c77682381c01ffb31a0d090f2a412ca1e664dc42049304487f79"},
		// New: both ship doors' backfill, MintRecordAssetGen per record.
		{"internal/provision/assetgen.go", "MintMissingAssetGens", "record-writer", "key:MintRecordAssetGen", "0b1d0f31bb9d1a151735ec3f64668ab1f7c0c6006885a67c160f967b451c4300"},
		// New read: lists RecordsPrefix and returns the hosts; writes nothing.
		{"internal/provision/assetgen.go", "RecordHosts", "key-site", "key:RecordsPrefix", "7c6d7addf6896460f470d82c092b7febd782f97a0d00eaa19e06a606ec7f4059"},
		// New read: the status door lists the app's records; writes nothing.
		{"internal/console/apiassets.go", "Server.handleAPIAssetsStatus", "key-site", "lit:instances", "4a803ea2a329cfc115bce3ed08324d8c0000b4fa2c876b5a6a6c4523efd18bd4"},
		// New CLI client: PATCHes .../instances/<host> with only assets; the console's door writes.
		{"apimode.go", "apiSession.instanceSetAssets", "key-site", "lit:instances", "86345ad58a8b25d48f6d1d3dd3e1271bb377444fa620e3eab1c640cdfc608fbc"},
		// The PATCH gains assets and a change message; the same UpdateRecord under the etag.
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "87a2c627395e4b4a4f6363ead1a03514d96198ad46136b9e76862804932d2174"},
		// Creators: EnsureAssetGen before the same CreateRecord.
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceCreate", "record-writer", "key:CreateRecord", "b900d268387e5d458974bee655a5e8eb6636609db5afc23140d398df18a50d71"},
		{"internal/console/apiinstanceimport.go", "Server.beginImport", "record-writer", "key:CreateRecord", "09c224a5f60bd7b083361b7fc386616da7a98036153014fee771c235f036e443"},
		{"internal/console/apiinstanceseed.go", "Server.beginFrom", "record-writer", "key:CreateRecord", "589db720bda69ce4b4b157b19335a85842505efc011ac285bf975905fb2c24bf"},
		{"internal/console/domainattach.go", "Server.attachDomainAs", "record-writer", "key:CreateRecord", "00d59ac42561978ea9e61830121bfa57de4c536cc1696293fb203711d1cc1ffa"},
		{"internal/provision/replica.go", "CreateRecordReplica", "record-writer", "key:CreateRecord", "d2cddcb76ed96d7e34a078f49e69d2214ee2b0c0d37ce90d7ad47727c99f1f8e"},
		// EnsureAssetGen on the prepared record; still writes nothing.
		{"internal/hostops/record.go", "PrepareInstance", "key-site", "key:RecordKey", "f689f3b3ef1fd51eac9d3c03b34b16e078b315cf3803f15ba913a97ac9dafa5c"},
		// Two more routes (assets purge, assets status); literals unchanged.
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "ceafd41cda5acea083898215033758ed0a364fc59f4117e1b9fb7f303dff5f68"},
		// The assets verb and two help lines; literals unchanged.
		{"main.go", "main", "key-site", "lit:instances,lit:sidecars", "a2fa7952b202540708cbd686dd7768b79b8e30ced8ac8d48bb0e3f6551973263"},
		// The set-assets arm; literal unchanged.
		{"cli.go", "runInstances", "key-site", "lit:instances", "146f915df9dea4a8c599ae05fcd2524b7a09650e51ef45310a235fc3890abeb9"},
		// Converges the asset columns (Registry.SetAssets) and reports completeness; no record write.
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "53158d6b9b0cbf46068b14551c88f4889af7402b35a5f8b044f961b22d0fba73"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			entries = append(entries, r)
		}
	}
	return entries
}
