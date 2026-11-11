Round 1 review of `725d1c6bde8b7b2f44658a9fbc2c781171823942`. Static review only; no files changed or tests run.

1. **P1 — Slice 1, Tasks 1 and 5: the stated function calls do not compile.**  
   [Task 5](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:139) registers `runInstancesBackups` with `raw`, but its proposed signature takes writers and returns an integer. `raw` accepts only `func([]string)` (`commands.go:37`). Task 1 also specifies a four-argument `CalcRestorePlan` call; the installed dependency requires five, including a logger, as used in `internal/dbdoor/plan_from.go:119`.  
   **Fix:** specify a CLI adapter around the testable runner and supply the logger argument.

2. **P1 — Slice 1, Task 3: the authorization test contradicts the middleware.**  
   [Line 106](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:106) expects every disallowed role to receive identical 404 bytes. The proposed `kindCLI` registration instead rejects disallowed roles before the handler with 403 and a role-dependent body (`internal/console/authcli.go:524–544`). The cited DB test explicitly expects 403 (`internal/console/apidb_test.go:354–378`).  
   **Fix:** distinguish role refusals from scope refusals: test the existing 403 behavior for disallowed roles, and byte-identical 404s for admitted roles targeting another app/account.

3. **P1 — Slice 1, Tasks 3 and 5: the required parity entry is missing.**  
   [Task 5’s file list](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:137) includes generated `parity/cli.tsv`, but no edit to `parity/parity.tsv`. Regeneration cannot invent that row; `TestParityCLIPaths` requires every command to belong to one (`internal/parity/repo_test.go:62–70`).  
   **Fix:** add the `instances backups` row before regeneration and run the parity checks. Also add the command to `docs/site/cli.md`, as repository instructions require; this does not require a separate backups documentation page.

4. **P2 — Slice 1, Task 5: the API path is malformed.**  
   [Line 147](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:147) passes `"instances/"+host+"/backups"` to `apiPath`. That helper concatenates the tail directly after the app (`apimode.go:468–469`), producing a path such as `/api/cli/apps/bab/shopinstances/…`.  
   **Fix:** use `"/instances/"+host+"/backups"` and assert the exact requested path in the fake-console test.

5. **P2 — Slice 1, Task 1: the restore boundary remains duplicated.**  
   [Line 62](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:62) shares a helper between `PlanFrom` and `HistoryFrom` but explicitly prohibits touching `restore.go`. The actual CLI restore retains its separate boundary calculation at `internal/dbdoor/restore.go:183–187` and oldest-file selection at `:277–284`. This does not implement spec §1 and §12’s shared boundary function.  
   **Fix:** include `restore.go` in the task and make the planner, history reader and CLI restore use the same boundary rules. Retain the restore-oracle tests.

6. **P2 — Slice 1, Task 2: intrinsic classification is not shared with `db pull`.**  
   [Lines 73–82](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:73) introduce a console classifier with its own pool and fleet checks. Existing DB reads keep those checks in `resolveReplica` (`internal/console/apidb.go:54–71`); no task changes that caller. An agreement test is useful, but does not satisfy spec §1’s single shared classification function.  
   **Fix:** extract the intrinsic classification and call it from both paths, keeping region availability separate so forwarding remains intact.

7. **P2 — Slice 1, Tasks 1–2: one cache miss lists the replica twice.**  
   [Task 2](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:73) consumes both `PlanFrom` and `HistoryFrom`; Task 1 implements the latter with another `CalcRestorePlan`. `PlanFrom` already lists through its own `listing` (`internal/dbdoor/plan_from.go:110–119`). Without shared listing results, a miss makes twenty level listings, contradicting spec §1/§9’s ten-level budget. A shared counting wrapper would also count each file twice.  
   **Fix:** derive position and history from one bounded listing snapshot. Test actual listing calls and acceptance at the configured file cap, alongside the over-cap test.

8. **P2 — Slice 1, Task 6: the census proposal step lacks its required input.**  
   [Line 153](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice1.md:153) requests `make census-propose` with a name but has no CLAIMS-file task. The target refuses execution without both `NAME` and `CLAIMS` (`Makefile:65–67`).  
   **Fix:** explicitly create the per-unit CLAIMS file, supply both arguments, and commit the generated overlay and chain line. Slice 2a already describes this correctly.

