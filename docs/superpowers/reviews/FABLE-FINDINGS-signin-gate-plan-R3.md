# Fable findings: sign-in gate implementation plan, round 3 of 3

Reviewed: `docs/superpowers/plans/2026-12-07-signin-gate-plan.md` (revision 3)
against `docs/superpowers/specs/2026-12-07-signin-gate-design.md` (rev 8.1,
including §22) and the code at `ddf14e7172ec60d32794d9597cc11c3a6c59a60d`
(branch `signin-gate`).

How I checked: read plan rev 3 whole, spec §3, §3.2, §3.7, §3.8, §4 (the
refusal list), §5.1, §5.3, §7, §9 and §22, the rev 8 to rev 8.1 spec diff, and
my round 1 and round 2 files. Opened every file:line cited below. Checked each
done-check `-run` pattern against the test names in its package. No test was
run. I did not read Astra's round 3 findings.

## Round 2 disposition (my own P2s; there was no P1)

| Round 2 finding | Now |
|---|---|
| P2-1, seven console inventories and three empty done-check patterns | **Resolved.** The registration checklist names all seven, and one done-check pattern covers every declaring task (8, 12, 13, 14) in `internal/console` and `cmd/console`. Every test name in that pattern exists. The three sign-in CLI doors are closed doors, and `walkClosedDoors` (`internal/console/svcroutes_test.go:1934-1964`) fills `{account}`, `{app}` and `{host}`, so they need no new wildcard. |
| P2-2, B8 re-pin list missed Tasks 3 and 16 | **Resolved.** Both are classified, and the done checks of Tasks 2 to 17 run `TestPlan9B8`. |
| P2-3, Task 16's tests could not run in the named harness | **Resolved.** In process with `useTempCredentials` (`auth_test.go:23`) and `watchOrigin` (`deploy_e2e_test.go:179-186`); both clients built by `newWatchClient` over a `watchTransport` seam. One done-check pattern is wrong: new P2-3. |
| P2-4, the fixture's TLS option broke the shared helpers | **Resolved** in design (a per-test CA, the default transport replaced, a dial map). Two details are left unsaid: P3-3. |
| P2-5, key and callback queries in the access log | **Resolved.** `TestSigninLegQueriesNotRecorded` and the scrub in `requestResponse` (`internal/edge/reqrecords.go:41-45`); the sign-in point (`edge.go:2535`) is ahead of the guard (`:2955-2957`). |

## P1

None.

## P2

### P2-1. `signin_state` has five values in the plan and four in the spec [contract: §22 item 3]

**Tasks:** 15, 16, 17.

**Evidence.** Spec §22 item 3 (`:3351-3355`): the views report `signin_state`
as `""`, `"on"`, `"pending"` or `"off"`. Plan Task 15 defines `""`, `"on"`,
`"on (pending)"`, `"off (pending)"`, `"off"`. Task 16 picks the door from
"`signin_state` ends in `(pending)`", and the tests of Tasks 15 and 17 pin "the
same five responses".

**Failure.** The wire contract between the console and the CLI differs from
the spec. The plan says the spec wins and the builder reports the difference,
so Task 15 stops on it, or ships values a spec-following reader does not
expect.

**Fix (either, both are text only).** Take the spec's four values: a pending
change is `"pending"`, and its direction is already in `gate_kind` (`password`
is a pending set, `signin` is a pending clear); Task 16's rule becomes
`signin_state == "pending"`, and the tests pin four states. Or the author
amends §22 item 3 to the five values. The first needs no spec edit.

### P2-2. The set-time refusal of demo apps is in no task [coverage: §22 item 1]

**Tasks:** 13, 1 (and the §10 coverage table).

**Evidence.** Spec §22 item 1 (`:3343-3347`): "Set refuses with 409 on any app
whose record or route is demo-marked; the edge also admits nobody on a
demo-marked sign-in target (defence in depth, plan Task 6)". The plan has only
the edge half (Task 6, `TestSigninDemoTargetAdmitsNobody`). Task 13's tests are
"every §4 refusal item 1 to 14", and Task 1's inventory is "§4 items 1 to 14":
neither has the demo refusal or its sentence. "demo" does not appear in Tasks
1, 13 or the coverage table. The console can read the mark from the record
(`Record.Demo`, `internal/provision/provision.go:47`).

**Failure.** A member can set the gate on a demo app. The edge then shows the
Sign-in page and admits nobody, so the app is cut off for everyone with no
refusal telling the member why. The spec asks for the refusal at set.

**Fix.** Task 13: set refuses with 409 when the app's record carries `Demo`,
checked with the other shape refusals; add `TestSigninSetRefusesDemoApp`
through the door. Task 1: add the refusal sentence to the inventory. Add the
row to the coverage table.

### P2-3. Task 16's done check does not run the deploy end-to-end tests [done check]

**Task:** 16.

