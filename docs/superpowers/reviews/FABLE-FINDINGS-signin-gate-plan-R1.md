# Fable findings: sign-in gate implementation plan, round 1 of 3

Reviewed: `docs/superpowers/plans/2026-12-07-signin-gate-plan.md` (revision 1)
against `docs/superpowers/specs/2026-12-07-signin-gate-design.md` (rev 8) and the
code at `557265a97a98d30a11121fa62e01d8e3c80ba4dc` (branch `signin-gate`).

How I checked: read the plan whole and spec §0 to §11; opened every file:line the
plan cites (results in "Citation check" at the end); measured the code-health
allowances with the ratchet's own counting rule (code lines, no blanks or comment
lines), which reproduced the recorded figures exactly. No test suite was run and
`make code-health` was not run. I did not read Astra's round 1 findings.

Each finding names its fault family in brackets.

## P1

### P1-1. No task builds the CLI half of the deploy watch (§7), and Task 10 alone turns a working watch into a timeout [coverage: §7 deploy watch]

**Task:** none; Task 10 builds only the console doors, Task 16 only `carlos gate`.

**Problem.** Spec §7 has two halves. The console half (the `signin-pass` door, and
the legacy gate-pass door refusing a `signin` record with 409) is in Task 10. The
CLI half is in no task: the watch asking the new door for a pass, sending it as
`__Host-carlos_signin`, probes stopping at the first redirect unless it goes to
the exact original https origin, header mode reading `X-Carlos-Version` on the
redirect response itself, and §10's "Watch: ... redirects stop" test. The file
map has no `deploywatch.go`, `deploy.go`, `canary.go` or `apimode.go`.

**Evidence.**
- The watch gets its pass from `instanceGatePass` (`apimode.go:4130-4131`), which
  posts to `/gate-pass`; callers at `canary.go:677` and `deploy.go:1697`
  (`passGatedTargets`).
- `instanceGatePass` reads **409 as `errGateOpen`** (`apimode.go:4137-4138`; the
  comment at `:4125-4127`: "a 409 is errGateOpen (the gate was cleared ... so the
  host needs no pass)").
- The watch then marks the host open (`deploywatch.go:793-794`, `st.open = true`)
  and polls it with no cookie.
- Task 10 makes the legacy door answer exactly that 409 for a sign-in record
  (plan lines 545-546; spec §7 last paragraph).

**Failure.** After the handbook's gate is set, every `carlos deploy` and
`carlos canary` on it asks the legacy door, gets 409, treats the host as ungated,
polls the 401 Sign-in page until its timeout and reports a deploy that landed as
failed. Today, behind the password gate, the same watch works. The door Task 10
builds for this has no caller. The first user is a static app that is deployed
this way.

**Fix.** Add one task after Task 10 (unmarked, or `[REDIRECT]` since it follows
redirects carrying a credential): the watch calls the `signin-pass` door when the
record's `gate_kind` is `signin` (needs Task 15's view field, so order it after
15 or move `gate_kind` into Task 10); sends the value as `__Host-carlos_signin`;
stops at the first redirect unless it targets the original https origin; header
mode reads the redirect response; a 403 for a service credential prints the
people-only sentence (copy for Task 1). Tests in the root package through
`carlosTestEnv`. New code goes in a new file: `apimode.go` is at its file
allowance (`.amadan/code-health.tsv:2212`, 4120).

## P2

### P2-1. Tasks 11, 12 and 13 name tests that need set, clear and the finisher, which land in Task 14 [order]

**Tasks:** 11, 12, 13 (and 14, which needs all three).

**Problem.** Task 14 depends on the lock (11), the touch (12) and the floor (13),
and their test lists depend on Task 14:
- Task 11: `TestBusyWithinBound` ("set and a finisher answer busy"),
  `TestNoDeadlockConvergeSetDoor`, `TestImportBodyHoldsNothing` ("a set arriving
  meanwhile succeeds", spec §4.3), `TestExclusiveOnlyTryLock` (a guard over
  callers that do not exist yet) (plan lines 607-612).
