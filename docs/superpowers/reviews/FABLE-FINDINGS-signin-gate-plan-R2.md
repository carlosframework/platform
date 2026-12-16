# Fable findings: sign-in gate implementation plan, round 2 of 3

Reviewed: `docs/superpowers/plans/2026-12-07-signin-gate-plan.md` (revision 2)
against `docs/superpowers/specs/2026-12-07-signin-gate-design.md` (rev 8) and the
code at `ad47f43c0ded42a8d4af9d428e98d8081ef209f9` (branch `signin-gate`).

How I checked: read plan rev 2 whole, spec §4 (the refusal list), §6.3, §7, §9,
§10 and §11, and my round 1 file. Opened every file:line cited below. Measured
function and file sizes with the ratchet's counting rule (code lines, no blank or
comment-only lines). Checked which planned edit sites the B8 census sees by
reading its parse rule and searching the inventory layers. No test was run. I did
not read Astra's round 2 findings.

## Round 1 disposition (my own P1 and P2)

| Round 1 finding | Now |
|---|---|
| P1-1, CLI half of the deploy watch | **Resolved** by Task 16 (new client in its own file, kind-aware fetcher at the three call sites, 409 never read as open, redirect rule, header mode). Its test harness is wrong: new P2-3. |
| P2-1, Tasks 11 to 13 tested doors that did not exist yet | **Resolved.** Lock, touch and floor are tested as functions (Tasks 9 to 11); door-level and contention cases moved to Task 13. |
| P2-2, helpers unreachable from console tests | **Resolved.** The `staleView` cases moved to `internal/provision`, the `AssetsFor` case to `internal/edge`, and the mirror's exported surface is a Task 7 deliverable. One accessor is still unnamed (P3-4). |
| P2-3, console inventories | **Partly.** Parity rows, route lines in `claim-routes.txt`, `linkedPolicies` and the three worker files are now in the declaring tasks. Seven more inventories the same routes and workers must enter are still missing: new P2-1. |
| P2-4, code-health allowances | **Resolved.** The list is right: I measured `ServeHTTP` 369, `migrate` 335, `Reconcile` 792, `handleAPIInstanceCreate` 769, `dispatchRemote` 357, `runDeploy` 329, all at their allowance; `serve` 357 of 358; `runAgent` 673 of 685; `agent.go` 3007 of 3030; `server.go` 4039 of 4051. `apimode.go` measures 4104 of 4120, so it is close, not full. |
| P2-5, legs dispatched from `serveReservedFirst` | **Resolved.** Task 6 names the point: after `selectUpstream` (`internal/edge/edge.go:2526`) and the `!ok` backhaul branch (`:2600-2643`), before `admitGate` (`:3003`). |
| P2-6, the shared fixture | **Resolved** in design (`newSigninFx` in Task 8, on the real S3 store over s3fake). The TLS half is underspecified: new P2-4. |
| P2-7, account-move refusals | **Resolved.** `moveApp` (`internal/console/store.go:2702`) refuses in its transaction for both callers; `carlos accounts migrate` checks in preflight before the claims-off return and at the copy. |
| P2-8, cross-compile and census rerun | **Resolved** (Task 21 steps 1 and 3; the five targets match `.amadan/ci.d/20-cross@5:43-47`). |
| P2-9, six §10 tests in no task | **Resolved.** All six are assigned (Tasks 5, 6, 13, 16, 18). One more §10 test is still in no task: new P2-5. |

## P1

None.

## P2

### P2-1. Seven console inventories the new routes and workers must enter are still missing, and three done-check patterns select nothing useful [gate inventories]

**Tasks:** 8, 12, 13, 14 (and the "Console inventories" rule in Global constraints).

**Problem and evidence.** The rule lists parity, `claim-routes.txt` for routes,
`linkedPolicies`, B8, and for workers `claimWorkers`, `jobLabels`,
`startClaimWorker` and `s.jobs.Run`. The code holds these as well:

