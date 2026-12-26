# Census approval: snapshot-resume-2137

Ruling `census-ruling-snapshot-resume-2137`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `third_party/litestream/db.go` `DB.Pos` | body | unchanged (1) | #2137: answers the snapshot number a start resumed from while no local level 0 file is newer. The number comes from memory (DB.resumedFrom); no read added |
| `third_party/litestream/db.go` `DB.checkDatabaseBehindReplica` | body | unchanged (1) | #2137: lists the replica's level 0 and level 9 first (Replica.remoteHead) and compares the local position with the newest of both instead of level 0 alone. A local marker counts only up to the newest snapshot in that listing (DB.loadResumePoint). When the newest is a snapshot it notes its number in the local level 0 directory, which it has just emptied (DB.SetResumePoint), and fetches nothing. The level 0 path is unchanged; no read added |
| `third_party/litestream/db.go` `DB.verifyWithExecutor` | body | unchanged (2) | #2137: takes a full image, as with fullNextSync, when the position is the resumed snapshot; same files read; the number comes from memory |

Envelopes re-pinned: `third_party/litestream`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `third_party/litestream/db.go` `DB.Pos`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream litestream v0.5.14 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443)
- `third_party/litestream/db.go` `DB.checkDatabaseBehindReplica`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream litestream v0.5.14 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443);rev3=census-ruling-litestream-checkpoint-gap;basis=before replacing the local L0 files, forgets that everything was copied; no read changed
- `third_party/litestream/db.go` `DB.verifyWithExecutor`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-litestream-pin-1443;basis=vendored byte-for-byte from upstream litestream v0.5.14 (until now compiled into root from the module cache, outside the census); no read added or changed. Only acquireReadLock (BeginTx context) and ltx Compactor.Compact (header error returned) differ from upstream (#1443);rev3=census-ruling-replica-gap-l1-1786;basis=#1786: with fullNextSync set, reads the WAL header (the same file verify already reads) and answers a full image from the WAL header offset; no new kind of read;rev3=census-ruling-litestream-checkpoint-gap;basis=reads the WAL header first; a WAL with other salts than the last LTX file's is continued only when allCopied says nothing was lost with it, and otherwise gets a full image; the frame scan is gone; no new path

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `third_party/litestream/db.go:DB.SetResumePoint`: reads +file:OpenFile; written legacy, accepted-legacy, frozen
- new `third_party/litestream/db.go:DB.resumeMarker`: reads +file:ReadDir; written legacy, accepted-legacy, frozen

Seal: `bd1afb5562c3b2c32283b332538eda5490cf12ae328fb69e8344f8deee776fc8` → `91299deb3e8e9244e743a82e2a78b4c757b8b229796512a34eb07d2f77f26051`.

Overlay: `internal/provision/testdata/plan14-root-reads-snapshot-resume-2137.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
