package provision

// plan14MovesOfflineWriteCensusOverlay is the offline operator move's
// record-write sites (docs/superpowers/plans/2026-10-20-offline-operator-move.md),
// census-ruling-moves-offline: RULED by the census owner (platform-1c,
// 2026-10-20), accepted as classified
// (docs/superpowers/notes/census-proposal-moves-offline.md).
//
// The three record writers reach the store only through the typed
// provision.SetRecordMove: the console's door (offlineApply, user
// carlos-console) and the agent's sealer and landing (offlineKeepStop,
// offlineLand, user carlos). The five Put sites write no record key: the
// console's one-move lock (control/offline-moves/active.json, create-only,
// released at its etag), the boxes' reports under control/offline-moves/
// (writeOfflineReport, putOfflineCreateOnly), and the sealed archive, its
// manifest, the timers snapshot and the env report under the move's
// moves/@offline/ prefix in the target data bucket (offlineArchive,
// offlineTakeSeal). Hence nonrecord. OfflineManifest names record paths in
// prose and builds no key: reference. The four changed sites keep main's
// class; their changes add the offline verb, route and name, and no write.
var plan14MovesOfflineWriteCensusOverlay = []censusEntry{
	{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "2d415897086483fbedf03497573c2a659c21099c1aecb285b3a8dafd208d0b2c"},
	{"internal/layout/extras.go", "var platformNames", "key-site", "lit:instances", "5e7d7b72d9c70c3c5eef748e7af90c8e0c960fba0fd544d95268644e9acaa05b"},
	{"internal/provision/provision.go", "updateRecordSeeding", "record-writer", "key:RecordKey,key:WriteRecord", "0b9146b53aaa29b7436f9dc165c3c15cf1cddd6f8994b3c8657533a5c469c51e"},
	{"move.go", "moveMain", "key-site", "lit:instances", "df49e358a39d3b4a212282231eb5ef3599e0c7befc14a31342c5e63997437941"},
	{"internal/console/apiinstancemove_offline.go", "Server.offlineApply", "record-writer", "key:SetRecordMove", "0ee1115f8dcac6cb69280e7f5d9f931e262e24d9ae5e0d43439f6fc2b4bc8d77"},
	{"internal/console/apiinstancemove_offline.go", "Server.offlineTakeLock", "nonrecord", "sel:Put", "3afefdbb0a0584e0b3addcc0974a2fb18b6b7f1f15ed3d75837a77ddb62a646f"},
	{"internal/host/movesoffline.go", "putOfflineCreateOnly", "nonrecord", "sel:Put", "303094d7293045486936215263bf4ea28a1967488424fe8cf27bebd66b960b14"},
	{"internal/host/movesoffline.go", "writeOfflineReport", "nonrecord", "sel:PutReplace", "37502f0f956b65609b6704f5df00824043d9f324367924598643362ba8a4d70e"},
	{"internal/host/movesoffline_land.go", "movesWorker.offlineLand", "record-writer", "key:SetRecordMove", "55f5aaa04c83ad343ab44d477274b89f3e1a8efe29fc7ccb60251fef4ac7fe87"},
	{"internal/host/movesoffline_seal.go", "movesWorker.offlineArchive", "nonrecord", "sel:Put", "58b241315fc036eb41593a7685fba1dcc091960d0583bfaabd3833917d5f27ef"},
	{"internal/host/movesoffline_seal.go", "movesWorker.offlineKeepStop", "record-writer", "key:SetRecordMove", "c6d413dda550eabb77274227613a33cdcde5923003aff77034a852e5b4175f32"},
	{"internal/host/movesoffline_seal.go", "movesWorker.offlineTakeSeal", "nonrecord", "sel:Put", "efe8259f5e704fbc7c1aed79c8d6934ae9d74de8aae2e88dd169736e98a67dad"},
	{"internal/moves/offline.go", "var OfflineManifest", "reference", "lit:instances", "507fd6615d9d38be634644f9313ef2195742c8696889dc8cd0ad664528b75e83"},
}

// plan14MovesOfflineWriteCensusInventory is claim-step6-artifacts' inventory
// with the moves-offline overlay: a changed site replaces its entry, a new
// one is added.
func plan14MovesOfflineWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), plan14ClaimStep6ArtifactsWriteCensusInventory()...)
	for _, replacement := range plan14MovesOfflineWriteCensusOverlay {
		found := false
		for i, entry := range entries {
			if entry.File == replacement.File && entry.Unit == replacement.Unit {
				entries[i], found = replacement, true
				break
			}
		}
		if !found {
			entries = append(entries, replacement)
		}
	}
	return entries
}
