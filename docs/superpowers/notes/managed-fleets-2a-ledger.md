# SDD ledger — plan: docs/superpowers/plans/2026-11-01-managed-fleets-2a-core.md

Managed fleets 2a build ledger: tasks, commits, review results, rulings and deferred minors.
Branch managed-fleets-2a, base main b7802fd8, plan tip 8c4ed4ff. Implementers: Astra (codex). Reviews: Opus
subagents for Tasks 4-7 and the whole branch. Later rulings supersede earlier ones on the same point.

Ruling: SDD workspace (briefs, reports, review packages) lives in /home/paulca/.cache/managed-fleets-2-notes/sdd, not
.superpowers/sdd in the worktree — the sandbox mounts the worktree read-only — cost if wrong: none.

## Pre-flight scan

Conflict table: /home/paulca/.cache/managed-fleets-2-notes/sdd/preflight.md, “Conflicts and proposed rulings”. Binding decisions: /home/paulca/.cache/managed-fleets-2-notes/sdd/preflight-rulings.md. No new review round; rounds 1–3 remain closed.

Ruling: C01 Keep Task 1 BYO-only; move managed views to Task 9 and provider integration to Task 10; define token derivation in Task 4 — sequential tasks must compile without forward dependencies — blocked tasks or empty placeholder tests
Ruling: C02 Resolve immutable config/generation snapshots with a pure function after label allocation; pass deployment explicitly — Store cannot call a Server resolver or infer missing frozen inputs — launch identity or config drifts on retry
Ruling: C03 Persist op region/size/preparation start and box ready time/observed version with scan/write contracts — open show and restart recovery need durable observations — lost deadlines or misleading progress
Ruling: C04 Persist every joined request ID and validated payload in account-scoped aliases — joined invocations must replay after closure — duplicate batches after a lost response
Ruling: C05 Return 202 for a durable zero-box add op; worker prepares then atomically quota-checks/allocates; exclude preparing ops from completion — preparation must precede new reservations without blocking admission — unrecoverable preparation or premature closure
Ruling: C06 Assign conditional deletion, owned bucket updates, consoleRegistry, remote tests and census to Task 5 — the preparation task must compile and preserve registry ownership — missing interfaces or overwritten owner/secrets fields
Ruling: C07 Name the Task 6 case TestManagedFrozenLaunchRetryAcrossConfigChange — Task 4 already declares the original name — duplicate test declaration breaks compilation
Ruling: C08 Create-only PUT then GET; absent is proven unpublished, matching present is published and becomes ready without termination; only proven unpublished at 20 minutes fails into cleanup; uncertainty/mismatch stays publishing with durable uncertain reason in show, quota held, no revoke/terminate, hourly verification after deadline and op closure allowed; test both publication windows — ready.json may authorize work before console verification; operator resolves mismatch and 2d removal drains first — termination of a box already running workloads
Ruling: C09 Add a safe frozen region/size/type/count projection to operation replies and CLI; compare actual reply with preview — members must see what was reserved — misreported capacity after config changes
Ruling: C10 Preview looks up request aliases and matching owned open ops before config; ambiguous POST retries directly with the same ID — disabled or removed config must not block frozen joins/replays — CLI cannot recover an accepted operation
Ruling: C11 GeneratedAt zero or more than two minutes ahead is pending; retain BoxStale for age and test boundaries — BoxStale alone accepts future timestamps — untrusted timestamps bypass readiness
Ruling: C12 Expand the one final race run to all touched packages and explicit rotation/system/show/change-index/startup patterns — the prior command omitted changed code and a risky test — races survive the local gate
Ruling: C13 Implementers mark/list COPY strings without running copy review; controller reviews before merge — the execution contract assigns copy review to the controller — implementation blocks or unreviewed copy ships
Ruling: C14 Implementers end at local checks, commit, census proposal and report; controller owns review/#280/push/CI/landing on Paul's go — implementation must stay within the dispatch boundary — unauthorized publication or landing

