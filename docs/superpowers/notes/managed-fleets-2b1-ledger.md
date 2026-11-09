# SDD ledger — plan: docs/superpowers/plans/2026-11-08-managed-fleets-2b1-console-aws.md

Managed fleets 2b-1 build ledger: tasks, commits, review results, rulings and deferred minors.
Branch managed-fleets-2b1, base main 9622c65a, plan tip f2b1abce. Controller session: Opus (build-2b1 handoff from
8423ef5). Implementers: Opus subagents. Reviews: Astra (codex gpt-6-astra, high) every task; Fable second reviewer on
Tasks 3-6 and the whole branch. Later rulings supersede earlier ones on the same point.

Ruling: SDD workspace (briefs, reports, review packages) lives in /home/paulca/.cache/managed-fleets-2b-notes/sdd —
the plan's notes dir already holds recon/decisions; the worktree stays clean — cost if wrong: none.

## Pre-flight scan

| Rows | Produces / consumes | Finding |
|---|---|---|
| T1 ↔ T2 | both edit managedstore/history/enrol/worker; T1 adds errManagedEnrolRetryable (503, Retry-After 5); T2 needs-operator enrolment refusal is 503/5 | Consistent; T2 reuses T1's sentinel (P1 below) |
| T1 ↔ T2 | T1 holds lockFleet over registry snapshot + deferred allocation; T2 "lock only to reload/validate/commit" | Tension, ruled P2 |
| T2 ↔ T3 | T2 defines compute.ErrLaunchConflict; T3 maps IdempotentParameterMismatch to it | Consistent |
| T2 ↔ T4 | T2 changes RotateFleetCredentials(ctx, fleet, keep, delivered) + ErrDeliveredKeyStillLive; T4 implements against IAM | Consistent |
| T3 ↔ T4 | T3 creates clients.go/export_test.go; T4 extends both | Consistent |
| T3 ↔ T5 | EC2 ops Run/Describe(Instances,Images)/Terminate/GetConsoleOutput + launch-time CreateTags vs T5 grants | Consistent |
| T4 ↔ T5 | T4 IAM op list + S3 op list + fleet-data actions vs T5 host grants/boundary | Consistent (T5 adds scoped DeleteUser per decision 6, no runtime method) |
| T4 ↔ T6 | T6 relies on T4 fleet credential not reaching the deployment bucket | Consistent |
| T2/T3/T4 ↔ T7 | T7 consumes export_test.go With constructors from external test pkg in same dir; extends managedrecovery (T2), managedbudget | Consistent |
| T1 self | tests in Step 1 match Step 2 -run; files list covers registry + console | OK |
| T2 self | Step 2 -run selects TestFakeClientToken / TestFleetCredentials but Step 1 lists no new fake tests | Ruled P3 |
| T3 self | TestManagedCoreImports exists in internal/compute/imports_test.go | OK |
| T4 self | existing TestFleetCredentialsDoubleLostRotation (fleetstore) vs new TestAWSFleetCredentialsDoubleLostRotation | OK, distinct names |
| T5 self | Go TestManagedFleetRenderedPolicyIsolation cannot render HCL; tofu test does the exact rendered diff | Ruled P4 |
| T6 self | OK | OK |
| T7 self | census consolidated here | Ruled P5 |
| Process | plan says Astra implements / Opus reviews / risky-only per-task review; Paul 2026-11-08 said Opus implements, Astra + Fable review, every task reviewed | Ruled P6 |

Ruling: P1 T2 enrolment refusal for needs-operator reuses T1's errManagedEnrolRetryable mapping (503, Retry-After: 5,
no-store) — one retryable contract for the 2b-2 client — cost if wrong: a second sentinel later.
Ruling: P2 T1's lockFleet over the bounded registry snapshot + allocation stands; T2's release rule covers
compute-provider and readiness-observation I/O (its title) and SQL transactions, not the 30 s registry read — T1 Step 4
names lockFleet explicitly and the registry read is bounded — cost if wrong: one fleet's member ops wait ≤30 s.
Ruling: P3 T2 updates/extends TestFakeClientToken (changed spec → ErrLaunchConflict, not ErrLaunchRejected) and adds
TestFleetCredentials* fake-guard cases so its -run selection is non-empty and meaningful — cost if wrong: none.
Ruling: P4 T5's Go test does structural assertions over the checked-in fixtures; the HCL tftest does the exact
rendered-vs-fixture diff locally (CI does not run tofu tests) — cost if wrong: fixture drift only caught locally.
Ruling: P5 implementers run `make census-card` on census-touching tasks and list the units in their report; Task 7
writes the single consolidated census-propose; intermediate tips may fail census in CI, only the tip must be green —
cost if wrong: red intermediate CI runs.
Ruling: P6 follow Paul's 2026-11-08 execution method over the plan text (Opus implements; Astra reviews every task;
Fable second reviewer on Tasks 3-6 and the branch) — Paul's later instruction — cost if wrong: extra review spend.
Ruling: P7 severities: P1 = Critical, P2 = Important (fixed in a fix dispatch with a scoped re-review that does not
count as a new round), P3 = minor (deferred here). Stop at the first round with no P1; ≤3 rounds; two rounds in one
fault family → Paul — merges the plan's stopping rule with SDD's re-review discipline — cost if wrong: one extra
cheap re-review per task.

