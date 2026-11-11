# Member backups, slice 1: the backups door, section and CLI — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Owners, members and release automation can read, for one instance, the last change saved to its copy, how far back history reaches, and what isn't copied, through a console door, a section on the instance page and `carlos instances backups`.

**Plan rev 3** (2026-11-11): Astra plan round 2's one slice 1 finding applied (P2-17). **Plan rev 2**: Astra plan round 1 (`docs/superpowers/notes/reviews/member-backups/CODEX-FINDINGS-member-backups-plans.md`, NOT READY) fully applied; findings marked **(P-N)**.

**Architecture:** One intrinsic classifier, shared with `db pull`'s `resolveReplica`, decides what is known about an instance's copy. One door, `GET /api/cli/apps/{account}/{app}/instances/{host}/backups`, answers a fixed, contents-free schema built from one bounded listing (`dbdoor.PositionAndHistory`), memoised. The instance page calls the same function in-process; the CLI prints the door's answer.

**Tech Stack:** Go; `internal/console` (doors, templates, copy), `internal/dbdoor` (Litestream planning), the root CLI (`clireg`).

**Spec:** `docs/superpowers/specs/2026-11-11-member-backups-design.md` rev 4.1 (approved by Paul 2026-11-11): §1, §2, §8, refusals 6-8, §12. Read it first. Discussion #898.

## Global Constraints

