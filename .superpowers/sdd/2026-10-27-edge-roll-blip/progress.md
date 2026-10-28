# SDD ledger — plan: docs/superpowers/plans/2026-10-27-edge-roll-blip.md

# edge-roll-blip progress (#434 part B)

Controller started 2026-10-27 (overnight). Finish line: MERGE-READY. No merge/release/roll/infra.

## Phase
- [x] 1 Spec (child) ae035edf  -> docs/superpowers/specs/2026-10-27-edge-roll-blip-design.md
- [ ] 2 Spec review (Astra, max 3 rounds) -- STOPPED at R2, stopping rule 2 (2026-10-28)
- [ ] 3 Plan (child) -> docs/superpowers/plans/2026-10-27-edge-roll-blip.md ; amadan tasks
- [ ] 4 Build (SDD)
- [ ] 5 Whole-branch Astra review
- [ ] 6 Merge origin/main, push, CI green, handoff, #434 reply

## Review round history
- Spec R1 (brief e0b2877a): NOT READY, 2 P1 (rollback compatibility; restart admission), 4 P2. Revised 6e029fd9.
- Spec R2 (brief dad8843b): NOT READY, 1 P1 (INV-R guard reads failed status query as inactive; SAME FAMILY as R1 P1 -> rule 2), 1 P2 (D10b readmission allowance ignores probe timeout/sequential probing; same family as R1 admission P1). All R1 P2s resolved.

## Decisions
- D1 carlos-edge.socket (not fd store: stop+start loses store; store handed to old binary on rollback)
- Rollback: old appliers disable --now added units; ExecStartPre edge-socket-check refuses old binary at socket start
- Residual: off-road manual downgrade w/o reboot = dark (row 14); morning notes
- D10 loopback TCP dial hold 13s (same as unix upstream window)
- R1 fix: INV-R enforced by carlos-edge.service.d guard drop-in (stops socket if binary fails edge-socket-check) + socket ExecStartPre gate; activation is TWO-STEP on existing boxes (roll 2 switch-over, roll 3 first 0-refused). Fresh boxes at once. Decision for Paul.
- D10b probed local routes held: 13s + rise_after*interval, cap 30s
- boxes systemd 257 (Debian 13 arm64)

## Open items / resume note
STOPPED (rule 2). Choice posted on #434 2026-10-28:
 1. fix INV-R in one place (fail-closed guard via systemctl show + guard simulation), D10b P2, then spec R3 (last)
 2. cut socket activation: ship only D10/D10b local-upstream hold + listener log line
 3. refuse up front: 2 now, socket later behind a rollback version floor
 Recommended 2 then 3. Resume: on Paul's pick, revise spec accordingly (R3 is the last round if option 1;
 options 2/3 shrink scope -- a cut spec still counts as round 3 of this design), then plan, build, branch review, CI.

## RESUMED 2026-10-28: Paul ruled "2 then 3" (#434)
Scope now: local-upstream hold (D10 loopback dial hold 13 s; D10b probed local routes wait for readmission, R2 P2 timing fix) + startup log line reworded for no-socket build. NO socket, no unit/root/updater/rollback change. Socket design -> "Later: option 3" section, not built.
Next: spec revision -> Astra R3 (FINAL; P1 => stop, post cut, no R4) -> plan -> SDD build -> witness (restart local upstream under load via edge, count 502/503) -> branch review -> merge main -> CI.

## Spec R3 + plan
- Spec R3 (brief 70a10389, FINAL): READY AFTER FIXES, 0 P1, 4 P2 (hold deadline bounds each dial; witness isolation; D8 empty-addr normalization + bound addr; wake-wait claim). P2s applied 91e351a1. Plan 9476af66. amadan tasks 925-930.

