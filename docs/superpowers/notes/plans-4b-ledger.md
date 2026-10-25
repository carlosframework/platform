# SDD ledger — plan: docs/superpowers/plans/2026-10-25-plans-4b-email-and-storage-stages.md
Pre-flight: T1 produces planMailPauseAt, T4 consumes (match); T2 produces SetWritesDenied/EnsureUser(denyWrites)/Record.WritesDenied, T3 consumes (match); T3 produces storageDenyDue, T4 consumes (match). T4 changes planNoticesOf signature (4a callers updated in T4).
Task 1: Ruling: enforceAccountMail runs from a defer at the top of enforceMailLimits, so it follows every per-sender outcome (including an already-paused sender) — the plan said 'after the per-sender checks' — cost if wrong: none.
Task 1: complete (commits 4944c8b..9c76cd7, tests: go test ./internal/console/ -run 'PlanMailPauseAt|AccountMail|PlanMailPause|PlanResume|SESEvent|Enforce|MailCount|ResumeStale' → ok  	github.com/carlosframework/platform/internal/console	21.530s)
Task 2: complete (commits 9c76cd7..c5b0081, tests: go test ./internal/objstore/ -run 'StorePolicy|GrantWritesTheWriteDeny|SetWritesDenied|Grant|Enforce' → ok  	github.com/carlosframework/platform/internal/objstore	(cached))
Task 3: Ruling: the storage regrant runs under claimAppCall action 'plan-storage-regrant' (added to TestClaimAppMutationGate's door list), the scan-regrant precedent; the audit actor is 'plan' — cost if wrong: an action rename.
Task 3: complete (commits c5b0081..a089ae0, tests: go test ./internal/console/ -run 'StorageDeny|ClaimAppMutationGate|GracePass' → ok  	github.com/carlosframework/platform/internal/console	(cached))
Task 4: Ruling: planNoticesOf takes a stage func(capState) string (nil allowed) instead of limits and ceilings — the banner and CLI pass s.planStage(acct, now), the email pass passes nil — same effect, one fewer threaded value — cost if wrong: none.
Task 4: Ruling: 4a's test fixture moved from 2x to 1.5x storage, because 2x is now the hard-ceiling stage (Paul's 2026-10-25 call) and correctly shows the storage-denied text — cost if wrong: none (fixture).
Task 4: note: the email-paused banner reads the hourly-measured row, so it can lag the event-driven pause by up to an hour.
Task 4: complete (commits a089ae0..6081376, tests: go test ./internal/console/ -run 'BannerSays|CLIWarning|Banner|GracePass|ExpiredPeriod' → ok  	github.com/carlosframework/platform/internal/console	(cached))
Task 5: Ruling: no record-write census layer — TestPlan9B8RecordWriteCensus names no site (SetWritesDenied writes through objstore.PutIn, an existing writer) — cost if wrong: CI names it.
Final: fixed (1) failed storage regrant never retried — TestStorageDenyRetriesAFailedRegrant RED→GREEN (Record.WritesDenyApplied, set after a successful grant)
Final: fixed (2) concurrent pause could be overwritten — TestSetSenderPausedIfChecksTheRereadSender, TestPlanResumeRereadsTheSender RED→GREEN (mail.SetSenderPausedIf asks eligibility of the sender read inside the mutation)
Final: fixed (3) delayed SES event re-paused — TestDelayedSESEventDoesNotRepause RED→GREEN (account check measures today)
Final: fixed (4) one broken app blocked the rest — TestAccountMailContinuesPastABrokenApp RED→GREEN (loops aggregate errors; storage too)
Final: fixed (5) removed storage limit kept the deny — TestStorageDenyClearedWhenLimitRemoved RED→GREEN (clearStorageDeny when the plan offers no storage cap)
Final: minor (deferred): the email-paused banner derives from the measured row and the current threshold, so an upgrade mid-day hides it while senders stay paused until the day rolls
Final: minor (deferred): the live MinIO contract run does not exercise the write deny (JSON and MemProvisioner tests only)
Final: Ruling: objstore helper named updateStore, not updateRecord — the record-write census matches the name as a key site; the writes go through objstore.PutIn, an existing inventoried writer — cost if wrong: none.