9. **P2 — Slice 2a, Task 5: group-box drill assignment is absent.**  
   [Task 5](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:109) adds identity and budget handling but no serving-roster input or group assignment step. Existing `HibernatingHosts` only walks the local registry (`internal/ops/hibernate_verify.go:45–65`). Spec §3 explicitly assigns group hosts to their HRW box over `serving(region)`; local registry membership does not implement that rule.  
   **Fix:** add a task for group candidate discovery and deterministic assignment, preserving fixed-box behavior. Test exactly one assignment per host across multiple serving boxes and reassignment when a box leaves.

10. **P2 — Slice 2a, Tasks 3 and 5: the time budget does not bound an active drill.**  
    [Line 121](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:121) only stops *starting* hosts after the budget expires. A planning call or restore started just before that point can continue indefinitely. Task 3 also specifies `CheckDB`, which deliberately uses `context.Background()` (`internal/lease/check.go:37–38`). The proposed fake-clock test covers completed hosts, not blocked work.  
    **Fix:** propagate the remaining run deadline through planning, download, restore and integrity checking; use `CheckDBContext`. Add a blocked-operation test proving cancellation, scratch cleanup and publication of completed results using a separately bounded publish context.

11. **P2 — Slice 2a, Tasks 1 and 5: replica-derived failures can bypass the closing identity check.**  
    [Line 121](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:121) immediately maps an empty plan to `nothing_replicated` and restore/integrity errors to `failed`; it does not require confirmation before those exits. Existing DB reads deliberately run check B before replica-derived failure results (`internal/dbreads/read.go:119–135`, `:174–179`). A deletion or recreation during a failing read must take precedence over that result.  
    **Fix:** funnel every replica-derived outcome through confirmation. Add deletion, same-account recreation, cross-account recreation and move cases during both planning and download, including failure paths. Explicitly translate `CodeRecordChanged` (`"record-changed"`, `internal/dbreads/result.go:29`) to the proposed verdict reason `"record_changed"`.

12. **P2 — Slice 2a, Tasks 4 and 8: the record cannot retain the last decided verdict’s age.**  
    [The proposed verdict fields and merge rules](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:96) retain only the latest `VerifiedAt` and `FirstSeen`. Once an unverified result replaces a passed/failed result, the timestamp needed by the seven-day coverage rule is lost. Using the latest attempt time continually refreshes coverage; using `FirstSeen` can alert immediately after a recent successful test.  
    **Fix:** persist a separate last-decided timestamp, advance it only for passed/failed outcomes, and reset it when identity changes. Test a recent pass followed by unverified attempts across the seven-day boundary.

13. **P2 — Slice 2a, Tasks 5–7: an empty fleet never clears its previous contribution.**  
    [Task 6, line 143](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:143) explicitly says a box with no sleeping hosts publishes nothing. That preserves today’s early return (`internal/ops/ops.go:314–316`) and contradicts the promise that departed hosts disappear on the next run. Moving the last host off a box leaves both its bucket contribution and local alert copy stale indefinitely.  
    **Fix:** distinguish a box that has never contributed from one whose fleet became empty. For the latter, publish an empty contribution and update the local alert copy. Test moving/deleting the last host.

14. **P2 — Slice 2a, Task 5: matching the owner reference does not prove a live lease.**  
    [Line 121](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups/docs/superpowers/plans/2026-11-11-member-backups-slice2a.md:121) selects local freshness comparison when `Ref == SelfRef`. `lease.LockState` also returns `held`, and explicitly retains the owner string for an expired lock (`internal/lease/lockstate.go:39–47`, `:78`). An expired self-owned lock therefore passes the stated reference check without proving ownership.  
    **Fix:** require a successful read, `held == true`, successful owner parsing and a matching reference. Add expired-self, absent, malformed and unreadable-lock cases that assert no local database read and unknown freshness.

Slice 1 — **NOT READY**  
Slice 2a — **READY AFTER FIXES**