- Task 12: `TestSetAt65Minutes`, `TestTooRecent` (set's 409 and `Retry-After`),
  `TestRecreatedAfterTouch`, `TestSecondRecordRetiredAfterTouch`,
  `TestConsoleRestartedAfterTouch`, `TestEveryFamilyRemoval`, and the guard that
  `BumpChangeIndexPast` is called "only from the touch and the finisher" (plan
  lines 646-659).
- Task 13: the serving-set and cap cases are stated as "set is refused (409)"
  (plan lines 696-710).

**Failure.** Each task's done check (plan lines 622, 661, 712) cannot pass when
the task is built in order; a subagent either stalls or builds part of set early,
outside its review.

**Fix.** In 11 to 13, test the functions directly: the acquire functions and
`deleteRecordIfMatch`; the touch plus one evidence judge returning a typed
refusal; the floor and cap judge returning a refusal. Move every door-level case
(set's answers, busy within bound, no deadlock, the two guards over set, clear
and finisher) to Task 14's list.

### P2-2. Task 12 and Task 17 use helpers that cannot be reached from `internal/console` tests [tasks name real, reachable functions]

**Problem.**
- `staleView` is in `internal/provision/recordview_test.go:1019`, package
  `provision` (`:1`): a `_test.go` helper is not importable. Plan line 652 uses it
  from `internal/console/signin_touch_test.go`.
- `AssetsFor` is a method on the unexported `homeMap`
  (`internal/edge/homemap.go:1432`; the plan and spec say `:1448`). Plan lines
  650-651 call it from a console test.
- `fastTick` is unexported (`internal/host/agent.go:3224`). Task 17 runs "an
  agent tick feeding the mirror" from `internal/console` (plan lines 820-822), and
  Tasks 9 and 17 drive Task 7's mirror from console tests, which needs an exported
  constructor with a clock and a serial-observation method that Task 7 does not
  list.

**Failure.** Those tests do not compile where the plan puts them.

**Fix.** Put `TestMissedBump` and the recreated-index cases in
`internal/provision` (driving `release.BumpChangeIndexPast` and the record write
directly), `TestFarEdgeRefusesBeforeSet` in `internal/edge`, or add small exported
test seams and name them. In Task 7, list the mirror's exported surface (new,
clock, observe serial, admits) as a deliverable, since Tasks 9 and 17 depend on it.

### P2-3. Console inventories the new routes and workers must enter are missing, and the parity rows are one to six tasks late [gate inventories]

**Tasks:** 9, 10, 14, 16.

**Problem and evidence.**
- **Parity.** Every non-CLI `routeDecls` entry needs a `parity/parity.tsv` row or
  `TestParityTableCoversConsoleRoutes` fails
  (`internal/console/parity_test.go:48-51`; AGENTS.md:564-572). Task 10 adds
  `GET /signin/begin` and `GET /signin/authorize` and lists that test in its done
  check (plan lines 566, 571), but `parity.tsv` is edited only in Task 16 (plan
  lines 799-800). Task 10's done check fails as written; so does Task 14's form
  route in the full gate. Begin and authorize also have no CLI counterpart, so
  they are `console-only` rows with a reason (as `parity/parity.tsv:24-29`), not
  additions to the `gate` row.
- **Claim route census.** `TestClaimConsoleRouteCensus` compares every registered
  route with `internal/console/testdata/claim-routes.txt`
  (`internal/console/claim_routes_test.go:24-47`). Five new routes, no task
  updates the file, and no done check runs the test.
- **Linked policy.** The table is `linkedPolicies` in
  `internal/console/linkedpolicy.go:39-48`. The plan points at
  `internal/console/apicli.go:143`, which is a call site.
- **Workers.** A console background job is registered in three places:
  `s.claimWorkers` (`internal/console/claim_workers.go:30`), `jobLabels`
  (`internal/console/jobs.go:318`) and `cmd/console/main.go:1017`;
  `internal/console/jobs_test.go:461-491` fails on a worker with no label and on a
  count mismatch. The drain, the renewal, the finisher sweep and the two sweeps
  (Tasks 8, 9, 14) are new workers; none of the three files is in the file map,
  and the labels are operator-facing text absent from Task 1's inventory.

**Failure.** Task 10's done check fails; the rest fail in Task 19's `make test`,
after thirteen per-task reviews.

