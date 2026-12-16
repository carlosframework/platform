# Sign-in gate (#852, console provider) — Implementation Plan

**Status:** revision 4, **final for the build** (Paul's ruling R14,
2026-12-08: apply round 3's findings, no further plan round, then build).
Round 3: Astra NOT READY (8 P1, 2 P2), Fable READY AFTER FIXES (3 P2, 7
P3). Every P1, P2 and P3 of the three rounds is applied and mapped at the
end. The spec is approved for planning (R13, 2026-12-07).

**Claims mode is outside v1 (R14).** Set requires the lifetimes
record-lifecycle mode (§4.4). A console switched to host claims
(`CARLOS_HOST_CLAIM`) after a gate is on runs `ConfigureClaimRuntime`
(`internal/console/claim_runtime.go:23`), which replaces `cfg.Releases`
with the claim boundary store (`:94`); that store is not atomic-marked,
so every sign-in store writer's step 0 writes nothing. The console then
fails closed: issuance refuses, renewal stops, the lists expire, and the
account's sign-in apps close within 10 minutes (§6.3); **publication of a
removal is not guaranteed on a claims console**, and none is attempted.
No mutation-classifier entry is added for the list object
(`internal/hostops/mutation_classifier.go`); Task 12 tests exactly this
behaviour.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task by task. Steps use checkbox (`- [ ]`) syntax. One amadan task per plan task on the branch.

**Goal:** an owner marks an app "sign-in only"; the edge then serves it only
to members of the app's account who sign in through the console, and a
removed member is refused within seconds. First user: an operator's
handbook, a static app on its platform hostname, today behind the password
gate and deployed with `carlos deploy`, whose watch must keep working.

**Spec:** `docs/superpowers/specs/2026-12-07-signin-gate-design.md`, rev
8.1 (commit `ddf14e717`). Section numbers (§) are the spec's. Read §0 (R1
to R13), §3 to §9, §11 and §22 (the rev 8.1 clarifications: demo apps
refused at set, set and clear for people only, `signin_state`) before
starting. Where this plan and the spec
differ, the spec wins; report the difference.

**Architecture:** a new leaf package, `internal/signin`, holds every wire
format the console signs and the edge verifies (pass, list, attempt token,
voucher, seal, subject, `next` normalisation). The record gains `signin`,
`gate_since`, `gate_index_gen`, kept by `provision.WriteRecord`. The
registry gains a `signin` column kept as a pair with `gate`. The edge
answers `/.carlos/signin/*` once the route row is known, strips the
sign-in cookies before every dispatch that can reach tenant code, admits on
a pass plus a current list, and keeps a mirror of the lists. The console
adds the shape lock, the touch, the floor, set/clear and the finisher, the
list publisher, begin/authorize and the watch door. The CLI's deploy watch
asks the watch door for a sign-in app.

**Switch-on.** On in the first release that carries this branch. No
deployment switch: the per-app gate is the only switch, and nothing changes
for any app until an owner sets one. Set refuses (§8 floor) until every
platform box and every channel pointer runs that release, so the handbook
can be gated once the release has rolled everywhere, dev first.
`SigninGateFloor` names that release (Task 3, confirmed in Task 21). The
CLI that deploys a gated app must be at that release too (Task 19 runbook
line).

**Slices.** One. The spec's deferred items (§12, §15) are follow-ups. The
first merge is the observable one (stopping rule 6): set the gate on the
handbook, sign in, deploy with a working watch, get refused after removal.

## Global constraints

- **Order.** Each task's done check passes when the task is reached: a
  task tests only what exists by then. Every production witness has one
  owning task. Door-level and contention witnesses live in the task that
  builds the door: Task 13 for set, clear, the finisher and the legacy
  gate-pass door; Task 14 for begin, authorize and the watch door.
- **Census scope.** The root binary is `go list -deps .`: the root package
  (the `carlos` CLI: `gate_cli.go`, `deploy.go`, `canary.go`,
  `deploywatch.go`, `apimode.go`, `accounts*.go`), `internal/provision`,
  `internal/registry`, `internal/release`, `internal/edge`,
  `internal/gate`, `internal/host`, `internal/edgesfile`,
  `internal/domains` and the new `internal/signin`. The root-read census
  (`TestPlan14RootReadCensus`, `TestCensusScopeIsTheRootBinary`) goes red
  from Task 2 and stays red until Task 20 writes the overlay. Expected.
  `internal/console` and `cmd/console` are out of the root-read census.
- **The B8 record-write census is separate and stays green task by task.**
  `TestPlan9B8RecordWriteCensus`
  (`internal/provision/plan9_b8_census_test.go:360`) takes every
  production declaration that selects `Put` or holds a literal containing
  `instances/` (`:148-176`) and diffs its source digest against a layered
  inventory (today `platformPushSubmissionWriteCensusInventory`,
  `internal/provision/platform_push_submission_census_test.go:26`, which
  pins `var routeDecls` and `var linkedPolicies` among others). Task 2
  creates `internal/provision/signin_gate_census_test.go` with
  `signinGateWriteCensusInventory()` layered on the current top, points
  the test at it, and adds a doc comment entry per site. **Every task from
  2 to 17 re-pins or classifies each site it adds or changes in the same
  commit, with a one-line reason, and runs
  `go test ./internal/provision/ -run TestPlan9B8 -count=1` in its done
  check.** Known units by task: 2 (`WriteRecord`, setters), 3
  (`BumpChangeIndexPast`, `nonrecord / sel:Put`, as `BumpChangeIndex` at
  `agent_start_demo_3_census_test.go:28` and `BumpChangeIndexScope` at
  `s3_polling_3_census_test.go:82`), 4 (registry writers if any), 8 (none
  expected; checked), 9 (`deleteRecordIfMatch` and its callers,
  `handleAPIInstanceCreate`, the import, `accounts_record_sequence.go`),
  10 (the password doors), 12 (the publisher's `Put`, `nonrecord`), 13 (the
  converge, `routeDecls`, `linkedPolicies`, `apigatepass.go`), 14
  (`routeDecls`, `linkedPolicies`), 15 (`recordView` if it changes), 16
  (`instanceSigninPass`, `key-site / lit:instances`, as
  `instanceGatePass` at `apimode.go:4131`).
- **Wire shapes are additive.** `signin`, `gate_since`, `gate_index_gen`
  are `omitempty`; an old record parses unchanged; the registry column
  migrates by `ALTER TABLE ... ADD COLUMN`
  (`internal/registry/registry.go:816`).
- **Code-health ratchet** (`make code-health`, `.amadan/code-health.tsv`).
  Measured with the ratchet's rule (code lines only), these are at or near
  their allowance. A task that edits one makes room first by extracting an
  existing block into a helper in the same commit, so the count does not
  rise:
  - `(*Edge).ServeHTTP` 369 of 369 (`:2180`) — Task 6;
  - `(*Store).migrate` 335 of 335 (`:2176`) — Task 8. Its `db-no-context`
    allowance is 2 (`:1687`), counted per function: move **statement
    strings** out of the lists at `internal/console/store.go:172` and
    `:561` into the helper's list, never the `Exec` loops (`:555`, `:699`),
    so no new `Exec` site appears;
  - `Reconcile` 792 of 792 (`:2205`) — Task 4 (the compare at
    `internal/provision/reconcile.go:2353` becomes one call,
    `signinPairDiffers(existing, rec)`, net 0);
  - `cmd/console serve` 357 of 358 — Task 8 adds exactly one line,
    `startSignin(st, srv, startClaimWorker)`; Tasks 12 and 13 add their
    workers inside that helper, never in `serve`;
  - `(*Server).handleAPIInstanceCreate` 769 of 769 — Task 9 (the refusal
    goes in a helper the handler already calls, or a block is extracted
    first);
  - `(*Registry).dispatchRemote` 357 of 357
    (`internal/registry/remote_dispatch.go:182`) — Task 4 (`SetGate`'s case
    at `:405-406` gains an argument in place, net 0);
  - `runDeploy` 329 of 329 — Task 16 (the pass fetcher closure at
    `deploy.go:594-595` becomes one helper call, net 0);
  - `runAgent` 673 of 685 — Task 7 adds at most three lines in the edge
    ready callback (`internal/host/agent.go:1294`).
  File allowances: `internal/host/agent.go` 3007 of 3030 (Task 7 adds the
  hand-off lines in `fastTick` and the ready callback only; the rest in
  `internal/host/signin_mirror.go`), `internal/console/server.go` 4039 of
  4051 (one `signin *signinState` field), `apimode.go` 4104 of 4120 (Task
  15 adds two fields to `apiInstanceRecord`; Task 16's client goes in a
  new `signinpass_cli.go`). `edge.go` has no file entry; new edge code
  still goes in `internal/edge/signin*.go`. New SQL uses `...Context` calls
  so `db-no-context` gains nothing. Run `make code-health` before each
  push.
- **Writing Go here:** deadlines on network calls; a function with a `ctx`
  passes it on; `errors.Is`/`As`; tests wait on a signal or a seam, never
  `time.Sleep`; new CLI code returns errors.
- **Race.** `70-race` runs all of `internal/edge` and only the
  `internal/host` tests matching `Loop|Lease`
  (`.amadan/test-gate.sh:76`). Host tests this plan needs under race are
  named `...Loop`. Edge tests reading the log use `captureLog`.
- **Fixtures** (built in Task 8, used from Task 9 on):
  - `newSigninFx(t, opts)` in `internal/console/signin_fixture_test.go`, on
    `newConsoleFixtureWith` (`internal/console/server_test.go:96`) with
    `consoleFixtureOptions{S3: &perfLatency{}}` (a real `release.S3Store`
    over `internal/s3fake`, which evaluates `If-Match`, so
    `release.HasAtomicConditionalPut` is true as in production; the
    option uses `t.Setenv`, so these tests are never parallel); `Tweak`
    setting `CONSOLE_RESERVE_PLATFORM_DOMAINS`, the apps domain and the
    signing key; the cutover marker written and the gate driven to `on`
    with the lifetimes clock (`useLifetimesClock`,
    `internal/console/lifetimes_cutover_test.go:45`); a customer account
    with a member and an owner; one static app whose one record is at
    `<app>.<sqid>.<apps-domain>`; a mesh key at `control/edge-mesh-key`;
    one edges file and one heartbeat written by the production writers;
    and `st.InitSigninSecret(ctx)` called by the fixture itself, as
    `serve` calls it (the fixture builds `NewServer`, not `serve`).
  - `fx.advance(d)` moves the lifetimes clock and rewrites the heartbeat at
    the new time, so a test that waits 65 minutes still passes the
    ten-minute box floor (`lifetimesBoxReportFresh`,
    `internal/console/lifetimes_floor.go:119`).
  - **TLS.** `consoleFixtureOptions.TLS` (new): one test CA minted per
    test (`internal/console/signin_tls_test.go`: `newSigninCA(t)`, a
    `tls.Config` whose `GetCertificate` mints a leaf for the requested
    `ServerName`); the console listener is `httptest.NewUnstartedServer`
    with that config, started with `StartTLS`; then **`fx.ts.URL` is set
    to the logical `https://console.test`** (no port) and `Config.Origin`
    is that same value, so every helper that builds a URL from
    `fx.ts.URL` (`fx.u`, `server_test.go:207`; `signUp`, whose OAuth
    assertion compares `client_id` and `redirect_uri` with `fx.ts.URL`,
    `:272-287`; `sessionToken`, which reads the jar for `fx.ts.URL`,
    `:321-324`; `signInPaul`, `:499`) sends the server name the CA mints
    for and stores cookies on the logical host. For the life of the test
    `http.DefaultTransport` is replaced by a clone whose
    `TLSClientConfig.RootCAs` holds the CA and whose `DialContext` maps a
    logical `host:443` to a listener address through a table;
    `fx.addDial(host, addr)` adds an entry (Task 18 adds
    `*.<apps-domain>` for the edge it builds after the fixture); restored
    in `t.Cleanup`. `newBrowser` (`:227`), `rawReq`
    (`apiinstances_test.go:43`) and `cliToken` (`authcli_test.go:788`) use
    the default transport and so work unchanged; `TestSigninFixture`
    proves `signUp`, `sessionToken`, `signInPaul`, `cliToken` and `rawReq`
    each do. The CLI's console client also falls back to
    `http.DefaultTransport` (`planWarningTransport` with a nil base,
    `planwarnings.go:22-27`, built at `auth.go:415`), so the root-package
    tests of Task 16 trust the CA the same way, through a root-package
    helper `useSigninTLS(t)` that replaces the default transport.
  - **Reopen.** `consoleFixtureOptions.Reopen` (new): a database path and
    whether to open it with `OpenGated`, applied **before** the `Open` at
    `server_test.go:114`, so a claims console (`HostClaim`, which
    `NewServer` refuses on an ungated store, `internal/console/server.go:2000`)
    can be built over a sign-in console's database, bucket and keys. A
    claims console built this way then runs `ConfigureClaimRuntime`
    (`claim_runtime.go:23`) exactly as `serve` does, so the store it
    writes through is the production claim boundary. Plain claims-console
    refusals use the existing `newClaimCase`
    (`claim_invariant_world_test.go:457`).