- The door returns no database contents: no rows, schema, file bytes or sizes beyond what §1 lists.
- Admitted: any account member (person), and service credentials with `deploy` or `operate` (`svcrole.Allow(svcrole.Deploy, svcrole.Operate)`; admin is implied). `db query` and `db pull` gates are unchanged.
- No "backed up", "up to date", "current" or tick anywhere. Known gaps say "no copy" / "aren't copied"; unknowns say "not shown".
- Other-region instances: the door answers `not_shown`/`other_region`; the page still shows the `db pull` command; `db pull` forwarding is untouched.
- Planner bounds: 10-second deadline, at most 20,000 LTX files listed per host, concurrent misses share one load, results memoised 5 minutes per host.
- The instance page has no tab bar (`instancepage.go:245`, `templates/app_instance.html`), so spec §2's "Backups tab" is a `<section>` on the instance page; layout is the builder's (spec §13).
- Not announced as "backups" anywhere outside the section itself (no release-note headline, no docs page in this slice).
- Copy: only strings approved in Task 0, verbatim. No em dashes in copy.
- Local verification: changed packages only, with `-run`. CI runs the full suite.
- `internal/dbdoor` and the root CLI are in the root binary's census scope: Task 6 runs `make census-card` and proposes overlay `member-backups-1` for approval on #280.
- Commit subjects under 80 characters, body after a blank line, ending `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. One amadan task per plan task on the build branch.

## Review Focus

1. **A replica with nothing in it yet** (an instance created a minute ago): expect `not_shown`/`nothing_replicated`, never an error page. Test in Task 3.
2. **A sleeping instance whose snapshots were pruned while awake, then slept for weeks**: the history start must still equal the earliest `--at` the CLI would accept. Oracle test in Task 1.
3. **A service credential bound to a different app, or an app-less `deploy` token**: byte-identical 404 as other doors. Test in Task 3 (role table).
4. **A replica listing over the file cap or past the deadline**: `not_shown`/`too_large_to_plan`, and a second concurrent request does not start a second listing. Test in Task 2.
5. **A demo instance and a pooled instance**: demo says no copy, pooled says not shown, and neither reads the bucket. Test in Task 2.

---

### Task 0: Copy review

**Files:**
- Create: `docs/superpowers/plans/member-backups-slice1-copy.json` (approved record)
- Create: `approved_member_backups_copy_test.go` (repo root)

- [ ] **Step 1:** Extract these strings (spec §8, slice 1 subset) with IDs `MB1-C1`..: section heading "Backups"; "Last change saved: {time}."; "You can go back as far as {date}. A restore uses the newest saved point at or before the time you pick."; "We keep about 7 days of history. For anything older, use a copy of your own."; "Restore tests aren't shown here yet."; "Files this app keeps on disk aren't copied yet. Only the database is."; "Copies of files on disk aren't shown here yet." (born HA); "This instance doesn't sleep, and we don't keep a copy of its database yet."; "This instance is served from its own address, so we don't keep a copy of its database."; "{host} isn't an instance, so it has no database for us to copy."; "This is a demo instance. Its data isn't kept."; "Backups for pooled instances aren't shown here yet."; "Backups for instances on your own servers aren't shown here yet." (fleet); "Backups for instances in {region} aren't shown here yet."; "Nothing has been copied yet. Check back in a minute."; "This copy is too large to show here. You can still get a copy:"; "Get a copy on your own computer:"; the CLI's labels for the same lines.
- [ ] **Step 2:** Run the copy-review skill on them; apply Paul's edits verbatim into the JSON record.
- [ ] **Step 3:** Write `TestApprovedMemberBackupsCopy` calling `checkApprovedCopy(t, raw, ".", ids, fragments)` (`approved_copy_test.go:71`) against the record, pinning every ID. Run: `go test . -run TestApprovedMemberBackupsCopy` → FAIL until Tasks 4-5 land the strings; mark it `t.Skip` with a note until Task 5, then remove the skip there.
- [ ] **Step 4:** Commit.

### Task 1: `dbdoor.PositionAndHistory`, one listing, one boundary rule (P-1, P-5, P-7)

**Files:**
- Modify: `internal/dbdoor/plan_from.go`, `internal/dbdoor/restore.go:183-187,277-284`
- Test: `internal/dbdoor/plan_from_test.go`, `internal/dbdoor/restore_test.go`

**Interfaces:**
- Produces:
  - `func PositionAndHistory(ctx context.Context, rd ReplicaReader, maxFiles int) (RestorePlan, time.Time /*history from*/, bool /*history known*/, error)`: ONE pass over the levels (each level listed once), from which both the newest plan (as `PlanFrom(ctx, rd, time.Time{})` computes it) and the history start are derived. `CalcRestorePlan` takes its fifth argument, the logger, as `plan_from.go:119` does. Past `maxFiles` listed files it returns `ErrTooManyFiles` (new sentinel). `ErrNothingReplicated` passes through; absent listing times give `known=false`.
  - One unexported pair used by `PlanFrom`, `PositionAndHistory` AND the CLI restore (`restore.go:183-187` boundary, `:277-284` oldest-file selection): `isHistoryStart(f LTXFile) bool` (snapshot level or `MinTXID == 1`) and `historyBoundary(oldest time.Time) time.Time` (`Truncate(time.Second).Add(time.Second)`). Those three call sites stop computing it themselves.

- [ ] **Step 1: Failing tests.**
  - `TestPositionAndHistoryMatchesRestoreBoundary`: replicate with `dbdoortest.Replicate` across batches and a snapshot; the history start equals the `Oldest` of the `*BeforeHistoryError` the CLI's `restoreAt` returns for an `--at` an hour before the first batch; `PlanFrom(ctx, rd, from)` succeeds and `PlanFrom(ctx, rd, from.Add(-time.Second))` is before-history; the plan equals `PlanFrom(ctx, rd, time.Time{})`.
  - `TestPositionAndHistoryTxidOneFileBeforeSnapshot`.
  - `TestPositionAndHistoryEmpty` → `ErrNothingReplicated`.
  - `TestPositionAndHistoryListsEachLevelOnce`: a counting `ReplicaReader` sees exactly one listing per level.
  - `TestPositionAndHistoryFileCap`: exactly `maxFiles` files succeeds; `maxFiles+1` gives `ErrTooManyFiles`.
  - Existing `restore_test.go` boundary tests pass unchanged.
- [ ] **Step 2:** `go test ./internal/dbdoor -run 'PositionAndHistory|Restore|PlanFrom'` → FAIL (undefined).
- [ ] **Step 3:** Implement: a listing that caches each level's entries for the duration of one call, so `CalcRestorePlan` and the history scan read the same snapshot; the shared helpers above replace the three copies.
- [ ] **Step 4:** Tests PASS.
- [ ] **Step 5:** Commit.

### Task 2: The classifier and the bounded, memoised read

**Files:**
- Create: `internal/console/backups.go`
- Test: `internal/console/backups_test.go`

**Interfaces:**
- Consumes: `dbdoor.PositionAndHistory` (Task 1); `dbreads.ClassRefusal`; `registry.FleetPlacement`; `s.dbReplica`; `regionlabel.ForCode`.
- Modifies: `internal/console/apidb.go:54-71` (`resolveReplica`) and `:242` (`dbClassRefusal`) to call `replicaIntrinsic` (P-6), keeping their existing errors and messages byte for byte.
- Produces:
  - `type backupClass string` with `backupReplicated = "replicated"`, `backupNoCopy = "no_copy"`, `backupNotShown = "not_shown"`.
  - `func replicaIntrinsic(rec provision.Record) (backupClass, string /*reason*/)`: the intrinsic classes only, shared by the door, `resolveReplica` and `dbClassRefusal` (P-6).
  - `func classifyBackups(rec provision.Record, consoleRegion string) (backupClass, string /*reason*/)`: `replicaIntrinsic`, then region (separate, so `db pull` forwarding is untouched). Order: `ClassRefusal` (reasons `not_instance`, `own_address`, `no_sleep`, from exactly the record fields `ClassRefusal` reads: `Kind`, `Addr`/`Addrs`, `HibernateOrDefault`; `Unit` alone is not a refusal, as in `db pull`), then `rec.Demo != nil` (`no_copy`, `demo`), then `Pool` (`not_shown`, `pooled`), then `FleetPlacement` (`not_shown`, `fleet`), then region (`not_shown`, `other_region`). Otherwise `replicated`, `""`.
  - `type backupsView struct { Class backupClass; Reason, Region string; CopiedTo *backupsPosition; HistoryFrom *time.Time; HABorn bool }` and `type backupsPosition struct { Transaction uint64; WrittenAt time.Time }`, JSON tags as spec §1 (`class`, `reason`, `region`, `copied_to{transaction, written_at}`, `history_from`, plus `files: "not_copied"|"not_shown"`).
  - `func (s *Server) backupsFor(ctx context.Context, rec provision.Record) backupsView`, memoised per host for 5 minutes with an in-flight map (copy `analyticsMemo`, `analyticsview.go:290-395`), 10-second deadline, one `PositionAndHistory(ctx, rd, 20000)` call per miss (P-7). `ErrNothingReplicated` → `not_shown`/`nothing_replicated`; `ErrTooManyFiles` or deadline → `not_shown`/`too_large_to_plan`; any other error → `not_shown`/`unavailable` (logged).

- [ ] **Step 1: Failing tests.**
  - `TestClassifyBackupsTable`: one row per reason above, plus a Unit-only record (expects `replicated`, matching `db pull`) and a fleet record in the console's region.
  - `TestClassifyBackupsAgreesWithResolveDBSource`: for every table row, `classifyBackups` says `replicated` exactly when `s.resolveDBSource` returns no error (the oracle that keeps the door and `db pull` in agreement, spec §1 R2-2: only intrinsic classes must agree; `other_region` rows assert `resolveDBSource` returns `ErrResidency`).
  - `TestBackupsForReadsPositionAndHistory`: `dbFixture` + `fx.replicate`; `CopiedTo` and `HistoryFrom` equal Task 1's results.
  - `TestResolveReplicaUsesIntrinsic`: `resolveReplica` and `dbClassRefusal` return the same errors and messages as before for every table row (golden values captured before the refactor).
  - `TestBackupsForNotShownNeverReadsBucket`: demo, pooled, fleet and other-region rows: the stubbed `dbReplica` is never called.
  - `TestBackupsForBounds`: a reader listing 20,000 files succeeds and 20,001 gives `too_large_to_plan`; a reader that blocks gives it after the deadline (inject the deadline); two concurrent calls on one host call `dbReplica` once; a second call within 5 minutes reads nothing.
  - `TestBackupsForNothingReplicated`.
- [ ] **Step 2:** Run `go test ./internal/console -run 'TestClassifyBackups|TestBackupsFor'` → FAIL.
- [ ] **Step 3:** Implement as the Interfaces block says. `HABorn` is `rec.HA`; `files` is `not_shown` when `HABorn`, else `not_copied`.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit.

### Task 3: The door

**Files:**
- Modify: `internal/console/routedecls.go` (one `routeDecl`)
- Create: `internal/console/apibackups.go`
- Modify: `internal/console/linkedpolicy.go`, `internal/console/testdata/claim-routes.txt`, `internal/console/claim_invariant_fixtures_test.go`, `internal/console/deploydoors_test.go`, `internal/console/teamdoors_test.go` (as their tests demand)
- Test: `internal/console/apibackups_test.go`

**Interfaces:**
- Consumes: `backupsFor`, `classifyBackups` (Task 2).
- Produces: `{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}/backups", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Deploy, svcrole.Operate), Handler: (*Server).handleAPIInstanceBackups}`; JSON body = `backupsView`.