## SDD preflight scan
| Pair/task | Produces -> consumes | Found |
|---|---|---|
| T1->T2 | newEdge, localHold, noHold, defaultLocalHold | consistent |
| T1->T3 | retryLocalDial, localDialHold | consistent |
| T1->T4 | localHold{dial,cap,probe,dialer}, isLocalUpstream, newEdge | consistent; T4 changes newEdge to build newProberSet(hold) |
| T2->T4 | runRestartWitness, witnessStats; T4 adds `probed` subtest | consistent |
| T1/T4/T5 share edge.go | different regions (tcpProxy/New; multiProxy/newProberSet; RunWithActivatorReady listen) | no overlap |
| T1 self | tests vs code agree; Step 6 only covers internal/edge callers | gap: external edge.New callers (root e2e_test.go, deploy_e2e_test.go, dbforward_e2e_test.go, internal/host/*, internal/fleetapi, internal/domains) |
| T2 self | negative control per-instance, no global mutation | ok (R3 P2) |
| T3 self | ok | ok |
| T4 self | formula defaults 19 s matches spec | ok |
| T5 self | ok | ok |
| T6 | cross-compile builds | ok |
- Ruling: T1 implementer greps the external edge.New callers for routes that expect a fast failure on a refused loopback addr, runs those tests (targeted -run) and reports durations; fix only if one now fails or slows by the hold — why: plan left it to CI, a CI timeout would cost a round trip — cost if wrong: one extra test run.
- Ruling: per-task review is a Sonnet task reviewer (spec + quality), not Astra/Opus — why: AGENTS.md rule 3 reserves Astra/Opus per-task review for risk areas (none here), SDD needs a task gate — cost if wrong: a defect caught later in the whole-branch Astra review.
- Ruling: go test runs with the Bash sandbox off (read-only go cache, unix socket() refused in sandbox) — cost if wrong: none.

## SDD tasks
Task 1: complete (commits e6ad40aa..0d6dc493, review clean)
Task 1: minor (deferred): applessroute_test.go `deadAddr` var now names a hang-up server (rename hangupAddr)
Task 1: minor (deferred): 100 ms timing windows in TestNonLoopbackAddrRouteFailsAtOnce / TestLocalHoldOffKeepsInstant502 may flake under load
Task 1: minor (deferred): cut && !retryable -> errHoldExpired also catches an unrelated non-retryable error at the deadline (filed as timeout)
Task 1: note: external test fixture TestErrshipAppLessRouteWritesNothing changed refused -> hang-up (52 s -> 0.14 s); reviewer judged purpose intact
Task 2: complete (commits 8116b09b..0f2ae3b2, review clean)
Task 2: witness run: tcp gap=1.504s req=2738 502=0 503=0 other=0 max=1.506s; unix gap=1.502s req=2813 0/0/0 max=1.508s; tcp-hold-off 502=2181
Task 2: minor (deferred): duplicate pass checks tcp/unix -> checkWitness helper
Task 2: minor (deferred): no "was held" floor (max >= gap/2) so unix could pass vacuously
Task 2: minor (deferred): p50/p99 over all requests hide the hold; add held=<n> count
Task 2: minor (deferred): CARLOS_RATE_LIMIT env could turn witness load into 429s; pin e.rateMode = RateOff per Edge
- Ruling: Task 4 folds Task 2's four witness minors in (it edits the same file and adds the probed subtest) — why: cheap hardening before a third copy of the checks — cost if wrong: a slightly larger Task 4 diff.
Task 3: complete (commits 81528751..af1172dd, review clean)
Task 3: minor (deferred): dialGenUntil repeats retryLocalDial loop skeleton (brief-mandated shape; generation logic inside loop)
Task 3: minor (deferred): no test pins generation-dial "retryable error stops at deadline, no extra attempt"
Task 3: minor (deferred): cut && non-retryable masks e.g. ErrPeerMismatch at the deadline as errHoldExpired (same as retryLocalDial)
Task 4: complete (commits 0a9793c5..53bce5ef, review clean)
Task 4: witness probed: gap=1.501s req=2486 ok=2486 502=0 503=0 other=0 max=1.710s held=8
Task 4: minor (deferred): no probed-path test for client cancel mid-hold (no Eject)
Task 4: minor (deferred): 100 ms slack in WaitsForReadmission/EmptyLiveSetOnArrivalWaits/HoldSurvivesReload (restart 200 ms vs 550 ms hold)
Task 4: minor (deferred): 150 ms want503At / 100 ms RemoteOnly/MixedSet bounds CI-sensitive
Task 4: minor (deferred): DelayedProbe helper goroutine calls t.Cleanup/t.Errorf off the test goroutine
Task 4: minor (deferred): multiProxy DialContext ~100 lines, 4 nesting levels
Task 4: minor (deferred): reload dropping the route mid-hold waits the full hold (bounded, by design)
Task 4: note: prober transport dials via hold.dialer (nil in prod); hold.probe<=0 -> probeTimeout
- Ruling: Task 6 also fixes the CI-timing minors (Task 1 100 ms windows; Task 4 minors 1-4) before CI sees them — why: a flaky CI run costs a round trip overnight — cost if wrong: a slightly larger cleanup diff.
Task 5: complete (commits 65e4e8d5..41a36bff, review clean)
Task 5: minor (deferred): ":0 " guard in listeners_test nearly vacuous; no test of %w-unwrap / empty-flag bind; non-dev bind path untested beyond helpers (largebox test covers it in CI)
Task 6: fix round 1/5 (1 addressed, 0 open — cancel test now drives DialContext directly: Go detaches dial ctx from request; commits 0608fe9c..005fd4ac)
Task 6: complete (commits 1ee33d28..005fd4ac, review clean after 1 fix round)
Task 6: note: gofmt/vet/darwin+windows builds clean; combined new tests PASS plain 10.5 s, -race 15.6 s
Task 6: minor (deferred): edge.go multiProxy "client left so don't eject" comment only true for direct DialContext callers (dial ctx detached)
Task 6: finding: witness/probed flaked 1 in ~9 runs: 502=2 'proxy error: EOF' = requests queued in the upstream's accept backlog when its Shutdown closed the listener (kernel RST). Real-world boundary case the dial hold cannot cover (connect succeeded).
- Ruling: do NOT add an idempotent-request replay in this branch; instead Task 7 makes the witness classify 502s by the Edge's recorded cause, pass on zero refused/timeout/no-upstream failures, and report boundary resets separately (bounded by worker count) — why: replaying GETs changes request semantics beyond Paul's option-2 ruling and the R3-reviewed spec; offered to Paul as a follow-up — cost if wrong: a few GETs at the exact upstream listener-close boundary still 502 until the follow-up.
Task 7: complete (commits 9ba1743c..18b9bd39, review clean)
Task 7: witness -count=10: 3/10 runs had boundary resets (probed 3, probed 1, unix 2); -race run probed 4, tcp 1; all within bound 8
Task 7: minor (deferred): no per-cause breakdown on failure; reset bound not time-correlated with Shutdown

## Branch phase
- Merged origin/main (01f1edc1). Census failed (Edge.Reload, RunWithActivatorReady body; envelope internal/edge) -> census-propose fe5e9dc5; census tests pass.
- CI on fe5e9dc5 started. Whole-branch Astra R1: brief 513f94fe, running (log $TMPDIR/erb/astra-branch-r1.log); also gives census verdicts (record on #280).
- Branch R1 (Astra, brief 513f94fe, reviewed fe5e9dc5): READY AFTER FIXES, 0 P1, 2 P2 (deadline masks unrelated errors; cancel test isolation), 1 P3. Census units + envelope APPROVED.
- Fix 54e35662; Astra fix check e2607f19: both P2 RESOLVED, no new issues, envelope re-APPROVED. Census verdict recorded on #280.
- Merged origin/main again (09767fb0), census overlay re-sealed on top of team-scoped-credentials. CI PASSED on 09767fb0.
- Ruling: keep the SDD workspace (BRIEF.md and progress.md are committed there and are the resume point) instead of deleting it per the SDD skill — cost if wrong: two small committed files.
- Final witness (09767fb0): tcp 2713 req 0 fail max 1.512s gap 1.509s; unix 2707/0 max 1.512s; probed 2363/0 max 1.710s; hold-off 502=2126.
STATE: MERGE-READY pending CI on the final docs tip. Not merged, not released, not rolled.