- **Production-wired witnesses.** Edge behaviour through `Edge.ServeHTTP`
  (`gatedEdge`, `internal/edge/gate_test.go:16`, is the pattern); console
  doors through the real handlers with real sessions and CSRF; SQL through
  `console.Open`; the bucket through s3fake (or a DirStore where the case
  is the DirStore refusal).
- **Test names.** New tests are `TestSignin...` (or `...Loop` in
  `internal/host`); done checks run `-run 'Signin'` plus named existing
  tests, never broad words. Task 4's one-off regression run of existing
  `Gate` tests in `internal/edge` and `internal/host` is the stated
  exception.
- **Local verification:** targeted `go test ./<pkg>/ -run '<X>' -count=1`.
  Leave `GOCACHE` at its default; on "read-only file system" from the
  toolchain, rerun that command with the sandbox off. The full gate runs
  once, in Task 21. Every task ends with `go build ./...`.
- **Console registration checklist.** One checklist, verified by the
  existing census tests, applied in the task that declares the route or
  worker.
  - **On a claims console every sign-in route refuses first** (R14:
    outside v1), before any other step, with 409 and one message,
    `claimSigninUnsupportedMsg` (copy from Task 1), added to
    `claimUnsupported` (`internal/console/claim_invariant_test.go:120`)
    with its reason, so `claimRefusalStatus` (`:108`) accepts 409 for it
    and the refused-fixture checks (`:505-520`) pass.
  - **Every route** in `routeDecls` (`internal/console/routedecls.go:97`):
    a `claimFixtures` entry (`internal/console/claim_invariant_fixtures_test.go:826`),
    `refused:` with that message, its request and its affected app, as
    `:834` — `claimFixtureCensus`, `claim_invariant_test.go:485-492`; a line in
    `internal/console/testdata/claim-routes.txt`
    (`TestClaimConsoleRouteCensus`, `claim_routes_test.go:24`); an entry
    in `linkedPolicies` (`internal/console/linkedpolicy.go:47`) for a
    pattern naming `{app}`; B8 re-pins of `var routeDecls` and `var
    linkedPolicies`.
  - **A browser route** (not `/api/cli`): a `parity/parity.tsv` row
    (`console-only` with a reason, as rows `:24-29`, for begin and
    authorize; the `gate` row `:97` for the form, changed once, in Task
    13) and `make parity-doc`; a GET screen also gets a `skip` line in
    `internal/console/testdata/perf-budgets.txt` (as `:35-36`), since
    `perfInventory` (`perfbudgets_test.go:147-160`) walks it and it answers
    a redirect or a 400; a `POST /a/{sqid}/apps/{app}/...` route answers
    `refuseAppNoBucket`'s 503 on a bucketless console or is listed in
    `noBucketPostAllowed` (`nobucket_posts_test.go:10-14`).
  - **An `/api/cli` route:** no parity row (`parity_test.go:35-51`
    refuses one); its roles named (`TestEveryCLIDoorNamesItsRoles`,
    `svcroutes_test.go:623`) or it is closed: the three sign-in CLI doors
    (`PUT` and `DELETE .../signin-gate`, `POST .../signin-pass`) are
    **closed to every service credential** (people only), added to
    `closedDoors` (`:112`) with the pinned count and its text updated
    (`:1979`, 133 → 135 in Task 13, → 136 in Task 14).
  - **Every worker:** registered in `s.claimWorkers`
    (`internal/console/claim_workers.go:30-45`, written as
    `\t\t"Name": s.Method,` so `TestEveryRegisteredClaimWorkerIsStarted`'s
    pattern matches it); a `jobLabels` entry (`jobs.go:299`; text from
    Task 1); a `jobPassFuncs` entry (`jobs_test.go:36`;
    `TestPassFailureLogsAlsoFailTheJob`, `:502-507`); its pass wrapped in
    `s.jobs.Run` (`TestEveryWorkerReportsItsRuns`, `:430`); a
    `worker <Name>` line in `claim-routes.txt` (as `:472-502`); every
    sign-in worker **returns at once on a host-claim console with a log
    line** (R14), so its `claimFixtures` entry is
    `claimRead("off on a host-claim console: sign-in gates need the lifetimes mode; it logs that and writes nothing")`
    (as `:2870-2873`) **and** its paired probe in the probe table,
    `claimLogWorkerProbe("<Name>", nil, "<label>", "host-claim console")`
    (`internal/console/claim_invariant_probes_worker_test.go:37`, as
    `:84-92`), which `claimProbeCensus`
    (`claim_invariant_probes_test.go:234`) requires for every read and
    non-app fixture; and a `startClaimWorker("Name")` line one tab deep in
    `startSignin` in `cmd/console/main.go` (the pattern
    `cmd/console/claimworkers_started_test.go:35` requires; as
    `startFleetWorkers`, `:1025`).
  - **An app-scoped SQL writer:** a witness in the claim invariant run or a
    `claimWriterReasons` entry (`claim_invariant_test.go:224`, checked at
    `:450`).
  - **The done check** of every route- or worker-declaring task (8, 12, 13,
    14) runs, in `internal/console`:
    `-run 'Signin|ClaimConsoleRouteCensus|ClaimConsoleMutationInvariant|ClaimConsoleMutationInvariantProbes|ParityTableCoversConsoleRoutes|LinkedPolicyCovers|RouteDeclsMatchRegistrations|EveryWorkerReportsItsRuns|PassFailureLogsAlsoFailTheJob|BackgroundJobsS3OnTheFixture|EveryCLIDoorNamesItsRoles|EveryClosedDoorRefusesAServiceCredential|DeployReachesExactlyItsDoors|NoBucketAppPostsRefuse|PerfInventory|ConsoleScreensMeetTheBudget|SubmissionGateCoversEveryServeDoor|LinkTokenRefusedEverywhereElse|LinkDoorsRefuseEveryOtherBearer'`,
    and in `cmd/console`: `-run 'Signin|EveryRegisteredClaimWorkerIsStarted'`.
- **Copy.** Every user-facing string is a draft until Task 1 returns it.
- **Commits.** At least one per task; subjects under 80 characters.
- **Per-task review (stopping rule 3).** Markers: `[SEC]` security gate,
  `[ROOT]` root binary, `[CACHE]`, `[STORAGE]` production storage (bucket
  objects or the console database), `[REDIRECT]`. A task with any marker
  gets its own Astra review (the other family from the Opus builder)
  before a task that builds on it starts; the brief names the markers.
  Unmarked tasks are covered by the whole-branch review (Task 21). Briefs
  follow `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md` and stopping
  rules 1 and 2.

## File map

| File | Responsibility |
|---|---|
| `internal/signin/` (new) | pass, list, attempt, voucher, seal, subject, `Next`, `IsLegPath`; no I/O |
| `internal/provision/provision.go`, `record_sequence.go`, `signin_record.go` (new) | record fields, shape, `signinFixed`, evidence, contexts |
| `internal/provision/signin_gate_census_test.go` (new) | the B8 inventory layer for this branch |
| `internal/provision/reconcile.go`, `signin_reconcile.go` (new) | pair compare (`signinPairDiffers`) |
| `internal/release/changeindex.go`, `layoutintent.go` | `BumpChangeIndexPast`; `SigninGateFloor` |
| `internal/registry/registry.go`, `remote_dispatch.go`, `forward.go`, `signin.go` (new) | column, pair rule, `SetGate` local and remote, forward classification, `Route.Gated()` |
| `internal/domains/namespacealiases.go` | export `SplitUnderApps` |
| `internal/gate/gate.go`, `signin_page.go`, `signin.html` (new) | `StripSigninCookies`, the Sign-in page |
| `internal/edge/signin.go`, `signin_legs.go`, `signin_mirror.go` (new); `edge.go`, `demo_api.go`, `demo_traffic.go`, `pathhop.go`, `reqrecords.go`, `storedoor.go` | legs, admission, cookie rules at every tenant dispatch, query scrub, mirror |
| `internal/host/signin_mirror.go` (new), `agent.go` | the mirror's wiring and serial hand-off |
| `internal/edgesfile/snapshot.go` | `PlacementView` carries whether `placement` was present |
| `internal/console/signin_*.go` (new) | tables, secret, lock, touch, floor, set, finisher, converge, publish, drain, renewal, begin, authorize, watch door, views |
| `internal/console/store.go`, `ownership.go`, `memberrevoke.go`, `store_gate.go`, `lifetimes_store.go`, `lifetimes_recovery.go` | queueing, reap, purge cleanup, post-commit drain, SQL classes, `settled_at`, recovery holds |
| `internal/console/{remoteinstances,hostclaimops,seedfinish,apiinstanceimport,expirypass,apitemporary,appsettings,apiinstances,apigatepass,apisidecars,fleetfloor}.go` | refusals, guarded deletes, notes, judge, views |
| `internal/console/routedecls.go`, `linkedpolicy.go`, `claim_workers.go`, `jobs.go`, `testdata/claim-routes.txt`, `testdata/perf-budgets.txt`, and the test inventories of the checklist | registration |
| `internal/console/templates/app_settings.html` | the settings section |
| `cmd/console/main.go`, `cmd/console/member.go` | `startSignin`; `migrate-app` refusal; member removal queue |
| `accounts.go`, `accounts_record_sequence.go`, `accounts_sealed.go` | `carlos accounts migrate` refusal and validated record bytes |
| `apimode.go` (two decoder fields), `signinpass_cli.go` (new), `deploy.go`, `canary.go`, `deploywatch.go` | the deploy watch for a sign-in app |
| `gate_cli.go`, `docs/site/cli.md`, `testdata/clireg-golden.jsonl` | `carlos gate ... -signin` |
| `docs/fleet-runbook.md` | the runbook rules |

---

### Task 1: UX pass and copy review for everything a person sees

**Markers:** none. Blocks every task that writes a string (6 to 17).

**Inventory:**
- edge Sign-in page (§3.8) and its closed-name, no-link and 503 variants;
  the 400 for an unreadable sign-in cookie;
- console pages: neutral refusal (§3.5), expired attempt (§3.5 step 2);
- settings section (§5.3): state chip (on, switching on, off, switching
  off, `cause`; the two "switching" chips are the UI's wording for
  `signin_state` `"pending"` with the direction from `gate_kind`), on
  control, owner-only off control and its
  confirmation;
- every set and door refusal: §4 items 1 to 14, "too recent" with
  `Retry-After`, busy, "the app changed...", floor refusals (channel, box,
  "box <b> is still finishing an update", silent), the cap, the
  no-serving-box refusal naming the placement, the store refusal, "turn
  the sign-in gate off first" (Task 9's doors and the migration commands);
  the demo-app refusal at set (§22 item 1); `claimSigninUnsupportedMsg`,
  the claims-console refusal of every sign-in route;
- audit lines (§3.5 step 12, §5.3): `signed in to <h> (console, sid
  <sid>)`, `set sign-in gate on <app>`, `cleared sign-in gate on <app>`;
- CLI: `carlos gate set/clear -signin` help, success, pending; `list`'s
  `signin`, `signin (pending)`; the deploy watch's lines (pass fetched,
  the people-only sentence for a service credential, "the sign-in gate is
  still switching; this host is not watched", a redirect not followed,
  console starting and retrying);
- job labels: the attempt sweep, the revocation sweep, the list drain, the
  list renewal, the gate finisher;
- operator lines: finisher alert, the edge's list-window and 32-account
  alerts, the closure log, the expiry worker's skip line.

- [ ] **Step 1: UX pass.** Mock the settings section in the console kit
  (`docs/console-mockup-kit/shell.html`, `docs/console-styleguide.md`),
  state first as a chip; mock the Sign-in page beside
  `internal/gate/login.html`. 390 px and desktop, light and dark;
  `impeccable` critique and distill.
