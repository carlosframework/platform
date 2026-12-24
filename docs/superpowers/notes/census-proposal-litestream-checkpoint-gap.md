# Census approval: litestream-checkpoint-gap

Ruling `census-ruling-litestream-checkpoint-gap`. The independent reviewer approves or rejects every change below, 3 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `third_party/litestream/db.go` `DB.checkDatabaseBehindReplica` | body | unchanged (1) | before replacing the local L0 files, forgets that everything was copied; no read changed |
| `third_party/litestream/db.go` `DB.sync` | body | unchanged (3) | publishes nothing, and calls nothing copied, unless the WAL's salts are still those verify saw, after the read and again before the rename; same WAL file |
| `third_party/litestream/db.go` `DB.verifyWithExecutor` | body | unchanged (2) | reads the WAL header first; a WAL with other salts than the last LTX file's is continued only when allCopied says nothing was lost with it, and otherwise gets a full image; the frame scan is gone; no new path |
| `third_party/litestream/db.go` `DB.execCheckpoint` | sites | +file:QueryRowContext | runs the checkpoint pragma only, on the pool or a connection it is given, and reports what was left to backfill; its callers hold the read lock now |
| `third_party/litestream/db.go` `DB.init` | sites | +file:QueryRowContext | keeps the connection that has PERSIST_WAL out of the pool and has it read _litestream_seq once, so that it closes last; same database; a failed open cleans up from the first connection on |

Envelopes re-pinned: `third_party/litestream`.

Removed units: the scan finds neither the declaration nor any of its sites.

| unit | recorded disposition | basis | what changed |
|---|---|---|---|
| `third_party/litestream/db.go` `DB.detectFullCheckpoint` | legacy, task accepted-legacy | accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream litestream v0.5.14 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443) | deleted |

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

A removed unit's recorded disposition and basis are in its table above. For a removed unit or a retired envelope, confirm from the diff that the code is deleted and not moved: a read that moved shows on this card as a change to the unit that took it, and a unit moved whole shows as a new unit, a decision. Reject if a check, refusal or validation that root relies on goes with the deleted code and its callers' changes on this card do not account for that.

Recorded dispositions, which each change must still satisfy:

- `third_party/litestream/db.go` `DB.checkDatabaseBehindReplica`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream litestream v0.5.14 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443)
- `third_party/litestream/db.go` `DB.sync`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream litestream v0.5.14 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443);rev3=census-ruling-replica-gap-l1-1786;basis=#1786: clears the one-shot fullNextSync flag once a snapshotting sync has renamed its L0; for a snapshotting sync that read WAL frames, re-reads the WAL header (the same file) and refuses the image if the salts changed; calls the tests-only FullImageReadHook; no new kind of read
- `third_party/litestream/db.go` `DB.verifyWithExecutor`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream litestream v0.5.14 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443);rev3=census-ruling-replica-gap-l1-1786;basis=#1786: with fullNextSync set, reads the WAL header (the same file verify already reads) and answers a full image from the WAL header offset; no new kind of read
- `third_party/litestream/db.go` `DB.execCheckpoint`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream litestream v0.5.14 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443)
- `third_party/litestream/db.go` `DB.init`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream litestream v0.5.14 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443)

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `third_party/litestream/wal_reader.go:WALReader.readAt`: reads +file:ReadAt; written legacy, accepted-legacy, frozen
- quiet `third_party/litestream/wal_reader.go:WALReader.readFrame`: reads nothing now; retired while it reads nothing (or its row keeps no sites)
- quiet `third_party/litestream/wal_reader.go:WALReader.readHeader`: reads nothing now; retired while it reads nothing (or its row keeps no sites)

Seal: `dd168eb9e1561c1a8b02e33940a493a80d2e53a97d3035d89e844a73c28e2756` → `5da2dfedaa577b013ddc6ef84e97ef8ca07a4ddfea8fdfc5f489cf63f7a9e8be`.

Overlay: `internal/provision/testdata/plan14-root-reads-litestream-checkpoint-gap.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
