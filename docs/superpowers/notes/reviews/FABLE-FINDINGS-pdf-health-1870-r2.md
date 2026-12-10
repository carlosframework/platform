# Fable findings: pdf-health-1870, round 2

Reviewer: Fable 5.2 (claude CLI), commit 872bdabfd8b328e64b4143cf0e24769bbcc88746, brief
`REVIEW-BRIEF-pdf-health-1870-r2-fable.md`. Verbatim below; dispositions at the end.

---

# Fable review: pdf-health-1870, round 2 (tip 872bdabfd)

No P1. One P2: the branch no longer lands on current `origin/main` without re-layering the write census. This was a source-only review; I ran no tests, as instructed.

## Round-1 P2 dispositions

- **P2-1 (GET health skipped the demo refusal): resolved.** `apipdfhealth.go:35-40` applies `demoMutationRefusal` on GET and HEAD; POST gets it in `apicli.go:89-94`. `TestPDFHealthDemoAppParity` covers both methods.
- **P2-2 (counts from separate snapshots): resolved.** `pdfrenders.go:90-124` runs all three queries on one read-only transaction with one cutoff. `apisystem.go:263` finishes it before the engine probe.

## P1

None.

## P2

**1. Write census: the branch is layered on a base that main has moved past.**

- **Problem:** `origin/main` is now 51153c90e, one commit past the brief's base ef59b8396. That commit added `attachNoSilentStaticWriteCensusInventory` and pointed the census at it. This branch points the same line at its own layer, which is built on the older one.
- **Evidence:**
  - `internal/provision/plan9_b8_census_test.go:369` on the branch reads `pdfHealth1870WriteCensusInventory()`; the same line on `origin/main` reads `attachNoSilentStaticWriteCensusInventory()`.
  - `internal/provision/pdf_health_1870_census_test.go:31` has `base := logshipHourCutWriteCensusInventory()`, and lines 5-6 call that "main's newest layer".
- **Failure scenario:** the squash conflicts on line 369. If it is resolved by keeping the branch's line, main's re-pin of `Server.attachDomainAs` is dropped and `TestPlan9B8RecordWriteCensus` fails on main.
- **Fix:** bring main in, set line 31 to `base := attachNoSilentStaticWriteCensusInventory()`, keep line 369 as the branch has it, and update the header comment. The two re-pinned digests should be unchanged, since 51153c90e touches neither `routedecls.go` nor `linkedpolicy.go`; confirm with the package's census test.
- **Fault family:** the record-write census is one linear chain, and every layer sits on main's newest.

The two-dot diff also shows `recordedRouteHost` and its tests as deleted. That is the same main commit, not this branch; the three-dot diff contains none of it.

## P3

- **Stats query cost.** `GET /api/cli/system/pdf` now scans the 24-hour window three times (`pdfrenders.go:95-122`). `outcome = 'refused' AND at >= ?` can only use `pdf_renders_by_age` (`store.go:397`), and the by-source GROUP BY sorts every refused row. Unknown-route refusals are recorded before the limiter (`apipdf.go:149-153`), so a credentialed caller can inflate that window; it could on main too. Operator-only and bounded by 24 hours, so a follow-up at most.
- **Refused rows with no reason.** If `proxy.ServeHTTP` returned without calling `ModifyResponse` or `ErrorHandler`, the row would keep `Outcome: refused` with reason "" (`apipdf.go:113`, `127-129`). I found no such path, and the CLI would print "reason not recorded". Initialising the outcome to `failed` after `acquire` would remove the case.
- **`--json` and C1 controls.** `system.go:935` writes the console's bytes unfiltered. Go's JSON encoder escapes C0 controls but not U+0080–U+009F, so a credential name carrying one would reach the terminal. This matches the existing `--json` commands (`explain_cmd.go:77`, `geo_cmd.go:60`); the stored route is printable ASCII and unaffected.
- **Abandoned waiter.** A waiter whose context is cancelled gets `ctx.Err()`, which the handler turns into `not_answering` (`apipdfhealth.go:76`, `:44`). Only a client that has already hung up sees it.