- [ ] **Step 2: Copy review.** Extract the strings into
  `~/amadan.net/carlos/copy-signin-gate/strings.json`, run the review
  server, give Paul the printed URL as a Markdown link, apply his edits.
- [ ] **Step 3: Commit** the mockups: `signin: UX pass mockups for the sign-in gate`.

**Done:** Paul approved every string.

---

### Task 2: Record fields, the shape and the write rule in `WriteRecord`; B8 layer

**Markers:** `[SEC]` `[ROOT]` `[STORAGE]`.

**Goal:** §4.1, §4.2 "The evidence lives in the record", §5.1.

**Files:** `internal/provision/provision.go` (`Record` fields;
`ValidateShape` `:710` calls `validSignInShape`);
`internal/provision/signin_record.go` (new: `SignInGate`, `SignInColumn()`,
`validSignInShape`, `signinFixed`, `ErrSigninProtected`,
`WithSigninConverge`, `WithGateReset`, `WithGateSince`, the evidence rule);
`internal/provision/record_sequence.go` (`WriteRecord` `:125` calls
`signinFixed` beside `replicaFieldsFixed` `:143` and `runtimeFixed`
`:149`; evidence in the prepared-body update `:152-159`);
`internal/provision/signin_gate_census_test.go` (new B8 layer).

- [ ] **Step 1: failing tests** (`internal/provision/signin_record_test.go`):
  `TestSigninWriteRecordShapeBreakersRefused`, `TestSigninWriteRecordCreateRefused`,
  `TestSigninGateEvidence`, `TestSigninRuleThroughNarrowSetterAndHostops`,
  `TestSigninValidShape`; existing `TestRecordWireShapeIsAdditive` passes.
- [ ] **Step 2:** implement; write the B8 layer and re-pin.
- [ ] **Step 3: Done:** `go test ./internal/provision/ -run 'Signin|RecordWireShape|TestPlan9B8' -count=1`;
  `go test ./internal/hostops/ -run Signin -count=1`.
- [ ] **Step 4: Commit:** `provision: sign-in shape and gate evidence in WriteRecord`.

---

### Task 3: `BumpChangeIndexPast` and `SigninGateFloor`

**Markers:** `[ROOT]` `[STORAGE]`.

**Files:** `internal/release/changeindex.go` (beside `bumpChangeIndex`
`:138`, passing `s.Put` as `BumpChangeIndex` does), `internal/release/layoutintent.go`
(beside `FleetSizesFloor` `:447`); the B8 layer classifies
`BumpChangeIndexPast` as `nonrecord / sel:Put`.

- [ ] **Step 1: failing tests:** `TestSigninBumpChangeIndexPastFloors`,
  `...RetriesLostCAS`, `...ReturnsErrors`, `...SurvivesPlusOneWriter`
  (value above 2^53 exact), `...CreatesAbsentIndex`;
  `TestSigninGateFloorPinned`.
- [ ] **Step 2:** implement. Name the floor as the first release that will
  carry this branch, after checking the tags and the release kit
  directory, never below `v0.52.0`; record why in the commit body.
- [ ] **Step 3: Done:** `go test ./internal/release/ -run 'Signin|ChangeIndex' -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `release: BumpChangeIndexPast and SigninGateFloor`.

---

### Task 4: Registry `signin` column, pair rule, `Route.Gated()`, reconcile pair

**Markers:** `[SEC]` `[ROOT]` `[STORAGE]` `[CACHE]` (`Gated()` decides
cacheability on the box).

**Files:** `internal/registry/registry.go` (`Route.SignIn`; `routeCols`
`:1140`; `scanRoute` `:1158`; migration list `:816`; `Upsert` pair rule;
`Fingerprint()` and `SnapshotFingerprint`; `SetGate(host, hash, signin)`
`:2800`, one UPDATE); `internal/registry/remote_dispatch.go`
(`remoteRequest` `:11` gains the field; the `SetGate` case `:405-406`
passes it, in place); `internal/registry/forward.go` (`forwardShape`
`:104` gains `"SignIn": "forbidden"` beside `"Gate"` `:124`;
`ForwardForbidden` `:148` gains `SignIn`/`signin`/`TEXT`; `InertForward`
checks it); `internal/registry/signin.go` (new: `Gated()`);
`internal/provision/reconcile.go` (`:2353` becomes `signinPairDiffers`,
defined in `signin_reconcile.go`, in mint and adoption alike).

**`SetGate` callers, all migrated here** to the three-argument form, with
an explicit `""` for `signin` where the call sets a password gate, and
every existing assertion unchanged (Go compiles every test file of a
package whatever `-run` selects): production `internal/provision/reconcile.go:2356`
(passes the record's `SignInColumn()`), `internal/registry/registry.go:2802`
(the remote call) and `internal/registry/remote_dispatch.go:406`; tests
`internal/registry/registry_test.go` (4 calls, including
`TestGateColumnPreservedByUpsertClearedBySetGate`, `:2738`),
`internal/registry/forward_writers_test.go` (1),
`internal/edge/fleetforward_test.go` (1, `:888`), `linkpin_test.go` (1),
`pagecache_reload_test.go` (1), `tunnel_client_addr_test.go` (1),
`tunnel_login_test.go` (1), `tunnel_ws_e2e_test.go` (2),
`internal/host/assetpublish_test.go` (2), `internal/host/link_e2e_test.go`
(5, `:657`). The CLI's `instanceSetGate` (`apimode.go:3950`) is a different
function and does not change.

**`Gated()` conversions, all here (none in Task 6).** Every `Route` gate
test in `internal/edge`, `internal/host`, `internal/provision` becomes
`Gated()` where the question is "is this route gated", including
`fleetFrontTarget` (`internal/edge/pathselect.go:489`),
`loginPassesThrough` (`edge.go:4643-4644`) and
`internal/edge/platformalias.go:168-170`. The sites that must tell a
password gate from a sign-in gate keep a `Gate` test and gain a `SignIn`
test first: `admitGate` (`edge.go:4620`), the login POST (`:2751`,
`:2999`). The guard `TestSigninGateTestsUseGated` (in
`internal/registry`, walking those three packages' sources from the module
root) refuses any `Route.Gate` comparison with `""` outside `Gated()` and
outside a named allowlist of exactly those functions.

- [ ] **Step 1: failing tests:** `internal/registry/signin_test.go`:
  `TestSigninUpsertKeepsGatePair`, `TestSigninSetGateWritesPair` (local and
  remote), `TestSigninFingerprint`, `TestSigninRegistryMigratesColumn`,
  `TestSigninGateTestsUseGated`; existing
  `TestForwardForbiddenMatchesTheTable` passes;
  `internal/provision/signin_reconcile_test.go`:
  `TestSigninReconcileRepairsPair`, `TestSigninForwardRowClearsSignin`;
  `internal/edge`: `TestSigninFleetFrontNotSigninTarget`.
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** `go test ./internal/registry/ -run 'Signin|Forward' -count=1`;
  `go test ./internal/provision/ -run 'Signin|TestPlan9B8' -count=1`;
  regression (stated exception): `go test ./internal/edge/ -run 'Signin|Gate|PlatformAlias' -count=1`,
  `go test ./internal/host/ -run 'Gate|^TestLink' -count=1`;
  every test package that calls `SetGate` compiles:
  `go test ./internal/registry/ ./internal/edge/ ./internal/host/ -run '^$' -count=1`.
- [ ] **Step 4: Commit:** `registry: signin column kept as a pair with gate`.

---

### Task 5: `internal/signin`, the shared formats

**Markers:** `[SEC]` `[ROOT]`.

**Goal:** §3.1, §3.3, §3.4, §3.5 step 11, §6.1, and the `next` rule of
§3.3 and §3.6: `signin.Next(s)` is `gate.SafeNext(s)` (which refuses
control bytes, `//`, `/\` and only the login path,
`internal/gate/gate.go:238-255`), then any path under `/.carlos/` becomes
`/`, and anything over 2 KB becomes `/`. `signin.IsLegPath(p)` is true for
every path under `/.carlos/signin/`.

**Files:** `internal/signin/{pass,list,attempt,voucher,seal,subject,next}.go`
and tests; the seal follows `internal/appconfig/crypto.go`'s `sealWith`
(`:188`) and `gcmFor` (`:375`) with info `"carlos-signin-v1"`.

- [ ] **Step 1: failing tests:** `TestSigninPassSignVerify`,
  `TestSigninPassOldGid`, `TestSigninPassMatchesRoute`,
  `TestSigninListVerify`, `TestSigninAttemptToken`, `TestSigninVoucher`,
  `TestSigninSealOpen`, `TestSigninSubject`, `TestSigninNext`,
  `TestSigninIsLegPath`, and an imports guard.
  (`domains.SplitUnderApps` is exported in Task 6 and tested there as
  `TestSigninSplitUnderApps`.)
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** `go test ./internal/signin/ -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `signin: pass, list, attempt, voucher and seal formats`.

---

### Task 6: Edge legs, admission, the Sign-in page and the cookie rules

**Markers:** `[SEC]` `[ROOT]` `[CACHE]` `[REDIRECT]`.

**Goal:** §3.2, §3.4, §3.6, §3.7, §3.8, §9. Admission reads lists through
an interface; Task 7 supplies the mirror, and here a fake list is used.

**Every path to tenant code in `ServeHTTP`** (`internal/edge/edge.go:2368`),
in order, and what each does with the legs and the two sign-in cookies.
"Strip" is `gate.StripSigninCookies`; "404" is the plain reserved-path 404
with `no-store`.

| Site | Reaches | Rule |
|---|---|---|
| `serveReservedFirst` `:2377` | platform answers, never a tenant | unchanged (never a sign-in target) |
| **`handleDemoRequest` `:2392`** (`internal/edge/demo.go:107`), the first demo entry, which can call `serveDemoTraffic` directly (`demo.go:120`) | a demo app's proxy | **inside the helper, before it can serve app traffic** (`demo.go:116-120`): the same demo guard as below, `e.signinDemoGuard(w, r, up, ok)`: a leg path → 404; a selected route carrying `signin` → the Sign-in page, admit nobody (fail closed, §22 item 1); otherwise strip the sign-in cookies |
| store door `:2454`, replica console `:2458`, hub `:2462`, burst notice `:2489` | platform answers | unchanged |
| `serveDemoAPIAlias` `:2521` (`internal/edge/demo_api.go:108`) | a demo app, through the alias | inside the helper: the same `signinDemoGuard` before proxying |
| `serveLinkNotHere` `:2531` | a refusal | unchanged |
| **sign-in point** (new, `e.serveSignin(w, r, host, up, sel)` in `signin_legs.go`), right after the pinned-miss branch `:2530-2533` and **before** the second demo branch `:2535` | — | **Only when this edge serves the host by exact key** (`e.servesExactly(host)`, `edge.go:2029`) and `ok`: on a sign-in target, answer the legs; a target whose route `IsDemo()` gets the page and admits nobody; on a closed name (the namespace alias entry, an exact key), the closed-name page; a leg path on any other exact row → 404. **Otherwise nothing here** (`!ok`, or a selection through a catch-all or an alias the box does not hold by exact key, `pathselect.go:69`): the request goes on to `serveNameOwner` (`pathhop.go:228`) or the backhaul, and the box that owns the exact host answers |
| `serveDemoTraffic` `:2537` (`demo_traffic.go:128`) | a demo app's proxy (two proxy calls, `:354` through the activator and `:358`) | at the **function's entry**: `signinDemoGuard` again (belt: both demo entries reach it) |
| `serveReplicaProbe` `:2545` | the probe | unchanged |
| `servePathRemote` `:2579` (`pathhop.go:97`) | another app on another box | inside the helper: strip before the hop |
| `routeHAIngress` `:2582`, `serveNameOwner` `:2590`, `backhaulTo` `:2617`, `backhaul` `:2634` | verified platform hops to the edge that holds the route | cookies kept (§9) |
| `serveAssetFar` `:2634`, `serveAssetFillForHop` `:2980` | cached bytes of an asset block | a sign-in app publishes no block (`Gated()`, Task 4); unchanged |
| `admitGate` `:3003` (`:4619`) | every remaining tenant, tunnel, customer-fleet, link and share dispatch | inside `admitGate`: on a sign-in target, the admission (pass + list), then strip all platform cookies; otherwise strip the two sign-in cookies before today's `carlos_gate` rule, unchanged |

**ServeHTTP budget (369 of 369).** One new line (the sign-in point's call
and return). Room is made first by extracting the gate-POST special case
(`:2686`, `:2736`) into a helper in `edge.go`; every other change
(`handleDemoRequest`, `serveDemoAPIAlias`, `serveDemoTraffic`,
`servePathRemote`, `admitGate`) is inside helpers outside `ServeHTTP`.

**Queries never recorded.** The legs' queries (seal, voucher, `state`,
attempt) are dropped before anything records a request: the request record
(`requestResponse`, `internal/edge/reqrecords.go:45`, sets `RawQuery` to
`""` when `signin.IsLegPath(path)`), analytics (`observeAnalytics`,
`internal/edge/analytics.go:133`, records the path only for a leg) and
the log lines `serveSignin` writes. The request guard
(`edgeguard.Check`, `edge.go:2955-2957`) reads the query but records only
its hit class; the sign-in point runs before it, and a leg never reaches
it.

**Files:** `internal/gate/gate.go` (`StripSigninCookies` beside
`StripCookie` `:312`; an unreadable sign-in cookie → 400);
`internal/gate/signin_page.go`, `signin.html` (new);
`internal/edge/signin_legs.go`, `signin.go` (new: legs, admission, `POST
/.carlos/gate` on a target with no compare, `private, no-store`,
`Direct`); `internal/edge/edge.go`, `demo_api.go`, `demo_traffic.go`,
`pathhop.go`, `reqrecords.go`, `analytics.go` (the table and the scrub);
`enableStaticFromEnv` `:6069` preconditions; mesh key
`internal/edge/mesh.go:164-171`; `internal/domains/namespacealiases.go`
(export `SplitUnderApps` `:38`).

- [ ] **Step 1: failing tests** (`internal/edge/signin_test.go`, through
  `ServeHTTP`): `TestSigninFullFlowOnRecordHost` and `...AcrossBackhaul`
  (fake console), `TestSigninClosedName`, `TestSigninNamespaceHandover`,
  `TestSigninNoPass401` (and `HEAD`), `TestSigninGatePOSTNoCompare`,
  `TestSigninRefusesForgedExpiredWrongGidRevoked`,
  `TestSigninRefusesCarlosGate`, `TestSigninLegs404OffTarget`,
  `TestSigninLegsFarEdgeBackhaul`, `TestSigninPinnedRequestNoLink`,
  `TestSigninCookiesNeverReachTenant` (one case per row of the table that
  reaches a tenant: ordinary, password after `Admit`, sign-in after
  admission, prefix target, demo through `handleDemoRequest`, demo alias,
  demo traffic, path remote, tunnel, customer fleet, link, share; kept
  across backhaul and HA hops),
  `TestSigninDemoTargetAdmitsNobody` (through both demo entries: a leg path
  is 404 and a marked sign-in target admits nobody, before any app traffic),
  `TestSigninLegsGoToExactOwner` (two boxes: box A serves the record host
  only through a local catch-all, box B holds it by exact key; a callback
  arriving at A reaches B through `serveNameOwner` and is answered there,
  never 404 at A), `TestSigninUnreadableCookie400`,
  `TestSigninSplitUnderApps`,
  `TestSigninCarlosGateRuleUnchanged` (plus the three existing tests,
  unchanged), `TestSigninLegHeaders`, `TestSigninLegQueriesNotRecorded`
  (with `captureLog` and an attached request recorder and analytics meter:
  neither the key nor the callback query appears in the log, a request
  record or an analytics event),
  `TestSigninCachesUntouchedBeforeAdmission`,
  `TestSigninNoPubkeyNoStoreAdmitsNobody`, `TestSigninKeyNoMeshKey503`,
  `TestSigninTxCookies`.
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** `go test ./internal/edge/ -run 'Signin|ForwardLoginThroughTheRealFleetGate|ForwardHostPathMapCookieAndHAIdentity|UngatedTunnelFrontLoginReachesTheGateThatRenderedIt|DemoAPIAlias|DemoTraffic' -count=1`;
  `go test ./internal/gate/ -count=1`; `go test ./internal/domains/ -run 'Signin|Namespace' -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `edge: sign-in legs, admission and cookie rules`.