**Fix.** The parity row, the `claim-routes.txt` line and the `linkedPolicies`
entry land in the task that declares the route (10 and 14), with
`ClaimConsoleRouteCensus|RouteDecls` added to those done checks. Add
`claim_workers.go`, `jobs.go` and `cmd/console/main.go` to Tasks 8, 9 and 14, a
`Jobs` test to their done checks, and the job labels to Task 1.

### P2-4. Three functions the plan must edit are at their code-health allowance with zero room, and the plan's warning names the wrong files [gate: code-health ratchet]

**Tasks:** 4, 6, 7, 8.

**Evidence** (allowance in `.amadan/code-health.tsv`; current count measured with
the ratchet's rule, equal to the allowance in each case):
- `(*Edge).ServeHTTP`, `internal/edge/edge.go:2368-3259`: 369 of 369 (`:2180`).
  Task 6 edits inside it: the gate POST special case (`edge.go:2686`, `:2736`),
  the admission call beside `admitGate` (`:3003`), the strip before every
  dispatch.
- `(*Store).migrate`, `internal/console/store.go:168-724`: 335 of 335 (`:2176`).
  Task 8 adds five tables and the `settled_at` column and backfill "in the
  additive migration (`store.go:165`)".
- `Reconcile`, `internal/provision/reconcile.go:1617-2876`: 792 of 792 (`:2205`).
  Task 4's compare at `:2353` is inside it.
- File allowances: `internal/host/agent.go` 3030 (`:2217`), about 3007 used
  (Task 7 edits `fastTick`); `internal/console/server.go` 4051 (`:2216`), about
  4039 used.
- The plan's warning (lines 62-64) says `edge.go` and `server.go` are past the
  file ratchet. `edge.go` has no `file-lines` entry (about 2843 code lines); the
  constraint in the edge is `ServeHTTP`, and `agent.go` is not mentioned.

**Failure.** One net code line in any of the three functions fails
`make code-health` (CI step 60). AGENTS.md:376-380 wants the split made in the
branch that would grow the function, and Task 19 says "do not raise".

**Fix.** Correct the global constraint: name the three functions and the two
files with their headroom. In Tasks 4, 6 and 8 say how room is made: new logic in
helpers in the new files, and an extraction from the function first where a call
must be added (for `migrate`, move a block of existing statements out before
adding the sign-in call).

### P2-5. Task 6 dispatches the legs from `serveReservedFirst`, where no route is known [edge: reserved legs]

**Evidence.** `serveReservedFirst` (`internal/edge/edge.go:2318-2347`) runs at
`:2377`, before connection tracking, demo handling and route lookup; its three
branches judge on the path alone. The legs need the route row: target or closed
name, the console origin from the `signin` column, 404 for a non-target, and "an
edge that does not hold it hands the reserved paths to the home box over the
verified backhaul hop ... and never answers 404 from its own lack of a row"
(spec §9). The spec says "`serveReservedFirst` style"; the plan says "dispatched
from `serveReservedFirst`" (line 339).

**Failure.** Built literally, a far edge without the row answers 404 or the page
from its lack of a row, which §9 forbids, and `TestSigninLegsFarEdgeBackhaul`
fails; or the builder moves the dispatch into `ServeHTTP` unplanned and meets
P2-4.

**Fix.** Name the dispatch point: after the upstream is resolved and the backhaul
hand-off decided, before redirect rules, `admitGate` and any tenant, tunnel,
customer-fleet, link or share dispatch; one helper in `signin_legs.go` called
from `ServeHTTP` within the line budget. Say what a pinned (linked) request gets.

### P2-6. The shared fixture the plan prescribes does not exist [fixtures]

**Evidence.** Global constraints (plan lines 67-75) put set-passing tests on
`consoleFixtureOptions{S3: ...}` "and the lifetimes cutover on (`newLifetimesFx`,
`internal/console/lifetimes_cutover_test.go:70`)". `newLifetimesFx` takes no
options and builds `newConsoleFixture(t)` on the `DirStore` (`:70-73`), where set
refuses (§4 item 14). Its app is in the ops account with host
`one.shop.example.com` (`:56`, `:75-80`), which fails §4 item 1, and it ends in
state `before` (`:86-88`).