## Tasks
Task 1: dispatched (BASE fd2c09c4, Opus implementer)
Task 1: implemented 029063f4 (DONE_WITH_CONCERNS: census red until T7 per P5; 503 for empty TunnelHost/hosts-used; prepared-keyed failure write; no lockFleet test). Astra R1 running.
Task 1: Astra R1 READY AFTER FIXES, no P1 (review closes per stop rule). P2-1 remote.call takes c.mu before ctx — fix dispatched (round 1 fix).
Task 1: minor (deferred): P3-1 no worker-level witness that lockFleet serializes deferred-allocation snapshot + allocation.
Task 1: Astra accepted concern 2 (503 for empty TunnelHost / unreadable hosts-used, preclaim, token unconsumed) and found concern 3 (prepared-keyed failure write) not reachable on ordinary adds.
Task 1: fix round 1 (1 addressed, 0 open — P2-1 context-aware remote slot; commits 029063f4..145d5b09); Astra scoped re-review ADDRESSED, no new P1/P2.
Task 1: minor (deferred): fix-P3 TestFleetContextRemoteQueued leaks its fake worker if the queued-error assertion fails before release (remote_test.go:432).
Task 1: complete (commits fd2c09c4..145d5b09, review clean; census red until T7 per P5)
Task 2: implemented ae5eed01 (DONE_WITH_CONCERNS: prepared path re-checks credentials; keep-deleted → generic 503; recheck mints before admission; TestManagedSealKeyLost changed; reuses managed_launch_uncertain). Astra R1 + Fable R1 running.
Ruling: Fable also reviews Task 2 (termination, token revocation, ready publication) though the handoff names Tasks 3-6 — the plan marks Task 2 as needing independent risk review — cost if wrong: one extra review.
Task 2: Astra R1 NOT READY (P1-1 publication freshness uses pass-start clock; P2-1 failed credential prep does not stop reserved launches; P2-2 readiness registry reads ignore ctx). Fable R1 READY (P3s only). Fix round 1 dispatched.
Task 2: minor (deferred): Astra P3-1 / Fable P3-1 missing keep key → permanent generic 503, reason not surfaced, no clearing path.
Task 2: minor (deferred): Fable P3-2 failManagedPreparation CASE-WHEN can keep an earlier transient op error over the needs-operator reason (unreachable today).
Task 2: minor (deferred): Fable P3-3 no unlocked-call test for readiness observation or ready-object GET/PUT; no failed-observation test inside refreshManagedPublication.
Task 2: minor (deferred): Fable P3-4 LastError order swap (readiness_timeout over enrolment_incomplete); reused managed_launch_uncertain code; bounded 10 s rotation retry on the complete branch.
Task 2: fix round 1 (2 addressed, 1 open — P1-1 freshness: ReadinessCheckedAt stamped after lock reacquisition, so lock wait ages checks (Astra reproduced 70 s-old checks publishing); commits ae5eed01..cb424b9e). Astra R2 NOT READY.
Task 2: STOP RULE — publication freshness is the same fault family in rounds 1 and 2. Fixes paused; options offered to Paul (invariant / cut delayed publication / refuse). Task 3 proceeds meanwhile (disjoint files).
Task 2: Ruling (agent manager for Paul, delegated 2026-11-03): invariant option — stamp ReadinessCheckedAt inside the observation callback when the last check returns; re-read the clock after the ready GET, immediately before the PUT, refuse if > 60 s; one enforcement point; randomized interleaving simulation + mutation checks. Astra R3 is the last; the same family again → stop and escalate. Fix dispatch waits for Task 3's commit (shared worktree/index).
Task 2: fix round 2 dispatched (freshness invariant + randomized sim + mutation checks in a scratch copy).
Task 3: implemented e6484535 (DONE_WITH_CONCERNS: AMI-shape failure → ErrLaunchRejected; tagless launch answer takes request identity; ARM allowlist copied from console; empty UserData rejected; dup tags mismatch in Terminate). awsmanaged not in root scope. Astra R1 + Fable R1 running.
Task 3: Astra R1 NOT READY (P1-1 empty reservation bypasses validation → usable prefix). Fable R1 READY AFTER FIXES (P2-1 GetConsoleOutput without Latest=true). Fix round 1 dispatched with P1-1, P2-1 and Fable P3-5 (in-process IMDS disable, global constraint) + P3-1 (re-run race).
Task 3: minor (deferred): ARM allowlist duplicated from console managedconfig.go (Astra P3-1 / Fable P3-4) — move to internal/compute or parity test.
Task 3: minor (deferred): Fable P3-2 duplicate-tag classification differs (mismatch vs ambiguity); Launch dup branch untested.
Task 3: minor (deferred): Fable P3-3 Terminate want-refusal and ConsoleOutput failure subtests assert only err != nil.
Ruling: Task 3 fix runs concurrently with Task 2's fix in the shared worktree, both with path-scoped commits — disjoint packages (awsmanaged vs console) — cost if wrong: an index.lock retry or a mixed commit to split.
Task 3: fix round 1 (4 addressed, 0 open — P1-1 reservation validation, P2-1 Latest=true, P3-5 in-process IMDS off, P3-1 race rerun; commit 57d7727e). Astra R2 READY.
Task 3: complete (commits 14452287..57d7727e, review clean). Note for Task 5: confirm GetConsoleOutput Latest=true needs no extra IAM action.
Task 4: dispatched (Opus), concurrent with Task 2 fix, path-scoped commits.
Task 2: fix round 2 (invariant) committed 6f78e606: managedPublishFresh single pre-PUT check; stamp inside observation; sim 5000 seeds / 11691 PUTs clean; 4 mutations caught. Incident: the fixer's failed scratch-copy chain reset 4 awsmanaged files to HEAD 57d7727e (~23:10-23:16Z); Task 4 implementer told to re-check. Astra R3 (last) running.
Task 2: Astra R3 READY — P1-1 ADDRESSED (single guard managedPublishFresh, stamp inside callback, sim oracle independent of ReadinessCheckedAt); P2-1/P2-2 hold; C08 preserved; no new breakage.
Task 2: complete (commits 8aa5e20c..6f78e606, review clean after 3 rounds; ledger commits interleaved).
Task 6: dispatched (Opus) out of order, concurrent with Task 4 — disjoint package internal/edge; Task 5 waits for Task 4's op lists.
Task 4: implemented aedea9cf (DONE_WITH_CONCERNS: bucket prefix ≤24 chars for 2048-char inline limit; adapter cannot refuse protected/app-store prefix overlap without config fields; s3:prefix on ListBucketMultipartUploads may be ignored; no delete-marker expiry; aws partition only). Astra R1 + Fable R1 running.
Task 6: implemented 39458f63 (DONE; extra test reads console source text for managedReadyKey parity; sibling status/metrics writes remain open, out of brief scope). Astra R1 + Fable R1 running.
Task 6: Astra R1 READY, Fable R1 READY (no P1/P2).
Task 6: minor (deferred): source-text parity test for managedReadyKey is brittle (Astra P3-1 / Fable P3-1) — share the key builder (e.g. internal/release) with a behavioral parity test.
Task 6: minor (deferred): Fable P3-2 pre-existing: a box can write sibling boxes' status/metrics objects under fleets/<fleet>/ — record for 2b-2.
Task 6: minor (deferred): Fable P3-3 wire test always sends X-HTTP-Method-Override: PUT; make it a variant.
Task 6: complete (commit 39458f63, review clean)
Task 4: Astra R1 NOT READY (P1-1 CreateBucket before identity check can reset ACLs on an existing us-east-1 bucket; P2-1 inactive keep masks a later delivered key's sentinel; P2-2 plan-mandated s3:prefix on ListBucketMultipartUploads unsupported). Fable R1 READY (7 P3). Fix round 1 dispatched.
Ruling: drop s3:ListBucketMultipartUploads from the fleet-data policy (plan said grant it with prefix conditions) — AWS has no s3:prefix key for it and no in-repo consumer lists uploads — cost if wrong: a later multipart-listing consumer needs a grant + policy review.
Ruling: keep s3:DeleteObjectVersion out of the fleet-data policy despite Fable P3-1 naming box-side move abort/install/land consumers — plan requires a named production consumer plus a separate policy review; 2b-1 runs no managed boxes — cost if wrong: moves on managed fleets fail AccessDenied until 2b-2/2c grant it (carry to 2b-2 handoff).
Task 4: minor (deferred): Fable P3-3 adapter could statically refuse app-store prefix overlap; Task 5 module validation covers protected/app-store prefixes and the 24-char cap.
Task 4: minor (deferred): Fable P3-4 changing our own lifecycle rule later makes every existing bucket a permanent drift refusal (no repair for our rule ID).
Task 4: minor (deferred): Fable P3-5 console-composition needs-operator subtest only via fleetstore fake (Task 7 composition).
Task 4: minor (deferred): Fable P3-6 inspectUser maps every GetUser failure incl. AccessDenied to "uncertain".
Task 4: fix round 1 committed b4b0ed33 (inspect-before-create, full delivered scan before keep, ListBucketMultipartUploads removed). Astra R2 running; Task 5 dispatched in parallel.
Task 4: fix round 1 (3 addressed, 0 open; commit b4b0ed33). Astra R2 READY, no new breakage.
Task 4: complete (commits 57d7727e..b4b0ed33 [aedea9cf, b4b0ed33], review clean)
Task 5: implemented d137d106 (DONE_WITH_CONCERNS: two managed regions exceed the role's 10,240-char inline aggregate, precondition refuses; shared boundary lets store users get fleet-bucket reach when both features on; region-mismatch reading; group-mode refusal untested (module group tests don't parse on tofu 1.12.5; CI runs no tofu tests); no snapshot resource for RunInstances; 770 MB provider cache kept in scratch). Astra R1 + Fable R1 running.
Ruling: Task 5 keeps the inline host policy with a plan-time precondition limiting it to one managed region — the 2b-2 drill is single-region and the brief names aws_iam_role_policy — cost if wrong: multi-region managed fleets need a switch to a customer-managed policy later (follow-up).
Task 7: Steps 1-4 + COPY inventory dispatched (Opus) concurrently with Task 5 review; census Step 5 deferred until Task 5 closes.
Task 5: Astra R1 NOT READY (P1-1 wildcard store_bucket_prefix/store_user_path bypass namespace separation; P2-1 no group-mode refusal witness). Fable R1 READY (9 P3). Fix round 1 dispatched with P1-1, P2-1, Fable P3-1 (comment overstates store-user guarantee) and P3-9 (stale boundary description).
Task 5: minor (deferred, 2b-2 drill list): Fable P3-2 snapshot resource at launch unverified offline (Astra: AWS AMI examples omit it); P3-3 EBS default encryption key (Encrypted=true, no KmsKeyId) not covered.
Task 5: minor (deferred): Fable P3-4 host_inline_policies / policy_union hand-maintained for the 10,240 check; P3-8 inline budget tight, real names may be longer than the fixture; check runs at apply on first enable.
Task 5: minor (deferred): Fable P3-6 console/module region divergence → DescribeImages AccessDenied treated as uncertain (quota held) rather than refusal.
Task 5: minor (deferred): Fable P3-7 instance-type syntax in three places; module regex is a superset of Task 3's armFamilies.
Task 7: Steps 1-4 committed e7dc6010 (tests only; DONE_WITH_CONCERNS: Step 4 race on internal/console exceeds go test's 10 min default, passed with -timeout 50m in 861 s; secret-surface test split adapter/console). Astra R1 running.
Task 7: Astra R1 READY AFTER FIXES (P2-1 SDK logger and encoded UserData not captured in the log scan; P2-2 missing ready objects/show silently pass the secret scan; P2-3 COPY inventory omits awsmanaged error variants; P3-1 race command needs an explicit timeout). Fix dispatched for P2-1, P2-2, P3-1.
Ruling: Task 7 P2-3 not fixed — awsmanaged errors are internal fragments/diagnostics that never reach a member; Paul's copy-review-scope rule keeps them out of copy review — cost if wrong: an operator-facing awsmanaged string ships unreviewed (none is surfaced until 2b-2 wiring).
Task 7: fix round 1 (3 addressed; commit ea233b21). Astra scoped re-review READY, no new breakage. Steps 1-4 complete; census Step 5 waits for Task 5.
Task 5: fix round 1 committed 81c84b24 (wildcard-free store prefix/path when managed on; bad_group_mode witness; tests moved to tests/managed_fleets/; boundary comment/description fixed with ignore_changes=[description] on the boundary). Astra R2 running.
Task 5: fix round 1 (4 addressed; commit 81c84b24). Astra R2 READY (13 extra namespace probes pass; ignore_changes causes no replacement).
Task 5: minor (deferred): moving the test to tests/managed_fleets/ drops it from default discovery; use `tofu init -backend=false -test-directory=tests/managed_fleets && tofu test -test-directory=tests/managed_fleets`.
Task 5: minor (deferred): with ignore_changes, a store boundary that later also bounds fleet users keeps object-store wording (output description says it is shared).
Task 5: complete (commits 57d7727e-era base..81c84b24 [d137d106, 81c84b24], review clean)
Task 7: census Step 5 dispatched (resume).
Task 7: census committed 6d650d6a (17 units; overlay census-proposal-managed-fleets-2b1.md; card "Nothing to approve"). Also fixed a red TestPlan9B8RecordWriteCensus: layered inventory managed_fleets_2b1_census_test.go (removes stale verifyManagedPublication Put entry; managedPublishFresh nonrecord; fleetDataPrefixes key-site) — reviewer must confirm.
Task 7: complete (commits 6f78e606-era..6d650d6a [e7dc6010, ea233b21, 6d650d6a], review clean for Steps 1-4; census verdict in branch review)
Copy review: 25 human-facing strings (member 429/409, enrolment 503, tofu descriptions/errors/outputs, managed-only boundary description) served to Paul; operator awsmanaged error fragments excluded per scope rule.
Branch review R1: Astra (code + census verdict) and Fable dispatched on 9622c65a..6d650d6a.
Branch review R1 (9622c65a..6d650d6a): Astra READY AFTER FIXES (BR1-P2-01 CLI fleets show drops credential_state/credential_reason); CENSUS APPROVED at 6d650d6a (all 18 units + 4 envelopes; record-write inventory internal/provision/managed_fleets_2b1_census_test.go approved). Fable READY (8 P3). Both: no deferred minor blocks merge.
Branch: minor (deferred, before 2b-2 switch-on): Fable F-1 pre-dispatch DescribeImages failure classed ambiguous holds quota forever with hourly Find.
Branch: minor (deferred, before 2b-2 switch-on): Fable F-2 / T2 P3-1 a fleet whose keep key is gone has no recovery path; F-8 runbook: deleting the earlier delivered key removes that box's bucket access.
Branch: minor (deferred, 2b-2): Fable F-3 / T6 P3-2 a box can write a sibling's heartbeat, which readiness consumes.
Branch: minor (deferred): Fable F-4 needs-operator recheck runs provider rotation under lockFleet in the member request path; F-7 enabled=false does not stop that recheck on add (moot while providers are nil).
Branch: minor (deferred): Fable F-5 managedFleetCredentials deliver=true branch has only test callers; F-6 op closed failed for needs-operator while a sibling box of the same op is launching.
Branch fix wave dispatched: BR1-P2-01 (CLI) — one dispatch, then one scoped re-review + census re-propose.
CI 54d75824: FAIL TestTerminationProofCredentials (objstore text tripwire on store_user_boundary after Task 5 restructure) — added to the branch fix wave (re-evaluate intersection, update tripwire, pin fleet resources).
Branch fix wave committed 72b657fb (CLI fleets show credential line) + f5889545 (termination-proof tripwire re-pinned after re-evaluating the intersection; root envelope re-proposed). Pushed. Astra scoped re-review (+ census envelope verdict) running.
Copy review: second review served for the 2 new CLI strings (fleets show credential lines).
Branch fix re-review: BR1-P2-01 ADDRESSED; tripwire NOT fully addressed (BRF1-P2-01: Resource-line-only pin misses an added NotResource statement; intersection itself safe). CENSUS APPROVED for f5889545 (root envelope). Small P2 fix dispatched (pin whole boundary blocks).
Branch fix 2 (186153e7): Astra BRF1-P2-01 ADDRESSED. New note: the store_user_boundary digest includes the managed-only description (main.tf:725), so a copy edit to that string trips the test.
Ruling: no further fix wave for that note — the copy-application commit re-pins the digest if Paul edits tofu.boundary.managed_description; the trip is a conservative false positive, not a safety gap — cost if wrong: one digest update in the copy commit.
Final review: closed (Astra code READY AFTER FIXES → all P2s addressed; Fable READY; census approved at f5889545; no open P1/P2).
Census approval recorded on #280 (Astra, tips 6d650d6a / f5889545; HEAD 186153e7 clean).
CI PASSED at 186153e7. Remaining: Paul's copy review (two links), apply approved strings verbatim (+ re-pin boundary digest if its description changes), CI on that tip, Paul's merge go.
Main merged into the branch at 46a3ea51 (chain conflict resolved, census re-proposed); Astra re-confirmed census, recorded on #280. Copy approved by Paul with no edits (both decks). Paul's merge go relayed by 8423ef5.