## Checks that passed

1. **Authentication parity.**
   - Both patterns are Service-only and `linkedRefuse` (`routedecls.go:1262-1263`, `linkedpolicy.go:297-298`).
   - The handler's first act is `apiAccountApp` (`apipdfhealth.go:27`), so another app's credential and another account's token get the render's 404.
   - `%68ealth` decodes to the health handler, which proxies nothing. `health/` and `health%2Fx` fall to `{route...}`, where the escaped-path split refuses them (`apipdf.go:144-153`). No allowlist bypass.
2. **Cost.**
   - The health handler never calls `acquire`, `pdfPlanCheck` or `recordPDF`.
   - The engine sees one probe per 10 seconds, failures included (`apipdfhealth.go:66`, `91-95`), bounded at 3 seconds for both requests (`:99`).
   - A panic caches `errPDFEngineCheckUnfinished` and still closes the channel (`:91-95`, `:102`).
3. **`pdfEngineCheck`.**
   - All fields are read and written under `mu`, and `probing` is cleared before `close(done)`, so no waiter sleeps forever.
   - The cache is keyed on the address, and a negative age is rejected (`:66`).
4. **Reasons.**
   - All nine refusal paths set one: `apipdf.go:151, 158, 164, 169, 175, 186, 269` and `pdflimit.go:118-133`.
   - The deferred clear runs after the abort and watchdog overrides (`apipdf.go:119-129`), so no non-refused row keeps a reason.
5. **Stored route.**
   - Printable ASCII only, at most 100 bytes (`apipdf.go:82-93`); the CLI strips controls again in its local `clean` (`system.go:943-950`).
   - Nothing else reads `route`: `AccountPDFRenders` counts `rendered` rows only (`pdfrenders.go:46`).
6. **Migration.**
   - A constant-default `ADD COLUMN`, guarded for a second start (`pdfrenders.go:16-24`).
   - The old column-named INSERT still works, per `TestPDFRendersReasonMigration`.
   - The INSERT stays under `withMailAppSQL`, and the gate keys on `account` and `app` (`store_gate.go:258`).
7. **CLI.** Absent lists print nothing (`system.go:972`, `:980`); `--json` prints the body as received (`:935`).

## Census verdict, envelope `.`

**APPROVE** at 872bdabfd.

- `system.go:919-940`: one new boolean flag, and the body is printed. No new read, exec or path.
- `system.go:970-988`: formats the decoded fields through the control-stripping `clean` (`:943-950`).
- `system_pdf_api.go:48-68`: the same fixed GET of `/api/cli/system/pdf`, the same status check and decode; it also returns the body.
- `system_pdf_copy.go:6-34`: static strings and a map lookup.

Root opens, runs, queries and follows nothing new, and no check is weakened.

Record-write census: no record write is added. `handleAPIPDFHealth` writes no record, bucket object or row (`apipdfhealth.go:26-49`), and the two `linkedPolicies` entries are refusals. The re-pins are justified, but the layering needs P2-1.

**READY AFTER FIXES**

---

## Dispositions (author)

No P1, so the review stops here (AGENTS.md, Stopping rules 1).

- P2-1 (write census layered on a superseded base): fixed. Main (51153c90e)
  is merged in, `pdfHealth1870WriteCensusInventory` now builds on
  `attachNoSilentStaticWriteCensusInventory`, and line 369 keeps the branch's
  layer. Both re-pinned digests are unchanged; `TestPlan9B8RecordWriteCensus`
  and `TestPlan14RootReadCensus` pass on the merged tree.

## P3 follow-ups (not started; none starts a round)

1. Stats query cost on a large 24-hour refused window (an index on
   `(outcome, at)`, or one pass).
2. Initialise the row outcome to `failed` after `acquire`, so a proxy return
   with no callback can never leave a refused row with no reason.
3. `--json` passes U+0080-U+009F through, as the other `--json` commands do.
4. A waiter whose caller hung up reports `not_answering`; only a client that
   is already gone sees it.