## Tasks
Task 1: Ruling: implementers keep running census-card/census-propose per task so each push stays census-green; the
controller consolidates the per-task proposals into one branch proposal for a single independent approval on #280
before merge — cost if wrong: a few overlay files to fold together.
Task 1: complete (commits 78552501..67db5e65, no individual review per handoff; branch review covers it). Copy
strings listed in sdd/task-1-report.md; census proposal census-proposal-managed-fleets-2a-task-1.md (approval pending).
Task 2: complete (commits 67db5e65..d174f108, no individual review per handoff; three mutation checks caught).
Note: .git/packed-refs.lock (empty, 2026-11-01 18:32) in the main repo makes commits warn; not deleted — Paul's call.
Task 3: complete (commits d174f108..7a67c035, no individual review per handoff). Also fixed Task 1's missing
fleet-show door in svcroutes_test.go (refusal census now 79 doors). Windows vet of internal/release fails on the
pre-existing versions_test.go syscall.Umask call (not this branch).
Task 4: implemented a9cb23c3 (3 mutation checks); concern: managedTransaction refuses claim-bound/OpenGated stores. Opus task review dispatched.
Task 4: review (Opus) — spec ❌ (missing open-op foreign test; extra 0600 seal-key mode), 2 Important, 10 Minor.
Task 4: Ruling: revert the new exact-0600 check in loadConnectorSealKey — the brief asked only to factor out the
existing path, and tightening the live alert-seal load could refuse an existing key at console start — cost if
wrong: a key with loose mode is still accepted, as today.
Task 4: Switch-on precondition (2b): with CARLOS_HOST_CLAIM on, managedTransaction refuses (managedstore.go:92-95);
a gated store needs a trusted BEGIN IMMEDIATE seam before managed fleets can run under host claims.
Task 4: minor (deferred): 10 Minors in sdd/task-4-review.md "Minor" section (final review triages them).
Task 4: fix round 1/5 (3 addressed, 0 open; commits cf8d7d71..d395ede1)
Task 4: minor (deferred): a second Advance from the same `after` returns (false, nil); callers reload first (documented).
Task 4: complete (commits 7a67c035..d395ede1, review clean after 1 fix round)
Task 5: implemented 9a8df665; concerns: new HostsModeOff history mode, record-write census entries for earlier tasks. Opus task review dispatched.
Task 5: review (Opus) — spec ❌ (HostsModeOff misreads decision 7), 3 Important, 12 Minor (sdd/task-5-review.md).
Task 5: Ruling: no new stored history mode; decision 7's "mode off" is the existing `incomplete` (history not
active); managed preparation under incomplete matches the BYO data-create door exactly — the new mode loosened a
fail-closed check for every BYO caller — cost if wrong: managed fleets created before history activates are not
born examined (same as BYO fleets today).
Task 5: Ruling: prepareManagedFleet returns early once preparation succeeded; the 30-minute deadline applies only
while preparation is pending — otherwise a restart fails a healthy op — cost if wrong: none.
Task 5: fix round 1/5 (3 addressed, 0 open; commits 137061d1..062b7445)
Task 5: note: TestStartupCheckGatesCreates fails under -race at main too (test writes cfg.Releases at
hostsused_tripwire_test.go:140 while the tripwire goroutine reads it, hostsused_tripwire.go:34); pre-existing.
Task 5: minor (deferred): stray blank line in ReserveManaged.
Task 5: complete (commits d395ede1..062b7445, review clean after 1 fix round)
Task 6: implemented f7e8558e (4 mutation checks). Opus task review dispatched.
Task 6: review (Opus) — spec ❌, 3 Important, 11 Minor (sdd/task-6-review.md). CI at afbc94c2 red: claim route /
authority census missing the branch's new routes (Tasks 1, 3) and worker; sweep/reload tests to classify.
Task 6: Ruling: only an exact-cloud-ID NotFound after a persisted exact-ID attempt proves termination; an empty
identity Find never does; an identity mismatch stays in cleanup with quota held — spec: terminate only provably —
cost if wrong: a vanished box holds quota until an operator clears it.
Task 6: Ruling: with no compute provider a reserved box stays reserved and fails at its 30-minute reserved deadline
as never launched (quota released, no termination) — keeps the never-launched proof — cost if wrong: none.
Task 6: fix round 1 committed 3a52d27f: three Important fixed; claim census fixtures added for Tasks 1/3/5/6 routes,
worker and seal.Open; edge sweep/watch CI failures were branch-caused (a9cb23c3 fleet-owner query regression), fixed.
Local full internal/console run hit the 60-minute alarm (machine load; no assertion failure); CI is the gate.
Task 6: fix round 1/5 (5 addressed, 0 open; commits afbc94c2..3a52d27f). CI green at 90025008.
Task 6: minor (deferred): a mismatch reason can be overwritten in status by a later retry reason (safety unaffected).
Task 6: minor (deferred): the system-config storage classifier rule accepts a `null` body the console never writes.
Task 6: 2b precondition: the AWS adapter must report NotFound only when AWS is definite the instance is gone
(throttling/eventual consistency must not count).
Task 6: complete (commits 062b7445..3a52d27f, review clean after 1 fix round)
Task 7: implemented 1e7ff910 (3 mutation checks). Opus task review dispatched.
Task 7: review (Opus) — spec ✅, 1 Important (global enrol limit drained by one over-limit IP), 8 Minor (sdd/task-7-review.md).
Task 7: fix round 1 committed 7c89bcae (limiter order); scoped re-review dispatched. Task 8 started in parallel (limiter fix is isolated).
Task 7: fix round 1/5 (1 addressed, 0 open; commits 79e15d79..7c89bcae)
Task 7: complete (commits 90025008..7c89bcae, review clean after 1 fix round)
Task 8: complete (commits 7c89bcae..443223fe, 3 mutation checks; no individual review per handoff — branch review to focus on C08 publication paths).
CI e6bb13e5: failed only TestQueuedFleetRunAtACutoverExpiresByTheCLI (cutover-witness, root pkg; run expired before activation); passes 5/5 locally on the same commit — flake candidate, not a known family; investigate if it recurs.
Task 9: complete (commits e6bb13e5..adc1feea; no individual review per handoff). HostClaim (CARLOS_HOST_CLAIM) unsupported for managed fleets in 2a — see Task 4 switch-on precondition.
CI 37c848d6 (Task 9 tip): TestPlan9B8RecordWriteCensus rejects 1 record-write site; to be fixed with Task 10's gates.
Task 10: complete (commits 37c848d6..5af9f0a6; no individual review per handoff). Concerns: the create handler
charges the daily create throttle before the request-ID lookup (lost-POST retries can be throttled); API/CLI proof
is composed (handler tests + existing CLI tests), not one subprocess end to end.
Open before final review: TestPlan9B8RecordWriteCensus fails — authcli.go Server.registerCLIRoutes digest changed.

