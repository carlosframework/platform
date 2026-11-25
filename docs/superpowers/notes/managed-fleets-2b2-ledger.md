# SDD ledger — plan: docs/superpowers/plans/2026-11-08-managed-fleets-2b2-box-side.md

Managed fleets 2b-2 build ledger: tasks, commits, review results, rulings and deferred minors.
Branch managed-fleets-2b2, base main 97c70feb (2b-1 merged), plan 55d99085 (approved by Paul 2026-11-09).
Controller: Opus session (build-2b2 handoff from 8423ef5). Implementers: Opus subagents, one per task.
Reviews: Astra (codex gpt-6-astra, high) every task; Fable (claude-fable-5-1) also on Tasks 2-5, Task 6 wiring and the
whole branch. Later rulings supersede earlier ones on the same point.

Ruling: SDD workspace (briefs, reports, review packages) lives in /home/paulca/.cache/managed-fleets-2b-notes/sdd2b2;
the worktree stays clean — cost if wrong: none.
Ruling: Task 1 is reviewed by Astra alone; the plan's "Task 1 + Task 2 as one security unit" is honoured by giving
Task 2's Astra + Fable review the Task 1 diff as context — cost if wrong: a Task 1 seam defect surfaces one task later.

## 2b-1 carry items (2b-1 ledger "carried to 2b-2")

