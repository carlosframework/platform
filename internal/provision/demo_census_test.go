package provision

// Demo Plan 1 guard repair: source and callers checked by the implementer.
// This inventory records the write paths; controller review remains pending.
func demoWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), managedFleets2aTask5WriteCensusInventory()...)
	// The wrapper now only takes the locks and calls the locked writer below.
	for i, entry := range entries {
		if entry.File == "internal/console/hostsused.go" && entry.Unit == "Server.createRecordMarked" {
			entries = append(entries[:i], entries[i+1:]...)
			break
		}
	}
	for _, next := range []censusEntry{
		// Task 8: retain local demo identity until the signed retirement worker
		// has purged it. The early continue adds no record write or key site;
		// hub and ordinary retirement still use the existing path. Covered by
		// TestDemoOfflineRetirementKeepsBinding; controller review remains pending.
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "b1163c21abce59f60e0b6f513d3fc7e293a1e46d7a2739c25fe5b701273ac997"},
		// Registers demo HTTP handlers; the instance/sidecar strings are routes.
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "d0fe26b67084cfcbd20df02f804eb6e0439e77d5830e0396731f74ec266eafe3"},
		// Skips demo records before the existing typed fleet-box CAS.
		{"internal/console/fleetrelabel.go", "Server.writeRelabels", "record-writer", "key:SetRecordFleetBox", "f560538daecde5dd2949dabc6c348e47e38640649fc73a09f13d036b019f1228"},
		// Refuses demo mutations and the reserved fleet before the existing typed writer.
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "19e3829dce8a106054bde07cb2bdfef63db586cfc1ee90eda08566b5462c2802"},
		// Validates demo config and seeds admission reads; record-like strings are routes.
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "62652fbbfa9710e422a67e641e50c1dba213185bef9c107580c6ca4f29e255f9"},
		// Excludes the worker stream from request timing; names only HTTP paths.
		{"internal/console/server.go", "consolePerfSkip", "key-site", "lit:instances", "8f4981a3b2c207f8ac834f11f9862911cb639386e0b69801b8099674c6c330b9"},
		// Installs local unit files and refuses bad demo config; no bucket record write.
		{"internal/host/bootstrap.go", "bootstrapWith", "key-site", "lit:instances", "a55f9f90065579c13a4cb4dfe73b4e4d44b76d69d6e500fc9d024d51f2e469df"},
		// Adds descriptor/placement checks before and after sequencing; the sole Put remains.
		{"internal/provision/record_sequence.go", "WriteRecord", "record-primitive", "key:IsRecordKey,key:WriteRecord,key:preparedRecordKey,sel:Put", "42feb4f9f153221955098368b8520368af4491d37ca67929f014ed03582e8603"},
		// Writes only the create-only demo-initialized marker in the files store.
		{"internal/activator/demo_durability.go", "ExecBackend.restoreDemoLocal", "nonrecord", "sel:Put", "783f1f9b46972a7156c2663ee1d463e6ea0b075bf35f09f2f9488cd9e78bb3e0"},
		// Both callers supply demo source/job keys, under the app lock and SQL recheck.
		{"internal/console/demo_jobs.go", "Server.putDemoObject", "nonrecord", "sel:Put", "41da9bc04403d0c94f191d5a34562415d81fdbddcacf219ec80174f0044c2573"},
		// Round 1: adds demoRecordReservation before any mark/write. Both callers
		// still hold app and hostname locks; only placeDemoLocked supplies the
		// private context authority. TestDemoZoneRecordCreators and
		// TestDemoZoneDescriptorDoesNotAuthorizeCreate cover the refusal.
		{"internal/console/hostsused.go", "Server.createRecordMarkedLocked", "record-writer", "key:CreateRecord,key:RecordKey", "b4cbb54c137e354b69fd81efe096d9ce6bf17598c15f7d2cda2f74eafc2fb468"},
		// Same reservation before BeginAllocation; no change to the slot,
		// sequence or recovery protocol. Seed/import witnesses run with lifetimes on.
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked", "key-site", "key:RecordKey", "53402d617ed4f9616cba944027774a45b10df09f81bd5a7e3941f28915bf0c72"},
		// Shared reservation after normalization, before any claim/record write.
		// Existing proof, ownership and static CreateRecord behavior is retained.
		// P2b-1 T3 reviewed change: gate a new HA first route on capacity before
		// claim/lifetime/record writes; standing records retain reattachment.
		// doorRefusal literals now use keyed fields. Same typed CreateRecord,
		// record-writer class and key site; no new write authority.
		{"internal/console/domainattach.go", "Server.attachDomainAs", "record-writer", "key:CreateRecord", "f354f571fc210ea5759ccfadad933abb157fed3e6595b059435a17805f21d434"},
	} {
		found := false
		for i, old := range entries {
			if old.File == next.File && old.Unit == next.Unit {
				entries[i] = next
				found = true
			}
		}
		if !found {
			entries = append(entries, next)
		}
	}
	return entries
}