**Evidence.** The pattern is `'SigninWatch|GatePass|DeployWatch|Canary|DeployE2E'`.
No test in the root package matches `DeployE2E`: the tests are
`TestE2EStaticDeployThroughConsole`, `TestE2EDeployThroughConsole` and
`TestE2EStaticDeployMintsPlatformHost` (`deploy_e2e_test.go:77`, `:266`,
`:471`).

**Failure.** Task 16 rewrites the pass fetcher inside `runDeploy` (at its
allowance) and both watch clients. The existing tests that drive that path
through a console are not run before the task's own review; a break shows
first in Task 21.

**Fix.** Replace `DeployE2E` with `E2E.*Deploy`.

## P3

1. **Spec revision.** The plan's header says "rev 8 (commit `629936b5d`)" and
   Task 21 gives the reviewer "spec rev 8". Both should say rev 8.1, and the
   reading list should include §22.
2. **Task 6, where the leg 404 is answered.** The sign-in point sits before
   `routeHAIngress` (`edge.go:2582`) and `serveNameOwner` (`:2590`), and
   answers 404 for a leg path on any row with `ok`. `ok` is wider than "this
   edge holds the host's row" (spec §9, `:2518-2521`): a catch-all or an
   attached alias also selects, and `nameOwnerVerdict` then sends the request
   to the owner (`internal/edge/pathhop.go:173-216`). The v1 shape keeps a
   sign-in host away from those cases, so I found no reachable failure. Say
   it anyway: the 404 is given only when `e.servesExactly(host)`
   (`edge.go:2029`); otherwise the request goes on to the hand-off, as the
   `!ok` case does.
3. **TLS fixture, two details.** (a) The shared helpers build URLs from
   `fx.ts.URL` (`fx.u`, `server_test.go:207`; `signInPaul`, `:499`), which is
   the listener's `https://127.0.0.1:<port>`. For them to "work unchanged" the
   fixture must set `fx.ts.URL` to `https://console.test`; otherwise the
   request carries no server name for `GetCertificate`, and the cookies land on
   the wrong host. (b) The dial map names the edge listener, which Task 18
   creates after the fixture is built; give the fixture a method that adds a
   dial entry. `TestSigninFixture` would catch (a).
4. **Done-check patterns.** `go test ./internal/domains/ -run Split` (Task 6)
   and `PathSelect` in `internal/edge` (Task 4) match no test. `Canary` in the
   root package (Task 16) matches 35 tests and `Gate` in `internal/host` (Task
   4) matches 101; the second is the stated exception, the first is not.
5. **Line numbers that drifted.** `var routeDecls` is `routedecls.go:97`;
   `var linkedPolicies` `linkedpolicy.go:47`; `var jobLabels` `jobs.go:299`;
   `var claimWriterReasons` `claim_invariant_test.go:224`; `apiInstanceRecord`
   `apimode.go:3518`; the recovery loops' first locks
   `lifetimes_recovery.go:62`, `:82`, `:95`. `serveDemoTraffic` starts at
   `demo_traffic.go:128`; `:358` is one of its two proxy calls (the other is
   through the activator at `:354`), so the strip goes at the function's
   entry.
6. **Task 8, the `migrate` extraction.** `(*Store).migrate` has a
   `db-no-context` allowance of 2 (`.amadan/code-health.tsv:1687`), counted per
   function. Move statement strings into the helper (the lists at
   `internal/console/store.go:172` and `:561`), not the `Exec` loops (`:555`,
   `:699`), or the helper is a new site with no allowance.
7. **Task 4, `SetGate`'s new argument.** Ten test files call `SetGate`
   (six in `internal/edge`, two in `internal/host`, two in
   `internal/registry`). All are in packages Task 4's done check runs; name
   them in the files list so the change is not a surprise.

## What is right

§22 items 2 and 4 are followed: set and clear are closed doors with the pinned
count raised (133 to 135, then 136, `svcroutes_test.go:1979`), and `AssetsFor`
is cited at `homemap.go:1432`. Task 6's table of every path to tenant code
matches `ServeHTTP` line for line (`:2521`, `:2530-2537`, `:2579`, `:2582`,
`:2590`, `:2617`, `:2634`, `:2980`, `:3003`). The start-up wiring compiles
against the test that guards it (`cmd/console/claimworkers_started_test.go:27`,
`:35`). The migration refusal sits before the first write and feeds the bytes
the copy uses (`accounts.go:402-415`, `:919-921`; `accounts_sealed.go:21-34`).
Order, markers, census, `docs/site/cli.md`, copy review, the five cross-compile
targets, the whole-branch review and "no release without Paul" are present.
Nothing is added that the spec does not ask for.

## Verdict

**READY AFTER FIXES**

No P1. Three P2s, all edits to the plan's text: one contract value set, one
refusal with its test and string, one done-check pattern. None changes the
task order or the design, so they need no further round.