---

### Task 7: The edge's revocation mirror and refresh worker

**Markers:** `[SEC]` `[ROOT]` `[CACHE]`.

**Exported surface** (used by Tasks 12 and 18): `edge.NewSigninMirror(store
release.Store, pub ed25519.PublicKey, clock func() time.Time, accounts
func() []string) *SigninMirror`; `(*SigninMirror).ObserveSerial(serial
int64)` (the type of `release.SerialDoc.Serial`,
`internal/release/serial.go:24`); `(*SigninMirror).Admits(sqid, sub string,
iat time.Time) bool`; `(*SigninMirror).Run(ctx)`; a test seam for GET
completion times; `(*Edge).SigninMirror() *SigninMirror` (the mirror the
edge admits on). **The mirror is built and started in
`(*Edge).EnableStatic(store, pub, cacheDir)`** (`internal/edge/edge.go:784`),
which production reaches through `enableStaticFromEnv` (`:6069`, called
at `:5685`) and tests call directly (as
`internal/console/demo_e2e_test.go:84` does). So `edge.New` plus
`EnableStatic` gives a running mirror, a standalone edge with no agent
has one and relies on its backstop, and an edge without static serving
admits nobody on a sign-in target (§6.3 preconditions). The mirror's
goroutine lives for the process, as `staticTrees.run` does (`:796`), with
a test seam that stops it at `t.Cleanup`.

**Files:** `internal/edge/signin_mirror.go` (new; the door-key mirror
`internal/edge/doorkeys.go` is the pattern, ticker at `:49`);
`internal/host/signin_mirror.go` (new: the wiring);
`internal/host/agent.go`: the edge's ready callback in `runAgent`
(`edge.RunWithActivatorReady(..., func(e *edge.Edge) {...})`, `:1294`)
stores `e.SigninMirror()` where `fastDeps` reads it; `fastTick`
(`:3224`) calls `ObserveSerial(doc.Serial)` **only when the tick read the
serial and the read succeeded** (`!held && err == nil`, as the
managed-ready leg is told at `:3266`), before the clamp (`:2676`) and
`runFull` (`:3310`). A held or failed tick is not an observation.

- [ ] **Step 1: failing tests** (`internal/edge/signin_mirror_test.go`,
  fake clock, `captureLog`): `TestSigninMirrorAdmitsNobodyWithoutCurrentList`,
  `TestSigninMirrorSkew`, `TestSigninMirrorRevisionOrder`,
  `TestSigninMirrorFirstGetBound` (the edge half only: N = 32, `g = 1 s`,
  first GET of the new revision at or before `E + 38 s`; the publication
  acceptance test with failures is Task 12's), `TestSigninMirrorCoalescesDuringRound`,
  `TestSigninMirrorOwnSerialRead`, `TestSigninMirrorAlertsPast32Accounts`,
  `TestSigninStandaloneEdgeHasMirror`;
  `internal/edge/storedoor_test.go`: `TestSigninDoorRefusesListToFleet`;
  `internal/host`: `TestFastTickSigninMirrorLoop` (a successful read
  observes; a held serial and a failed read do not, so the mirror's own
  read still fires after 4 s).
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** `go test ./internal/edge/ -run 'Signin' -count=1`;
  `go test ./internal/host/ -run 'FastTickSigninMirrorLoop' -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `edge: sign-in revocation mirror and refresh worker`.

---

### Task 8: Console fixture, tables, the secret, queueing, reap and purge

**Markers:** `[SEC]` `[STORAGE]`.

**Goal:** §5.2 tables and "The secret, and key loss", §6.2 queueing,
`settled_at`, the SQL census, the shared fixture.

**Files:**
- `internal/console/signin_fixture_test.go`, `signin_tls_test.go` (new):
  `newSigninFx`, `fx.advance`, `newSigninCA`; `internal/console/server_test.go`:
  the `TLS` and `Reopen` options.
- `internal/console/signin_store.go` (new): `(*Store).migrateSignin`
  (`CREATE TABLE IF NOT EXISTS` with `ExecContext`); the start-up
  transaction **exported** as `(*Store).InitSigninSecret(ctx) error`; the
  two sweeps. **`migrate` budget (335 of 335):** move existing statement
  strings out of `migrate`'s lists (`store.go:172`, `:561`) into the
  helper's own list first, never an `Exec` loop (`db-no-context`, see
  Global constraints), then add the one `migrateSignin` call; net 0.
- `cmd/console/main.go`: `startSignin(st *console.Store, srv
  *console.Server, startClaimWorker func(string))`, a new top-level
  function in `main.go`: it runs `st.InitSigninSecret` (fatal on error)
  and then `startClaimWorker("SigninAttemptSweep")` and
  `startClaimWorker("SigninRevocationSweep")`, one tab deep; `serve` gains
  the one call `startSignin(st, srv, startClaimWorker)` beside
  `startFleetWorkers` (`:1025`), before the listener. `console.Open` never
  initialises the secret, so `cmd/console member` (which opens the
  database) cannot create a key.
- `internal/console/lifetimes_store.go`: `settled_at` in `setState`
  (`:131`), backfill.
- `internal/console/store.go`: `removeMembershipRowsTx` (`:1757`) queues;
  `ReapAccount` (`:2009`): the deletion list (`:2018-2025`) gains
  `DELETE FROM signin_gates WHERE account_id = ?`, plus one account-wide
  row queued; `signin_lists` and `signin_revocations` stay;
  `forgetAppTx` (`:2451`, run by `PurgeAppRow` `:2417` when the app row
  is deleted) gains `DELETE FROM signin_gates WHERE account_id = ? AND
  app = ?`, so a recreated app of the same name starts with no row.
- `internal/console/ownership.go`: `DeleteAccount` (`:1011`) queues.
- `internal/console/memberrevoke.go`: `afterMemberRemoved` (`:453`) calls
  `s.wakeSigninDrain(acct.ID)`, a no-op until Task 12.
- `internal/console/store_gate.go`: `claimSQLTables` (`:210`):
  `signin_gates` app-scoped; the other four `NonApp`.
- The registration checklist for the two sweep workers.
- `cmd/console/member.go`: queue; read, never create, the key.

- [ ] **Step 1: failing tests:** `TestSigninSecretInitOnlyWithoutGates`,
  `TestSigninKeyLossResetsAndCutsOff`, `TestSigninEveryRemovalQueues`,
  `TestSigninReapDeletesGatesKeepsLists`, `TestSigninPurgeDeletesGateRow`
  (purge, then recreate the name: no `signin_gates` row exists before the
  first set), `TestSigninDeleteAccountQueues`,
  `TestSigninOneMembershipDeletePath`, `TestSigninSettledAt`,
  `TestSigninSweeps`, `TestSigninSecretNotInitByOpen`,
  `TestSigninFixture` (S3 store atomic; cutover on; record on the sqid
  host; `fx.ts.URL` and `Config.Origin` both `https://console.test`,
  served over TLS; `signUp` (its OAuth assertion included),
  `sessionToken`, `signInPaul`, `cliToken` and `rawReq` work;
  `fx.addDial` adds a host; `Reopen` with `OpenGated`, `HostClaim` and
  `ConfigureClaimRuntime` builds a claims console over the same database,
  bucket and keys); `TestSigninWorkersOffOnClaimsConsole` (the two sweeps
  return at once with their log line; their probes pass); `cmd/console`:
  `TestSigninMemberCmdQueuesNeverCreatesKey`, `TestSigninStartSignin`
  (the helper runs the init before any worker starts).
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** the checklist's `internal/console` and
  `cmd/console` runs, plus `-run 'ClaimSQL|EveryStoreTeardownRetiresMedia'`
  in `internal/console`; `go test ./cmd/console/ -run 'Member' -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `console: sign-in tables, key loss, queue and fixture`.

---

### Task 9: The shape lock, protected-app refusals, recovery and account moves

**Markers:** `[SEC]` `[STORAGE]` `[ROOT]` (`carlos accounts migrate`).

**Goal:** §4 "While the app is protected" and "Deletion and retirement
paths", §4.3, §4.4 expiry. Tests use a protected row inserted in SQL;
contention with set and the finisher is Task 13's, and the legacy
gate-pass door is Task 13's alone.

**Files:**
- `internal/console/signin_lock.go` (new): `signinShapeMu`, `signinHold`,
  acquire functions, `lockEvent` kind `signinshape`
  (`internal/console/lifetimes.go:175`).
- The §4 doors (domain attach, path maps; instance and sidecar create,
  import after `spoolImport` `apiinstanceimport.go:547-562`, delete, move;
  placement, tunnel, link, replication; the PATCH on `Addrs` and the
  password gate `apiinstances.go:3169-3178`, `:3241`, `:3255`; share
  create; rename, trash, purge; the account move door; `setAppTTL`
  `apitemporary.go:299`; per-host password doors `appsettings.go:1239`),
  each through one helper `s.refuseIfSigninProtected(...)`.
  `handleAPIInstanceCreate` (769 of 769) calls it from an existing
  pre-check helper, or a block is extracted first.
- `deleteRecordIfMatch` (`remoteinstances.go:888`) takes a `signinHold`;
  the three direct deletes move onto it (`seedfinish.go:155`,
  `apiinstanceimport.go:1181`, `hostclaimops.go:73`); `retireHostRecord`
  (`hostclaimops.go:16`) notes again after its delete.
- **Recovery** (`internal/console/lifetimes_recovery.go`): the shared hold
  at each loop entry, before the first per-item lock: the retirement loop
  (before `withAppHost` at `:62`), the allocation loop (before
  `lockAccount` at `:82`), the migration loop (before `withAppHost` at
  `:95`); passed into `recoverAllocationLocked` and the delete paths; a
  protected app's replay stays pending.
- Expiry: `expireOne` and `purgeOne` (`expirypass.go:178`, `:237`) take
  the hold before `lockApp` and skip a protected app.
- **Account moves.** `cmd/console migrate-app` (`main.go:317`, calling
  `st.MoveApp` at `:373`) and the console door `POST
  /a/{sqid}/apps/{app}/move` (`handleAppMoveAccount`, `routedecls.go:357`,
  calling `MoveAppChecked` at `appsettings.go:1841`) both reach `moveApp`
  (`internal/console/store.go:2702`), which refuses a protected app inside
  its transaction; the door also refuses at its shared hold.
  **`carlos accounts migrate`** (`accounts.go:356`): a new
  `refuseSigninRecords(ctx, store, plan)` runs in `runAccountsMigrate`
  beside `refuseDataRecords` (`:412`), after `validateMigrationRecords`
  (`:402`) and **before any destination write**, in both claims modes; it
  reads every record key of the plan once, refuses if any carries
  `signin`, and hands those exact bytes to the `configSnapshot`
  (`snapshotConfig` and `source`, `accounts_sealed.go:55`, `:26`, extended
  to serve record keys from the snapshot), so
  `copyMigrationPlan` (`:919`, which reads through `snap.source` at
  `:921`) writes the validated bytes and never re-reads a record. The
  refusal therefore never reaches `copyMigrationRecord`'s idempotency
  handling (`accounts_hostsused.go:153-165`): it is not "already copied"
  and not converted to success by the identical-content fallback.

- [ ] **Step 1: failing tests:** `internal/console/signin_lock_test.go`:
  `TestSigninShapeLockSharedFirst`, `TestSigninEveryDoorRefusesWhileProtected`
  (table over the §4 list above, through the real handlers; not the legacy
  gate-pass door), `TestSigninImportBodyHoldsNothing`,
  `TestSigninDeleteGuard`, `TestSigninRecoveryHoldOrder` (through
  `recoverLifetimes`' three loops), `TestSigninRecoveryReplayStaysPending`,
  `TestSigninExpiryWorkerSkipsProtected`, `TestSigninSidecarDeleteNotesTwice`,
  `TestSigninMoveAppRefusedInTx` (through `handleAppMoveAccount` and
  through `MoveApp`); `cmd/console`: `TestSigninMigrateAppRefused`, in
  the harness `TestMigrateAppVerb` uses (`cmd/console/main_test.go:99`);
  root package, **through the existing subprocess harness** (the built
  binary from `sharedCarlos(t)`, with `carlosTestEnv` and `cmd.Dir`
  scratch, as `TestMigrateCommandRefusesDataBeforeCopying`,
  `accounts_record_sequence_test.go:272`; `runAccountsMigrate` exits
  through `log.Fatal` on a refusal, `accounts.go:416`, so it cannot run in
  process): `TestSigninAccountsMigrateRefused` (non-zero exit, the
  refusal on stderr; claims on and off; a multi-object
  plan with a channel pointer and two records, one carrying `signin`:
  refused before any write, destination listing empty; the same with the
  destination already holding identical bytes of the other record:
  still refused, nothing written).
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** `go test ./internal/console/ -run 'Signin|ClaimConsoleRouteCensus' -count=1`;
  `go test ./cmd/console/ -run 'Signin|MigrateApp' -count=1`;
  `go test . -run 'SigninAccountsMigrate|TestMigrate' -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `console: sign-in shape lock and protected-app refusals`.

