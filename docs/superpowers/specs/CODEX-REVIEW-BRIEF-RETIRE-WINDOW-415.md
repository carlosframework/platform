# Review brief: branch retire-window-all-deletes-415, round 1 of 3

Repo carlos/platform, branch `retire-window-all-deletes-415`, commit named
in the prompt (the tip that adds this brief).
Under review: the diff `origin/main...HEAD` (console-only: internal/console).
Authorities: discussion #415 (the gap), the canary-retire guard as merged on
main (`retireUnsettled`, `recentRecordDeletion`, `noteRecordDeletion` in
`internal/console/remoteinstances.go`; `channelHosts` and
`handleRetireCanary` in `internal/console/server.go`), and the lifetime
retirement protocol as merged (`internal/console/lifetimes_retire.go`,
`lifetimes_create.go`, `lifetimes_recovery.go`, `lifetimes_migrate.go`).
Do not review against unmerged branches; if this work needs one, say so as
a P1 and stop. A sibling branch, `retire-app-lock-407`, is NOT an authority
here.

You are an independent reviewer. Read the diff, then the code it names,
and check every claim against that code.

## Fixed: do not re-argue

- Paul accepted the canary-retire guard's shape and its 15-minute window
  (`channelSettle`) on 2026-10-25 (#280, #407). The guard refuses while any
  record of the app changed or was deleted within the window. Report only
  mechanisms that fail to honour it.
- The deletion evidence is in-process memory (`deletions`) plus the audit
  log for another console process. "One console per deployment bucket" is
  the deployment assumption (`applocks.go`). Do not ask for a persisted
  deletion ledger.
- Over-refusing a retire (holding one that had nothing to wait for) is
  acceptable; letting one through early is not.

## What to check

1. **Coverage.** Every console path that deletes an instance or sidecar
   record, or turns one into a tombstone, now notes the deletion for the
   record's own account and app before the bucket sees it. Name any path
   that still does not, with file:line: detach (`detachRetireLocked`),
   recovery (`lifetimeRecoveryIteration` and its `recover*Locked`), the
   allocation's previous-owner cleanup (`allocCleanLocked`,
   `allocPrevOwnerCleanLocked`), `deleteUnderRetiredSlot`, `retireStaleLocked`,
   the migration's corrupt-body delete, and anything outside the lifetime
   files (claims are shelved and inert; say so if you rely on that).
2. **The right app.** `deleteRecordIfMatch` notes `(acct, app)` as passed.
   Check every call passes the key's own account and app, in particular
   the previous owner's (`plan.ownerAccount/ownerApp`, and the parsed
   `PrevOwnerKey`).
3. **The audit half.** `recentRecordDeletion` now also treats a
   `domain-detach` audit row inside the window as a deletion. Confirm that
   only adds refusals and cannot let a retire through.
4. **The witness** (`internal/console/deletion_evidence_test.go`, installed
   by `newConsoleFixtureWith`): does it really fail a test whose console
   code deletes a record key without a fresh note? Can its caller
   classification (`deletingCaller`, `isStoreMethod`) skip a console-made
   delete, so that a missing note would go unseen? Is it safe with
   background goroutines that outlive a test?
5. **The record-write census (9B8).** `internal/provision/retire_window_415_census_test.go`
   re-pins six console units with the classes they had. You decide it (AGENTS.md,
   "The census", and #280 2026-10-26: the reviewer decides every class).
   Give a verdict per unit, approve or reject, citing the lines: same key,
   same ETag-conditional delete, no new write, class unchanged. The
   root-read census does not apply: `internal/console` is outside its
   scope since C2 (7c9e9d6a), and `TestPlan14RootReadCensus` passes.
6. **The new tests** (`TestRetireWaitsAfterLifetimeDetach` and
   `...OnAnotherConsole`): do they fail on main's code for the stated
   reason, and pass on this branch for the right one?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