Ruling: C1 (Fable F-1) a DescribeImages failure before RunInstances is dispatched is classed ambiguous and holds quota
forever with an hourly Find. Fixed in Task 6 (pre-switch-on): a failure that provably precedes dispatch is a definite
not-launched outcome (box fails, quota released, reason recorded); only post-dispatch ambiguity holds quota (C08 rules
unchanged) — cost if wrong: a drill box's quota stuck until 2d removal.
Ruling: C2 (Fable F-2 / T2 P3-1) a fleet whose keep key is gone has no recovery path. Task 6 makes the state visible
and bounded: a confirmed-absent keep key (successful list, key not present) surfaces as needs-operator with a reason
naming it, never a silent hold; minting a replacement keep key is 2c key replacement (rule 10 territory) — cost if
wrong: an operator deletes the user's key by hand and the fleet stays needs-operator until 2c.
Ruling: C3 (Fable F-8) runbook note: deleting the earlier delivered access key removes that box's bucket access.
Written into the Task 7 drill card's cleanup notes and the managed-fleets runbook section touched by Task 6 docs — cost
if wrong: none (note only).
Ruling: C4 (Fable F-3 / T6 P3-2) a box can write a sibling's heartbeat/status objects (all boxes of one fleet share one
IAM user). Accepted for 2b-2 as one trust domain (one owner, one fleet user); readiness must not rest on the heartbeat
alone: Task 5 passes `router_probe` only on an exact echo with the hub's channel attestation for that box, and Task 5
adds a witness that a sibling-written heartbeat without the exact-channel probe never makes a box ready. Per-box IAM is
out of scope — cost if wrong: a compromised sibling can fake liveness for its own fleet only.
Ruling: C5 s3:DeleteObjectVersion stays out of the fleet-data policy in 2b-2: no 2b-2 path moves a managed box or
deletes versions (probe objects use DeleteObject, which writes a delete marker under versioning); managed-fleet moves
are 2c and grant it with a named consumer there. The drill exercises no move — cost if wrong: a move on a managed fleet
fails AccessDenied (none is offered before 2c).
Ruling: C6 drill checks for the RunInstances snapshot resource permission and the EBS default encryption key go on the
Task 7 card as read-only preflight (`aws ec2 get-ebs-default-kms-key-id`, describe of the AMI's snapshot) plus one
`run-instances --dry-run` listed as the first post-approval step — cost if wrong: the drill's first launch fails
UnauthorizedOperation and is cleaned up by the deadline.

## Pre-build rulings

Ruling: R1 Task 3 root runner (agent manager for Paul, 2026-11-09): no amadan CI runner has real root + systemd PID 1;
the root witnesses (`TestManagedCloudInitRootOwnership`, `TestManagedRootAdmissionForgery`,
`TestManagedControlCommitStrict`) run on the existing throwaway arm64 EC2 root-runner in dev (profile kass,
root-runner.py, always terminates; leftover check on tag purpose=plan14-root-runner before and after; never flagship).
Plan amendment to Task 3 Step 6: the tests follow the root-runner contract (`//go:build linux && rootrunner`, still
FAIL rather than skip when run without CARLOS_MANAGED_ROOT_TEST=1/capability); no `.amadan/ci.d/40-managed-root-contract`
job is added (on the bubblewrap runner it could only ever fail); the controller runs root-runner.py at the reviewed tip,
requires each `--- PASS: <name> (` line in the fetched log, and records run ID + tip here before merge; any later change
to the tested files re-runs it — cost if wrong: root witnesses are a controller step rather than an automatic gate, so a
post-merge regression in those files is caught only at the next root-runner run.
Ruling: R2 the stale empty `.git/packed-refs.lock` (08:15:40) stays (agent manager clears stale locks itself); the
amadan ledger post-commit hook error it causes is noise; pushes are retried — cost if wrong: none.

## Tasks
Task 1: implemented 6b7b0f81 (DONE; 7/7 mutations caught; census card "nothing to approve"; claim-routes, authority
census and a 2b-2 record-write layer updated; root-runner test under `linux && rootrunner`, not run). COPY: one new
string `invalid seed request` (managedseed.go:22).
Ruling: T1-D1 the script starts carlos-managed-boot.service with `--no-block` — a blocking start would outlive the
900 s bound while Task 2 retries the trade and misreport bootstrap_failed — cost if wrong: the script's exit no longer
reflects the boot unit's outcome (breadcrumbs from the unit carry it).
Ruling: T1-D2 apt runs only against a script-written HTTPS deb.debian.org source list (egress is 443 only); drill card
preflight confirms the image ships ca-certificates and the mirror is reachable over 443 — cost if wrong: first apt
update fails and the box ends at bootstrap_failed.
Ruling: T1-D3 `DecodeLaunchInput` accepts only canonical json.Marshal bytes (stricter than asked) — cost if wrong:
Task 2 fixtures must marshal exactly; none in production (the renderer writes the canonical bytes).
Ruling: T1-D4 every script write is atomic and idempotent so a cloud-init rerun after reboot rewrites the same files —
cost if wrong: none.
Ruling: T1-Q1 the image's unattended-upgrades/apt-daily timers are left as shipped; with 443-only egress and the
image's own sources they fail closed (no automatic package updates on managed boxes in 2b-2). Carried to 2c: system
sources on the HTTPS mirror, an unattended-upgrades policy and needrestart behaviour (cf. #359). The drill card records
the effective sources and whether needrestart is installed — cost if wrong: drill boxes go without OS security updates
for the drill's ≤4 h.
Task 1: Astra R1 NOT READY (P1-1 seed-door semaphore held indefinitely by stalled streams, no stream deadline;
P2-1 verified seed not fsynced/dir-fsynced before the unit is enabled; P2-2 `-updates` rendered as a component, not a
suite). Fix round 1 dispatched to the Task 1 implementer (concurrent with Task 2; explicit-path staging only).
Task 1: fix round 1 committed 64f7b619 (5-min stream deadline incl. store reads and socket writes; one stream per box;
fsynced seed + BootDir before unit install; separate base/updates/security sources). Astra R2 READY AFTER FIXES: all R1
resolved, no P1; R2 P2-1 a deadline-truncated 200 (curl exit 18) is not retried by `curl --retry`, bootstrap dies.
Ruling: stop at R2 (no P1, review rule); R2 P2-1 fixed without another round by a bounded script retry loop (403 stays
terminal) — plan Step 3 item 6's `curl --retry 20` is amended accordingly — cost if wrong: the loop is unreviewed by a
third round; Task 2's Astra + Fable review receives it as context.
Task 1: R2 P2-1 fixed 49e78113 (script-owned bounded retry loop, 403 terminal, ≤600 s / token expiry; real-curl
truncated-then-complete and refused witnesses; 2 mutations caught). Task 1: complete (6b7b0f81, 64f7b619, 49e78113);
its final seam is reviewed again as context in Task 2's Astra + Fable review.
Task 2: implemented 413f45cd (DONE_WITH_CONCERNS: no carlos.prev/applied.json written by the stable install — check
first update/rollback on a managed box; cloud-init may rewrite the consumed token on later boots, scrub only on first;
census overlay re-proposed at 49e78113 — unchanged, provision census tests pass). Deviations: DecodeBootInput for the
scrubbed boot-input; stricter reply format checks; 500/502/504 retried like transport errors, other non-200 terminal;
commit by rename (no second secret copy); extra injected seams. 10/10 mutations caught. Astra R1 + Fable R1 running.
Task 2: Astra R1 NOT READY (P1-1 EXDEV install path: dest dir not synced before source shred, and a half-shredded
source can overwrite a valid destination on restart → committed credentials lost after the token is consumed;
P2-1 stable binary chmod 0755 not fsynced before the complete marker; P2-2 scrub not repeated after cloud-init rewrites
user data (obj.pkl deletion triggers rediscovery) and files >16 MiB treated as token-free). Astra rules concern (a)
fine: decidePrev/notePrev handle absent carlos.prev/applied.json. Waiting for Fable R1.
Task 2: Fable R1 READY (8 P3: one-shot scrub vs cloud-init rewrites; post drops transport error; Expires wall-clock;
IMDS barrier checks table not rules; spurious enrol_failed on SIGTERM; partial staging survives a firewall-less boot;
test gaps; /dev/console without O_NONBLOCK). Fable concurs on (a); on (b) cloud-init rewrites user data every boot.
Ruling: T2-F1 Astra P1-1 fixed by refusing (before the trade, token unspent) unless staging and every destination are
on one filesystem; install by rename only, idempotent on restart — cost if wrong: an image with a split /var or /etc
never enrols (bootstrap_failed, deadline cleanup); the drill card records the image's mount layout.
Ruling: T2-F2 scrub repeats on every boot (best-effort on the complete path, fatal on first boot); obj.pkl is kept so
cloud-init does not rediscover; the boot unit orders after cloud-init's user-data write; >16 MiB files are scanned by
streaming. Cheap Fable P3s folded in (console O_NONBLOCK, no enrol_failed on SIGTERM, transport error class, wrong
component case). Remaining Fable P3s deferred: Expires wall-clock, IMDS rule-content check, partial staging on a
firewall-less boot — cost if wrong: hygiene/diagnostic only.
Task 2: fix round 1 dispatched to the Task 2 implementer (concurrent with Task 3).
Task 2: fix round 1 committed f0801639 (same-fs refusal before trade and on resume; rename-only install, committed/
wins; fsync after chmod; per-path rescrub every boot, obj.pkl kept (token remains in that root-only file, accepted);
streaming scan; boot unit After=cloud-init.service cloud-init-network.service; Fable P3s folded). 4/4 mutations caught.
Ruling: census for Tasks 2-3 is proposed once, after Task 3 commits, with joined claims (census-propose writes one
whole-tree overlay; proposing mid-Task-3 would freeze uncommitted units) — provision census tests are knowingly red
between f0801639 and that commit — cost if wrong: none (no CI tip is called green in between).
Astra R2 (scoped) running on f0801639.
Task 2: Astra R2 READY AFTER FIXES — R1 P1-1/P2-1/P2-2 resolved (P2-2 under T2-F2's accepted exceptions), no P1, no
recurrence of the credential-recovery family; R2 P2-1 streaming-scan witnesses don't straddle read boundaries and the
large clean file sits outside the scanned trees. Stop at R2; test-only fix dispatched without another round.
Task 2: R2 P2-1 fixed 5d36d2ce (tests only: TestManagedBootScanStraddles across reads 1/2/17, clean large file inside a
scanned tree; 2 mutations caught). Task 2: complete (413f45cd, f0801639, 5d36d2ce; Astra R2 READY AFTER FIXES → fixed,
Fable R1 READY). Census for Tasks 2-3 pending the joint proposal.
Ruling: Task 4 is built in parallel with Task 3 in a separate worktree (/home/paulca/.cache/managed-fleets-2b2-t4,
branch managed-fleets-2b2-t4 from 5d36d2ce) and rebased onto Task 3 afterwards; census proposed jointly after the
rebase — cost if wrong: rebase conflicts in agent.go/server.go (small, listed by the implementer).
Task 3: implemented e9eb6519 + census 2f64ba10 (DONE_WITH_CONCERNS; 10/10 mutations caught; systemd-analyze verify used
locally; joint census for Tasks 2-3 proposed, seal 2b890007…, record-write re-pins managedPublishFresh/Reconcile/
ReconcileSidecars; provision census green). COPY: "box is joining its fleet" (instancectl/managedadmit.go:24);
"waiting for the console's release signing key to publish the ready record" (managedworker.go:802).
Ruling: T3-Q1 root-runner.py runs a fixed `x.test -test.run` with no env, so rootrunner-tagged tests drop the
CARLOS_MANAGED_ROOT_TEST=1 requirement; the build tag gates them and each still FAILS (never skips) unless euid 0, a
second real uid and (where needed) systemd PID 1 are present — cost if wrong: none (the tag never builds in normal CI).
Ruling: T3-Q2 a BYO box whose /etc or /etc/carlos is not root-owned or is group/other-writable is treated as
managed-with-error and refuses workload starts (fail closed, logged) — bootstrap sets root 0755 — cost if wrong: a
hand-loosened BYO box stops starting workloads until its permissions are fixed. Reviewers asked to confirm.
Ruling: T3-Q3 a workload template added by a later binary gets its drop-in at the next root pass, not during system
apply — accepted for 2b-2, carried to the branch review list — cost if wrong: a new template could start un-gated on a
joining box between apply and the next root pass (no such template exists).
Note: TestPlan14ActivationNamedUnitPreflight and TestClaimReviewControlEntryKeepsServiceLifetime fail locally with
"lifecycle provider unavailable" on main 97c70feb too (controller reproduced) — pre-existing local-environment
failures, not 2b-2.
Task 3: Astra R1 + Fable R1 running.
Task 3: Astra R1 NOT READY — P1-1 lost ManagedAdmit reply / follow-up GET leaves the agent joining and re-reading
ready.json despite durable root admission (C08 family); P1-2 admission drop-ins are not a hard prerequisite of unit
publication (errors logged and continued; declaration read error → empty set; bootstrap.go and systemapply publish
units without the target binary's conditions; seed's template list installed before the stable bootstrap) — T3-Q3
REJECTED (rule-12 family); P1-3 declaredNamedUnits/ensureDropIn trust carlos-writable files/dirs (root-read family);
P2-1 declared prefix names (carlos-.service, carlos-instance-.service) gate maintenance units; P2-2 root tests still need
the env var and TestManagedControlCommitStrict lacks /run/carlos-control; P2-3 GROUP_ADMISSION refusal ignored once
admitted; P2-4 restart-only/rollback witnesses bypass production composition; P3-1 boot pass may dispatch twice.
T3-Q2 confirmed. CENSUS REJECT for internal/host + internal/managedboot envelopes (approve ., appconfig, instancectl,
provision; record-write re-pins approved). Waiting for Fable R1.
Task 3: Fable R1 READY AFTER FIXES (P2-1 root tests still need the env var; P2-2 managed-with-error identity →
log.Fatalf crash-loops carlos-edge; P2-3 start-surface witnesses assert hooks not surfaces, named-unit recovery gate
untested; P3s: ready read while root door down at arming, T3-Q3 cheap closure, double boot pass, door maps I/O to 403).
Ruling: T3-Q3 REVERSED (Astra P1-2): on managed boxes every unit publication path installs and reloads the target unit
set's admission drop-ins first and fails on any error; classification is default-gated (maintenance list is the
allowlist) — cost if wrong: a maintenance unit missing from the allowlist stays gated until admission (fails safe).
Ruling: T3-Q2 restated (Fable P2-2): managed-with-error identity and GROUP_ADMISSION on a managed box take one refused
path — agent/edge/heartbeat/probes keep running, every admission predicate closed; no Fatalf — cost if wrong: a
hand-loosened BYO box serves nothing until its /etc permissions are fixed (visible in logs).
Ruling: ready GET only in a tick where root has just answered managed+not-admitted (Astra P1-1 + Fable P3).
Task 3: fix round 1 dispatched (8 items) to the Task 3 implementer.
Task 4: implemented a5c0afa4 on managed-fleets-2b2-t4 (DONE_WITH_CONCERNS; 10/10 mutations caught; root-read census
red until the joint proposal; claims in task-4-claims.tsv). Deviations: new agent-side code status_unreadable (fail
closed); retry pacing in a boot method, 5-min key deadline; Task 2's fleetKey hook → fleetStore; managed door answers
503 for any no-change outcome; status file written on success (managed_key=ok); no key retry on later boots (a failed
key fails storage until deadline cleanup). Hunks in Task 3 files: agent.go statusTick one line; 2b-2 record-write
layer entries. Astra R1 + Fable R1 running on the side branch.
Task 4: Astra R1 NOT READY — P1-1 root reads the fleet-writable key object unbounded (S3Store.Get io.ReadAll) before
the 4 KiB limit; P2-1 fleetIdentityOK folds registry lookup errors into a terminal 403; P2-2 fleetKeyNotRecorded
(owner record written, registry write failed/ambiguous) is mis-classed as a no-change 503; P2-3 the first-writer race
witness uses a simulated registry; P3-1 filtered claim-invariant run has a failing parent (CI evidence owed).
Waiting for Fable R1.
Task 4: Fable R1 READY AFTER FIXES (P2-1 a failed KeyStatusPath write is swallowed, so a keyless box reports
managed_key="" and could reach ready; P2-2 the door's 503 contract is untested; P3s: heartbeat log noise, 5-min key
deadline with no later retry, leak sweep gaps).
Ruling: a failed first-boot status-file write fails the boot (Fable P2-1); ambiguous door outcomes are retryable 503
and converge on retry, "no change" only where proven (Astra P2-2); lookup errors → 503 (Astra P2-1).
Ruling: the 5-minute key deadline with no retry on later boots is accepted for 2b-2 — cost if wrong: a transient
bucket/console blip at first boot costs that box (deadline cleanup, quota released) rather than a retry.
Task 4: fix round 1 dispatched to the Task 4 implementer (t4 worktree).
Task 4: fix round 1 committed ae1ba1fd (bounded 4 KiB+1 streaming read; fleetIdentityCheck exposes lookup errors →
503; fleetKeyIncomplete → retryable 503 converging on retry; real-door concurrent race witness; status/host.env write
failure fails first boot; 503 contract tests; log rate-limit, leak sweep). 6/6 mutations caught. New COPY: "the
secrets key registration did not finish. try again shortly" (managedfleetkey.go:38). Open copy-review question: the
owner door's "nothing was changed" sentence on an incomplete registration. Astra R2 running.
Task 4: Astra R2 READY AFTER FIXES — R1 P1-1, P2-1, P2-3 and Fable P2-1/P2-2 resolved; R1 P2-2 partly: the owner door
still says "nothing was changed" on fleetKeyIncomplete (R2 P2-1, response-truthfulness family, second round). Audit
event after a committed-registry/lost-reply retry is not re-emitted (inherited best effort, noted). Claim-invariant CI
evidence still owed.
Ruling: stop at R2 (no P1). Two rounds in one family → the stopping rule's "invariant" option is taken by the
controller (Astra's recommendation): one enforced outcome class from the core, both doors map text only from it,
guard tests; the new owner-door sentence goes to Paul in copy review, where he can choose otherwise — cost if wrong:
Paul prefers a different option (refuse up front/cut) and the change is redone at copy review.
Task 4: R2 P2-1 fixed 2379f356 (fleetKeyErrClass: done / wrote-nothing / may-have-written; both doors map text from
it; owner door incomplete → new COPY "the key registration for <fleet> did not finish. run carlos fleets secrets-key
<fleet> <pubkey> again to complete it" (fleetsecretskey.go:159); unknown managed-door errors → retryable 503;
key-in-use classed may-have-written, still terminal 409). Task 4: complete on managed-fleets-2b2-t4 (a5c0afa4,
ae1ba1fd, 2379f356); rebase onto Task 3's fixed tip and joint census pending.
Task 3: fix round 1 committed 82bade12 + census 2ab60ac0 (root-first ready leg; default-gated publication on every
path, any failure publishes nothing; trusted descriptor-walk reads/writes; prefix-name refusal; env var dropped from
root tests, /run/carlos-control fixture; one refused path, no Fatalf; production-composition witnesses; once-only
boot pass; door 500 on I/O). 10/10 mutations caught. New root test TestManagedUnitTrustRoot. Test seam LoadIdentityAs
(test-only, grep-witnessed). Census seal 2e19c2ce…, bootstrapWithGroup re-pinned. Every gate call daemon-reloads on
managed boxes. Astra R2 running.
Task 3: Astra R2 READY AFTER FIXES — all R1 P1s resolved (no recurrence); CENSUS APPROVED for the Tasks 2-3 overlay at
2ab60ac0 (all six envelopes; record-write re-pins incl. bootstrapWithGroup). Remaining P2s: P2-1 a failed reload/
try-restart loses the owed instance-control restart after its ReadWritePaths drop-in is repaired (reproduced);
P2-2 RunAgent's group preflight log.Fatal runs before the managed refused path; P2-3 named-recovery witness calls
refusedByGate, not passOption.
Ruling: stop at R2. The liveness and recovery-witness families recurred across two rounds; the controller takes the
stopping rule's "invariant" option (Astra's recommendation): one managed/BYO startup decision at the RunAgent entry,
before any fatal group preflight, with guard tests through the production entry; an owed control restart persisted
until it succeeds; named recovery witnessed through passOption. Paul is told in the branch report — cost if wrong:
Paul prefers refuse/cut and the change is redone.
Rebase: managed-fleets-2b2-t4 rebased onto 2ab60ac0 (one census-test conflict resolved by merging both layers);
joint census for Tasks 2-4 proposed (seal 2a3c4f73, 51 claims, units the census does not see pruned) and committed
b454d88a; provision census + Task 3/4 targeted host/managedboot/console selections green on the rebased tip;
managed-fleets-2b2 fast-forwarded to b454d88a (Task 4 = 5eb12e44, d93dc701, b06b6fd1).
Task 3: R2 P2s fixed 5e519120 + census 4ff43b37 (owed control restart via root-owned /run marker until a
post-reload try-restart succeeds; one managed/BYO decision at RunAgent before group preflight, managed + any group
signal → refused path, BYO unchanged; named recovery witnessed through passOption; TestGroupNameClassCensus re-pinned
for the joining early returns; census seal 4793f5c2). 4/4 mutations caught. Open note: CARLOS_BOX_REFERENCE hidden on
managed boxes only from the entry's group-reference wait (other readers believed BYO-only; branch review to audit).
TestRootInventoryRefusesContradictoryTarget also fails locally on ad28b503 ("lifecycle provider unavailable"), same
pre-existing family. Task 3: complete (e9eb6519, 2f64ba10, 82bade12, 2ab60ac0, 5e519120, 4ff43b37).
Root-runner run at 4ff43b37 started (host: TestManagedRootAdmissionForgery, TestManagedControlCommitStrict,
TestManagedUnitTrustRoot; managedboot: TestManagedCloudInitRootOwnership).
Root-runner at 4ff43b37: host run 20261109T132510-5456b5 PASS — `--- PASS: TestManagedRootAdmissionForgery (0.10s)`,
`--- PASS: TestManagedControlCommitStrict (1.52s)`, `--- PASS: TestManagedUnitTrustRoot (0.28s)` (full log copied to
sdd2b2/rootrunner/host-4ff43b37-full.log); instance terminated. managedboot run 20261109T132832-4548e0 FAIL —
TestManagedCloudInitRootOwnership: script exit 1, bootstrap_failed, empty stderr; instance terminated; no leftovers.
Diagnosis dispatched to the Task 1 implementer (harness vs real script defect), ≤4 runner runs.
Task 5: implemented 07700395 on managed-fleets-2b2-t5 (cut ad28b503; DONE_WITH_CONCERNS; 10/10 mutations caught;
C4 witness TestManagedProbeSiblingHeartbeat; claims task-5-claims.tsv; record-write layer gains
managedProber.challenge + serveDemoTraffic re-pin; 8 COPY readiness reasons managedprobe.go:43-50). Deviations:
exported SignFleetProbe + hub constants; channel taken from the signed body; hub checks the echo before relaying;
storage judged only on an authenticated reply; budget via the worker's per-box gate + enrolled/publishing guard.
Concerns for Task 6: build the checks from the live server in NewServer and skip when TunnelHost is empty. Hunk in
agent.go runAgent (managedProbeOption(join)). Astra R1 + Fable R1 running.
CI at 4ff43b37 FAILED (internal/host): TestFixedAdmissionNoHibernateEntryPoints/RunAgent (entry-structure witness
broken by the RunAgent startup decision) and TestInstallNamedUnitsWaitsForTheConfigSyncLock (fake root refused as
"identity unreadable" on the bubblewrap CI runner; passes on docs-t1). Dispatched to the Task 3 implementer (fix the
class of fake-root gated-publication tests; production rule stays strict).
Root witness fix 1046b870 (Task 1 implementer): root cause a TEST defect — the witness rendered the golden LaunchInput
whose token expiry (2026-11-09 12:30Z) had passed, so the script correctly skipped the fetch (window closed) and exited
silently. Real boxes render a live expiry. Fix: live expiry in the witness, Harness.Explain diagnostics, the script's
silent exits now name themselves on stderr (exit conditions unchanged, golden regenerated), new unprivileged
TestManagedCloudInitFetchWindow. Census re-proposed (seal cc27a0dc; template claim extended — the master
tasks-2-4-claims.tsv must carry that extension at the next proposal). Root-runner run 20261109T133737-20131d:
`--- PASS: TestManagedCloudInitRootOwnership (0.52s)`; no leftover instances. All four root witnesses have now passed
(host three at 4ff43b37; managedboot at 1046b870); re-run all four at the reviewed final tip before merge.
Task 5: Astra R1 NOT READY — P1-1 the probe reports the credentials-file key ID while the SDK may sign with another
credential (AWS_ACCESS_KEY/AWS_SECRET_KEY aliases, profile/web-identity), so storage can pass without proving the
delivered key (reproduced); P2-1 SDK retries exceed the 3-request probe budget (PUT GET GET DELETE reproduced), and the
console budget test lacks a heartbeat-GET counter; P2-2 probe decoders accept duplicate keys, null scalars, empty
storage objects. Census view: approve the listed units except managedProber.challenge/managedProberFor pending P1/P2.
Deviations accepted (exported SignFleetProbe, channel from signed body, router auth before storage). Waiting for Fable.
Task 5: Fable R1 READY (7 P3: cleanup DELETE shares the challenge context; no hub replay memory; dead publishing
allowance; router reasons collapse 503/502/transport; Task 6 must build checks from the live server, no typed nil;
404 precision; comment on credential choice). Fable judged the env checks sufficient; Astra reproduced the
AWS_ACCESS_KEY alias case, so Astra P1-1 stands.
Ruling: the probe signs with a static provider built from the validated credentials file (no SDK default chain) and
makes one attempt per operation — cost if wrong: none (narrower than the default chain).
Task 5: fix round 1 dispatched (Astra P1-1, P2-1, P2-2 + Fable P3-1/2/3/4/6/7).
Task 5: fix round 1 committed a6aac5e6 (lease.NewStaticFilesStore: static provider from parsed /etc/carlos/credentials,
no retries; strict decoders: duplicate keys, nulls, case-variant keys, exact storage members; cleanup DELETE
WithoutCancel 2 s; hub replay seen-set ≤4096/60 s; three router reasons; 404 precision; publishing allowance KEPT —
verifyManagedPublication → refreshManagedPublication probes a publishing box with stale checks). 6/6 mutations caught.
New COPY (managedprobe.go:44-46): "the fleet hub has no tunnel to this box right now"; "the box did not answer the
probe correctly"; "the console could not reach the fleet hub". Astra R2 running.
Task 5: Astra R2 READY — R1 P1-1/P2-1/P2-2 resolved (witnesses re-run by Astra), census view approves
managedProber.challenge, managedProberFor and the lease envelope delta; NewStaticFilesStore has one production caller
and loses no validation. Task 5: complete on managed-fleets-2b2-t5 (07700395, a6aac5e6).
Task 5: minor (deferred): Astra R2 P3-1 the replay seen-set evicts valid entries at 4096 capacity, so a replay is
possible after enough authenticated traffic (no false readiness, no channel bypass); Fable P3-5 (build probe checks
from the live server, no typed nil) carried to Task 6.
Task 3: CI-test fix 7eda50c1 (test-only): root cause — the test seam used the production identity loader for the
host's real "/" (InstallNamedUnits publishes under "/"); on the bubblewrap CI runner /etc shows owner 65534, so the
strict loader correctly reads managed-with-error and refuses publication; the seam now answers BYO for the host's own
"/" (managed-box tests stub the loader with their fake root; production unchanged). Entry-structure witness updated
to decideAgentStartup with the same BYO guarantee. Reproduced and verified under `unshare --user --map-current-user`;
the full host package exceeds 40 min locally (CI runs it); 213 gated-path tests pass in that namespace.
Task 5 rebased onto 7eda50c1 (clean) with joint census for Tasks 2-5 (seal 576c0e4b, tasks-2-5-claims.tsv, runAgent
claims merged, NewStaticFilesStore claim pruned — not a census-seen unit); managed-fleets-2b2 fast-forwarded to
13ca6944 (Task 5 = 908524bf, c6ac7934). Census + targeted edge/host/managedboot/console selections green before the
final rebase; build + provision census re-checked at 13ca6944.
Controller handover 2026-11-09: previous controller (paseo b2c14ce) stopped on a usage limit mid Task 6 and mid Task 7
preflight. Worktree clean at ef10f2f3, no Task 6 code, no task-6-report; Task 7 left only a scratch infra copy in
~/.cache/managed-fleets-2b2-preflight/pinfra. New controller re-dispatches Task 6 (fresh Opus implementer, same brief)
and Task 7 part 1 (read-only, same brief) in parallel.
Task 7 part 1 (read-only) done: card ~/.cache/managed-fleets-2b-notes/sdd2b2/managed-fleets-2b2-drill-card.md,
evidence task-7-preflight.md. AMI ami-020434b3e0470d552 (debian-13-arm64-20261103-2651), single ext4 root, cloud-init
25.1.4 with cloud-init-network.service, ca-certificates/python3 present, needrestart absent, unattended-upgrades present,
EBS default key AWS-managed (no KMS statement needed). tofu plan (-lock=false, target module.host_ie, ref v0.34.34):
1 add, 1 change, 0 destroy. Open items O1-O7 on the card.
O1 BLOCKER for Paul (infra): carlos-dev-host inline policy would reach 10,689 chars > IAM 10,240 limit (hand-made
carlos-dev-host-route53-demo + root files not seen by the module check); only single fit is dropping the root's
deny-release-key-reads (duplicate of the module's carlos-dev-host-release-key-deny), 58 chars spare. Not decided here.
Ruling: T1-Q1 premise corrected — image apt sources are HTTPS (cdn-aws.deb.debian.org) and work with 443 open, so a
drill box may take Debian security updates; acceptable for the drill, recorded on the card — cost if wrong: an
upgrade mid-drill changes a package under test, visible in console output.
Ruling: boot script apt-get gets a DPkg::Lock::Timeout so an apt-daily/unattended-upgrades lock cannot end the box at
bootstrap_failed; fixed as a small follow-up after Task 6 lands (not concurrent with the Task 6 implementer) — cost if
wrong: one extra small commit.
Task 6: committed 40582b27 (feat: wire managed fleet providers behind an opt-in switch). Astra R1 NOT READY (P1-1
missing keep key masked by delivered-key-still-live → tells operator to delete the remaining working key; P2-1 cleanup
discovers and terminates without the one diagnostic read; P2-2 opt-in config validation incomplete: URL-shaped
tunnel host, reserved bucket prefixes, 512-byte user path; P2-3 one-box test stops at root admission; P3-1 failed
diagnostic read shown as "no boot progress"; P3-2 race timeout recorded as not a failure). Fable R1 READY AFTER FIXES
(P2-1 narrowed 2b-1 guard skips main.go before the KeyValueExpr check; P2-2 deactivated keep key → opaque timeout;
P2-3 cli.md claims key deletion surfaces needs-operator but only a rotation lists keys; P3-1 = Astra P2-3; P3-2 opt-in
checks raw env not parsed cfg; P3-3 enrolment-incomplete boxes skip the read and read errors go unlogged; P3-4 note).
Ruling: Astra P2-3 / Fable P3-1 — the plan text mandates TestManaged2B2OneBox through stable install, edge queue,
agent relay and Reconcile placing/starting the native shop record; the test is extended with fakes, and only a step
that provably needs real root is cited to an existing root-runner witness by name — cost if wrong: a longer test.
Ruling: Fable P2-2 — a deactivated keep key gets a named needs-operator reason in the same family as C2 (no automatic
reactivation or replacement; 2c) — cost if wrong: one more COPY reason.
Ruling: Fable P2-3 — docs describe what the console actually detects (or the console gains the check); implementer
picks the smaller truthful change and reports it — cost if wrong: one doc sentence in copy review.
Task 6: fix round 1 dispatched (Astra P1-1, P2-1, P2-2, P2-3, P3-1, P3-2; Fable P2-1, P2-2, P2-3, P3-2, P3-3).
Task 6: fix round 1 committed 88bae25f (keep key missing/deactivated precede older-delivered check, new reason
fleet_access_key_inactive; cleanup-discovered and enrolment-incomplete boxes get the one console read before
termination intent; failed read gets its own COPY; opted-in config validated before constructors from parsed cfg;
one-box + key-failure witnesses moved to internal/host/managed2b2_onebox_linux_test.go through real boot, stable,
edge queue, prober, root admission and Reconcile; 2b-1 guard closes NewFake in main.go; cli.md reworded: keep-key loss
noticed at next key issue). Implementer concerns: prompt keep-key detection would cost one IAM list per add (not
added); host test swaps http.DefaultTransport; shop record via provision.CreateRecord; GOOS=darwin vet fails on
pre-existing haingress_alias_test.go:134. Astra R2 running.
Task 6: fix round 1 re-review (Astra R2) READY AFTER FIXES — all addressed except Astra P2-3 (composition stops at
admission predicates; a post-admission Acquire fails ha_pool_ineligible because the fixture omits ServedPools); no new
P1/P2; census approves the root `.` envelope delta; P3 fixture emits the CARLOS_SECRETS_PUBKEY unset warning.
Ruling: no third Astra round (Paul's stop-at-first-no-P1 rule); P2-3 + the fixture warning go to one fix dispatch,
checked by the controller (test present, asserts start-after-admission, passes) and by the whole-branch review —
cost if wrong: a weak start witness reaches the final review instead of a task review.
Task 6: fix round 2 dispatched (Astra P2-3 workload start + P3 fixture warning).
Task 6: fix round 2 committed 17c0f48d (test-only: one-box start invariant — joining box's start attempt refused with
ErrTenantAdmission and no bucket request, before boot-ready and before root commit; after admission the same route
takes and releases the instance lease through the production lease client; SecretsPub set, warning gone; mutation
removing the admission gate caught). Controller check: `go test ./internal/host -run TestManaged2B2 -count=1` ok.
Ruling: the witness stops at ExecBackend.Acquire (the only lease-taking site, admission gate first) rather than the
process exec; exec needs a deployed build, litestream restore and systemd delegation; systemd's pre-admission refusal
is covered by root-runner TestManagedUnitTrustRoot — cost if wrong: an exec-path regression after Acquire is caught
only by the dev drill.
Task 6: complete (40582b27, 88bae25f, 17c0f48d; Astra R1 NOT READY → R2 READY AFTER FIXES, no third round; Fable R1
READY AFTER FIXES, all addressed).
Task 6: minor (deferred): Fable P3-4 diagnostic codes lost if the CAS after the out-of-lock read fails; prompt keep-key
detection would cost one IAM list per add (docs say next key issue); fake S3 in the one-box test does not enforce
conditional writes; GOOS=darwin vet fails on pre-existing internal/host/haingress_alias_test.go:134.
Apt-lock follow-up (Task 7 ruling): 3115ba7b + 6ee1791b — both apt-get calls carry -o DPkg::Lock::Timeout=120;
update retries up to 12 times, 10 s apart (lists lock not covered by the dpkg option), then exits with apt's status as
before; golden + TestManagedUserDataAptWaitsForDpkgLock. 3115ba7b's census regeneration replaced 39 reviewed bases
with generic text; corrected in 6ee1791b from the master claims file (overlay diff vs 17c0f48d = template rows,
managedboot coverage pin, seal 70892628…; census-card clean). Not reviewed separately; whole-branch review covers it.
Next: push, CI, whole-branch review (Astra + Fable).
Whole-branch review (base 97c70feb, tip 05538e59): Astra NOT READY — P1-1 local launch-request preparation failure
after the launching commit (first dispatch, Launch=0) records failed and holds quota forever (C1 gap at the
commit-to-dispatch boundary, managedworker.go:560); P2-1 managed refusal path still hands raw CARLOS_BOX_REFERENCE to
newSystemLeg (updates off) and groupStatusTick (heartbeat suppressed or label replaced) — Task 3's deferred "other
readers" item, must fix before merge; P3-1 bootstrap_failed COPY blames release verify/install for any boot failure.
Triage: all other deferred minors follow-up. Apt commits verified by shell witnesses; census correction keeps claims.
CI 05538e59 FAILED (gate): internal/release TestS3StoreOpenersClassified — lease.NewStaticFilesStore (Task 5) S3Store
literal not classified; needs an otherBucketOpeners entry with its reason.
Whole-branch review: Fable READY (P3-1 dpkg lock option is a no-op for update and install waits once, no retry;
drill card line 111 stale; P3-2 opt-in never checks CARLOS_RELEASE_KEY/PUBKEY are one pair → every box
publishing-uncertain with quota held and no reason; P3-3 script unlinks seed-request.json so the Go shred never sees
it; P3-4 roll check: BYO boxes with non-root-owned or group/other-writable /etc or /etc/carlos now refuse all starts
409 — stat preflight on the dev-first roll). Root witnesses owed at the final tip (R1).
Ruling: ONE final fix dispatch (Task 6 implementer) covers Astra P1-1, P2-1, P3-1, the CI TestS3StoreOpenersClassified
failure, Fable P3-1 (install retried like update), P3-2 (key pair guard, named variable), P3-3 (overwrite before
unlink), and card updates (line 111, P3-4 roll preflight, apt behaviour); then one scoped Astra re-review; then the
controller runs the R1 root witnesses at the final tip — cost if wrong: none beyond one fix wave.
Final fix wave committed 34d988c8: P1-1 first-dispatch preparation failure after the launching commit → terminated
with reason, quota released (TestManaged2B2LaunchPreparationAfterCommit); P2-1 managed decision answers no to the
group-reference and own-/etc group-marker checks → updates + heartbeat under the fleet label, workloads refused
(TestManagedRefusedKeepsMaintenance); NewStaticFilesStore classified; bootstrap_failed COPY "the box's boot setup
failed before it could join its fleet"; update+install share the 12x10 s retry, install keeps the 120 s dpkg wait;
release key pair guard; seed-request overwritten before unlink; drill card apt row + P9 BYO /etc stat preflight.
Census seal 27e1c6e7… (runAgent, managedGroupConfiguration, groupMarkerPresent rows updated, others byte-identical).
Implementer concern: root `system apply` checks the group marker itself, so a managed box with a stray group marker
may still have an update refused at the root step (untested). Scoped Astra re-review + R1 root witnesses next.
R1 root witnesses at 8d5f0bcf (code = 34d988c8): host run 20261109T175221-7c8043 — `--- PASS: TestManagedRootAdmissionForgery
(0.08s)`, `--- PASS: TestManagedControlCommitStrict (1.53s)`, `--- PASS: TestManagedUnitTrustRoot (0.39s)` (full log
sdd2b2/rootrunner/host-8d5f0bcf-full.log); managedboot run 20261109T175418-fc135a — `--- PASS:
TestManagedCloudInitRootOwnership (0.55s)`. Both instances terminated; no leftovers before or after.
Final fix wave scoped re-review (Astra): READY AFTER FIXES — P1-1, P3-1, Fable P3-1..P3-4 and the opener CI failure
ADDRESSED; census delta approved (seal 27e1c6e7…, card clean). P2-1 partially fixed: heartbeat and agent update
scheduling repaired, but root `system apply` (systemapply.go:355, separate process) still requires group maintenance
when a stray group marker sits on a managed box (group_maintenance_required / group_config_invalid).
Ruling: parked — managed P2-1 root-apply recurrence. Managed boxes are built by the console with no group marker; the
marker needs root-level misconfiguration; no workload-admission or authority bypass; the fix is in root apply (a
security-sensitive path) and this is the final review's second round with no further fix wave. Follow-up: extend the
managed/BYO classification to root maintenance from the root-owned identity, keeping BYO permit enforcement, with a
guard test through root apply — cost if wrong: an operator who leaves a group marker on a managed box cannot update it
until the marker is removed. Raised to the coordinator/Paul as a merge-time call.
Card P3 (out of scope): "about two minutes" counts sleeps only; install's lock wait adds per attempt; script cap 900 s.
CI 8d5f0bcf FAILED: internal/activator TestStatelessMovedBeforeSpawn (branch does not touch internal/activator; passes
-count=5 locally) — flake; rerun queued (job 5387).
CI rerun job 5387 at 8d5f0bcf FAILED: internal/activator TestStatelessStatefulChangedCopyKeepsStartClassification/
before_declaration. Main fd6d39ec fails the same family (TestStatelessFinalRecordRefusesMoveDuringPreparation/channel);
the branch changes no activator code; both branch failures pass -count=10 locally. Ruling: pre-existing main flake
family (stateless replicas activator tests), not this branch — cost if wrong: a real activator regression is masked;
mitigated by main failing identically. Second rerun queued. Merge gate needs a green branch-tip run (coordinator).
Branch state for handoff: tip 8d5f0bcf (code 34d988c8); Tasks 1-6 complete; Task 7 part 1 card done (read-only);
parked: managed P2-1 root-apply recurrence; O1 IAM policy size blocker for Paul; copy review owed on the COPY inventory
(task-6-report.md "COPY inventory 2b-2" + final-wave COPY changes); Task 7 drill itself needs merge + release + Paul's
approval of the card.
CI job 5390 at 8d5f0bcf: SUCCESS (green branch tip). Ledger commit a2d9b9bf is local, not pushed, so the green run stays the tip CI; push it with or after the merge decision.
Resume 2026-11-10 (finish session): steps 1-2 of the finish handoff were already done above. origin/main moved 52
commits past 97c70feb (28 census overlays added); merge conflicts in internal/console/server.go, internal/edge/edge.go,
internal/host/group_names_test.go, internal/instancectl/server.go, internal/provision/plan9_b8_census_test.go, the
census chain and system.go. #280 holds no 2b-2 census verdict yet and no review approved the final joint overlay as a
whole. Ruling: merge origin/main now (Opus implementer), re-seal the overlay last on main's chain with the same claims
(extended only where main's own bytes moved a digest), CI, then ONE Astra census review of the whole overlay at the
merged tip, recorded on #280 — cost if wrong: one extra census review.
Paul's rulings 2026-11-10 (decisions.md 14-16 via the parent session): (16) no further review rounds unless one
finds a P1; one census proposal for the branch; (15) the Task 7 card widens (Rails + Postgres in the VPC, custom domain,
console restart mid-create, version roll onto the managed box, AWS-side terminate), the drill fleet stays standing,
cleanup becomes a later separately approved step, O1 becomes a customer-managed policy in module region-host.
Card revised (sdd2b2/managed-fleets-2b2-drill-card.md; v1 kept beside it): V9-V13, P10-P15, O8-O15; V13 expected
finding: a ready box terminated from AWS keeps its row ready and its quota held (no watcher yet).
Merge of origin/main 173c7033: 85b66d3a (conflicts edge ServeHTTP: managed probe first, then main's HA control-path
and drain checks; instancectl managedGate outermost; managed-boot moved into main's command registry with parity rows;
seed + managed-key doors moved into routeDecls; record-write layer chained on billingOverviewSpeed). Census re-sealed
last on main's chain, same units, 8 claims extended for main's own digest moves, runSystem/systemVerb claims dropped
(main's code now); seal d3906cac…; card clean. Ruling (implementer's design call): main's gVisor units classified —
carlos-instance-gvisor@ and carlos-demo-build-gvisor@ workload (gated), carlos-instance-gvisor-probe and carlos-runsc
maintenance (run before admission, like the other probes) — goes to the census reviewer; cost if wrong: a platform
installer runs on a joining box before admission. Targeted tests, cross-builds and -race edge/instancectl green.
Copy deck served (78 strings): copy-review e3d467ylbkq54c4l4cyocjagua.
Next: push, CI, one Astra census verdict on the whole overlay at the merged tip (recorded on #280), R1 at the merged tip.
R1 root witnesses at the merged tip ac5e4aa6: host run 20261110T174717-8f1821 — `--- PASS: TestManagedRootAdmissionForgery
(0.11s)`, `--- PASS: TestManagedControlCommitStrict (1.52s)`, `--- PASS: TestManagedUnitTrustRoot (0.66s)` (full log
sdd2b2/rootrunner/host-ac5e4aa6-full.log from s3); managedboot run 20261110T174923-d3bca8 — `--- PASS:
TestManagedCloudInitRootOwnership (0.52s)`. Both instances terminated; no plan14-root-runner leftovers before or after.
Later commits are edge-only and test-only, so these stand.
Census (the branch's one proposal, rule 16): Astra whole-overlay verdict at ac5e4aa6 APPROVED (58 units, 10 envelopes,
record-write layer, gVisor classification, 8 merge claim extensions) with P2-1: probe markers survived the reserved
replica-console forwarding path. Fixed 69d543bb (strip right after the managed-probe branch; witness case; mutation
caught); scoped Astra census check APPROVED, seal 31622206…. Verdict recorded on #280.
CI ac5e4aa6 and 69d543bb FAILED in internal_host@0: TestPlan14LaunchVerifierCallerOrder/guard-close "caller
deadlocked" (2 s window). Root cause (debugger, by timings + goroutine dump, not reproduced locally): the caller migrated
a fresh SQLite registry inside the window; modernc libc's process-wide malloc lock is contended by parallel tests on a
slow shard. Test-only fix 649d0616: registry migrated in setup, timeout unchanged; rebuilt shard 0 passes -count=3.
CI 649d0616 FAILED in rest: internal/lease TestMirrorPrefixParallelContextEnds (main's test from 771ca01b; branch's
only lease change is endpoint.go NewStaticFilesStore; passes -count=200 locally). Ruling: main flake, rerun via this
ledger commit — cost if wrong: a real MirrorPrefix cancellation bug is masked, but this branch does not touch it.
Copy deck approved by Paul 78/78, no edits (review e3d467ylbkq54c4l4cyocjagua). Drill card revised per rule 15.
2026-11-25 (Paul, decisions 20-23 via the coordinator): MERGE 2b-2 after merging main; card rev 3; follow-ups.
Merge of origin/main 65951fbb: 96b2c6cc (183 commits; conflicts resolved both sides: edge ServeHTTP link pin first, then
managed probe, then the probe-marker strip on every request, then main's HA/drain; RunAgent markAgentStart before the
startup decision; fastTick keeps main's serial hold with managedReady told the serial was not read; named-units
admission drop-in moved into installNamedUnitsLocked so main's second writer gates too; carlos-edge-drain.service,
carlos-mailer.service/.socket and carlos-mailer-arm.path classified maintenance; fleetprobe 503s via UnavailableHeader
for #421). Astra census re-confirm APPROVED (judgement calls a-e approved).
Main's new gates then failed the branch, each fixed, none raised: c7d75072 bounded AWS client (NewStaticFilesStore via
rootaws.BoundedHTTPClient) and systemctl via systemd.Command in newManagedBoot (Astra census check APPROVED, new unit
newManagedBoot accepted-legacy); 0a4564fa staticcheck SA findings in three tests; 655fa96e code-health ratchet (10
offences: test sleeps to signals, ctx threaded into RunSystemManagedBoot/newManagedJoinAt, managed blocks extracted from
serve, ServeHTTP, runAgent, Reconcile, server.go and agent.go; record lowered by make code-health-record); Astra census
check of the splits APPROVED, seal 4bb3547d…; 54ea6767 TestRunAgentStartupWiring follows agentBootPass (test-only).
Census verdicts recorded on #280. R1 root witnesses PASS at 96b2c6cc and at 655fa96e (host runs 20261125T135046-70477e,
20261125T164101-f9e56e: TestManagedRootAdmissionForgery, TestManagedControlCommitStrict, TestManagedUnitTrustRoot;
managedboot TestManagedCloudInitRootOwnership); instances terminated, no leftovers.
O1 follow-up: not needed. main's f359ec13 already made the managed-fleet grant a customer-managed policy with a
two-step managed_fleets_inline_retired input; the drill's dev root sets it true. Empty branch managed-fleets-iam-policy
deleted.
Rails Postgres example: branch rails-shop-postgres (examples/rails-shop-postgres), Astra R1 NOT READY (P1 DATABASE_URL
leak in boot errors; P2 secrets-key prerequisite) -> e0be1aeb R2 READY; copy by Luna (delegated); gitleaks fix 83e97d9c;
CI green at d449e7b6. Merge on Paul's go.
Drill card rev 3 (sdd2b2/managed-fleets-2b2-drill-card.md; v2, v3a, v3b kept beside it): Postgres container on a
t4g.nano, V9 on examples/rails-shop-postgres, V12/V13 on throwaway drill-2b-e with exact-name cleanup and continuing
abort custody, defaults hostname echo.drill-2b.dev.oncarlos.com and standing cost USD 0.95/day expected, 1.50/day
escalation threshold. Astra completeness read 1 NOT READY (5 P1, 4 P2) -> fixed -> read 2: one retained P1 (abort
custody after handoff) -> fixed with continuing custody per rule 23 (Paul may cut V12-V13 instead, O18); no third read.
