package provision

// plan14SelfServeMoves1WriteCensusInventory is the record-write inventory for
// the self-serve moves plan 1 (lifetimes and order), built over the roster
// binding inventory without editing it. Ruled
// census-ruling-self-serve-moves-1 (Paul 2026-10-24, amadan discussion 280:
// every proposed row accepted;
// docs/superpowers/notes/census-proposal-self-serve-moves-1.md). Later tasks
// of the plan extend this function.
//
// Task 1 (record lifetime fields, the host incarnation slot):
//   - provision.go:GetRecordETag is removed: it no longer builds a record key.
//     It reads through GetRecordRaw and hides a tombstone, and it writes nothing.
//   - lifetime.go:GetRecordRaw is a key-site (RecordKey): the raw reader that
//     sees a tombstone and a corrupt body. A read only; Task 6a shares its
//     decoding and path checks with ObserveWith through decodeRecordAt.
//   - lifetime.go:WriteHostIncarnation is nonrecord: it Puts only
//     control/host-incarnations/<host>.json, conditionally (create-only or
//     If-Match). The key is not an instance or sidecar record key, and the
//     unit names no record-key constructor or record literal.
//
// Task 6a, reviewed dispositions (all ruled):
//   - updateRecordSeeding: record-writer; judge each read, including a CAS
//     retry, before invoking mut; write only through WriteRecord.
//   - claimRawUpdateRecord: record-writer; judge the re-read before the
//     caller's ETag check and preserve the existing WriteRecord CAS.
//   - IndexRecords: key-site; retain all candidate owner keys for each host;
//     no body or verdict is cached, and this function writes nothing.
//   - ListRecordsCompleteJudged: key-site; list the app prefix, cap by keys,
//     and omit only present stale bodies; missing reads remain skipped.
//   - ListRecordsStrictJudged: key-site; list the app prefix, fail on reads
//     or truncation, name corrupt hosts, and omit present stale bodies.
//   - readAllRecordsJudged: key-site; discover known-account record keys and
//     judge them with bounded parallel reads; strict errors and tolerant
//     incompleteness preserve gaps. None of the judged listings writes.
//
// Task 0 (the lifetimes cutover), reviewed dispositions (all ruled):
//   - lifetimes_cutover.go:Server.handleAPILifetimesCutover: nonrecord; one
//     create-only Put of control/lifetimes-cutover.json (an operator, a
//     claims-off console); no record key, no record literal.
//   - Server.runImportUpload, Server.runFrom: record-writers as before through
//     SetRecordSeed; each now carries its request's admitted unit and ends it
//     after its last write. No write site added or moved.
//   - Server.handleAPIInstanceList: key-site as before; lists through
//     ListRecordsCompleteJudged with the request's judge (nil before the
//     cutover: ListRecordsComplete). A read; no write.
//   - Server.registerCLIRoutes: key-site as before; registers the cutover door.
//   - NewServer: key-site as before; the judge, the gate and its first marker
//     read; claims-off app materialisation moves to the cutover watch. No write.
//
// Task 3 (the create protocol and its recovery), reviewed dispositions (all
// ruled):
//   - apiinstances.go:Server.handleAPIInstanceCreate: record-writer as before
//     through CreateRecord for a unit admitted before the cutover; a unit
//     admitted on dispatches to createRecordWithLifetime, and the leftover
//     rail's existence read is judged. No new write site.
//   - domainattach.go:Server.attachDomainAs: record-writer as before through
//     CreateRecord on the legacy path; a unit admitted on leaves for
//     attachFirstRouteWithLifetime. No new write site.
//   - apiinstanceseed.go:Server.beginFrom, apiinstanceimport.go:
//     Server.beginImport: no write site any more; each calls
//     createSeedRecord.
//   - apiinstanceseed.go:Server.createSeedRecord: record-writer; the seed
//     doors' first record: createRecordWithLifetime admitted on, else
//     today's CreateRecord, create-only.
//   - lifetimes_create.go:Server.allocRecordLocked: record-writer; steps 6
//     and 7: one create-only WriteRecord of the allocation's persisted body
//     from {} with the record sequence on (record_seq introduced), then the
//     SQLite commit. No raw Put.
//   - lifetimes_create.go:Server.fenceRecord: record-writer; WriteRecord of
//     the exact bytes observed against their own ETag with the sequence on,
//     so record_seq is introduced or advanced; never another body.
//   - lifetimes_create.go:Server.allocCleanLocked: key-site; DeleteIfMatch of
//     a stale body on the ETag the allocation recorded or observed, never a
//     plain delete; no Put.
//   - lifetimes_create.go:Server.deleteUnderRetiredSlot: key-site; reads a
//     body under a retired slot and DeleteIfMatch-es it on that ETag, never
//     a plain delete; no Put.
//   - apidomains.go:Server.handleAPIDomainAttach (fix round 1): key-site as
//     before; a refusal from the attach core is answered through
//     writeDoorRefusalJSON, so the app gone under the lifetime create's lock
//     is the family's http.NotFound. No write site.
//
// Task 5 (the lazy migration), reviewed dispositions (all ruled):
//   - record_sequence.go:WriteRecord: record-primitive as before; it now
//     refuses a before marked with incarnation_migrating (ErrRecordMigrating,
//     a CAS conflict) unless ctx carries WithMigration of that marker. A
//     refusal only: no Put added, a create-only write is unaffected.
//   - provision.go:updateRecordSeeding: record-writer as before through
//     WriteRecord; an ErrRecordMigrating answer is read again every second up
//     to 30 s, without spending the one CAS retry. No write site added.
//   - lifetimes_create.go:Server.fenceRecord: record-writer as before; over a
//     marker of another migration (which admission proves is not pending) the
//     exact bytes are rewritten under WithMigration of that marker.
//   - lifetimes_migrate.go:Server.migrationMarkLocked: record-writer; step
//     (1): the observed bytes with incarnation_migrating set, one WriteRecord
//     by CAS from the observed ETag, sequence on, under its own marker id.
//   - lifetimes_migrate.go:Server.migrationFinishLocked: record-writer; step
//     (3): the marked bytes at incarnation 1 with the marker removed, one
//     WriteRecord by CAS from the marked ETag, under its own marker id. Step
//     (2) is WriteHostIncarnation, nonrecord.
//   - lifetimes_migrate.go:Server.migrationStepsLocked: key-site; the
//     dispatcher; its only bucket write is DeleteIfMatch of a corrupt body on
//     the observed ETag after quarantineCopy, never a plain delete; no Put.
//   - lifetimes_migrate.go:Server.migratePreLifetimeRecords: key-site; the
//     pass lists judged records with no lifetime (marked or not) and orders
//     them; it writes nothing itself.
//   - Fix round 1: WriteRecord, the fence and an adoption read the marker
//     through provision.RecordMarker (the value DecodeRecord reads), so two
//     spellings cannot disagree; updateRecordSeeding's wait ends with its
//     context; migrationMarkLocked adopts a marker whose operation is gone
//     (no slot) by CAS, writing under that marker's id; migrationStepsLocked
//     dispatches the adoption and logs a corrupt body under a slot. No write
//     site added; the same WriteRecord calls.
//   - lifetimes_migrate.go:Server.quarantineCopy: nonrecord; one create-only
//     Put of control/quarantine/<account>/<app>/<host>.<unix nanos>.json; the
//     record key is not touched.
//
// Task 4 (retirement through a tombstone), reviewed dispositions (all
// ruled):
//   - lifetimes_retire.go:Server.retirementStepsLocked: record-writer; the
//     retirement dispatcher's only record write is N1, one WriteRecord of
//     TombstoneBody(the exact bytes observed) by CAS from their ETag with the
//     sequence on; its removals are DeleteIfMatch on an observed ETag
//     (through deleteUnderRetiredSlot), never a plain delete; the slot
//     writes are WriteHostIncarnation (nonrecord) from the captured ETag.
//   - lifetimes_retire.go:Server.retireRecordWithLifetimeLocked: key-site;
//     builds the record key for its errors only; the writes are the
//     dispatcher's, the orphan retirement's and the migration's.
//   - lifetimes_retire.go:Server.retireStaleLocked: key-site; a stale or
//     corrupt body under no slot of this key: quarantineCopy, then
//     DeleteIfMatch on the observed ETag, no Put.
//   - lifetimes_create.go:Server.deleteUnderRetiredSlot: key-site as before;
//     each attempt is a fresh observation and deletes only while the slot is
//     still this key's at N, retired (a successor's body is never read as
//     stale).
//   - lifetimes_create.go:Server.fenceRecord: record-writer as before; its
//     own-tombstone test now needs the operation's incarnation.
//   - apiinstanceimport.go:Server.deleteRead, Server.importDeleteRule,
//     seedfinish.go:Server.finishSeedOnce: as before for a unit admitted
//     before the cutover (DeleteIfMatch on the read ETag); admitted on, the
//     removal is retireRecordWithLifetime with the read's expectation. No
//     raw Put. Server.readDeletedRecord has no write site any more: it is
//     the judge's (or the unjudged) observation.
//   - apiinstances.go:Server.handleAPIInstanceCreate: record-writer as
//     before; the sibling undo states the lifetime it made.
//   - lifetimes_cutover.go:Server.handleAPILifetimesCutover: nonrecord as
//     before; the box floor is read before the marker Put.
//   - lifetime_judge.go:RecordEvidenceJudged, ListRecordHosts,
//     IsInstanceRecordKeyOf: key-site; list or test the app's instance
//     record keys and judge them; no write.
//   - Fix round 1: Server.handleAPILifetimesCutover re-pinned (the box floor
//     reads the wall clock); no write site added.
//
// Task 6b (consumers observe the lifetime), reviewed dispositions (all
// ruled): no write site added, moved or made raw; every record write
// stays on WriteRecord through the typed provision API.
//   - reconcile.go:Reconcile: key-site as before; the decode loop observes
//     each listed key through ObserveWith and the removal phase observes a
//     row's own key (Observe). Reads only; the registry writes are as before.
//   - seedreconcile.go:journalPass, journalRecord; seedrollback.go:
//     journalRecordByKey: key-site as before; the journal's record is read
//     under the pass's judge. seedrollback.go:journalRecordJudged: key-site;
//     parses the journal's record key and observes it; no write.
//   - seedrollback.go:cleanUpImport: record-writer as before through
//     SetRecordSeed; its re-read is judged, so a stale record is not marked.
//   - host record-writers re-pinned as before through SetRecordMove,
//     SetRecordRun and SetRecordSeed: the moves worker's park, open, probed,
//     close and revert steps read the record through judgedRecord; the runs
//     worker's pickup runs a picked run's detached execution under
//     WithLifetimes; seedPlacedHook arms its context with the box's judge
//     before SetRecordSeed. No write site added.
//   - host key-sites re-pinned: retention.go:appRecords observes each key;
//     rootRestartRequestSource.target and .creation and
//     rootUpdateSource.resolve read through ReadRecordJudged with the
//     source's judge. Reads only.
//   - Fix round 1: Reconcile re-pinned (the removal phase's known-account
//     guard; the pass arms its own context); the claims-on host key-sites
//     rootGenerationSource.resolve and generationRequiredInventory read
//     through ReadRecordJudged with the context's judge (nil there). No write
//     site added.
//
// Task 6c (the console consumers observe the lifetime), reviewed
// dispositions (all ruled): no write site added, moved or made raw. Every
// instance-record read in the console goes through a lifetimes_read.go
// wrapper that takes its judge from the context (recordCtx's), so each unit
// below keeps its class and kinds and only its digest moves:
//   - record-writers through UpdateRecord (Server.handleAPIInstanceUpdate,
//     Server.handleAppGate, Server.handleAPIInstanceChannel,
//     Server.executePendingRouteChannel): the read the ETag comes from is
//     readRecord; claimRawUpdateRecord judges its own re-read as before.
//   - Server.placeAppTarget: record-writer through SetRecordRegion as before;
//     its seed rule reads through placeSeedBlock with the context's judge.
//   - Server.handleAPIInstanceCreate, Server.attachDomainAs: record-writers
//     through CreateRecord as before; their reads are readRecord or
//     listRecords. Server.allocRecordLocked: record-writer through WriteRecord
//     as before; the replay check after a create-only conflict is readRecord
//     (a tombstone or stale body is not this allocation's).
//   - key-sites Server.handleAPIInstanceList (listRecordsComplete) and
//     Server.finishSeedOnce (readRecord): reads only.
//   - nonrecord Server.offlineTakeLock (the lock holder's record is
//     readRecord) and assignLegacyRoute (importInFlight takes the context's
//     judge): their only Put is a control key, as before.
//
// Task 7 (move_seq on the record and the pair on rows), reviewed
// dispositions (all ruled): no record write site added, moved or made
// raw.
//   - offline_move.go: OfflineStart (offlineBegin), OfflineStartStaged,
//     OfflineOpenTransition, OfflineAbort from stopping through landed and
//     OfflineFinish of a move that went offline now advance move_seq and
//     stamp move.seq inside their mutation. They are mutations for
//     SetRecordMove, which writes through updateRecordSeeding and
//     WriteRecord with the sequence discipline as before; none builds a key
//     or Puts, so none is a census unit, and no row changes for them.
//   - reconcile.go:Reconcile: key-site as before; the existing-row rules
//     write the registry only (InstallLifetimeIf, DeleteIfHold); no bucket
//     write.
//   - reconcile.go:mintHeld: key-site as before (the claim's record key);
//     the held mint carries the hold's lifetime pair in its INSERT; no
//     bucket write.
//
// Task 9 fix round 1 (a delayed create whose replay already committed),
// reviewed disposition (ruled): no write site added, moved or made raw.
//   - lifetimes_create.go:Server.allocRecordLocked: record-writer through
//     WriteRecord as before, re-pinned in place. When its SQLite commit is
//     refused it asks committedElsewhere, which reads the allocation row and
//     the record through readRecord (judged) and writes nothing; a row
//     committed by recovery and a valid record at the allocation's
//     incarnation answer the create as a success.
//
// Final review fix round (all ruled): no write site added, moved or made
// raw.
//   - F1: lifetimes_cutover.go:Server.handleAPILifetimesCutover: nonrecord
//     as before, re-pinned in place. The box floor is skipped only once a
//     validated marker body was read (or written by the door), never on the
//     gate's state alone; the marker Put is unchanged.
//   - F3: domains/claims.go:InstanceLabelCounts leaves the inventory and
//     instanceHosts takes its place: the listing of the app's instance
//     record keys moved into that helper, which InstanceLabelCounts and
//     InstanceLabelCountsJudged share. key-site as before: it lists keys and
//     writes nothing. The judged counter observes each key through the
//     context's judge (provision's ObserveInstance) and writes nothing.
//   - F5: lifetimes_migrate.go:Server.migratePreLifetimeRecords: key-site as
//     before, re-pinned in place; it returns the migrations it attempted
//     rather than the candidates it listed. No write site changes.
//
// Final review fix round 2 (ruled): no write site added, moved or made
// raw.
//   - R1: lifetimes_create.go:Server.planCreateLocked (not a census unit)
//     sends a present corrupt or stale body under this key's live slot to
//     lifetimes_retire.go:Server.retireStaleLocked (key-site as before): the
//     quarantineCopy Put of a control key first for a corrupt body, then a
//     cleanup retirement whose writes are the dispatcher's
//     (WriteHostIncarnation, then DeleteIfMatch on the observed ETag).
//
// Merge with main (2026-10-25): the inventory now wraps main's last,
// edgeAssetCache1WriteCensusInventory (edgeRateLimitWriteCensusInventory
// before the second merge). No write site added, moved or made raw.
// Seven units both sides changed are re-pinned in place over the merged
// source, kinds unchanged: authcli.go:Server.registerCLIRoutes,
// server.go:NewServer, apiinstances.go:Server.handleAPIInstanceCreate and
// Server.handleAPIInstanceUpdate, domainattach.go:Server.attachDomainAs,
// apidomains.go:Server.handleAPIDomainAttach and reconcile.go:Reconcile.
// Two of main's record-writers, apiruns.go:Server.admitRun (SetRecordRun)
// and appsettings.go:Server.handleAppRateLimit (UpdateRecord), now read the
// record through the judged readRecord; each is removed from main's
// inventory and re-added at the same class and kinds.
//
// Merge review fix (2026-10-25): seedrollback.go:journalRecordJudged
// observes the journal's record through freshStore, the bucket under a
// record view snapshot. key-site as before, kinds unchanged, re-pinned in
// place.
//
// Second merge with main (2026-10-25): the inventory wraps
// edgeAssetCache1WriteCensusInventory (gatedDeployWatch164WriteCensusInventory
// since the third merge). registerCLIRoutes,
// handleAPIInstanceCreate, handleAPIInstanceUpdate, attachDomainAs and
// Reconcile are re-pinned in place over the merged source, kinds unchanged.
// Main's apiassets.go:Server.handleAPIAssetsStatus now lists through the
// judged listRecordsComplete; it is removed from main's inventory and re-added
// at the same class and kinds.
//
// Merge review 3 fix (2026-10-25): reconcile.go:Reconcile re-pinned in place
// (a kept row fails its app's report; a snapshot-stale record is judged
// again on the bucket for the report). No write site changes.
//
// Merge review 4 fix (2026-10-25): Reconcile re-pinned in place again, and
// lifetime_report_cache.go:reportRetirementConfirmed added as a key-site: it
// builds the record key to look up and remember a cached retirement
// confirmation and writes nothing.
//
// Merge review 5 fix (2026-10-25): reportRetirementConfirmed re-pinned in
// place. lifetimes_create.go:Server.createRecordWithLifetimeLocked is a
// key-site: it builds the previous owner's record key to persist it with the
// allocation and writes no record. Server.allocPrevOwnerCleanLocked is a
// key-site: it parses that key, observes it on the bucket and removes a stale
// body only by DeleteIfMatch on the observed ETag, as the create's step 5
// and retireStaleLocked do.
func plan14SelfServeMoves1WriteCensusInventory() []censusEntry {
	removed := []struct{ file, unit string }{
		{"internal/provision/provision.go", "GetRecordETag"},
		{"internal/provision/provision.go", "updateRecordSeeding"},
		{"internal/provision/provision.go", "claimRawUpdateRecord"},
		{"internal/provision/rootrecord.go", "IndexRecords"},
		{"internal/console/apiinstanceimport.go", "Server.runImportUpload"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList"},
		{"internal/console/apiinstanceseed.go", "Server.runFrom"},
		{"internal/console/authcli.go", "Server.registerCLIRoutes"},
		{"internal/console/server.go", "NewServer"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceCreate"},
		{"internal/console/domainattach.go", "Server.attachDomainAs"},
		{"internal/console/apiinstanceimport.go", "Server.beginImport"},
		{"internal/console/apiinstanceseed.go", "Server.beginFrom"},
		{"internal/console/apidomains.go", "Server.handleAPIDomainAttach"},
		{"internal/provision/record_sequence.go", "WriteRecord"},
		{"internal/console/apiinstanceimport.go", "Server.deleteRead"},
		{"internal/console/apiinstanceimport.go", "Server.importDeleteRule"},
		{"internal/console/apiinstanceimport.go", "Server.readDeletedRecord"},
		{"internal/console/seedfinish.go", "Server.finishSeedOnce"},
		{"internal/host/movesfinal.go", "sourceFinal.stampParked"},
		{"internal/host/moveslandcommit.go", "landingRun.open"},
		{"internal/host/moveslandcommit.go", "landingRun.probed"},
		{"internal/host/movesparks.go", "movesWorker.closeMove"},
		{"internal/host/movesrevert.go", "revertRun.probing"},
		{"internal/host/retention.go", "appRecords"},
		{"internal/host/roothistory_creation.go", "rootRestartRequestSource.creation"},
		{"internal/host/rootrestart_requests_source.go", "rootRestartRequestSource.target"},
		{"internal/host/rootupdates.go", "rootUpdateSource.resolve"},
		{"internal/host/runs.go", "runsWorker.pickup"},
		{"internal/host/seedwiring.go", "seedPlacedHook"},
		{"internal/provision/reconcile.go", "Reconcile"},
		{"internal/provision/seedreconcile.go", "journalPass"},
		{"internal/provision/seedreconcile.go", "journalRecord"},
		{"internal/provision/seedrollback.go", "cleanUpImport"},
		{"internal/provision/seedrollback.go", "journalRecordByKey"},
		{"internal/host/rootgeneration_requirements.go", "generationRequiredInventory"},
		{"internal/host/rootgenerations_launch.go", "rootGenerationSource.resolve"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate"},
		{"internal/console/appsettings.go", "Server.handleAppGate"},
		{"internal/console/channelmove.go", "Server.executePendingRouteChannel"},
		{"internal/console/apiinstancemove_offline.go", "Server.offlineTakeLock"},
		{"internal/console/apilegacyroutes.go", "assignLegacyRoute"},
		{"internal/console/channelmove.go", "Server.handleAPIInstanceChannel"},
		{"internal/console/fleets.go", "Server.placeAppTarget"},
		{"internal/provision/reconcile.go", "mintHeld"},
		{"internal/domains/claims.go", "InstanceLabelCounts"},
		{"internal/console/apiruns.go", "Server.admitRun"},
		{"internal/console/appsettings.go", "Server.handleAppRateLimit"},
		{"internal/console/apiassets.go", "Server.handleAPIAssetsStatus"},
	}
	added := []censusEntry{
		{"internal/provision/provision.go", "updateRecordSeeding", "record-writer", "key:RecordKey,key:WriteRecord", "0bd38721d7cc97f37dbe8f37803f89d3e6efdaf29f9d6542a1d1b4d8eb370a3e"},
		{"internal/provision/provision.go", "claimRawUpdateRecord", "record-writer", "key:RecordKey,key:WriteRecord,key:claimRawUpdateRecord", "782c1020ceea3661d972715f2ce2500119ebd56eb8e15f89c7a28d79d83758ba"},
		{"internal/provision/rootrecord.go", "IndexRecords", "key-site", "key:ParseRecordKey,lit:instances", "e44ac431865bf38baa4105f66c9cb23014cc3c7ffcd41d5385244cc76fc4c0b9"},
		{"internal/provision/lifetime_judge.go", "ListRecordsCompleteJudged", "key-site", "key:RecordsPrefix", "d851c7d8d04be82fbda88e257bc02825aff67c41b8a1f029f1a8c49f6fe4516c"},
		{"internal/provision/lifetime_judge.go", "ListRecordsStrictJudged", "key-site", "key:RecordKey,key:RecordsPrefix", "95eb5de787af1cabccdc2c3ae56da5226ee876f203d253a2e8335322b20a5d5b"},
		{"internal/provision/lifetime_judge.go", "readAllRecordsJudged", "key-site", "key:ParseRecordKey,lit:instances", "e56e43bb89e7a013445033b390cd57bf6eda16a539f5a398d1dd26597fe30ca4"},
		{"internal/provision/lifetime.go", "GetRecordRaw", "key-site", "key:RecordKey", "1e893cadc5dedac4687a6877457254c8e07c328a91b2c5923ef87fd3c41ff1fc"},
		{"internal/provision/lifetime.go", "WriteHostIncarnation", "nonrecord", "sel:Put", "c5f2719a53447c0477706600081a9846444071f39b85759a463d1ee757dc760e"},
		{"internal/console/lifetimes_cutover.go", "Server.handleAPILifetimesCutover", "nonrecord", "sel:Put", "d420b4fd0bcaf52feb0e4271bd1c30a84c7008e83444c9726a581e3e350308f7"},
		{"internal/console/apiinstanceimport.go", "Server.runImportUpload", "record-writer", "key:SetRecordSeed", "f602216e89e9a93c330afb5153894621918ab390655897c1dc9bd2435f5cab80"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceList", "key-site", "lit:instances", "8e290e7771e58b2c5d20029ef9a1e22564eafd83cb8a97506bb28218a2202d15"},
		{"internal/console/apiinstanceseed.go", "Server.runFrom", "record-writer", "key:SetRecordSeed", "0f0ed34b5a5c99cc7f8245f2e8d6284c300b4c7314b312af69f96d6d49f0d4c0"},
		{"internal/console/authcli.go", "Server.registerCLIRoutes", "key-site", "lit:instances,lit:sidecars", "53cf1a4d1c604f44fe4e73e3785db187760c9b242f4c5f7b5ef31d91f1b33f6f"},
		{"internal/console/server.go", "NewServer", "key-site", "lit:instances", "abd834e2e747b4d7fff7465762d052e3d6e645b01103397666faec7eba569d79"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceCreate", "record-writer", "key:CreateRecord", "36354184685c3ebf0de986ae22df063b4689691eee294ea65973da65307a027b"},
		{"internal/console/domainattach.go", "Server.attachDomainAs", "record-writer", "key:CreateRecord", "5b4e38ab6fc3701f7811e13beaae0b3e41f736528813b9d5b319853a4361a611"},
		{"internal/console/apiinstanceseed.go", "Server.createSeedRecord", "record-writer", "key:CreateRecord", "a6fabf99b13e7e2302dbf2c30fb7c782f76f787141a5cc12580fde59805dfd4a"},
		{"internal/console/lifetimes_create.go", "Server.allocRecordLocked", "record-writer", "key:RecordKey,key:WriteRecord", "004b8ea62416916a9655132797604fbe0a277ff935b99df9ca7ea3791f916305"},
		{"internal/console/lifetimes_create.go", "Server.fenceRecord", "record-writer", "key:RecordKey,key:WriteRecord", "efee3393b8d4a362fc395271671f59c9c75d6f7dc2f6970494725dbecb3275d8"},
		{"internal/console/lifetimes_create.go", "Server.allocCleanLocked", "key-site", "key:RecordKey", "035cf56d8f69517b66dc8ea6f9121d463e482d7dd05daf2b0c494aef1255f522"},
		{"internal/console/lifetimes_create.go", "Server.deleteUnderRetiredSlot", "key-site", "key:RecordKey", "16d160495d03f8ea606f2d4bb724dedcde6677cc4d5428ce76770a429c300109"},
		{"internal/console/apidomains.go", "Server.handleAPIDomainAttach", "key-site", "lit:instances", "9c8c84bf03ef25449c8e07a7dc49bdc94d7b9212ae6b12b507f9bc7e92a18f89"},
		{"internal/provision/record_sequence.go", "WriteRecord", "record-primitive", "key:IsRecordKey,key:WriteRecord,key:preparedRecordKey,sel:Put", "60bf5d78fd9b544d585192f2f474374fc5f44f648ea31cd39b0d571e5f63c16d"},
		{"internal/console/lifetimes_migrate.go", "Server.migrationMarkLocked", "record-writer", "key:RecordKey,key:WriteRecord", "337a2818254cda934193630720afe01ece59cf7ba64b94ec5a214f38c02f4b8f"},
		{"internal/console/lifetimes_migrate.go", "Server.migrationFinishLocked", "record-writer", "key:RecordKey,key:WriteRecord", "6729c5e00f700ccce6432586baa32859da0d3d03079b9fff4c0ddf874fdf6fbb"},
		{"internal/console/lifetimes_migrate.go", "Server.migrationStepsLocked", "key-site", "key:RecordKey", "094a3316195e4144a71c35a2c25392d5f71f6d4b22aeb6803ed852b93ff4cca6"},
		{"internal/console/lifetimes_migrate.go", "Server.migratePreLifetimeRecords", "key-site", "key:RecordKey", "bd57e53f1d49b05d5cb4aba43fa3822f1a3e89dd74d014f42b354ee599843aea"},
		{"internal/console/lifetimes_migrate.go", "Server.quarantineCopy", "nonrecord", "sel:Put", "d4b7f4a8729b3e51789b5a53d8dd6cbc735f3a072314eafb02f92969a9818afb"},
		{"internal/console/apiinstanceimport.go", "Server.deleteRead", "key-site", "key:RecordKey", "1b9be43c3bff269739301b24da159af790a63bb4dbe255a8affa0eec12fdd1ab"},
		{"internal/console/apiinstanceimport.go", "Server.importDeleteRule", "record-writer", "key:SetRecordSeed", "173efd41a392c443cfd12036a15ff72bf61e5a32354bf5c692776d488e992834"},
		{"internal/console/seedfinish.go", "Server.finishSeedOnce", "key-site", "key:RecordKey", "0b3896b3c4dbf4a938eb5a88cacdeb65f2efdc96adef9b6521ba2d18b109c3ee"},
		{"internal/console/lifetimes_retire.go", "Server.retireRecordWithLifetimeLocked", "key-site", "key:RecordKey", "a62cf1b58fadff3e82dd1bf936d6a2aa03f93e3dfa27cd6a92269bc9c2b1f826"},
		{"internal/console/lifetimes_retire.go", "Server.retireStaleLocked", "key-site", "key:RecordKey", "a1fd801aaff5c121e3b05dff4b81106ca45c9d9496f130a551ebcb23a5bd8e4c"},
		{"internal/console/lifetimes_retire.go", "Server.retirementStepsLocked", "record-writer", "key:RecordKey,key:WriteRecord", "8998f80c7138d89f381620b95d5ef36bb60b00371d38c44271fe7e8d628f78c5"},
		{"internal/provision/lifetime_judge.go", "IsInstanceRecordKeyOf", "key-site", "key:RecordsPrefix", "d08980ec2debf1e7c6ea71c80057a0b5a1e82d886ac7177fbd8a28e1362fcf99"},
		{"internal/provision/lifetime_judge.go", "ListRecordHosts", "key-site", "key:RecordsPrefix", "e046fed7a0a5fdd03a4b8fc0d5ced7625b9f74f98fd0a5c81a5ab5c9e3067f16"},
		{"internal/provision/lifetime_judge.go", "RecordEvidenceJudged", "key-site", "key:RecordsPrefix", "8f0f1fcf5fc6cfdadd83c0ccdaaf7098cfd78247465d7eaf129f75d294a85e58"},
		{"internal/host/movesfinal.go", "sourceFinal.stampParked", "record-writer", "key:SetRecordMove", "63d439d5c1928a58701f1fafcc623273ece1f2e62deee8b8b68c5910acb9ca4c"},
		{"internal/host/moveslandcommit.go", "landingRun.open", "record-writer", "key:SetRecordMove", "0b18c8b938263ec844f372cf0614a2835b6b6c29c45fc9eaa9829371f410c671"},
		{"internal/host/moveslandcommit.go", "landingRun.probed", "record-writer", "key:SetRecordMove", "23ffa0835c89978cb4da40c1d71b7f74141c997cdd369ef4512a87e671a29cc8"},
		{"internal/host/movesparks.go", "movesWorker.closeMove", "record-writer", "key:SetRecordMove", "f5d7a3ad0a286a593c9161ad8ff1a80bf5a0fa73b1252634a82c6007d6a3e55d"},
		{"internal/host/movesrevert.go", "revertRun.probing", "record-writer", "key:SetRecordMove", "89b0158f37a28788bb5c09756bb236ae37c1e03078aabb1290206e4e9210b4b6"},
		{"internal/host/retention.go", "appRecords", "key-site", "key:RecordsPrefix", "24682a59c0f21de938c44996ac7069833883761e69279223606c2d593301dbf4"},
		{"internal/host/roothistory_creation.go", "rootRestartRequestSource.creation", "key-site", "key:RecordKey", "14842fc83b5b695d87039f07b5336a28b50e7865054381a5296c6a7d924b3972"},
		{"internal/host/rootrestart_requests_source.go", "rootRestartRequestSource.target", "key-site", "key:RecordKey", "aff3b00501e130532f5bc6cddc3f0a042f542688cfccc059a797c6c17e1481e7"},
		{"internal/host/rootupdates.go", "rootUpdateSource.resolve", "key-site", "key:RecordKey", "a9bb5ed9c1b9071b00ff2f3f5bb214cf490cf21504549fea50fda279c708ed44"},
		{"internal/host/runs.go", "runsWorker.pickup", "record-writer", "key:SetRecordRun", "462358cebd1c89f2c9fafa4cfdf8a93487ddbb9dfb520c7744938f106f2b2006"},
		{"internal/host/seedwiring.go", "seedPlacedHook", "record-writer", "key:SetRecordSeed", "16919dae2f43919610d0e18097cf054a9082897ec239fdbaee444d4f78bd37f0"},
		{"internal/provision/reconcile.go", "Reconcile", "key-site", "key:ParseRecordKey,key:RecordKey,lit:instances", "55de885ecce655182dc057cfb05751a23394fcf8dc65e2eb0799298083c873b9"},
		{"internal/provision/seedreconcile.go", "journalPass", "key-site", "key:RecordKey", "90c1d7db21ce78f4e6dfc871f44afff1da34cba9a01ec35d60dac8d7fd21cb7c"},
		{"internal/provision/seedreconcile.go", "journalRecord", "key-site", "key:RecordKey", "6d2be83a87dee789c8fe6dff056ede2d341afd141ae703cda64992740749568a"},
		{"internal/provision/seedrollback.go", "cleanUpImport", "record-writer", "key:SetRecordSeed", "19c33612f01046c9de64bfca596cbba862f144365abc428e315acb4e63db8b21"},
		{"internal/provision/seedrollback.go", "journalRecordByKey", "key-site", "key:RecordKey", "cb15f26875f21280b080611d5978b3f97e2e802b823a4f2d61f30d047e607e69"},
		{"internal/provision/seedrollback.go", "journalRecordJudged", "key-site", "key:ParseRecordKey,key:RecordKey", "db2188712db4a3c9605e8e1e7f55796523ee4cb95ca75b1924f9e4b121e5d321"},
		{"internal/host/rootgeneration_requirements.go", "generationRequiredInventory", "key-site", "key:RecordKey", "e1d05dbe1b9eb564fd36af7387ada592e25890b53f8de30d82d9250baca85040"},
		{"internal/host/rootgenerations_launch.go", "rootGenerationSource.resolve", "key-site", "key:RecordKey", "83709d0cb22958a52060bf1b124f859e4b51c070ac0f2af02ca6748820d22037"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "10e9ee57706e27cadcff624eb9f141c81a256a61cf6a677682f9e78cd4c89dab"},
		{"internal/console/appsettings.go", "Server.handleAppGate", "record-writer", "key:UpdateRecord", "01c8829440732f32f3d1e743a8db2486d7d387f1541d11fd37684878456419d8"},
		{"internal/console/channelmove.go", "Server.executePendingRouteChannel", "record-writer", "key:UpdateRecord", "ffccec280dfb2831165977eb2d6536d14b29b258958719d9aeebdaeca651e93d"},
		{"internal/console/apiinstancemove_offline.go", "Server.offlineTakeLock", "nonrecord", "sel:Put", "4efdb130b5927fb21f3f4addbf946930add93f76700bebd902a87ac8e57da7e5"},
		{"internal/console/apilegacyroutes.go", "assignLegacyRoute", "nonrecord", "sel:Put", "0b9406b61203e2bf08e7d7d612001e558dfad4f989ba9c9b9a000e239733bc1e"},
		{"internal/console/channelmove.go", "Server.handleAPIInstanceChannel", "record-writer", "key:UpdateRecord", "94d0979010cbe5bed720c16d5e96bfa7dc000711c836709fbc44681aab4ce3f7"},
		{"internal/console/fleets.go", "Server.placeAppTarget", "record-writer", "key:RecordsPrefix,key:SetRecordRegion", "c7afc71427abb8e831670d7ea9cf0d42f870aca7e132f1655d1ce968254bea19"},
		{"internal/provision/reconcile.go", "mintHeld", "key-site", "key:RecordKey", "0c11b996b5e773011047c1bfefb959dd694080abd614b67709290f50f2093e85"},
		{"internal/domains/claims.go", "instanceHosts", "key-site", "key:instanceRecordsPrefix", "0552090e94107e58bfc06c8f69a827b88d0d063d4ca889252080b32b463e57ff"},

		{"internal/console/apiruns.go", "Server.admitRun", "record-writer", "key:SetRecordRun", "b8b20b284e26f224bde005045e5c2611e4bfebd3079f1946fefe0a9578a504d1"},
		{"internal/console/appsettings.go", "Server.handleAppRateLimit", "record-writer", "key:UpdateRecord", "449077653aa80fdce164c51583fc58e1256bcaad1f70ae57beb876bcca6acf9f"},
		{"internal/provision/lifetime_report_cache.go", "reportRetirementConfirmed", "key-site", "key:RecordKey", "04d189602ef022896ef04e889d5d037745a07c0521d33825daca187a976bace8"},
		{"internal/console/lifetimes_create.go", "Server.allocPrevOwnerCleanLocked", "key-site", "key:ParseRecordKey", "60110104e36eb5dbc8cf5ff3d00cc4e9c44d547a921b32a56736ca3ce9886b8d"},
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked", "key-site", "key:RecordKey", "f2303a8ffba254baf1f66b3b8b08926318b558663ad6a243d869afab777948c4"},
		{"internal/console/apiassets.go", "Server.handleAPIAssetsStatus", "key-site", "lit:instances", "64918c78e55f125ea3d7b83049769f65c6532c23a47c4318a0cee3e7224eb00c"},
	}
	entries := gatedDeployWatch164WriteCensusInventory()
	for _, r := range removed {
		found := false
		for i, entry := range entries {
			if entry.File == r.file && entry.Unit == r.unit {
				entries = append(entries[:i], entries[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			panic("self-serve moves 1 removal of an unlisted unit " + r.file + ":" + r.unit)
		}
	}
	return append(entries, added...)
}