**Failure.** Tasks 9 to 14 and 17 each need an S3-backed console with lifetimes
on and a record at `<app>.<sqid>.<apps-domain>`. With no owner, each subagent
writes its own.

**Fix.** Add a step to Task 8: `newSigninFx(t)` in
`internal/console/signin_fixture_test.go` (S3 store, https origin,
`CONSOLE_RESERVE_PLATFORM_DOMAINS`, cutover on, a customer account, one static
record on its sqid host, a mesh key, production-written edges file and
heartbeat). Later tasks use it.

### P2-7. Two refusals in §4's "while protected" list have no file and no test [coverage: §4 doors]

**Evidence.** Spec §4: "account move (`console migrate-app` refuses inside its SQL
transaction; `carlos accounts migrate` stops before copying a record that carries
`signin`)". They live in `cmd/console/main.go:279-309` (`migrateApp`) and the
root package's `accounts.go`, both outside `internal/console`. Task 11 says only
"account move" (plan line 593); neither file is in the file map and
`TestEveryDoorRefusesWhileProtected` drives console doors.

**Failure.** An operator's account move takes a protected app's SQL row to
another account while the record, its `gid` and its passes stay under the old
sqid.

**Fix.** Add both files and one test each to Task 11 (`go test ./cmd/console/ -run
MigrateApp`, `go test . -run AccountsMigrate`).

### P2-8. No cross-compile step, and no census rerun after late fixes [gate steps]

**Evidence.** CI cross-compiles darwin and windows (`.amadan/ci.d/20-cross@5:43-47`).
The plan builds only for the host (`go build ./...`, lines 85 and 875), while
Tasks 6, 7 and 16 add code to packages every target compiles. Task 18 writes the
overlay before Task 19's review fixes and before "Task 19 updates the constant
and the pin" (plan line 242, `internal/release`, in scope); AGENTS.md's stopping
rule 1 keeps the census check on the diff the P2 fixes produce.

**Failure.** A platform-specific break, or a census gone red again, shows only in
CI after the whole-branch review.

**Fix.** Task 19 step 1: `GOOS=darwin GOARCH=arm64 go build ./...` and
`GOOS=windows GOARCH=amd64 go build ./...`, once. Task 19 step 2: after any fix
to an in-scope file, rerun `make census-propose NAME=signin-gate` and the two
census tests, and give the reviewer the new card.

### P2-9. Six tests §10 requires are in no task [coverage: §10]

- Secret and key loss: "an edge that refreshes its list while its registry still
  holds the old `gid`" refuses every old pass before it installs the new record;
  "no gate is issuable before the cutoff is stamped". Task 8 has only the
  console transaction.
- Pass: "a pass with an old `gid` after purge and recreate is refused".
- Subject: "the key is never in a deployment-bucket object or on a box".
- §9: an unreadable sign-in cookie is refused 400 (`StripSigninCookies`).
- Set: "set while legacy units drain (refused as a mutating unit)".
- Watch: "redirects stop" (with P1-1).

**Fix.** The first to Task 9 (needs the mirror and the drain), the second and
third to Task 14 or 17, the fourth to Task 6, the fifth to Task 14.

## P3

1. **Citations to correct.** `routeCols` is at `internal/registry/registry.go:1140`
   (`:414` is a comment in the `Route` struct). `mu.Lock()` is at
   `internal/console/apidoorkeys.go:92`. `AcceptsInbound` is at
   `internal/edgesfile/snapshot.go:68`. `staleView` is at `recordview_test.go:1019`.
   `AssetsFor` is at `homemap.go:1432`.
2. **Task 15** names `apiInstanceRecord` as the console's view builder; that is
   the CLI's type (root package, `apimode.go:3585`). The console's views are the
   structs carrying `Gated` in `internal/console/apiinstances.go:243`, `:1476`,
   `:1490`.
3. **Task 1 blocks more than 6, 10, 14, 15, 16.** Its inventory holds strings
   written by Tasks 7 (edge alerts), 9 (closure log), 11 (the 409 and the expiry
   log line), 12 (too recent) and 13 (floor refusals).