- [ ] **Step 1: Failing tests.**
  - `TestAPIInstanceBackupsKeySets` (P2-17): decode into `map[string]any` and compare the exact key set per class. `replicated`: `class`, `copied_to`, `files`, plus `history_from` only when known. `no_copy`: `class`, `reason`, `files`. `not_shown`: `class`, `reason`, `files`, plus `region` only for `other_region`. No other keys ever; `copied_to` has exactly `transaction` and `written_at`. Use a member token.
  - `TestAPIInstanceBackupsRoles` (P-2): deploy, operate, admin → 200; every other role → the `kindCLI` middleware's 403 (`authcli.go:524-544`), asserted as that middleware writes it; an admitted-role token bound to another app, an app-less token where the gate requires an app, and another account's member → the byte-identical 404 the instance gate gives.
  - `TestAPIInstanceBackupsBadHostAndMissing`: bad shape and unknown host → the instance gate's standard 400/404.
  - `TestAPIInstanceBackupsOtherRegion`: `not_shown`/`other_region` with the region label; and `db pull`'s forward for the same host still admits (call the existing forward door and assert it is not refused).
- [ ] **Step 2:** `go test ./internal/console -run TestAPIInstanceBackups` → FAIL.
- [ ] **Step 3:** Handler: `s.instanceGate` → `principalFrom` → `provision.ValidHostShape` → `s.readRecord(ctx, acct.Sqid, app, host)` → `s.backupsFor` → JSON. No audit row (metadata, as other GET doors). Add the door to every route table the census tests name.
- [ ] **Step 4:** Run `go test ./internal/console -run 'TestAPIInstanceBackups|TestLinkedPolicyCoversEveryAppRoute|TestClaimConsoleRouteCensus|TestDeployReachesExactlyItsDoors|TestEveryCLIDoorNamesItsRoles|TestTeam'` → PASS.
- [ ] **Step 5:** Commit.

