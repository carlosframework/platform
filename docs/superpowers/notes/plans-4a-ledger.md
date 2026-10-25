# SDD ledger — plan: docs/superpowers/plans/2026-10-25-plans-4a-warnings-and-grace.md
Pre-flight: T2 produces measureCaps/capMeasure, T3 consumes them (match); T1 produces CapStates/RecordCapNotice/capState/afterGraceDue, T3-T5 consume (match); T3 produces planNoticesOf/planNoticeText, T4/T5 consume (match). No conflicts.
Task 1: complete (commits 113a2c4..82a5b0f, tests: go test ./internal/console/ -run 'CapLevels|EvaluateCap|AfterGraceDue|CapState|RecordCapNotice|ClaimSQL|StoreGate' → ok  	github.com/carlosframework/platform/internal/console	(cached))
Task 2: Ruling: a storage sweep that marks any of the account's stores unswept makes the storage cap unknown (error), not a smaller total — spec §5.5 counts from the sweep and an unswept store would understate usage — cost if wrong: storage warnings pause while a store's credentials are broken.
Task 2: complete (commits 82a5b0f..a4d9d59, tests: go test ./internal/usage/ ./internal/console/ -run 'GetStatement|AccountSends|MeasureCaps' → ok  	github.com/carlosframework/platform/internal/console	(cached))
Task 3: Ruling: email subject and settings link name the account by sqid ([carlos] Account <sqid>: plan usage), the storenotify precedent — no product name in platform code (provider-neutral, no tenant names) — cost if wrong: one string change after the Luna pass.
Task 3: note: TestClaimConsoleMutationInvariant failed once uncached on an unrelated subtest, passed on rerun; worker_StartPlanGracePass probe PASS.
Task 3: complete (commits a4d9d59..4752fde, tests: go test ./internal/console/ -run 'GracePass|EveryRegisteredClaimWorker|ClaimRoutes' → ok  	github.com/carlosframework/platform/internal/console	1.743s)
Task 4: Ruling: banner tests load the account home (/a/<sqid>/) — the plan's /a/<sqid>/apps is not a route; accountPage feeds every account page, so the home page proves the shared hook — cost if wrong: none.
Task 4: complete (commits 4752fde..9477549, tests: go test ./internal/console/ -run Banner → ok  	github.com/carlosframework/platform/internal/console	(cached))
Task 5: complete (commits 9477549..74f4885, tests: sh -c 'go test ./internal/console/ -run CLIWarning && go test . -run PlanWarningTransport' → ok  	github.com/carlosframework/platform	0.016s)
Task 6: Ruling: CLI warnings hook both gates — apiPrincipalAccount (wrapper) and apiAccountAppSaying — rather than renaming apiPrincipalAccountSaying (which would have been a removed+new census pair); the phase-1 move door, which calls the Saying form directly, carries no warning — cost if wrong: that one door prints no plan line.
Task 6: Ruling: the six new store units are a hand-written census decision overlay (plans-4a-store, legacy/accepted-legacy as console SQL on its own table, J4, Plan 1's disposition); approval goes to Astra with the final review per the census recipe — cost if wrong: an escalation to Paul.
Task 6: complete (commits 74f4885..802a3fe, tests: sh -c 'GOFLAGS=-buildvcs=false go test ./internal/provision/ -run 'Plan14RootReadCensus$|Plan9B8RecordWriteCensus$'' → ok  	github.com/carlosframework/platform/internal/provision	(cached))
Final: fixed (1) stale upsert erased notice — TestPutCapStateKeepsConcurrentNotice RED(mutation)→GREEN, suites green
Final: fixed (2) notice not tied to the episode shown — TestRecordCapNoticeMatchesTheEpisodeShown RED(compile)→GREEN
Final: fixed (3) error page could count as banner notice — TestBannerNoticeOnlyWhenRendered RED(compile)→GREEN
Final: fixed (4) expired periods due/shown — TestExpiredPeriodIsNotDueOrShown RED(mutation)→GREEN
Final: fixed (5) upload/stream clients bypassed warnings — TestUploadAndStreamClientsPrintWarnings RED(compile)→GREEN
Final: Ruling: test fixture overRow now dates the first over at time.Now()-1h — page views and CLI record notice at the real clock, and notice before the first over no longer counts — cost if wrong: none (fixture only).
Final: census — Astra approved every unit and envelope technically; the six plans-4a-store dispositions are a decision for Paul (census owner).