4. **Markers.** Task 13 changes `internal/edgesfile` (in census scope by the
   plan's own list) and has no `[ROOT]`; Task 10 writes `signin_attempts_used`
   and has no `[STORAGE]`. Both get their own review anyway through `[SEC]`.
5. **Task 8's start-up transaction has no call site.** It must not run in
   `console.Open`, which `cmd/console member` also uses, or
   `TestMemberCmdQueuesNeverCreatesKey` cannot hold. Name the serve path.
6. **Task 4** does not say which package holds `TestGateTestsUseGated`, and its
   done check does not run `internal/host`. The scan will also meet
   `internal/edge/platformalias.go:168-170`, which §9's list does not name.
7. **Broad done-check patterns.** `Hold`, `Finish`, `Publish`, `Drain`, `Begin`,
   `Gate`, `Svc` and `Member` match many existing tests; prefix the new tests
   `TestSignin...` and run `-run Signin` plus the named inventories.
8. **Runbook lines** (Task 19 step 5) go only into release notes; the spec calls
   them runbook rules. `docs/fleet-runbook.md` is the lasting home.
9. **Task 17** offers "the existing cross-package e2e home if one fits better";
   name the file, since it also decides which exported seams P2-2 needs.

## Citation check

Every file:line in the plan was opened. Correct apart from P3-1 and the
`linkedAppPolicy` location (P2-3): `server_test.go:64-95`,
`lifetimes_cutover_test.go:70`, `gate_test.go:16`, `provision.go:710` and `:439`,
`record_sequence.go:125`, `:143`, `:149`, `:152-159`, `reconcile.go:2353` and
`:613`, `changeindex.go:106` and `:138`, `layoutintent.go:447`,
`registry.go:816`, `:1158`, `:2800`, `namespacealiases.go:38`, `gate.go:238` and
`:312`, `edge.go:2318`, `:2686`, `:2736`, `:4619`, `:6069`, `mesh.go:164-171`,
`doorkeys.go:49`, `storedoor.go:732`, `agent.go:2676`, `:3224`, `:3259`, `:3266`,
`:3310`, `crypto.go:188` and `:375`, `store.go:165`, `:1583`, `:1757`, `:2009`,
`:2021`, `lifetimes_store.go:131`, `ownership.go:1011` and `:1062`,
`store_gate.go:210`, `apidoorkeys.go:83` and `:357`, `serial.go:51`,
`serialbump.go:32`, `routedecls.go:94`, `apigatepass.go:79`,
`edgeproof.go:132`, `lifetimes.go:175`, `apiinstanceimport.go:547-562` and
`:1181`, `apiinstances.go:3169-3178`, `:3241`, `:3255`, `apitemporary.go:299`,
`appsettings.go:1239`, `remoteinstances.go:873-881` and `:888`,
`seedfinish.go:155`, `hostclaimops.go:16` and `:73`, `lifetimes_create.go:495`,
`expirypass.go:178` and `:237`, `lifetimes_cutover.go:117` and `:301`,
`sidecar.go:128`, `fleetfloor.go:109` and `:179`, `snapshot.go:37` and `:259`,
`fleet.go:236`, `lifetimes_floor.go:77` and `:119`, `fleetsize.go:58-67`,
`gate_cli.go:43`, `:110`, `:120`, `:184`, `:216`, `docs/site/cli.md:2139`,
`parity/parity.tsv:97`.

The three membership deletes are the only ones in the tree (`store.go:1765`,
`:2021`, `ownership.go:1062`). The three direct record deletes Task 11 moves are
the only direct `release.DeleteIfMatch` calls on a record key in
`internal/console` outside `claim_*.go` (`apiinstanceimport.go:1181`,
`hostclaimops.go:73`, `seedfinish.go:155`).

## What is right

Coverage of §3 to §6, §8 and §9 is otherwise complete and each mechanism has one
home. The single slice is the observable one. Review markers match stopping
rule 3 apart from P3-4. Census, `docs/site/cli.md`, the UX pass before the copy
review, the whole-branch review and "no release without Paul" are present. The
plan adds nothing the spec does not ask for, and depends on no unmerged work.

## Verdict

**NOT READY**

One P1 (P1-1): the CLI half of spec §7 is in no task, and Task 10's 409 makes the
deploy watch of a sign-in app time out on every deploy. The fix is one added
task. P2-1 to P2-9 are fixed in the same revision.