---

### Task 10: The touch and the password-gate precondition

**Markers:** `[SEC]` `[STORAGE]`.

**Goal:** §4.2. The touch, run by the password doors after their write and
later by set; one evidence judge `s.signinEvidence(ctx, rec) *signinRefusal`
that set (Task 13) calls. The touch checks
`release.HasAtomicConditionalPut` itself before its first write.

**Files:** `internal/console/signin_touch.go` (new), called from the
password doors (`appsettings.go:1239`, `apiinstances.go:3255`); reads
`provision.RecordsPrefix` and `provision.SidecarsPrefix`, the deletion
note (`remoteinstances.go:873-881`), `onAt` (`lifetimes_cutover.go:117`),
`release.ReadChangeIndex`; writes under `s.recordCtx`
(`lifetimes_cutover.go:301`) as a mutating lifetimes unit.

**Where each case is tested.** Index and view mechanics in
`internal/provision/signin_evidence_test.go` (`TestSigninMissedBump` with
`staleView`, `recordview_test.go:1019`; `TestSigninRecreatedIndexBoxAhead`).
The far-edge hit in `internal/edge` (`TestSigninFarEdgeRefusesBeforeSet`,
through `homeMap.AssetsFor`, `homemap.go:1432`). The console touch and the
judge in `internal/console/signin_touch_test.go`.

