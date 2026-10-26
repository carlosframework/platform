package provision

// Record-write census entries for retire-app-lock-407 (#407: console record
// writes that can add a follower share the app lock with the canary
// retire's final section), layered on regionHAP1aWriteCensusInventory
// (main's newest at fd93024a). Reviewed by the branch author and the
// cross-model reviewer (Astra) with the branch.
// No record write is added, moved or reclassified. Each unit below keeps
// its own provision call (CreateRecord, CreateSidecarRecord or
// UpdateRecord, same key, same ETag), now run inside
// Server.withRecordLock(acct, app, ...), which holds s.lockApp for the
// record's own account and app around that one call:
//   - Server.createRecordMarked, Server.createSidecarMarked: the lifetimes-off
//     instance create and the sidecar create take the lock for the mark and
//     the create.
//   - Server.attachDomainAs: the lifetimes-off first-route record. Re-pinned
//     after merging region-ha-p1a (fd93024a), whose own approved line
//     (rec.HA = s.shouldStampHA(rec)) sits in the same body; this branch's
//     change there is only the lock around the CreateRecord call.
//   - Server.handleAPIInstanceChannel, Server.executePendingRouteChannel:
//     the channel move and a confirmed channel-move proposal.
//   - Server.handleAPIInstanceUpdate, Server.handleAppGate,
//     Server.handleAppRateLimit, Server.applyUpdates,
//     Server.requestInstall: the other record updates.
func retireAppLock407WriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), regionHAP1aWriteCensusInventory()...)
	replacements := []censusEntry{
		{"internal/console/hostsused.go", "Server.createRecordMarked", "record-writer", "key:CreateRecord,key:RecordKey", "bba49e85274c5feb0b5c878ccc1a415f5951884c36d2a40ceedbc9af121f7b26"},
		{"internal/console/hostsused.go", "Server.createSidecarMarked", "record-writer", "key:CreateSidecarRecord,key:SidecarRecordKey", "6e35b29038b60ac6318307e70a323ee9fc2a9eec6d116e832b3e50baaf52b036"},
		{"internal/console/domainattach.go", "Server.attachDomainAs", "record-writer", "key:CreateRecord", "626663b0f9307d33b391b12800341e822bfa855ecb1ba3e08feb6196fa061378"},
		{"internal/console/channelmove.go", "Server.handleAPIInstanceChannel", "record-writer", "key:UpdateRecord", "7027e176c4837eb2555a0809f841e758a3781ef8e782d47171791c6da6762e27"},
		{"internal/console/channelmove.go", "Server.executePendingRouteChannel", "record-writer", "key:UpdateRecord", "fe42beaeab844b59001bff3701c580e0837e5cedd7c46b7037c743ec16ef023f"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "ebe33cca7d5aced0d363d9fa0db08566c4a941857180f23494a9466877814869"},
		{"internal/console/appsettings.go", "Server.handleAppGate", "record-writer", "key:UpdateRecord", "b2157b5190efeac5c25600d0f8808387302b0c253ff156547865ca35750d3e8a"},
		{"internal/console/appsettings.go", "Server.handleAppRateLimit", "record-writer", "key:UpdateRecord", "466f0d859d9b3fcdb21e56ca463caea929e160e245955b3babc8150704eb8696"},
		{"internal/console/updatescore.go", "Server.applyUpdates", "record-writer", "key:UpdateRecord", "daf50fce4496999bb13da954c1139930612ae461a1e89bfeed2c2b5178800953"},
		{"internal/console/updatescore.go", "Server.requestInstall", "record-writer", "key:UpdateRecord", "2e06c79d437fcaf7ccf3b3b5f9b47fe5fe23ebef531705ae40e4016fe4707fcc"},
	}
	for _, r := range replacements {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				entries[i], found = r, true
			}
		}
		if !found {
			panic("retire-app-lock-407 replacement of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	return entries
}
