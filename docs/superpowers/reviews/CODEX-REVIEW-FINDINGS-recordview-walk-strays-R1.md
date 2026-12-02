Reviewed `origin/main..HEAD` at `41d511059f5e1edea47e327ab09f0f68a9f0c18f`, round 1. No P1 findings. One P2; no P3 findings.

**P2 — Preserve the read failure in the snapshot when an app panics.**

At [recordview.go:615](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/recordview-walk-strays/internal/provision/recordview.go:615), recovery sets `e = nil`. The following condition therefore omits the app from `sn.apps`; only `RecordView.pending` remembers its failure.

Failure scenario: during the first rebuild, reading an existing app’s record panics. `Rebuild` returns nil and publishes an incomplete snapshot, but:

- `ListDirs` over that snapshot omits the app.
- `ListAllRecordsStrict` consequently returns a shortened record set without an error.
- `ListAllRecordsTolerant` can report `complete=true`.
- Direct cached record reads report absence through [recordview_store.go:214](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/recordview-walk-strays/internal/provision/recordview_store.go:214).

**Broken invariant:** an unsuccessful scope read must remain unknown, rather than become authoritative absence through the snapshot store. Existing tests explicitly require strict readers to fail and tolerant readers to report incompleteness after scope failures ([recordview_test.go:614](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/recordview-walk-strays/internal/provision/recordview_test.go:614)).

**Fix:** retain an app entry carrying the recovered error in both record listings and the cached manifest/tombstone reads. Keep the scope pending. Extend the panic test to assert strict-reader failure, tolerant-reader incompleteness, and read errors rather than `os.ErrNotExist`.

This is P2 because the current host and console entry points check `Complete` and fall back to the bucket; I found no production removal path bypassing those protections.

**Other correctness and panic checks**

The stray filtering closes the reported nil-listing dereference. Empty-account prefixes cannot represent known accounts, and both record parsers already reject empty app segments. I found no actionable record that the new filtering hides from a complete snapshot.

`forEach` releases its semaphore slot and completes its wait-group entry after recovery, then re-raises only after all workers finish. Its callers retain their normal-path behavior. `recoverLocked` forces the next refresh to rebuild; publication remains incomplete, and the successful rebuild replaces `applied` and `pending`. I found no additional worker goroutine launched by `RecordView` or `ChangeWatch` outside the covered helper.

Both [host viewStore](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/recordview-walk-strays/internal/host/changeindex.go:128) and [console recordWalkStore](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/recordview-walk-strays/internal/console/recordview.go:36) return the live store after refresh errors or incomplete snapshots.

**Security answer**

I found no current tenant-controlled path among the inspected doors that can create the malformed account/app prefixes responsible for this crash:

- Account/app validators reject empty segments and slashes ([names.go:10](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/recordview-walk-strays/launchctx/controlname/names.go:10)). Console creation validates app names; CLI API writes resolve an authorized existing app, and release shipping validates account and manifest names.
- Log/error/analytics key builders share `CheckApp`; their shippers refuse invalid keys before writing ([chunk.go:60](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/recordview-walk-strays/internal/applog/chunk.go:60)). Usage objects are written under `usage/`.
- Fleet writes pass [canonicalKey](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/recordview-walk-strays/internal/edge/storedoor.go:574), which rejects empty path segments before authorization. `aclWriteAppFamily` restricts writes to the authenticated account’s nonempty app segment and allowed telemetry families.

Privileged deployment-bucket writers can still create malformed objects. This branch handles the historical malformed prefix; it does not change write authorization. No current tenant-triggerable security finding was established.

**Census verdict: APPROVE** the `internal/provision` envelope at the reviewed commit. The changed functions introduce no new root read destination or authority and preserve the production completeness gates. The record-write census classification of `RecordView.walk` remains appropriate: it reads and writes nothing to storage. Apply the P2 fix and perform the required census check within this round, without reopening review.

Validation limits: targeted tests could not start because the read-only sandbox blocked Go’s build directory. Discussion #1652 was inaccessible because networking was blocked. The committed diff passes `git diff --check`. I wrote nothing; concurrent uncommitted edits appeared during review and are excluded from this verdict.

**READY AFTER FIXES**