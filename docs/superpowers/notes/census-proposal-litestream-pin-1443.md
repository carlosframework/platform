# Census approval: litestream-pin-1443

Ruling `census-ruling-litestream-pin-1443`. The independent reviewer approves or rejects every change below, 68 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `.`, `internal/lease`, `third_party/litestream`, `third_party/litestream/file`, `third_party/litestream/internal`, `third_party/litestream/s3`, `third_party/ltx`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `third_party/litestream/db.go:DB.EnforceL0RetentionByTime`: reads +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.EnsureExists`: reads +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.MaxLTX`: reads +file:ReadDir; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.Open`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.Pos`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.SnapshotReader`: reads +file:Open, +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.checkDatabaseBehindReplica`: reads +file:Create; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.checkpointIfNeeded`: reads +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.detectFullCheckpoint`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.ensureWALExists`: reads +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.execCheckpoint`: reads +file:QueryRowContext; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.init`: reads +file:Open ×2, +file:QueryRowContext ×2, +file:Stat ×2; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.openLocalLTXFile`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.sync`: reads +file:Open, +file:OpenFile, +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.syncLocked`: reads +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.verifyWithExecutor`: reads +file:Open, +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.walFileSize`: reads +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.writeLTXFromDB`: reads +file:ReadAt ×2; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.writeLTXFromWAL`: reads +file:ReadAt; written legacy, accepted-legacy, frozen
- new `third_party/litestream/file/replica_client.go:ReplicaClient.GenerationsV3`: reads +file:ReadDir; written legacy, accepted-legacy, frozen
- new `third_party/litestream/file/replica_client.go:ReplicaClient.LTXFiles`: reads +file:Open, +file:Readdir; written legacy, accepted-legacy, frozen
- new `third_party/litestream/file/replica_client.go:ReplicaClient.OpenLTXFile`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/file/replica_client.go:ReplicaClient.OpenSnapshotV3`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/file/replica_client.go:ReplicaClient.OpenWALSegmentV3`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/file/replica_client.go:ReplicaClient.SnapshotsV3`: reads +file:ReadDir; written legacy, accepted-legacy, frozen
- new `third_party/litestream/file/replica_client.go:ReplicaClient.WALSegmentsV3`: reads +file:ReadDir; written legacy, accepted-legacy, frozen
- new `third_party/litestream/file/replica_client.go:ReplicaClient.WriteLTXFile`: reads +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/go.mod:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `third_party/litestream/go.sum:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `third_party/litestream/internal/internal.go:CreateFile`: reads +file:OpenFile; written legacy, accepted-legacy, frozen
- new `third_party/litestream/internal/internal.go:MkdirAll`: reads +file:Lstat, +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/internal/internal.go:ReadCloser.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- new `third_party/litestream/internal/internal.go:ReadCounter.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- new `third_party/litestream/internal/limit_read_closer.go:LimitedReadCloser.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- new `third_party/litestream/internal/resumable_reader.go:ResumableReader.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- new `third_party/litestream/litestream.go:readWALFileAt`: reads +file:Open, +file:ReadAt; written legacy, accepted-legacy, frozen
- new `third_party/litestream/litestream.go:readWALHeader`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/litestream.go:removeTmpFiles`: reads +file:Walk; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:ReadTXIDFile`: reads +file:ReadFile; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:Replica.Restore`: reads +file:Create, +file:Stat ×2; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:Replica.RestoreV3`: reads +file:Stat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:Replica.applyLTXFile`: reads +file:Read; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:Replica.applyWALSegmentsV3`: reads +file:OpenFile; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:Replica.downloadSnapshotV3`: reads +file:Create; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:Replica.follow`: reads +file:OpenFile, +file:ReadAt; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:Replica.uploadLTXFile`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:WriteTXIDFile`: reads +file:Create, +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:checkIntegrity`: reads +file:Open, +file:QueryRowContext; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica.go:checkpointV3`: reads +file:Exec, +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica_client.go:FetchPage`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica_client.go:fetchPageIndexData`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `third_party/litestream/replica_url.go:ParseReplicaURLWithQuery`: reads +file:Query; written legacy, accepted-legacy, frozen
- new `third_party/litestream/server.go:Server.Start`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `third_party/litestream/server.go:Server.handleSyncStatus`: reads +file:Query; written legacy, accepted-legacy, frozen
- new `third_party/litestream/server.go:Server.handleTXID`: reads +file:Query; written legacy, accepted-legacy, frozen
- new `third_party/litestream/store.go:Store.EnableDB`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/store.go:Store.Open`: reads +file:Open ×2; written legacy, accepted-legacy, frozen
- new `third_party/litestream/store.go:Store.RegisterDB`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/litestream/wal_reader.go:WALReader.FrameSaltsUntil`: reads +file:ReadAt; written legacy, accepted-legacy, frozen
- new `third_party/litestream/wal_reader.go:WALReader.readFrame`: reads +file:ReadAt ×2; written legacy, accepted-legacy, frozen
- new `third_party/litestream/wal_reader.go:WALReader.readHeader`: reads +file:ReadAt; written legacy, accepted-legacy, frozen
- new `third_party/ltx/checksum.go:checksumPagesSerial`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `third_party/ltx/decoder.go:DecodePageData`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `third_party/ltx/decoder.go:DecodePageIndex`: reads +file:Read; written legacy, accepted-legacy, frozen
- new `third_party/ltx/decoder.go:Decoder.Close`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `third_party/ltx/file_spec.go:FileSpec.ReadFrom`: reads +file:ReadFrom; written legacy, accepted-legacy, frozen
- new `third_party/ltx/go.mod:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `third_party/ltx/go.sum:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `4d4fdb77961d811bcfeae751b17089f0104d2333923a15b4c1ab5cc05d58d89f` → `022a082b517b59ada965bbd7673e941be7c8bb4ae7547a5632f6be0570c97551`.

Overlay: `internal/provision/testdata/plan14-root-reads-litestream-pin-1443.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
