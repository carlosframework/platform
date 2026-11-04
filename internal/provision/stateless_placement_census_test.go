package provision

// Plan 2 Tasks 1, 2a and 2b author review; independent approval is controller-owned.
// These notes explain each re-digest. Independent approval is controller-owned.
func statelessPlacementWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), demoWriteCensusInventory()...)
	for _, next := range []censusEntry{
		// Fix round 1 I1/I2/P17: nonblocking app/name locks and current fleet ownership isolate failures. Fresh count, policy and selection precede each typed action. Successful actions alone update load; dirty SQL clears only after success, discovery clears at count one without assignments. Independent approval pending.
		{"internal/console/replicaplacement.go", "Server.reconcileReplicaApp", "key-site", "key:replicaRecordKey", "931aba66ff12c3c11df54c6993d85f506aaff1cc6fb9e4290a644d7b7e546262"},
		// Fix round 1 P17: pure canonical record JSON plus the ETag already read by fleetInventory. No store read; a changed stamp requires fresh publication evidence. Independent approval pending.
		{"internal/console/replicaplacement.go", "replicaStamp", "key-site", "key:replicaRecordKey", "2844f820cbf80a88474581a363120072f36e3cb626e739db95beb4b60d2b3b33"},
		// Fix round 1 m2/m5: one none/set/clear/halt decision per record. Nil-assignment active swaps freeze safely. Halt retains current assignment; only set/clear can change load. No new store read. Independent approval pending.
		{"internal/console/replicaplacement.go", "Server.replicaAction", "key-site", "key:replicaRecordKey", "79f003d35c73ceaa17d0cb0a61c3bbddaa2938721f3332d6bfc3ef875548383f"},
		// Fix round 1 m5: sole typed-write dispatch for set, clear and halt. Caller holds fleet/app exclusion; current selected-manifest evidence and the existing lifetime/region/sequence/revision CAS remain required. None performs no write. Independent approval pending.
		{"internal/console/replicaplacement.go", "Server.applyReplicaAction", "record-writer", "key:ClearRecordReplicaAssignment,key:HaltRecordReplicaDeploy,key:SetRecordReplicaAssignment,key:replicaRecordKey", "5e698ca9bd1edad6c0f927afdb20dd195a52c8414148f5520152a2ff600a515d"},
		// Slice 3b, author inspection; independent approval pending: New typed P16 writer checks Expect CAS, current manifest evidence, desired one, exactly one member, no Retiring, no active swap and no other live authority; writes legacy FleetBox and clears assignment.
		{"internal/provision/replicaassignment.go", "ClearRecordReplicaAssignment", "record-writer", "key:ClearRecordReplicaAssignment,key:updateRecord", "ef79b839935baeaf38eb2f0592658cdc27b4f0ab9cd7b737bc0e9b42b9fbf45e"},
		// Slice 3b, author inspection; independent approval pending: New typed halt writer checks instance/assignment/deploy CAS and active swap, records unknown with incremented revision, retains ActiveBox, never grants a new permit.
		{"internal/provision/replicaassignment.go", "HaltRecordReplicaDeploy", "record-writer", "key:HaltRecordReplicaDeploy,key:updateRecord", "6bed7109bfa46d605a0da0cea65a6b9a3551098c0ce9c33ac9207d75de2cd66b"},
		// Slice 3b, author inspection; independent approval pending: Set records use one deterministic coordinator choice; removed authority cannot renew, replacement waits for expiry/release. Legacy gate unchanged.
		{"internal/provision/replicacoordinator.go", "SetRecordCoordinator", "record-writer", "key:SetRecordCoordinator,key:updateRecord", "6ac20980d26216c9ff64930dcbfbfad4aa59fc621e7ecfcd0d80a61d5cbf7e36"},
		// Slice 3b, author inspection; independent approval pending: Set release writer checks chosen coordinator against current assignment; legacy field checks retained.
		{"internal/provision/replicadeploy.go", "SetRecordReplicaRelease", "record-writer", "key:SetRecordReplicaRelease,key:updateRecord", "cfedd1d20eedb92021b6e8ee684bbf40b9daa377b96cef77bd755be7170227c3"},
		// Slice 3b, author inspection; independent approval pending: Retired ACK uses fleetIdentityOK and the locked current record; only the authenticated retiring box and exact lifetime/revision reach RecordReplicaRetired. No payload grants identity.
		{"internal/console/replicacoordinator.go", "Server.handleReplicaCoordinator", "record-writer", "key:RecordReplicaRetired,key:SetRecordCoordinator", "48f3deb684696f842d707d7f4a24e89c7b262dc2486299fbfd3c403753c2d8f1"},
		// P14, author-inspected: admit the same judged atomic record through
		// assignment shape/sequence/lifetime validation, without a manifest hook
		// or new read. Exec independently fences any stateful set generation.
		// Fix round 1, P11: current-record membership also retires legacy rows;
		// replace only a proven older counter, retain unknown/newer lifetimes, and
		// log conditional retirement outcomes. Same record reads and no stop ACK.
		// Slice 2b: author-inspected instance pass uses only existing record reads,
		// protects unverifiable assignments, and conditionally retires its own local
		// projection without changing Retiring or claiming a stop proof.
		// Slice 3b, author inspection; independent approval pending: Reports only validated scoped replica records from the existing complete pass snapshot to the tick worker; does not ACK removal. Binding callback now permits set rows.
		// merge of origin/main 9b8b2c50: Retain departure inventory and completeness reporting alongside replica observations, membership, and removal gates.
		// Final fix I1, author inspection: legacy successor records reach the existing ownership judgement; newer row counters remain protected. Same record reads and removal writers. Independent census approval remains controller-owned.
		// merge of origin/main 6be08467: Retain signed demo retirement ownership alongside replica membership, lifetime fences and legacy successor recovery.
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "dd8f231fc8efdb03a4225b9d797d442ecc7dc4f9a2dddc815e506e5478ca08ed"},
		// Slice 3a, author-inspected: the only assignment writer here is the
		// existing typed CAS. It receives selected canonical manifest evidence
		// under app/fleet exclusion, and unchanged assignments are not written.
		// Slice 3b, author inspection; independent approval pending: Calls typed assignment, halt or legacy-clear CAS under publication exclusion. Active swap loss halts first; one-member proof-complete records clear via P16.
		// Complete cached fleet records, ownership, locked current count and
		// authorized selections precede writes. P15 bounds additions by that
		// count; all writes delegate to placeReplicaRecord. No direct record Put.
		// Slice 3b, author inspection; independent approval pending: Skips legacy siblings at count one; serial includes P16 conversion. Existing cached inventory and current count under app locks.
		// Fix round 1 I1/P17: dispatches apps independently under the fleet lock, using cached inventory stamps only to skip unchanged work. Errors are joined after peers run. Serial bumps only for actual typed actions. No new record read. Independent approval pending.
		// merge of origin/main 6be08467: Refuse placement on the configured demo fleet, including when demo admission is disabled.
		{"internal/console/replicaplacement.go", "Server.reconcileReplicaFleet", "key-site", "key:replicaRecordKey", "d0af3968ac7d8116552584be4d7af51b23207a6a6f21f0284f139f507cff2580"},
		// Pure candidate calculation from the supplied view and authorized
		// manifest. Preserves retirement obligations and selects distinct boxes.
		// Slice 3b, author inspection; independent approval pending: Retains eligible coordinator, freezes membership during active swap, and identifies losses from the existing complete view. No store read.
		// Fix round 1 m5: pure stable placement is evaluated once after evidence. Candidate eligibility shares the same read-free helper as the cache trigger; swap decisions belong to replicaAction. Independent approval pending.
		{"internal/console/replicaplacement.go", "Server.replicaNext", "key-site", "key:replicaRecordKey", "4259edff6601a36b7842b69ef3fee86475e61edbd643a6e8eb459236aec9b040"},
		// Pure key construction for the inventory record; no store read/write.
		{"internal/console/replicaplacement.go", "replicaRecordKey", "key-site", "key:RecordKey,key:replicaRecordKey", "a98e902f0e2b91ce6b26bce277bde1b74cf42a1d36b60e26f241cbcc3dd85b0c"},
		// Fix round 1, P10: unknown assignment members survive ordinary writes;
		// the typed CAS now refuses them before changing any record bytes.
		// Slice 2a: typed assignment CAS checks lifetime, region, RecordSeq and
		// assignment revision on every attempt. Manifest evidence is supplied
		// under caller publication exclusion; no new store read. Retirement
		// obligations survive until the separate proof writer clears them.
		// Slice 3b, author inspection; independent approval pending: Typed assignment CAS additionally refuses an active swap. New sets use RecordSeq as a revision floor, so P16 re-opt-in cannot reuse a prior ACK revision. Existing manifest evidence, lifetime, region, sequence and revision gates remain.
		{"internal/provision/replicaassignment.go", "SetRecordReplicaAssignment", "record-writer", "key:SetRecordReplicaAssignment,key:updateRecord", "56b25e30f39d806f2f0ec61e8be02c05eb63cfe6bed346d9254b4a9900b1aec6"},
		// Slice 2a: authenticated termination ACK persistence checks lifetime
		// and assignment revision again on CAS retry; removes only the named
		// retiring member and advances revision/sequence. Caller verifies proof.
		// Slice 3b, author inspection; independent approval pending: Authenticated caller supplies proof; typed CAS independently checks lifetime, valid assignment and revision, refuses active swap, and removes only the named obligation. No manifest read is needed to remove authority.
		{"internal/provision/replicaassignment.go", "RecordReplicaRetired", "record-writer", "key:RecordReplicaRetired,key:updateRecord", "e3d68c95519faa17c34324310a2421cb3f49dca82f0b0097eb761eefa6159a2e"},
		// Slice 2b: same region CAS/read, now refuse a region change while any
		// set remains. A region-only edit cannot move the set or prove termination.
		// Final minor 2, author inspection: removed an unreachable duplicate replica refusal. Existing assignment refusal and typed region CAS remain; no write authority or destination changed. Independent census approval remains controller-owned.
		{"internal/provision/provision.go", "SetRecordRegion", "record-writer", "key:SetRecordRegion,key:updateRecord", "846bef0bb088624d4214d0fb1dd2ceede30a10f8ee7fd99c50fbaba921cd7b56"},
		// Slice 2b: same label CAS; a changed label must already be in the set.
		// Records without an assignment keep the previous read/write path.
		{"internal/provision/fleetbox.go", "SetRecordFleetBox", "record-writer", "key:SetRecordFleetBox,key:updateRecord", "44a7facbc2de04197c584a0e1f30f104ead59844b2ed88554e6869a6b90548b2"},
		// P7: sidecar create keeps the existing app lock and typed writer, pins the admitted name, and refuses counts above one before hostname marks or record creation. This also covers a fleet that shrank after count admission.
		{"internal/console/hostsused.go", "Server.createSidecarMarked", "record-writer", "key:CreateSidecarRecord,key:SidecarRecordKey", "228da907d8e1f8cebc691c2eb728f2b8d80251f10f51e9da9673a278392f1faa"},
		// P7: the default-bundle CAS preserves all fields and retains an explicit count after a decrease. It writes only config.json and its existing generation signal, never an instance record.
		{"internal/appconfig/copies.go", "SetCopies", "nonrecord", "sel:Put", "9de5a7707d67f23d0b549c4b5b83f9216392564bb3aa5760d84f16881ea11c89"},
		// P7: an optional validation callback inspects the already-read bundle before the unchanged swap-policy CAS. Existing callers retain their path; the console refuses hold at copies>1 under its app lock.
		{"internal/appconfig/swap.go", "claimRawSetSwapPolicy", "nonrecord", "sel:Put", "6a9479976d7178cffdb542ccff429ebc95532a681d3ae5fb373f97981a4ba659"},
		// Slice 1a registration adds the person-only copies route beside swap. No record writer, key constructor, or service role is granted.
		// merge of origin/main 9b8b2c50: Retain domain-purchase and PDF routes alongside the person-only copies route; no record write added.
		// Merge 0b3098cb: preserve main's five managed-fleet routes and this branch's copies route, all closed to service credentials. Registration adds no record writer; both parents' handlers and authorization stay intact.
		// merge of origin/main 6be08467: Keep demo routes and copies registration.
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "c98f37805ed52c0e81ce6b565c7f596d98f2abe8104fe6a48769546cc3bb5f95"},
		// Approved channel execution now holds the app/name locks across fresh count, target and assignment checks and the existing typed UpdateRecord/ETag write.
		{"internal/console/channelmove.go", "Server.executePendingRouteChannel", "record-writer", "key:UpdateRecord", "a9d19169ddf33dcbc5e67ffe2f3e0c81f7b4be98972aa48aef611b4c428fdfd4"},
		// The direct channel door uses the same app/name lock and target checks before its unchanged typed UpdateRecord/ETag write.
		{"internal/console/channelmove.go", "Server.handleAPIInstanceChannel", "record-writer", "key:UpdateRecord", "209a9f818aa47beb8f7b35b004c42f5ba0c0e2b16f3cf577310706083e284cf6"},
		// Create still holds the app and hostname locks. It also pins the admitted app name, checks the count and target, and stamps a new replicated binary instance always-on before marks or CreateRecord. It returns that admitted record so the API echoes the persisted setting.
		// merge of origin/main 6be08467: Shared locked helper retains demo reservation and copies admission before marks or the typed create; returns admitted record.
		{"internal/console/hostsused.go", "Server.createRecordMarkedLocked", "record-writer", "key:CreateRecord,key:RecordKey", "635e680f5124c65297e382946b9a2a613add8c8902d927e49782538805dab6b9"},
		// Fix round 2: check the app lifetime before copy admission so a purged app keeps its existing refusal. Both checks remain before any durable allocation. Existing lifetime, maintenance, hostname and CAS checks remain; assignments are not written here.
		// merge of origin/main 6be08467: Retain demo reservation, copies name lock, lifetime precedence and copies check before allocation.
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked", "key-site", "key:RecordKey", "6aa90509f7851c544f079fdb7e371a55a7c03493e043c1accd6acf0809c13524"},
		// API/browser update settings hold the app/name locks across count and selected-build validation and the existing typed UpdateRecord/ETag write.
		{"internal/console/updatescore.go", "Server.applyUpdates", "record-writer", "key:UpdateRecord", "93a7d457b058237300d38cff142169755951ed625495da4bc76c626941eb12cf"},
		// Install requests hold the app/name locks across fresh record/count/target checks and the unchanged monotonic request-ID UpdateRecord CAS/retry.
		{"internal/console/updatescore.go", "Server.requestInstall", "record-writer", "key:UpdateRecord", "200eb79d6b54c08a9fb48f8a1686bb8f36cd6bdd86100def2921f28904878f2e"},
	} {
		found := false
		for i, old := range entries {
			if old.File == next.File && old.Unit == next.Unit {
				entries[i] = next
				found = true
				break
			}
		}
		if !found {
			entries = append(entries, next)
		}
	}
	return entries
}
