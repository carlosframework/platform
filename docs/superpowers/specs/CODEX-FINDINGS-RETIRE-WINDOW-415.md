Reviewed `origin/main...3a23d0947e5793a9167cad5fb73f133466ee385a`, round 1.

The six record-write census entries are **approved**. Their fingerprints match the source; no class changes or new storage writes were introduced.

| Unit | Verdict and evidence |
|---|---|
| `allocCleanLocked` | **Approve — key-site.** Both deletes retain their keys and ETags. Previous-owner evidence uses `plan.ownerAccount/ownerApp`. [lifetimes_create.go:324](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/console/lifetimes_create.go:324) |
| `allocPrevOwnerCleanLocked` | **Approve — key-site.** Account/app come from parsing `PrevOwnerKey`; deletion retains that key and `prev.ETag`. [lifetimes_create.go:353](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/console/lifetimes_create.go:353) |
| `deleteUnderRetiredSlot` | **Approve — key-site.** Same retirement-owned key, slot checks and observed ETag. [lifetimes_create.go:533](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/console/lifetimes_create.go:533) |
| `migrationStepsLocked` | **Approve — key-site.** Corrupt-body deletion retains the migration’s key and `obs.ETag`; quarantine ordering is unchanged. [lifetimes_migrate.go:224](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/console/lifetimes_migrate.go:224) |
| `retireStaleLocked` | **Approve — key-site.** Same account/app-derived key and conditional delete. [lifetimes_retire.go:202](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/console/lifetimes_retire.go:202) |
| `retirementStepsLocked` | **Approve — record-writer.** Adds an in-memory note before dispatch; the existing tombstone `WriteRecord` and conditional removal remain unchanged. [lifetimes_retire.go:233](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/console/lifetimes_retire.go:233), [lifetimes_retire.go:314](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/console/lifetimes_retire.go:314) |

Detach and normal/cleanup recovery reach the noted retirement dispatcher. Orphan recovery, allocation recovery and migration cleanup reach the noted delete helper. Every helper call passes the deleted key’s own account/app. Existing instance, sidecar, seed-finish, owner-purge and early-expiry-purge paths already note deletion. Claims are treated as shelved and inert, as the brief specifies.

Adding `domain-detach` only introduces another refusal condition; it removes no existing check. The witness’s mutex and `done` flag prevent background deletes from calling `t.Errorf` after cleanup.

**P1: none found.**

**P2 — Coverage: the lifetimes-off hourly trash sweep still deletes records without noting them.**  
At [lifetimes_purge.go:231](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/console/lifetimes_purge.go:231), `sweepTrashedApp` calls `release.PurgeAppIfTrashedAt` directly. Unlike `purgeOne`, this path has no preceding note. The release sweep deletes every app key, including instance and sidecar records, at [trash.go:376](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/release/trash.go:376).

An expired app swept with lifetimes off therefore loses records without updating deletion evidence or invalidating cached ownership facts. This is an existing omission left unresolved by the promised complete coverage. Add `noteRecordDeletion(a.Account, a.App, time.Now())` before the purge dispatch and cover the lifetimes-off hourly sweep.

Fault family: every console record deletion must record evidence for its owning app before storage changes.

**P2 — Witness: helper deletes bypass verification entirely.**  
[deletion_evidence_test.go:100](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/console/deletion_evidence_test.go:100) identifies `deleteRecordIfMatch` as `helper`; [deletion_evidence_test.go:43](/home/paulca/.cache/tmp/claude-1001/fu/retire-window-all-deletes-415/internal/console/deletion_evidence_test.go:43) then returns before checking evidence.

Consequently, removing the helper’s note—or passing the wrong account/app during previous-owner cleanup—would escape this witness. The restart accommodation exempts these deletes even on the original server. Associate observations with the server performing the delete, including restarted servers, and remove the exemption. Verify that missing-note and wrong-owner mutations fail.

Fault family: the deletion witness must independently check evidence at the storage boundary.

**P3: none found.**

By code tracing, the two new tests exercise the intended regression: the first clears audit evidence, while the second uses a fresh server and disables its startup hold. Main lacks the respective memory and audit evidence. Execution remains unverified: the targeted test command failed before compilation because the sandbox cannot create Go’s work directory. No full suites ran; the root-read census pass was not independently reproduced. `git diff --check` passed. No files changed.

READY AFTER FIXES