# Review brief: branch import-config-env (#2040), round 3 of 3 (the last)

Repo carlos/platform, branch `import-config-env`.
Under review: the diff `origin/main..HEAD` (base `2bd2f3996`).
Authorities: AGENTS.md (The census; Stopping rules), docs/site/cli.md "carlos instances import".

You are an independent reviewer, and also the census reviewer for this branch. Read the diff, then the code it names, and check every claim against that code.

## Context

Tito is converting ~89 legacy address-backed routes (`titogo@` systemd units) with `carlos instances import --replaces`. Every one of them has `/data/<host>.config.env`, written by config sync for opted-in address-backed routes (`internal/appconfig/syncexec.go`, `execAddrCandidate`). With the hostname history active every import sets CheckStorage, and `layout.ImportPathsClear` refuses any depth-1 `<host>.*` entry, so no such route can be imported.

## Round history

Round 1 was NOT READY (three P1s, one P2): reaping the flat config broke rollback; the nested rendered config blocked a retry after abort; settlement keyed by host let a swapped route wake without config. Round 1's fixes: no reap; a cleanup hook removing the nested rendered config; settlement keyed by host AND path.

Round 2 was NOT READY (three P1s, two P2s, one P3), all in one fault family (two writers, config sync and the rollback, on one directory with no shared lock):

1. *P1: an in-flight config pass undoes the cleanup.* A pass that listed the import's nested row could render into the directory after the cleanup emptied it.
2. *P1: wrong temp pattern, recursive delete.* The purge named `<host>.config.env.tmp`, but the nested writer's temps are `.<host>.config.env.tmp-<16 hex>`, and `PurgeProven` removes recursively.
3. *P1: settlement path from a separate List; cleanup never forgot settlement.* `syncExecLocked` read the paths with its own `reg.List()`, which could disagree with the rows the pass delivered by, and nothing forgot a host's settled delivery when its directory was emptied.
4. *P2: cleanup predicate ignored `j.Original`.*
5. *P2: a route named `<host>.config` collides with the `<host>.config.env` the storage check lets through.*
6. *P3: a comment.*

Per the platform stopping rules (two rounds, one fault family), Paul chose the "one place for the invariant" fix (2026-12-19), and this round is the last.

## What changed in round 3

1. **One critical section** (P1-1, P2-4). The rendered-config removal is out of `cleanUpImport` (`internal/provision/seedrollback.go`, back to `origin/main`'s body). In `rollBackRoute` steps 3 and 4 run as one function, `restore`: retire the key, remove local data, `RemoveRenderedConfig`, `RestoreImportRoute`. It runs inside the new `SeedHooks.WithConfigSync` (`seedreconcile.go`), still under the fence, while the row is still the closed import row. The changed-under-the-fence check comes first as one condition. Any failure inside it returns with the fence and journal kept, and the next pass runs the whole section again. The host wires `WithConfigSync` to `rollbackWithConfigSync` (`internal/host/seedwiring.go`): it holds `configSyncMu`, the lock every config pass takes (`serializeWithConfigSync`), then `configSettled.forget(host)`. No pass is in flight across the removal and the restore, and the next one lists the original row.
2. **The purge** (P1-2). `ExecBackend.PurgeNestedRenderedConfig` (`internal/activator/seedplace.go`) opens the instance directory with `instancefs.OpenDirBeneath`, lists it, and unlinks only `<host>.config.env` and names matching `.<host>.config.env.tmp-` followed by exactly 16 lowercase hex digits (`renderedConfigNames`). It uses `instancefs.RemoveBeneath`, which is never recursive, so a directory errors. Then it lists again and proves none is left. Test: `internal/activator/seed_rendered_config_test.go` (the real WriteAtomic temp, lookalikes kept, a link unlinked with its target kept, a directory refused with its contents kept).
3. **Settlement from the pass itself** (P1-3). `SyncExecWithCallbacks` (`internal/appconfig/syncexec.go`) records `ConfigEnvPath(dataDir, rt)` for each in-scope host from the row it delivers by. A new option, `WithHostPathOutcome(host, path, done)`, reports it with the done flag. `syncExecLocked` (`internal/host/configbeforewake.go`) records exactly that (no `reg.List`). `settledHosts.forget(host)` deletes the host's delivery and its asked window. Tests: `syncexec_makedir_test.go` (path outcome), `TestRollbackWaitsForAConfigPassAndForgetsTheHost`, `TestConfigSettledIsAtThePathItWasDeliveredTo`.
4. **The collision** (P2-5). `swapImport` (`internal/provision/seedswap.go`): once the storage check is clear, a route named `<host>.config` refuses the import. Test: the `collides` case of `TestImportSwapRequiresStorageEvidence`.
5. **Rollback test**: `TestRollbackRemovesTheRenderedConfigUnderConfigSync` (`seedrollback_test.go`) proves the removal runs inside `WithConfigSync`, after the local data goes and before the original route is back. It also proves a failed removal keeps the fence, the import row and the journal, and that the cleanup never asks.

## What to check

1. Each round-2 finding: is it actually closed? Point at what you read.
2. The critical section: can any config pass (the loop, a host-writes pass, the wake path `deliverConfigBeforeWake`) render into the import's nested directory after `RemoveRenderedConfig` runs? Can the section deadlock (is `configSyncMu` ever held by a caller of the rollback, i.e. is Reconcile ever run under it)? Is a partial failure always retried whole?
3. Settlement: can a host be reported settled for a path it was not delivered to, or stay unsettled forever?
4. The purge: can it remove anything but config sync's own file and the nested writer's temps for this host?
5. Census: for each changed unit and envelope on the card (`docs/superpowers/notes/census-proposal-import-config-env.md`), a verdict, citing the lines read. The record-write re-pins are in `internal/provision/import_config_env_census_test.go`.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks. Then the census verdict per unit and envelope. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