1. **Claim invariant fixtures, for every route and every worker.**
   `claimFixtureCensus` fails on any registered entry with no fixture
   (`internal/console/claim_invariant_test.go:366`, message at `:492`:
   "registered %s (handler %s) has no claim fixture: add a door, or a read or
   nonApp reason").
   The plan mentions only the SQL-writer half (`claimWriterReasons`). Six routes
   and five workers each need an entry in `claimFixtures`
   (`claim_invariant_fixtures_test.go:826`); a `read` or `nonApp` entry also needs
   a probe. Precedents are short: `refused:` for a door a claims console refuses
   (`:834`, `:865`), `claimRead("off on a host-claim console ...")` for a worker
   (`:2870-2873`). The drain is not "off" on a claims console (spec §10: a member
   removed in that mode is still published), so it is a `nonApp` entry with a
   probe.
2. **`worker <Name>` lines in `claim-routes.txt`.** Workers are claim entries
   (`internal/console/claim_workers.go:41`) and the file lists them
   (`testdata/claim-routes.txt:472-502`). The plan adds lines for routes only.
3. **`jobPassFuncs`.** `TestPassFailureLogsAlsoFailTheJob` fails on a worker with
   no entry (`internal/console/jobs_test.go:504-507`; the map is at `:36`).
4. **`TestEveryRegisteredClaimWorkerIsStarted`**
   (`cmd/console/claimworkers_started_test.go:18`). It reads `main.go` only and
   matches `^\tstartClaimWorker\("Name"\)$` (`:35`). So the helper that the
   `serve` extraction creates must stay in `cmd/console/main.go` with its calls
   one tab deep, as `startFleetWorkers` is (`cmd/console/main.go:1025`).
5. **Perf budgets for the two GET routes.** `GET /signin/begin` and
   `GET /signin/authorize` enter `perfInventory`
   (`internal/console/perfbudgets_test.go:147-160`). A screen with no path
   parameter and no entry is walked as `{path, 200}`
   (`perfWalkTargets`, `perfwalk_test.go:719`), and both answer a redirect or a 400, so
   `TestConsoleScreensMeetTheBudget` (`:948`) fails. Each needs a `skip` line in
   `testdata/perf-budgets.txt`, as the OAuth callbacks have (`:35-36`).
6. **Service-credential classification for the three `/api/cli` routes.**
   `closedDoors` is asserted as an equality
   (`internal/console/svcroutes_test.go:105-112`), and
   `TestEveryCLIDoorNamesItsRoles` (`:623`) wants every CLI door to name its roles
   or be closed. Task 14 covers `signin-pass`; Task 13's `PUT` and `DELETE
   .../signin-gate` say nothing about which roles may set or clear.
7. **`noBucketPostAllowed`.** Every `POST /a/{sqid}/apps/{app}/...` must answer
   `refuseAppNoBucket`'s 503 on a bucketless console or be listed
   (`internal/console/nobucket_posts_test.go:10-14`, test at `:52`). The form
   route in Task 13 is one.

Done checks that miss them:
- Task 8 adds two workers and runs `ClaimConsoleMutationInvariant`, which fails
  on item 1 as written; it does not run `ClaimConsoleRouteCensus`, so item 2
  first fails in Task 9's done check, on work Task 9 did not do.
- Task 12 adds three workers and runs only `Signin|EveryWorkerReportsItsRuns`.
- Task 14's pattern `Svc` matches no test in `internal/console` (there is no
  `Test...Svc...` function); the tests are named in item 6.
- No done check in `cmd/console` runs item 4.

**Failure.** Task 8's done check fails; the rest surface one or more tasks late
or only in Task 21's `make test`, after the per-task reviews.

**Fix.** Add the seven to the Global constraints rule. Give every task that
declares a route or worker (8, 12, 13, 14) this done check in
`internal/console`:
`-run 'Signin|ClaimConsoleRouteCensus|ClaimConsoleMutationInvariant|ParityTableCoversConsoleRoutes|LinkedPolicyCovers|EveryWorkerReportsItsRuns|PassFailureLogsAlsoFailTheJob|EveryCLIDoorNamesItsRoles|EveryClosedDoorRefusesAServiceCredential|DeployReachesExactlyItsDoors|NoBucketAppPostsRefuse|PerfInventory|ConsoleScreensMeetTheBudget'`,
and in `cmd/console`: `-run 'Signin|EveryRegisteredClaimWorkerIsStarted'`. State
in Task 13 which service roles, if any, reach set and clear.

### P2-2. The B8 re-pin list misses two tasks that add census units, and three listed tasks do not run the test [gate: B8 census]

**Tasks:** 3, 16; 8, 12, 15.

**Evidence.** The census takes every production declaration that selects `Put`
or holds a literal containing `instances/`
(`internal/provision/plan9_b8_census_test.go:148-176`), and fails on an unlisted
unit.
- **Task 3.** `BumpChangeIndex` and `BumpChangeIndexScope` are units because they
  pass `s.Put` (`agent_start_demo_3_census_test.go:28`,
  `s3_polling_3_census_test.go:82`, both `nonrecord / sel:Put`).
  `BumpChangeIndexPast` must do the same to reach `bumpChangeIndex`'s `put`
  argument (`internal/release/changeindex.go:138-141`). Task 3 is not in the
  list, and its done check does not run `TestPlan9B8`.
- **Task 16.** `apiSession.instanceGatePass` is a unit (`key-site /
  lit:instances`) because of `"/instances/"+...+"/gate-pass"` (`apimode.go:4131`).
  `instanceSigninPass` posts to `.../instances/{host}/signin-pass`, so it is a
  new unit too. Task 16 is not in the list.
- **Tasks 8, 12, 15** are in the list ("Tasks 2, 4, 8, 9, 10, 12, 13, 14, 15"),
  and the rule says each such task's done check runs `TestPlan9B8`. Theirs do
  not. Task 12's publisher is new code that calls `Put`.

**Failure.** Task 3's unit turns the census red, and it is first seen in Task
4's done check; Task 16's is seen only in Task 20. The plan's statement that B8
"stays green task by task" does not hold.

**Fix.** Add Tasks 3 and 16 to the list. Add
`go test ./internal/provision/ -run TestPlan9B8 -count=1` to the done checks of
Tasks 3, 8, 12, 15 and 16.

### P2-3. Task 16's tests cannot run in the harness the plan names [tests: deploy watch]

**Task:** 16.

**Evidence.** The plan says "root package, through `carlosTestEnv`, `cmd.Dir`
scratch, a fake console and a fake edge on `httptest` TLS". `carlosTestEnv` is
the subprocess rule. The watch can be pointed at a stand-in edge only through
the unexported `watchOrigin` variable, which a subprocess cannot reach; that is
why the deploy end-to-end test runs `runDeploy` in process with
`useTempCredentials` (`deploy_e2e_test.go:11-26`, seam used at `:179-186`).
Second, the same-origin rule is about an https origin and a `__Host-` cookie, so
the stand-in edge must be TLS, but both watch clients are built inline with no
transport seam: `client := &http.Client{Timeout: 10 * time.Second}`
(`deploywatch.go:703`, and the static watch at `deploy.go:1796`). They will not
trust an `httptest` certificate.

**Failure.** As written the six tests cannot reach a fake edge. The builder
either adds an operator-visible knob (which the seam's comment refuses) or
replaces `rolloutWatch.check`, which skips the client and redirect rule under
test.

**Fix.** In process: `useTempCredentials`, the `watchOrigin` seam, as
`deploy_e2e_test.go`. Build both watch clients through one helper in
`signinpass_cli.go` (`newWatchClient(kind)`), which is where `CheckRedirect`
goes anyway, with an unexported package variable for the transport that tests
set to the stand-in's. `TestSigninWatchRedirectCrossOrigin` needs two TLS
stand-ins.

### P2-4. The fixture's TLS option breaks every shared console test helper, and the plan does not say how they trust it [fixtures]

**Tasks:** 8 (fixture), 13, 14, 15, 18 (users).

**Evidence.** Set refuses unless the console origin is `https` (spec §4 item 6),
so every test that passes set runs on `opts.TLS`. The shared helpers use the
default transport: `newBrowser` returns an `http.Client` with no `Transport`
(`internal/console/server_test.go:227-239`), `rawReq` and friends use
`http.DefaultClient` (for example `internal/console/apiinstances_test.go:59`;
53 console test files name it), and `cliToken` and `signInPaul` are built on
them (`authcli_test.go:788`, `server_test.go:499`). Against
`httptest.NewTLSServer` each fails with an unknown-authority error.

**Failure.** Tasks 13 to 15 cannot sign in, get a CLI token or post a form on
the fixture they are told to use. Each builder solves it differently, or sets
`Origin` to an https string over a plain listener, which the fixture's own
comment rules out (`server_test.go:120-121`).

**Fix.** A step in Task 8: with `opts.TLS`, the fixture adds the test server's
certificate to the default transport's roots for the test and restores it in
`t.Cleanup` (these tests are already never parallel, because of `t.Setenv`), and
`TestSigninFixture` proves `signInPaul`, `cliToken` and `rawReq` work on it.
For Task 18: the `httptest` certificate names `127.0.0.1`, `::1`, `example.com`
and `*.example.com` (`net/http/internal/testcert/testcert.go:13`), and a
wildcard covers one label, so `<app>.<sqid>.<apps-domain>` needs a `ServerName`
override in the client or a certificate the test mints.

### P2-5. One §10 test, and the rule behind it, is in no task: the key and callback queries are not in the access log [coverage: §3, §10]

**Task:** 6.

**Evidence.** Spec §3 (`:380-382`): "The edge never logs the query of
`/.carlos/signin/callback` or `/.carlos/signin/key`; its access log records the
path only." Spec §10 Edge (`:2660-2661`): "the key and callback queries are not
in the access log". Task 6's list has `TestSigninLegHeaders` for the header half
only; the plan never mentions the access log. The query also reaches the request
guard (`edgeguard.Check(r.URL.Path, r.URL.RawQuery)`,
`internal/edge/edge.go:2955-2957`), which sits before the dispatch point Task 6
names.

**Failure.** The seal, voucher and `state` in those queries can land in a log
or a request record, and no test would notice.

**Fix.** Add `TestSigninLegQueriesNotLogged` to Task 6 (through `ServeHTTP` with
`captureLog`: neither query appears in the access log nor in a request record),
and say in "Where the legs are dispatched" whether `serveSignin` runs before the
guard's records.

## P3

1. **Task 4 citations.** `dispatchRemote` is in
   `internal/registry/remote_dispatch.go:182` (the `SetGate` case at
   `:405-406`), and `remoteRequest` (`:11`) needs the new field.
   `ForwardForbidden` is at `forward.go:148`; the `forwardShape` map (`:104`,
   `"Gate"` at `:124`) needs `SignIn` too.
2. **Tasks 4 and 6 both own the `Gated()` conversions.** Task 4's guard forces
   all of them in Task 4; drop the list from Task 6's files. The guard also needs
   an answer for the sites that must tell a password gate from a sign-in gate:
   `admitGate` (`edge.go:4620`), the login POST (`:2751`, `:2999`),
   `loginPassesThrough` (`:4643-4644`) and `pathselect.go:489`.
3. **Task 4's done check** runs `-run 'Gate|PlatformAlias'` in `internal/edge`
   and `-run 'Gate'` in `internal/host`, against the plan's own rule on broad
   words. Fine as a one-off regression; say so.
4. **Task 7's exported surface** has no way to attach the mirror to an `Edge` or
   for the host to get the edge's mirror. A standalone edge needs one with no
   agent (spec §6.3), and Task 18 builds "an `edge.New` edge with Task 7's
   mirror". Name the accessor.
5. **Task 8.** The fixture builds `NewServer`, not `serve`, so it must run
   `initSigninSecret` itself; say so. Task 8 writes two job labels, so Task 1
   blocks it too (the list says 6, 7, 9 to 17).
6. **Task 13's `TestSigninOpenStoreIsAtomic`** repeats
   `TestOpenStoreAtomicConditionalPut` (`cmd/console/atomicput_test.go:15`).
   Cite the existing test.
7. **Task 15.** Define `gate_kind` for `on (pending)` and `off (pending)`, since
   Task 16 picks the door from it and in both states one door refuses.
   `recordView` (`internal/console/apiinstances.go:1516`) is a free function with
   no store; reading the `signin_gates` row changes its callers, among them
   `handleAPIInstanceCreate` (769 of 769, and a B8 unit).
8. **Task 16.** Say that `gate_kind` and `signin_state` are added to
   `apiInstanceRecord` (`apimode.go:3585`); the file has about 16 lines of room.
9. **Task 17.** The parity `gate` row's CLI column lists subcommands
   (`parity/parity.tsv:97`); a flag adds none. The row changes once, in Task 13,
   for the form route.
10. **Task 20.** List in the CLAIMS the helpers that are existing lines moved
    out for the ratchet (the login POST block from `ServeHTTP`,
    `signinPairDiffers`), so the census reviewer reads them as moved code.
11. **Line numbers.** `afterMemberRemoved` is at `memberrevoke.go:453`; the
    recovery loops take their first per-item lock at
    `lifetimes_recovery.go:61`, `:83` and `:94`.
12. **Not a plan finding (the spec is fixed).** An older CLI sees `gated: true`,
    asks the legacy door, gets the 409 and reads it as "gate open"
    (`apimode.go:4137-4138`), so its watch times out on a sign-in app. One
    runbook line in Task 19: update the CLI before gating an app that is
    deployed with `carlos deploy`.

## What is right

The new order holds: every task tests only what exists when it is reached, and
I found no dependency on a later task apart from the done-check gaps above. The
B8 layer is the right mechanism and matches how earlier branches did it
(`platform_push_submission_census_test.go:26-52`). The fixture is on the store
production uses, and `TimeS3Store` keeps the atomic-put capability
(`internal/console/perfs3.go:21-24`). The account-move refusals reach all three
paths. Markers, census, `docs/site/cli.md`, copy review, the five cross-compile
targets, the whole-branch review and "no release without Paul" are present.
Nothing is added that the spec does not ask for.

## Verdict

**READY AFTER FIXES**

No P1. Five P2s, all additions to the plan's text (inventory lists, done-check
patterns, one test, two test-harness steps); none changes the task order or the
design, so they need no further round.
