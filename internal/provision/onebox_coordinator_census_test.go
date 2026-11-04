package provision

// F8 round 5: the console supplies sole-active-box proof from its registry.
// Both writers recheck the unlabelled legacy shape and proof box on every CAS.
// Host callers pass no proof. Independent approval remains controller-owned.
func oneBoxCoordinatorWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), regionHAP3bWriteCensusInventory()...)
	for _, next := range []censusEntry{
		{"internal/provision/replicacoordinator.go", "SetRecordCoordinator", "record-writer", "key:SetRecordCoordinator,key:updateRecord", "39a12e6f4371f01fae73034ba9f97c8c19c48743893742e58d54f1635fa6d394"},
		{"internal/provision/replicadeploy.go", "SetRecordReplicaRelease", "record-writer", "key:SetRecordReplicaRelease,key:updateRecord", "2d7715c902a2c1c9727ad705b67c4be5e41035727df9a7748973adb062e7ef36"},
		{"internal/console/replicacoordinator.go", "Server.handleReplicaCoordinator", "record-writer", "key:RecordReplicaRetired,key:SetRecordCoordinator", "7220b91f10337bd75041c61c97da77879d5754e852941da2826ec69af8dce069"},
		{"internal/console/replicacoordinator.go", "Server.handleReplicaRelease", "record-writer", "key:SetRecordReplicaRelease", "11a3ddf247ddbb7483ff20bf254ba545097ba5a1210c0b6d888b6300aac8b8db"},
	} {
		for i, old := range entries {
			if old.File == next.File && old.Unit == next.Unit {
				entries[i] = next
				break
			}
		}
	}
	return entries
}