## Final review

Final whole-branch review (Opus): merge with fixes; no Critical; 4 Important (record-write census digest; request-ID
retries charged before lookup; transient preparation error marks a done op failed; box ready just before the
20-minute deadline never published); must-fix minors T7-3 (enrolment lookup full scan), T7-6 (credential JSON
keys). Before-2b minors: T6 Minors 1, 2, 4; T4 Minor 3; T7 Minor 4. Full text: sdd/final-review.md.
Ruling: when all six checks pass, publish in the same step and gate on the persisted ready-to-publish time, not the
current time — a box ready before the deadline is published — cost if wrong: a box ready seconds before the deadline
gets published once (safe under C08).
Final fix wave committed 17191bcc (items 1-7 incl. census consolidation); scoped re-review dispatched.
Final fix wave re-review (Opus): items 1-7 ADDRESSED; no new Critical/Important. Residual minors parked:
Final: parked — N1 a new request ID joining the caller's own open op writes an uncharged alias row (unbounded while
the op is open) — Ruling: before 2b switch-on, charge or cap aliases per op — cost if wrong: an authenticated member
can grow one table during their own open op.
Final: parked — N2 for a capped member, 409 vs 429 order reveals that a foreign-owned fleet name has an open op (no
op ID) — Ruling: accept for 2a; fleet names are already a shared namespace visible through name-taken — cost if
wrong: a small existence signal.
Final: parked — N3 a pass that fails after preparation already succeeded (e.g. shutdown) rewrites the transient error
and later passes never clear it — Ruling: fix before 2b switch-on with the same clear-on-prepared rule — cost if
wrong: a done op can read "failed" after an unlucky restart.
Final: parked — N4 an uncertain box later read as absent is published on hours-old check results — Ruling: before 2b
switch-on, re-run the six checks when publication happens long after ready time — cost if wrong: a box that degraded
while uncertain gets ready.json; heartbeats still watch it.
Final: parked — test gap: no test that a NEW request ID still gets 429 once the budget is used (the code path is
reviewed correct) — Ruling: add with the N1 fix.
CI green at 85ad6e6a (after the final fix wave).