- [ ] **Step 1: failing tests** (console): `TestSigninTouchOver30sNoStamp`,
  `TestSigninInterruptedTouch`, `TestSigninRestoredHashRestarts`,
  `TestSigninEvidenceAt65Minutes`, `TestSigninEvidenceRecreatedAfterTouch`,
  `TestSigninEvidenceSecondRecordRetired`, `TestSigninEvidenceConsoleRestarted`,
  `TestSigninEvidenceEveryFamily`, `TestSigninTouchTooRecent`,
  `TestSigninPasswordDoorTouchSkipsTooRecent`,
  `TestSigninPasswordDoorOnDirStore` (the exact caller census of
  `BumpChangeIndexPast` is Task 13's, once the finisher exists); plus
  the provision and edge tests above.
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** `go test ./internal/console/ -run Signin -count=1`;
  `go test ./internal/provision/ -run 'Signin|TestPlan9B8' -count=1`;
  `go test ./internal/edge/ -run SigninFarEdge -count=1`.
- [ ] **Step 4: Commit:** `console: sign-in touch and password-gate precondition`.

---

### Task 11: The floor arithmetic, the serving set and cap, the channel judge

**Markers:** `[SEC]` `[ROOT]` (`internal/edgesfile`).

**Goal:** §8, §6.3 cap, as functions: `s.signinFloorReads(ctx, rec)
(signinFloorView, *signinRefusal)` (pointers, boxes, serving and cap sets,
for the record's ETag) and the channel judge in `fleetFloorPublish`. The
lock that spans set's floor reads through its commit, and both
publication interleavings, are Task 13's (they need the real set).

**Files:** `internal/console/signin_floor.go` (new): pointers as
`fleetCreateFloorRefusal` (`fleetfloor.go:179`); boxes from
`edgesfile.ReadSnapshot` (`snapshot.go:259`) and `status.LoadBoxesComplete`
(`fleet.go:236`) by `lifetimesBoxFloor`'s rules (`lifetimes_floor.go:77`,
`:119`) plus `signinBoxAtFloor(m)` (the `fleetSizesBoxAtFloor` shape,
`fleetsize.go:58-67`); serves and may-serve by `provision.BoxServesRecord`
(`reconcile.go:613`) with `AcceptsInbound` (`snapshot.go:68`); the judge
inside `fleetFloorPublish` (`fleetfloor.go:109`), taking `signinFloorMu`
and refusing below the floor while any row is protected.
`internal/edgesfile/snapshot.go`: `PlacementView` carries whether
`placement` was present (additive, not on the wire).

- [ ] **Step 1: failing tests** (`internal/console/signin_floor_test.go`,
  production-written edges files and heartbeats, the reads' refusal): every
  §10 Floor case (pointers; every box; rollback; evidence 503s; ambiguous
  and future heartbeats; serving and cap sets including the home-boxed
  `ie` record with a no-`CARLOS_REGION` box, `accepts_inbound: false`,
  unknown pools, `null` placement, `[]`; the 32nd and 33rd account);
  `TestSigninChannelJudge` (a protected SQL row; every channel, no
  override); `internal/edgesfile`: `TestSigninPlacementPresence`.
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** `go test ./internal/console/ -run 'Signin' -count=1`;
  `go test ./internal/edgesfile/ -run Signin -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `console: sign-in floor reads, serving set, cap and judge`.

---

### Task 12: The list publisher, the drain and the renewal

**Markers:** `[SEC]` `[STORAGE]`.

**Goal:** §6.1, §6.2. Tests insert protected `signin_gates` rows in SQL;
the edge side is Task 7's exported mirror.

**Files:** `internal/console/signin_publish.go`, `signin_drain.go`,
`signin_renew.go` (new); publisher pattern `apidoorkeys.go:83` with a
one-slot channel instead of `mu.Lock()` (`:92`); `release.BumpSerial`
(`serial.go:51`); `wakeSigninDrain` (Task 8's hook) runs the drain at
once; one start-up serial bump. Workers `SigninDrain` (with its 5 s scan)
and `SigninRenew` through the registration checklist (both `claimRead`
with a log probe: off on a host-claim console), started in `startSignin`.
No mutation-classifier entry is added for `control/signin/` (R14).

- [ ] **Step 1: failing tests** (`internal/console/signin_publish_test.go`):
  `TestSigninPublishRefusedWhileUnstamped`, `TestSigninPublishReservesBeforePut`,
  `TestSigninDelayedRenewalLosesToDrain`, `TestSigninPublishRebuildsFromSQL`,
  `TestSigninDrainStampsReadsPublishesBumps`,
  `TestSigninDrainKeepsRowOnFailedCASOrBump`,
  `TestSigninDrainImmediateAfterRemoval`,
  `TestSigninDrainPicksUpOtherProcessRemoval`, `TestSigninDrainPausedAcrossRenewal`,
  `TestSigninReapCutoffPublished`,
  **`TestSigninRenewalAcceptance`** (the one owner of §10's renewal
  acceptance check: fake clock, Task 7's mirror with N = 32 and
  `g = 1 s`, worst-case backstop phase; zero, one and two consecutive
  failures, each taking its whole 10-second deadline, injected in turn in
  the slot wait, the publication mutex, the GET, the SQL reserve, the PUT
  and the `published_at` statement: an accurate edge admits throughout and
  the slack measured at the first successful GET of each new revision is
  **at least 62, 37 and 12 s**; three full-deadline failures: it stops
  admitting at `s + 5:00`, the closure is logged, and it admits again when
  the next success is read; three quick failures: only the invariant),
  `TestSigninRenewalBookkeepingFailureRetries`,
  `TestSigninRenewalRestartPublishesAndBumpsOnce`,
  `TestSigninRenewalHungAccountIsolated`, `TestSigninPublishNothingOnDirStore`,
  `TestSigninWrongModeBefore` (the cutover marker removed: renewal and
  gate-on publish nothing, the existing pass lapses at the admission
  limit, a removal is still published by the drain and refused in
  seconds, a restart back reopens),
  **`TestSigninClaimsConsoleFailsClosed`** (R14: a gate on and a member
  holding a valid pass; the same database, bucket and keys reopened as a
  claims console through `Reopen` with `OpenGated`, `HostClaim` and
  `ConfigureClaimRuntime`; the sign-in workers return at once with their
  log line and nothing is written to the bucket under `control/signin/`
  (a recording wrapper under the claim boundary); `HasAtomicConditionalPut`
  on the console's store is false; the edge keeps admitting the pass until
  the last list's admission limit and then refuses it, within 10 minutes
  of the last publish; a member removed meanwhile is **not** published,
  and the test asserts no publish was attempted, not a seconds bound),
  `TestSigninNoUnstampedPublishAfterKeyLoss`.
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** the checklist's runs;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `console: sign-in list publish, drain and renewal`.

---

### Task 13: Set, clear, the converge and the finisher; the legacy pass door

**Markers:** `[SEC]` `[STORAGE]`.

**Goal:** §4 "How set runs", "A repeated set", §5.2 converge and
completion, §7's legacy door. Set calls Task 10's judge and Task 11's
floor reads; **one lock owner, `signinFloorMu`, is taken before the floor
reads and held through the hold's commit**; the hold's SQL in
`signinSetHoldTx(ctx, tx *sql.Tx, ...)`; set's own claim cache
`s.signinClaims` (`internal/domains/claimcache.go`).

**Files:** `internal/console/signin_set.go`, `signin_finish.go`,
`signin_converge.go` (new). Routes `PUT`/`DELETE
/api/cli/apps/{account}/{app}/signin-gate` (closed to every service
credential; `closedDoors` 133 → 135) and `POST
/a/{sqid}/apps/{app}/signin-gate` (the `gate` parity row; refuses
`refuseAppNoBucket` without a bucket), through the registration
checklist. Off is owner-only: `requireFreshAuth` (`stepup.go:285`) last on
the form, in the session → CSRF → owner → step-up order of
`handleRemoveMember` (`ownership.go:32-40`); `apiStepUpOwnerOnly` on the
API. Audit through `s.audit` (`server.go:5123`): `set sign-in gate on
<app>`, `cleared sign-in gate on <app>`. The finisher sweep is worker
`SigninFinish`, started in `startSignin`. The legacy gate-pass door
(`apigatepass.go`) refuses when the record carries `signin` **or** the
app's row is protected in SQL, before the mint at `:99`. **Demo apps
(§22 item 1):** set refuses with 409 and the reviewed sentence, checked
in step 1 with the other shape refusals and again in the hold's record
re-read, when the record carries `Demo` (`internal/provision/provision.go:47`)
or the console registry's route for the record host is demo-marked
(`registry.Route.IsDemo`, `internal/registry/demo.go:5`); the row and the
record stay unchanged. **On a claims console** every sign-in route
answers 409 `claimSigninUnsupportedMsg` first (checklist).

- [ ] **Step 1: failing tests** (`internal/console/signin_set_test.go`):
  every §4 refusal item 1 to 14 through the door; set while legacy units
  drain; `TestSigninSetRefusesDemoApp` (a record-only mark and a
  route-only mark: 409, no row, record unchanged);
  `TestSigninRoutesRefuseOnClaimsConsole`; `TestSigninBumpPastCallers`
  (guard: `release.BumpChangeIndexPast` is called only from the touch's
  file and the finisher's); `TestSigninRepeatedSet`; `TestSigninSetOnDirStore409`;
  `TestSigninRestartOntoDirStoreZeroWrites`; `TestSigninRecordChangesUnderSet`;
  `TestSigninWholeHold`; `TestSigninSharedClaimCacheContention`;
  `TestSigninHoldConnectionOccupied`; `TestSigninHoldDeadlineRollsBack`;
  `TestSigninHoldWriteLockFromOtherConn`; `TestSigninHoldTxShapeGuard`;
  `TestSigninStepThreeItem9Fails409`; `TestSigninTooRecentRetryAfter`;
  `TestSigninSetAt65Minutes` (with `fx.advance`); `TestSigninFloorLockInterleavings`
  (hooks, both orders: a channel publication judged just before set and
  one judged just after the floor reads; one of them sees the other);
  contention: `TestSigninBusyWithinBound`, `TestSigninNoDeadlockConvergeSetDoor`,
  `TestSigninImportBodySetSucceeds`, `TestSigninExclusiveOnlyTryLock`;
  authorization: `TestSigninAuthzMemberOn`, `TestSigninAuthzMemberOffRefused`,
  `TestSigninAuthzOwnerOffFreshAuth`, `TestSigninAuthzBadCSRF`,
  `TestSigninAuthzLinkedAppRefused`, `TestSigninAuthzServiceCredentialClosed`;
  `TestSigninAuditSetAndClear`; legacy door:
  `TestSigninLegacyPassDoorRefusesSigninRecord`,
  `TestSigninLegacyPassDoorProtectedBeforeConverge`; completion:
  `TestSigninFinishOn`, `TestSigninFinishOff`, `TestSigninNewerGenWins`,
  `TestSigninBumpPastFailureKeepsPending`, `TestSigninFinisherStartingNoCause`,
  `TestSigninPassingRunClearsCause`, `TestSigninFinisherAlertAfter10m`,
  `TestSigninRenewalReopensDroppedSignin`, `TestSigninConvergeOneCallSite`,
  `TestSigninCrashMidConverge`; `TestSigninKeyLossOrdering`. The store
  that `openStore` builds is already pinned atomic by
  `TestOpenStoreAtomicConditionalPut` (`cmd/console/atomicput_test.go:15`);
  the done check runs it.
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** the checklist's runs;
  `go test ./cmd/console/ -run 'OpenStoreAtomicConditionalPut' -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `console: sign-in set, clear and finisher`.

---

### Task 14: Begin, authorize and the watch door

**Markers:** `[SEC]` `[STORAGE]` (single-use rows) `[REDIRECT]`.

**Goal:** §3.3, §3.5, §7 (console half). Uses Task 13 to make a gate
issuable.

**Files:** `internal/console/signin_flow.go`, `signin_watch.go` (new);
routes `GET /signin/begin`, `GET /signin/authorize` (parity rows
`console-only`; `perf-budgets.txt` skip lines), `POST
/api/cli/apps/{account}/{app}/instances/{host}/signin-pass` (closed to
every service credential; `closedDoors` → 136), through the registration
checklist. Membership through `Store.RoleContext` (`store.go:1583`); mesh
keys through `edgeproof.LoadKeys` (`internal/edgeproof/edgeproof.go:132`);
`domains.SplitUnderApps`; `next` through `signin.Next`. Audit on a
successful authorize: `signin`, `signed in to <h> (console, sid <sid>)`
(best effort).

- [ ] **Step 1: failing tests** (`internal/console/signin_flow_test.go`):
  `TestSigninBeginWritesNothing`, `TestSigninBeginNextNormalised`,
  `TestSigninLegHeadersConsole`, `TestSigninAuthorizeCookieIsolation`,
  `TestSigninAuthorizeMismatchedAttempts`,
  `TestSigninAuthorizeReplayAfterConsumption`,
  `TestSigninAuthorizeSingleUseAfterChecks`,
  `TestSigninAuthorizeVoucherUnderNextKey`, `TestSigninAuthorizeTwoAttemptCookies`,
  `TestSigninAuthorizeEachStepNeutralRefusal`,
  `TestSigninAuthorizeRedirectFromComponents`, `TestSigninAuthorizeStarting503`,
  `TestSigninAuthorizeWrongModeOrStore` (cutover `before`: neutral
  refusal; `DirStore`: neutral refusal), `TestSigninFlowRefusesOnClaimsConsole`
  (begin, authorize and the watch door answer 409
  `claimSigninUnsupportedMsg` before any other step, R14),
  `TestSigninAuthorizeAudit`,
  `TestSigninRemovalBetweenCheckAndMint`, `TestSigninWatchDoorPersonOnly`,
  `TestSigninWatchDoorStarting503`, `TestSigninWatchDoorPendingConflict`
  (409 with the cause while `done_gen < gen`).
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** the checklist's runs; `make parity-doc` leaves no
  diff; `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `console: sign-in begin, authorize and watch pass`.

---

### Task 15: The record-to-CLI contract; the settings section

**Markers:** `[SEC]` (what leaves the console) `[ROOT]` (the CLI decoder).

**Contract.** Two sources, never mixed:
- **From the record** (what the boxes enforce now): `gated` =
  `rec.Gate != "" || rec.SignIn != nil` (unchanged meaning for an older
  client: true for any gate); `gate_kind` = `"signin"` when `rec.SignIn`
  is set, else `"password"` when `rec.Gate != ""`, else `""`.
- **From SQL** (what the owner asked for), exactly the four values of
  §22 item 3: `signin_state` = `""` when the app has no `signin_gates`
  row (an ordinary password gate, or never gated), `"on"` (issuable:
  `state = 'on' AND done_gen = gen`), `"pending"` (`done_gen < gen`, either
  direction), or `"off"` (`state = 'off' AND done_gen = gen`).

**The direction of a pending change comes from `gate_kind`:** a pending
set reads `gate_kind: "password"`, `signin_state: "pending"`; a pending
clear reads `gate_kind: "signin"`, `signin_state: "pending"`. The settings
page and `carlos gate list` turn that pair into their own words
("switching on", "switching off"; `signin (pending)`). The three response types embedding `provision.Record`
(`instanceListRecord` `apiinstances.go:194`, `HiddenGate`/`Gated`
`:239-243`; `instanceGetRecord` `:1467`; `apiRecordView` `:1487`, built by
the free function `recordView` `:1516`) gain shadow fields for `signin`,
`gate_since` and `gate_index_gen` (always zero, so omitted) and
`gate_kind`. `recordView` stays a free function (record-derived fields
only), so `handleAPIInstanceCreate` and the other write doors need no
change. `signin_state` is on the list and get responses only, from one
`signin_gates` read per request.

**CLI decoder.** `apiInstanceRecord` (`apimode.go:3518`) gains `GateKind
string json:"gate_kind"` and `SigninState string json:"signin_state"` (two
code lines; `apimode.go` 4104 of 4120). An older console sends neither:
the CLI then treats a `gated: true` host as a password gate, as today.

**Files:** `internal/console/apiinstances.go`, `signin_views.go` (new);
`apimode.go`; `internal/console/templates/app_settings.html` (Task 1);
`TestConsoleStyleguideClassesExist` stays green.

- [ ] **Step 1: failing tests:** console: `TestSigninViewsHideEvidence`
  (list, get and every write door's JSON), `TestSigninViewsContract`
  (the literal JSON of list and get, five cases over the four values:
  ordinary password gate with no row (`""`); a pending set with the
  finisher paused (`"password"`, `"pending"`); on (`"signin"`, `"on"`); a
  pending clear (`"signin"`, `"pending"`); off (`""`, `"off"`)),
  `TestSigninViewsGatedKeptForOldClients`, `TestSigninSettingsShowsState`
  (directional wording from the pair); root package:
  `TestSigninDecoderContract` (the same five responses, and an older
  console's response with only `gated: true`, through the real decoder).
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** `go test ./internal/console/ -run 'Signin|StyleguideClasses' -count=1`;
  `go test . -run 'SigninDecoder' -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `console: sign-in gate in API views and app settings`.

---

### Task 16: The deploy watch for a sign-in app (CLI half of §7)

**Markers:** `[SEC]` `[ROOT]` `[REDIRECT]`.

**Goal:** `carlos deploy` and `carlos canary` keep watching a sign-in app.
Today both fetch a pass from `/gate-pass` through `instanceGatePass`
(`apimode.go:4130`), which reads 409 as `errGateOpen` (`:4137`).

**Which door, from Task 15's contract:** `signin_state == "pending"`
(exact comparison) → no pass; the host is not watched, with the reviewed
line (neither door issues while a change is pending: the legacy door
refuses a protected row, the watch door a row not yet issuable);
otherwise `gate_kind` `signin` → `signin-pass`; `password`, or an older
console's `gated: true` with no `gate_kind`, → `gate-pass` as today.

**Files:**
- `signinpass_cli.go` (new): `(*apiSession).instanceSigninPass` posting
  to `.../instances/{host}/signin-pass` (a B8 `key-site / lit:instances`
  unit); 200 → `__Host-carlos_signin=<P>`; 403 → `*gatePassRefused` with
  the people-only sentence; 409 → an error with the cause (never
  `errGateOpen`); 503 starting → a typed transient. `newWatchClient(kind)`
  builds both watch clients (today inline at `deploywatch.go:703` and
  `deploy.go:1796`): `Timeout` 10 s, `Transport` the package variable
  `watchTransport` (nil in production and in tests: `http.DefaultTransport`,
  which the tests replace, so the watch client and the CLI's console
  client, `planWarningTransport` over the default, `auth.go:415`, trust
  the same test CA), and for a sign-in
  target a `CheckRedirect` that in **header mode always stops at the first
  redirect** (`http.ErrUseLastResponse`), and in path mode follows only a
  redirect to the exact original https origin.
- Header decision (`deploy.go:1938`): for a sign-in target, a 3xx
  response that carries `X-Carlos-Version` equal to the awaited version
  counts as seen, so the version on the redirect itself is read (§7).
- **Retry.** The static watch stops fetching once: `passGatedTargets`
  (`deploy.go:1710`) keeps a host whose fetch failed transiently (a 503
  starting, a 429, a network error), and `watchVersion` re-fetches for it
  each sweep through the rollout watch's `gatePasses` (`deploywatch.go:764`,
  reuse `gatePassReuse`), until the watch's deadline.
- Target selection: `gatedHosts(recs)` becomes a map host → door choice;
  the three call sites `deploy.go:594-595` (inside `runDeploy`, 329 of 329:
  one helper call, net 0), `canary.go:676-677`, `deploywatch.go:702-708`.

- [ ] **Step 1: failing tests** (root package, **in process**: `runDeploy`
  and the canary and rollout paths driven as `deploy_e2e_test.go` does,
  with `useTempCredentials` (`auth_test.go:23`) and the `watchOrigin` seam
  (`deploy_e2e_test.go:179-186`); the stand-in edge and console are
  `httptest` TLS servers under a test CA, and `useSigninTLS(t)` replaces
  `http.DefaultTransport` with a clone that trusts it, for both CLI
  clients):
  `TestSigninWatchUsesSigninPass` (deploy, canary and rollout), 
  `TestSigninWatch409IsNotOpen`, `TestSigninWatchPendingNotWatched`,
  `TestSigninWatchServiceCredential403`, `TestSigninWatchStartingRetries`
  (503 then 200: the static watch gets its pass and sees the version
  before the deadline), `TestSigninWatchRedirectSameOrigin`,
  `TestSigninWatchRedirectCrossOrigin` (two TLS stand-ins; the pass never
  sent to the other origin), `TestSigninWatchHeaderModeOnRedirect` (only
  the first, redirect response carries the version); existing watch tests
  unchanged.
- [ ] **Step 2:** implement.
- [ ] **Step 3: Done:** `go test . -run 'SigninWatch|PassGatedTargets|InstanceGatePass|GatePasses|DeployWatch|WatchVersion|RolloutWatch|E2E.*Deploy' -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `cli: deploy watch fetches a sign-in pass for sign-in apps`.

---

### Task 17: CLI `carlos gate set -signin`, `clear -signin`, `list`; docs

**Markers:** `[ROOT]` (root CLI; no root read).

**Files:** `gate_cli.go` (`gateCommand` `:43`, `gateFlags` `:110`,
`runGateSet` `:120`, `runGateClear` `:184`, `printGateList` `:216`): a
`-signin` flag on set and clear, exclusive with a password; `list` prints
from Task 15's pair: `signin` (`gate_kind` `signin`, `signin_state` `on`),
`signin (pending)` (`signin_state` `pending`, either `gate_kind`),
`password` (`gate_kind` `password` and no pending row), and today's
output for an older console;
new code returns errors. `docs/site/cli.md` under `### carlos gate`
(`:2139`): the flag, what on and off mean (off makes the app public), a
fenced example. No parity change (a flag adds no subcommand; the `gate`
row changed once, in Task 13). `testdata/clireg-golden.jsonl` if usage
text changes.

- [ ] **Step 1: failing tests** (`gate_cli_test.go`): `TestSigninGateSet`,
  `TestSigninGateClear`, `TestSigninGateList` (password, pending, on, an
  older console), `TestSigninGateSigninAndPasswordExclusive`.
- [ ] **Step 2:** implement; docs.
- [ ] **Step 3: Done:** `go test . -run 'SigninGate|TestCLIGolden' -count=1`;
  `go test ./internal/docsite/ -count=1`; `go test ./internal/parity/ -count=1`;
  `go test ./internal/provision/ -run TestPlan9B8 -count=1`.
- [ ] **Step 4: Commit:** `cli: carlos gate set and clear -signin`.

---

### Task 18: End-to-end browser witness: the handbook signs in

**Markers:** none beyond its parts.

**File:** `internal/console/signin_e2e_test.go` (console tests already
import `internal/edge` and `internal/host`, e.g.
`internal/console/apiassets_home_test.go`).

**Fixture.** `newSigninFx(t, signinFxOpts{TLS: true})` for the console at
`https://console.test`; an edge built with `edge.New(reg, nil)` and then
`e.EnableStatic(fx.srv.cfg.Releases, fx.srv.cfg.ReleasePub, t.TempDir())`
(as `internal/console/demo_e2e_test.go:84` does), which turns on static
serving and builds and starts the sign-in mirror (Task 7; `edge.New`
alone only reloads the registry), behind its own
`httptest.NewUnstartedServer` started with `StartTLS` and a `tls.Config`
from the same `newSigninCA`, so it presents a leaf for
`<app>.<sqid>.<apps-domain>` (minted per `ServerName`, after the account
exists); `fx.addDial("*.<apps-domain>", edgeAddr)` adds the edge to the
fixture's dial table, so the replaced default transport trusts the CA and
dials `console.test:443` and the app host to the two listeners; one
`newBrowser` client with a cookie jar, so the `Secure`, host-only
`__Host-` cookies cross the real redirects between two hosts. The box side
is the registry row installed by the reconciler's pair compare; the serial
reaches the mirror through `(*Edge).SigninMirror().ObserveSerial`.

- [ ] **Step 1: write:** `TestSigninHandbookSignsIn` (password-gated
  static app; touch; `fx.advance` to exactly 65 minutes, set refused;
  just after, set passes; finisher completes; a member signs in through
  start, begin, key, authorize, callback and reads the page; a stranger
  gets the neutral refusal; the member is removed and refused within
  `4 s + g + 2·ceil(N/4)·g` on the fake clock; gate off makes it public and
  voids the pass); `TestSigninPurgeRecreateOldGid` (after purge the
  `signin_gates` row is gone (Task 8) and an old pass is refused on the
  recreated app); `TestSigninSubjectKeyNeverPublished`;
  `TestSigninRevocationLatencyUnderLoad`.
- [ ] **Step 2: Done:** `go test ./internal/console/ -run 'SigninHandbook|SigninPurgeRecreate|SigninSubjectKey|SigninRevocationLatency' -count=1`.
- [ ] **Step 3: Commit:** `signin: end-to-end handbook witness`.

---

### Task 19: Runbook

**Markers:** none.

- [ ] Add a "Sign-in gates" section to `docs/fleet-runbook.md`: set a gate
  when no console release is due (a restart restarts the wait); after
  recreating `control/changes.json`, restart the agents or wait one
  backstop; no `carlos route` bindings, DNS overrides or `Backing` on a
  sign-in app; remove a retired box's edges file; to downgrade the
  platform below the floor, clear every gate first; update the `carlos`
  CLI to the release that carries sign-in gates before gating an app that
  is deployed with `carlos deploy` (an older CLI reads the legacy door's
  409 as "gate open" and its watch times out).
- [ ] Commit: `docs: sign-in gate runbook rules`.

---

### Task 20: Root-read census card and overlay

**Markers:** `[ROOT]` — the census reviewer decides.

- [ ] **Step 1:** `make census-card`. Expect units in `internal/provision`,
  `internal/registry`, `internal/release`, `internal/edge`,
  `internal/gate`, `internal/host`, `internal/edgesfile`,
  `internal/domains`, the root package (`gate_cli.go`, `deploy.go`,
  `canary.go`, `deploywatch.go`, `apimode.go`, `signinpass_cli.go`,
  `accounts*.go`) and a new envelope for `internal/signin`.
- [ ] **Step 2:** CLAIMS in `$TMPDIR/signin-claims.tsv`: the edge's GET of
  `control/signin/revocations/<sqid>.json` (console-signed; unverifiable
  admits nobody); the record's new fields; the registry column; the mesh
  key already loaded; the CLI's new console door and redirect rule; the
  migration refusal; and, named as **moved code with no behaviour
  change**, the blocks extracted for the ratchet (the gate-POST block from
  `ServeHTTP`, `signinPairDiffers`, the `migrate` block). No new path a
  tenant, app or box agent can write is opened, run or followed by root.
- [ ] **Step 3:** `make census-propose NAME=signin-gate CLAIMS=$TMPDIR/signin-claims.tsv`;
  `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary|TestPlan9B8' -count=1` → PASS.
  Remove the CLAIMS file.
- [ ] **Step 4: Commit:** `census: overlay for the sign-in gate`.
- [ ] **Step 5:** brief Astra on the card and the diff against amadan's
  `main`; record the verdict on #280 with the reviewer and the tip.

---

### Task 21: Full gate, whole-branch review, CI, merge

**Markers:** whole-branch.

- [ ] **Step 1: Full gate once.** `go build ./...`, `go vet ./...`,
  `gofmt -l .`, `make test`, `make race`, `make code-health`,
  `make staticcheck`; cross-compile the five CI targets once
  (`.amadan/ci.d/20-cross@5:43-47`, built at `:56` with `CGO_ENABLED=0`):
  `darwin/arm64`, `darwin/amd64`, `linux/arm64`, `windows/amd64`,
  `windows/arm64`, each `go build ./...`. Confirm `SigninGateFloor` still
  names the release this branch will ship in; if not, update the constant
  and its pin (Task 3).
- [ ] **Step 2: Whole-branch review.** Astra, from the template, with spec
  rev 8.1 (§22 included) at the commit the branch carries, this plan
  (rev 4), the per-task verdicts and the census verdict. Stops at
  the first round with no P1; P2s fixed without a new round; P3s on the
  branch's follow-up list; a fourth round needs Paul.
- [ ] **Step 3: After the fixes, inside the same budget** (stopping rule
  1): give the reviewer the diff of every P2 fix that touches a security
  gate, root, a cache, production storage or a redirect (whether or not it
  is in the root-read census), and if a fix or the floor update touched an
  in-scope file, rerun `make census-card`, `make census-propose
  NAME=signin-gate CLAIMS=...` and the three census tests, and give the
  census reviewer the new card. Re-pin B8 for any changed write site.
- [ ] **Step 4: Describe and CI.** Push to amadan; `amadan branch describe
  carlos/platform signin-gate -body -` (what changes, why, how tested and
  reviewed); `amadan ci status carlos/platform -branch signin-gate` exit 0,
  including the five `20-cross@5` shards and `60-code-health`.
- [ ] **Step 5: Merge** on Paul's "say merge": `amadan branch merge
  carlos/platform signin-gate -squash -expect <full 40-char tip whose CI
  passed> -message "..."`, subject under 80 characters; read `main`'s
  run; post on #852.
- [ ] **Step 6: No release without Paul.** The feature is on in the first
  release that carries it. The release notes point at the runbook section
  (Task 19).

---

## Spec §10 coverage

| §10 group | Task |
|---|---|
| Pass (incl. old `gid` after purge and recreate) | 5, 8, 18 |
| Subject (incl. never in the bucket or on a box) | 5, 18 |
| Secret and key loss (incl. the edge-with-old-`gid` case and "no gate issuable before the stamp") | 8, 12, 13 |
| Seal | 5 |
| Browser binding | 6 (edge side), 14 (console side) |
| Edge (production-wired), incl. unreadable cookie 400 and queries not logged | 6 |
| Revocation list and mirror, renewal, DirStore, wrong mode, fleet ACL | 7, 12 |
| Removal ordering | 14 |
| Queueing | 8, 12 |
| Latency | 7, 18 |
| Console authorize | 14 |
| Set and clear (incl. legacy units drain, repeated set, store, record change, whole hold, too recent, the two-sided lock) | 13 |
| Demo apps (§22 item 1): set refuses a record-only or route-only mark; the edge admits nobody on a marked target, through both demo entries | 13, 6 |
| `signin_state` four values (§22 item 3) | 15, 16, 17 |
| Claims console fails closed (R14) | 8, 12, 13, 14 |
| Lifecycle mode and expiry | 9, 13 |
| Cap | 11 |
| Completion | 13 |
| Shape across writers | 2, 9 |
| Lock | 9, 13 |
| Password-gate precondition | 10, 13 |
| Floor | 11, 13 |
| Registry pair | 4 |
| Guards | 4, 8, 9 |
| Watch (person only, `iat` order, redirects stop) | 14, 16 |
| API views | 15 |
| CLI | 15, 17 |

Tests this plan adds beyond §10: the fixture self-test, the recovery hold
order through the production loops, the account-move refusals (three
paths, multi-object and identical-destination cases), the password door on
a DirStore, the immediate post-commit drain, the handler authorization
witnesses, the legacy door before converge, the views' contract and the
CLI decoder, the deploy-watch client tests, the reap and purge
dispositions, the demo-path cookie and leg cases, the audit lines.

## Not in this plan

Everything in spec §12 and §15. Round-7 spec P3s were taken into rev 8.

## Round 1 findings and their fixes

| Finding | Fix |
|---|---|
| Astra P1.1 / Fable P2-7, account moves | Task 9: `moveApp` refuses inside its transaction; `carlos accounts migrate` checks before any write (rev 3: see round 2); tests in `cmd/console` and the root package |
| Astra P1.2 / Fable P1-1, CLI half of §7 | Task 16: `instanceSigninPass` in a new file; kind-aware fetcher at all three watch sites; 409 is not open; redirect rule; header mode on the redirect |
| Astra P1.3, touch on DirStore | Task 10: the touch checks the store first; `TestSigninPasswordDoorOnDirStore` through the real handler |
| Astra P1.4, recovery lock level | Task 9: the shared hold at each of the three loop entries of `recoverLifetimes`, before any per-item lock; witness through the production loops |
| Astra P1.5, reap leaves gate rows | Task 8: `ReapAccount` deletes `signin_gates`; lists and revocations kept |
| Astra P1.6, B8 census | Global constraints and Task 2: the B8 layer; every task 2 to 17 re-pins and runs it |
| Astra P1.7 / Fable P2-3, inventories | The registration checklist in Global constraints, applied in Tasks 8, 12, 13, 14 |
| Astra P1.8 / Fable P3-2, API contract | Task 15 (rev 3: record-derived `gated`/`gate_kind`, SQL-derived `signin_state`) |
| Astra P1.9 / Fable P2-1, order | Lock, touch and floor tested as functions (9 to 11); set, clear and the finisher (13) before begin/authorize (14); door-level witnesses in 13 |
| Fable P2-2, unreachable helpers | `staleView` cases in `internal/provision`, `AssetsFor` in `internal/edge`; the mirror's exported surface in Task 7 |
| Fable P2-4 / Astra P2.5, code-health | Global constraints name every function and file at its allowance and the extraction each task makes |
| Fable P2-5, legs dispatch point | Task 6 (rev 3: every tenant path enumerated) |
| Fable P2-6, fixture | Task 8: `newSigninFx` |
| Fable P2-8, cross-compile and census rerun | Task 21 steps 1 and 3 |
| Fable P2-9, six §10 tests | Assigned; table "Spec §10 coverage" |
| Astra P2.1, browser boundary | Task 5's `signin.Next`; begin and callback tests; console leg headers; unreadable cookie 400 |
| Astra P2.2, key-loss witness and immediate drain | Task 13's `TestSigninKeyLossOrdering`; Task 12's `TestSigninDrainImmediateAfterRemoval` |
| Astra P2.3, handler authorization | Task 13's authz witnesses and the legacy door before converge |
| Astra P2.4, race selection and TLS browser | Task 7's `TestFastTickSigninMirrorLoop`; TLS plan (rev 3) |
| Astra P2.5, markers | Corrected; cross-compile shards in Task 21 |
| Astra P3 / Fable P3-1, P3-2 | Citations corrected; console view types named |
| Fable P3-3 to P3-9 | Taken (Task 1 blocks string tasks; markers; secret on the serve path; guard home; `TestSignin...` names; runbook file; e2e file named) |

## Round 2 findings and their fixes

| Finding | Fix |
|---|---|
| Astra P1.1, demo dispatch before the reservation point | Task 6 enumerates every path to tenant code in `ServeHTTP`: the sign-in point moves before the demo branch (`:2535`); the demo alias, demo traffic and path-remote helpers strip and 404 inside themselves; verified hops keep the cookies; `admitGate` strips the rest; a demo-marked target admits nobody; tests per path |
| Astra P1.2 / Fable P2-1, inventories | The registration checklist: `claimFixtures` for every route and worker, `worker` lines in `claim-routes.txt`, `jobPassFuncs`, `closedDoors` and its count (133 → 135 → 136), the `startClaimWorker` pattern in `cmd/console/main.go`, perf `skip` lines, `noBucketPostAllowed` or the 503; one done-check pattern for every declaring task, in `internal/console` and `cmd/console`; service roles for set and clear stated (closed, people only) |
| Astra P1.3, start-up wiring that compiles | Task 8: `(*Store).InitSigninSecret` exported; `startSignin` in `cmd/console/main.go` runs it before any worker; the fixture calls it; the `Reopen` option selects `OpenGated` before `Open`; plain claims cases use `newClaimCase` |
| Astra P1.4 / Fable P2-4, TLS | Global constraints "TLS": a test CA minting leaves per `ServerName`, `Origin` `https://console.test`, the default transport cloned with the CA and a dial map for `console.test` and `*.<apps-domain>`, restored in cleanup; `fx.advance` refreshes the heartbeat across the 65 minutes |
| Astra P1.5, checks before the code exists | The legacy gate-pass door is Task 13's alone; Task 11 tests the floor reads and the channel judge; the lock lifetime and both interleavings are Task 13's, through the real set |
| Astra P1.6, record-to-CLI contract | Task 15: `gated`/`gate_kind` from the record, `signin_state` from SQL; decoder fields in `apiInstanceRecord`; an older console falls back to `gated: true`; tests for the five states and an old response through the real decoder |
| Astra P1.7, static watch retry and header mode | Task 16: transient failures retried each sweep through `gatePasses`; header mode stops at the first redirect and reads its version; tests for 503-then-200 and a version only on the redirect |
| Astra P1.8, migration idempotency | Task 9: `refuseSigninRecords` before any destination write, in both modes, handing the validated bytes to the snapshot the copy reads; multi-object and identical-destination tests |
| Astra P1.9 / Fable P2-2, B8 | Tasks 3 and 16 classify their units; every task 2 to 17 runs `TestPlan9B8` |
| Astra P2, serial observation | Task 7: `ObserveSerial(int64)`, called only on a successful, unheld tick read; loop witness covers held and failed reads |
| Astra P2, app purge | Task 8: `forgetAppTx` deletes the app's `signin_gates` row; `TestSigninPurgeDeletesGateRow`; Task 18 asserts it before recreation |
| Astra P2, audit and log coverage | Audit lines in Task 1's inventory and asserted in Tasks 13 and 14; Task 6's `TestSigninLegQueriesNotRecorded` against the request recorder, analytics and the log |
| Astra P2, review and merge evidence | Task 21: every security/storage P2 fix diff goes to the reviewer; `amadan branch describe`; `merge -squash -expect <full tip>` |
| Fable P2-3, Task 16 harness | Task 16: in process with `useTempCredentials` and `watchOrigin`, a `watchTransport` seam in `newWatchClient`, TLS stand-ins |
| Fable P2-5, queries in the access log | Task 6 (above) |
| Fable P3-1 | Task 4 cites `remote_dispatch.go:182`, `:405-406`, `remoteRequest` `:11`, `forwardShape` `:104`/`:124`, `ForwardForbidden` `:148` |
| Fable P3-2 | All `Gated()` conversions in Task 4, with the named allowlist of sites that tell the two gates apart |
| Fable P3-3 | Task 4's broad regression run stated as the exception |
| Fable P3-4 | Task 7: `(*Edge).SigninMirror()`, built by `enableStaticFromEnv`; host wiring in the ready callback |
| Fable P3-5 | The fixture calls `InitSigninSecret`; Task 1 blocks Task 8 |
| Fable P3-6 | Task 13 cites `TestOpenStoreAtomicConditionalPut` |
| Fable P3-7 | Task 15/16: the door choice for the pending states; `recordView` unchanged |
| Fable P3-8 | Task 15 adds the decoder fields |
| Fable P3-9 | The `gate` parity row changes once, in Task 13 |
| Fable P3-10 | Task 20's CLAIMS name the moved blocks |
| Fable P3-11 | `afterMemberRemoved` `:453`; recovery `:61`, `:83`, `:94` |
| Fable P3-12 | Task 19's runbook line on the CLI version |

## Round 3 findings and their fixes (R14: applied, no further round)

| Finding | Fix |
|---|---|
| Astra P1.1, removal publication after a claims-mode restart | Ruled by Paul (R14): claims mode is outside v1. Stated in the header: the claim boundary store is not atomic-marked, so every sign-in writer writes nothing; issuance refuses, renewal stops, lists expire, apps close within 10 minutes; removal publication is not guaranteed there and is not attempted. No mutation-classifier entry for the list object. Task 12's `TestSigninClaimsConsoleFailsClosed` builds the claims console as `serve` does (`OpenGated`, `HostClaim`, `ConfigureClaimRuntime`) and asserts exactly that; every sign-in worker is off on a claims console (log line and probe) and every sign-in route answers 409 `claimSigninUnsupportedMsg` first |
| Astra P1.2 / Fable P2-2, demo | Task 6: the first demo entry, `handleDemoRequest` (`edge.go:2392`, `demo.go:107-120`), runs `signinDemoGuard` before it can serve app traffic, as do `serveDemoAPIAlias` and `serveDemoTraffic` at its entry; tests through both entries. Task 13: set refuses a record-only or route-only demo mark with 409, row and record unchanged (`TestSigninSetRefusesDemoApp`); Task 1 has the sentence; coverage row added |
| Astra P1.3, legs answered on the wrong box / Fable P3-2 | Task 6: the sign-in point answers locally only when `e.servesExactly(host)` (`edge.go:2029`); a catch-all or alias selection goes on to `serveNameOwner` or the backhaul; `TestSigninLegsGoToExactOwner` with a local catch-all and a remote exact owner |
| Astra P1.4, probes for read and non-app fixtures; refused routes | Registration checklist: every sign-in worker is `claimRead` with its paired `claimLogWorkerProbe` (`claimProbeCensus`, `claim_invariant_probes_test.go:234`); every route is a `refused:` fixture with `claimSigninUnsupportedMsg`, added to `claimUnsupported` (`claim_invariant_test.go:120`) so 409 is its accepted status; the probe census is in the done check |
| Astra P1.5 / Fable P3-3, TLS fixture | `fx.ts.URL` and `Config.Origin` are both `https://console.test`, so `signUp`'s OAuth assertion, `sessionToken`'s jar lookup, `fx.u` and `signInPaul` work unchanged; `fx.addDial` for hosts added later; the CLI's console client and the watch client both use the replaced default transport (`useSigninTLS`); Task 18's edge gets static serving and a running mirror through `EnableStatic` |
| Astra P1.6 / Fable P2-1, `signin_state` values | Exactly §22's four values (`""`, `"on"`, `"pending"`, `"off"`); the direction comes from `gate_kind`; Tasks 15 to 17 and the watch compare `"pending"` exactly; literal-JSON tests through list, get and the CLI decoder |
| Astra P1.7 / Fable P3-7, `SetGate` callers | Task 4 lists every caller (production 3, tests 21 calls in 10 files) and migrates them with an explicit `""`; a `-run '^$'` compile check over the three test packages |
| Astra P1.8, two done checks | Task 9's migration refusal test runs through the existing subprocess harness (`sharedCarlos`, as `accounts_record_sequence_test.go:272`), since `runAccountsMigrate` exits through `log.Fatal` (`accounts.go:416`); `TestSigninBumpPastCallers` moves to Task 13, after the finisher exists |
| Astra P2, renewal acceptance owner | Task 12's `TestSigninRenewalAcceptance` owns it, with Task 7's mirror: minimum slack 62, 37 and 12 s at the first GET, closure and recovery after three full-deadline failures; Task 7 keeps only the edge's first-GET bound |
| Astra P2 / Fable P3-1, spec revision | Header and Task 21 cite spec rev 8.1 with §22 |
| Fable P2-3, deploy e2e pattern | Task 16's done check runs `E2E.*Deploy` and the existing watch tests by name (`PassGatedTargets`, `InstanceGatePass`, `GatePasses`, `DeployWatch`, `WatchVersion`, `RolloutWatch`), not the broad `Canary` |
| Fable P3-4, patterns | Task 6: `TestSigninSplitUnderApps` and `-run 'Signin|Namespace'` in `internal/domains`; Task 4: `PathSelect` dropped; Task 16: `Canary` dropped |
| Fable P3-5, line numbers | `routeDecls` `:97`, `linkedPolicies` `:47`, `jobLabels` `:299`, `claimWriterReasons` `:224`, `apiInstanceRecord` `:3518`, recovery `:62`, `:82`, `:95`, `serveDemoTraffic` `:128` (guard at entry) |
| Fable P3-6, `migrate` extraction | Global constraints and Task 8: move statement strings from the lists at `store.go:172`, `:561`, never an `Exec` loop, so `db-no-context` gains no site |
