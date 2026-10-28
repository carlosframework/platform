# edge-roll-blip: deferred minors and controller rulings from the SDD ledger (input to the whole-branch review)

- Ruling: T1 implementer greps the external edge.New callers for routes that expect a fast failure on a refused loopback addr, runs those tests (targeted -run) and reports durations; fix only if one now fails or slows by the hold — why: plan left it to CI, a CI timeout would cost a round trip — cost if wrong: one extra test run.
- Ruling: per-task review is a Sonnet task reviewer (spec + quality), not Astra/Opus — why: AGENTS.md rule 3 reserves Astra/Opus per-task review for risk areas (none here), SDD needs a task gate — cost if wrong: a defect caught later in the whole-branch Astra review.
- Ruling: go test runs with the Bash sandbox off (read-only go cache, unix socket() refused in sandbox) — cost if wrong: none.
Task 1: minor (deferred): applessroute_test.go `deadAddr` var now names a hang-up server (rename hangupAddr)
Task 1: minor (deferred): 100 ms timing windows in TestNonLoopbackAddrRouteFailsAtOnce / TestLocalHoldOffKeepsInstant502 may flake under load
Task 1: minor (deferred): cut && !retryable -> errHoldExpired also catches an unrelated non-retryable error at the deadline (filed as timeout)
Task 2: minor (deferred): duplicate pass checks tcp/unix -> checkWitness helper
Task 2: minor (deferred): no "was held" floor (max >= gap/2) so unix could pass vacuously
Task 2: minor (deferred): p50/p99 over all requests hide the hold; add held=<n> count
Task 2: minor (deferred): CARLOS_RATE_LIMIT env could turn witness load into 429s; pin e.rateMode = RateOff per Edge
- Ruling: Task 4 folds Task 2's four witness minors in (it edits the same file and adds the probed subtest) — why: cheap hardening before a third copy of the checks — cost if wrong: a slightly larger Task 4 diff.
Task 3: minor (deferred): dialGenUntil repeats retryLocalDial loop skeleton (brief-mandated shape; generation logic inside loop)
Task 3: minor (deferred): no test pins generation-dial "retryable error stops at deadline, no extra attempt"
Task 3: minor (deferred): cut && non-retryable masks e.g. ErrPeerMismatch at the deadline as errHoldExpired (same as retryLocalDial)
Task 4: minor (deferred): no probed-path test for client cancel mid-hold (no Eject)
Task 4: minor (deferred): 100 ms slack in WaitsForReadmission/EmptyLiveSetOnArrivalWaits/HoldSurvivesReload (restart 200 ms vs 550 ms hold)
Task 4: minor (deferred): 150 ms want503At / 100 ms RemoteOnly/MixedSet bounds CI-sensitive
Task 4: minor (deferred): DelayedProbe helper goroutine calls t.Cleanup/t.Errorf off the test goroutine
Task 4: minor (deferred): multiProxy DialContext ~100 lines, 4 nesting levels
Task 4: minor (deferred): reload dropping the route mid-hold waits the full hold (bounded, by design)
- Ruling: Task 6 also fixes the CI-timing minors (Task 1 100 ms windows; Task 4 minors 1-4) before CI sees them — why: a flaky CI run costs a round trip overnight — cost if wrong: a slightly larger cleanup diff.
Task 5: minor (deferred): ":0 " guard in listeners_test nearly vacuous; no test of %w-unwrap / empty-flag bind; non-dev bind path untested beyond helpers (largebox test covers it in CI)
Task 6: minor (deferred): edge.go multiProxy "client left so don't eject" comment only true for direct DialContext callers (dial ctx detached)
- Ruling: do NOT add an idempotent-request replay in this branch; instead Task 7 makes the witness classify 502s by the Edge's recorded cause, pass on zero refused/timeout/no-upstream failures, and report boundary resets separately (bounded by worker count) — why: replaying GETs changes request semantics beyond Paul's option-2 ruling and the R3-reviewed spec; offered to Paul as a follow-up — cost if wrong: a few GETs at the exact upstream listener-close boundary still 502 until the follow-up.
Task 7: minor (deferred): no per-cause breakdown on failure; reset bound not time-correlated with Shutdown

## Follow-up list after the whole-branch review (P3s and offers; none start a round)

- Branch R1 P3-1: the witness's tolerated `resets` are not tied to the shutdown moment. A reset in the baseline or after recovery would also be tolerated (up to 8).
- Offer to Paul: one replay of a bodiless idempotent request (GET/HEAD) when a local upstream resets after connect. The witness sees 0 to 4 such resets per restart, in about 3 of 10 runs. The dial hold cannot cover them.
- Option 3 (Paul's ruling): `carlos-edge.socket` in a release that refuses rollback or apply to a build older than the first socket-aware build. See the spec, "Later: option 3".