## Census

Independent census review (Claude Opus 5.5; author Astra) APPROVED every unit, envelope, record-write and
claim/authority entry at tip 85ad6e6a; verdict posted on #280 (2026-11-02). Three wording notes (UpsertFleet and
ClearFleetBoxDraining basis text; hostops envelope prose) change no verdict. If later commits move the census
(copy changes in scoped files), re-run census-propose with the same NAME and re-confirm.

## Copy review (approved, applied)

122 member/operator strings extracted (2,399 internal strings excluded, 25 shared with existing code left out; lists
in ~/.cache/managed-fleets-2-notes/copy-review/). Copy pass by Astra (Luna was at capacity): 45 rewrites folded into
the deck as drafts, each with the old text and the reason in its notes. Deck served 2026-11-02 at
http://docs-t1.tail5fd3ba.ts.net:46601 (deck/strings.json; result lands in deck/result.json).
Copy-pass flags for Paul (decisions, not wording): docs disagree on release state (2a is fake-only and off; say so);
persisted error codes shown raw in progress output (add readable text?); refusals for unavailable services, invalid
requests, limits (regions/sizes/remaining capacity), blocked actions, host-claim/change-index and request-ID conflicts
give no recovery path; settings refusals lack the size limit and the allowed instance types; `fleets show` resume
hint omits --account. Full list: copy-review/luna.md "## Flags".
After approval: apply verbatim, count each string's occurrences at b7802fd8 first (shared strings are a separate
change), re-run census-propose if a census-scoped file changes, push, CI, then ask Paul to merge.
2026-11-02 05:04Z: no copy result yet (no draft either); review server still up. The background watcher hit its 2-hour limit and was not restarted. Resume: when copy-review/deck/result.json exists, apply it as described above.
2026-11-03: Paul submitted 2026-11-02 11:41 (result.json = result-approved-0805.json): approve, no edits, all 45 drafts
taken. Applied verbatim at the 49 noted locations (whole literals first; occurrence counts at b7802fd8 all 0, so no
shared-string change). managedconfig.go:143 keeps "managed configuration store is unavailable" (excluded diagnostic).
Test fragment updated (system_managedfleets_test.go). Census: runSystemManagedFleets body changed, census-propose
re-run with NAME=managed-fleets-2a (seal -> 5156f2a1); record-write digest for handleAPISystemManagedSet re-pinned
(diff is jsonError strings only). Census re-confirm by Astra (author of this change is Claude).
2026-11-03: copy committed 4a86c8e4. Merged origin/main 16b2a0ce at e899e38b (7 conflicts: system verbs + pdf, console
server/NewServer, claim routes/probes, closed doors 85, record-write chain on devboxIdentity); census overlay re-proposed
on main's chain (seal 6982f730), registerCLIRoutes/NewServer digests re-pinned. CI passed at e899e38b. Astra census
re-confirm APPROVED both commits (notes census-reconfirm/verdict.md), posted on #280. Merge-ready; Paul's standing
merge approval does not cover this branch, so ask him before merging.