### Task 4: The section on the instance page

**Files:**
- Modify: `internal/console/instancepage.go` (`instanceDetail` gains `Backups *backupsView`; filled in `handleAppInstance`)
- Modify: `internal/console/templates/app_instance.html` (a `<section class="backups">` after `updates`)
- Modify: `internal/console/instancecopy.go` (Task 0's strings)
- Test: `internal/console/instancepage_test.go`

**Interfaces:**
- Consumes: `backupsFor`, `classifyBackups`.

- [ ] **Step 1: Failing tests** (browser fixture `newConsoleFixture` + `signInAs`):
  - `TestInstancePageBackupsReplicated`: shows "Last change saved", the history line, the 7-day line, "Restore tests aren't shown here yet.", the files line, and the `carlos db pull --app {app} --instance {host}` command plus an `--at` example whose time is inside the history.
  - `TestInstancePageBackupsKnownGaps`: no-sleep, own-address and demo show their "no copy" lines and no command.
  - `TestInstancePageBackupsOtherRegion`: the other-region line and still the command.
  - `TestInstancePageBackupsNoForbiddenWords`: across every class, the rendered section contains none of "backed up", "up to date", "current", "✓".
- [ ] **Step 2:** Run → FAIL.
- [ ] **Step 3:** Implement. Times in the viewer's zone as the page already formats them. Use existing styleguide classes only (`docs/console-styleguide.md`); no left-border accents.
- [ ] **Step 4:** PASS, plus `go test ./internal/console -run TestConsoleStyleguideClassesExist`.
- [ ] **Step 5:** Commit.

### Task 5: `carlos instances backups`

**Files:**
- Create: `instances_backups.go`, `instances_backups_test.go` (repo root)
- Modify: `cli.go` (`instancesCommand()` gains `raw("backups", cust, runInstancesBackups)`), `parity/parity.tsv` (a new `instances backups` row, added by hand first, P-3), then `parity/cli.tsv` via `make parity-doc`; `docs/site/cli.md` (one entry)
- Modify: `approved_member_backups_copy_test.go` (remove the Task 0 skip)

**Interfaces:**
- Produces: `func runInstancesBackups(args []string)` (the `raw` leaf, `commands.go:37`; exits as `runGeo` does) wrapping the testable `func instancesBackups(ctx context.Context, args []string, stdout, stderr io.Writer) int` (P-1), and `func printBackups(w io.Writer, app, host string, v backupsJSON)`.

- [ ] **Step 1: Failing tests:** `TestInstancesBackupsPrintsLines` (each class into a `bytes.Buffer`, the approved labels); `TestInstancesBackupsJSON` (`--json` writes the body verbatim plus newline); `TestInstancesBackupsRequestPath` (the fake console asserts the exact path `/api/cli/apps/{acct}/{app}/instances/{host}/backups`, P-4); `TestInstancesBackupsPicksOnlyInstance` (no `--instance`, one instance → uses it; several → refuses naming them, via `resolveDBInstance`); a fake console with `httptest.NewServer` + `newTestSession`.
- [ ] **Step 2:** `go test . -run 'TestInstancesBackups|TestApprovedMemberBackupsCopy'` → FAIL.
- [ ] **Step 3:** Implement following `runGeo` (`geo_cmd.go:35`): `requireAPISession`, `resolvedAccount`, `resolvedApp`, `sess.getJSON(ctx, apiPath(acct, app, "/instances/"+host+"/backups"))` (leading slash: `apiPath` concatenates, `apimode.go:468`), `apiErrorFromBody`.
- [ ] **Step 4:** `make parity-doc`; `go test . ./internal/parity -run 'TestInstancesBackups|TestApprovedMemberBackupsCopy|TestCLIProjection|TestParityCLIPaths'` → PASS.
- [ ] **Step 5:** Commit.

### Task 6: Census and branch close

- [ ] **Step 1 (P-8):** `make census-card`; write `docs/superpowers/notes/census-claims-member-backups-1.txt` with one claim per changed root-binary unit (the `dbdoor` boundary and listing changes, the CLI command) as AGENTS.md:303-399 describes; `make census-propose NAME=member-backups-1 CLAIMS=docs/superpowers/notes/census-claims-member-backups-1.txt`; post the proposal on #280; wait for the other-family reviewer's approval. Commit the overlay, the chain line and the proposal.
- [ ] **Step 2:** Changed packages only: `go test ./internal/dbdoor ./internal/console ./internal/parity . -run 'PositionAndHistory|Restore|PlanFrom|ResolveReplica|ParityCLIPaths|Backups|ClassifyBackups|InstancePageBackups|InstancesBackups|ApprovedMemberBackups|LinkedPolicy|ClaimConsoleRoute|DeployReaches|EveryCLIDoor|CLIProjection|Plan14'`. Push; `amadan ci status -branch <name>` green.
- [ ] **Step 3:** Whole-branch Astra review (three rounds at most). Then release, roll dev first, and the dev check (spec §12: the section on a dev instance matches `carlos db pull`'s position line). Reply on #898 and #893 (close #893 as absorbed).
