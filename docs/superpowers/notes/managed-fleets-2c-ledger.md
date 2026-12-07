# SDD ledger — plan: docs/superpowers/plans/2026-11-10-managed-fleets-2c-lite.md

Managed fleets 2c-lite build ledger: tasks, commits, review results, rulings and deferred minors.
Branch managed-fleets-2c, cut 2026-11-29 from managed-fleets-2c-plan b9b4bb5b (rebased onto origin/main d64ee012;
2b-2 merged as 72e6fe91 on 2026-11-25). Plan approved by Paul 2026-11-25 (rule 24).
Controller: Opus session (handoff-build-2c-lite from 8423ef5). Implementers: Opus subagents, one per task.
Reviews (rule 16): Astra (codex gpt-6-astra, high) one round per task; Fable 5.2 on Tasks 1, 4, 5, 7, 9, 10 and the
branch. Later rulings supersede earlier ones on the same point.

Ruling: SDD workspace (briefs, reports, review packages) lives in /home/paulca/.cache/managed-fleets-2c-notes/sdd;
the worktree stays clean — cost if wrong: none.
Ruling: rule 20's IAM follow-up (customer-managed policy) has NOT landed on main at d64ee012; Task 10 does the full
change — cost if wrong: a merge conflict with that branch if it lands mid-build (read main before Task 10).

## Pre-flight

Citation drift and conflict scan (Opus, 2026-11-29): ~155 citations on main d64ee012, 19 changed semantics, 0 missing;
full tables in /home/paulca/.cache/managed-fleets-2c-notes/sdd/preflight-drift.md (implementers read it for current
lines). 2b-2-owned files: line shifts only. Rulings on its findings (binding plan amendments; every brief points here):

Ruling F1 (Task 1): `SetFleetAuth` is built on `swapAuth` (which also captures and closes changed link connections),
taking the held set in the same critical section; `SetDynamicAuth` stays a wrapper keeping the held set — main moved
the auth swap; skipping the link-close capture would regress link auth — cost if wrong: none beyond Task 1.
Ruling F2 (Task 1): `firstUnheldOfFleet` also drops draining/closing channels (test `tunnelConnLost` under the one
lock; `serving()` takes `h.mu`); `serveManagedHold` sits in `serveReservedFirst` behind `!pinned` beside
`serveManagedProbe`; `serveFleetHold` in `serveHub` beside `serveFleetProbe`; the hub's 503s use
`UnavailableHeader(w, code, 2)` as the probe does — cost if wrong: a held channel routed during its own drain.
Ruling F3 (Task 7, Review Focus 4): main now relabels one-box fleets after a labelled box detaches (`relabelView`,
`relabelAfterDetach`). `stepManagedLostMove` stays (moves before detach, within a minute) but is implemented as
`relabelFleet` over `loadFleetViewRequiredAt(..., true)` with main's `movableVerified` / `chooseMoveDestination` /
`recordDestinationsRefused`; Review Focus 4 reads "the confirmed box's records move before the terminating CAS; a
restart between resumes; a failed relabel write holds the detach"; `TestManagedLostSuspicionBudget` asserts no listing
beyond what `relabelView` already reads (one-box fleets with a labelled detached box pay main's existing read, not a
new one) — cost if wrong: a budget assertion re-cut in review.
Ruling F4 (Task 10, Task 12): rule 20's follow-up landed inside the 2b-2 squash (one customer-managed
`aws_iam_policy.host_managed_fleets`, `${iam_name}-managed-fleets`, a 6,144-character precondition, its attachment,
variable `managed_fleets_inline_retired`, default false). Task 10 (a)/(a') shrink to verifying it against the plan's
grant and to a test proving the rendered policy for the first target's inputs stays under 6,144 characters (if it
cannot, the implementer STOPS and reports: a split into `-compute`/`-storage` would then be needed and is a controller
call); (b), the separate managed boundary behind `managed_fleets_legacy_boundary`, is built as planned. Task 12's card
IAM step uses `managed_fleets_inline_retired` (false at apply, true after the attached policy is verified) — cost if
wrong: the card's IAM step is re-cut before the drill (Paul approves the card anyway).
Ruling F5 (Task 6, Review Focus 5): the gate `NOT EXISTS` clause goes into `claimRawSetAppPlacementIf` (place door,
backfill) and `claimRawSetAppPlacement` (`apps create --place`) plus the claim and demo writes; on `!ok` the place door
does one gate read to answer C53 (gate set) rather than the existing incarnation-changed copy; the mapping is explicit
and `TestPlacementWritesCarryGate` handles multi-line SQL — cost if wrong: a gated place answers with the wrong copy.
Ruling F6 (Tasks 5-7): new verbs (`fleets boxes remove`, `fleets remove`, `system managed-fleets confirm-gone`) are
clireg nodes (Customer / Operator; confirm-gone gets its own runner since `runSystemManagedFleets` refuses positionals)
and return errors, never `log.Fatal`. C01/C04/C46 changes and the new verbs re-record `testdata/clireg-golden.jsonl`
with the repo's own recorder (find it from `TestCLIGolden`; never hand-edit to pass), and `make parity-doc` output
(`parity/parity.tsv`, `parity/cli.tsv`) is committed — cost if wrong: CI golden failure, fixed by re-recording.
Ruling F7 (Task 8): the sweep starts with `startClaimWorker("ManagedOrphanSweep")` like main's other workers — cost:
none.
Ruling F8 (Tasks 1, 4, 11): no new lines in files at their code-health record: `managedHoldHeartbeat` lives in a new
host file and `statusTick` stays net-zero lines; console `newManagedHoldSender` lives in `managedprobe.go`; the remote
`FleetChannelsHeld` case either extracts a helper out of `dispatchRemote` or raises its record with a `# raised:`
reason (implementer's pick, stated in the report); Task 11's gate adds `make code-health` — cost if wrong: CI ratchet.
Ruling F9 (Tasks 9, 11): `groupMarkerPresent` has 19 call sites (new: namedunitsfetch.go:256, harmless, it skips
managed boxes via `resolveFleetIdentity`; a second systemunits.go site :80/:105); Task 9's caller list and the census
claim use the current set — cost: none.
Ruling F10 (Tasks 1, 4, 11): (a) production `ManagedHold` gets a root+owner seam (`managedHoldAt(root, owner, ...)`
or equivalent) so `TestManagedHoldDoor` runs on fake drop-ins; production passes "/" and `RootOwner{}`; (b) Task 4
issues holds with `IssuedAt: now.UTC()`; (c) Task 11 drops the "replica-routed request" case from the harness world
(no replica routing there): the refusal is path-independent and Task 1's root witness proves no gated unit starts after
the commit whatever routed the request; hub fallback and a stale bound proxy stay in Task 11 — cost if wrong: one
routing path proven only at the box, which is where rule 21 puts the guarantee.
Ruling F11 (Tasks 4, 7, 8): Task 4 adds the `managedLost` type and `Lost` field in the launch blob with no behaviour
and leaves the Lost precedence as a no-op seam Task 7 fills; `managedConfirmDelay` takes the check counter as a
parameter; every schedule in the plan is a delay between checks (+1, +2, +5, +10 min then hourly = cumulative T+1,
+3, +8, +18); Task 7's sweep-driven tests call `noteManagedLostFromSweep` directly, the sweep-first versions run in
Task 8/11 — cost if wrong: a schedule constant re-cut in review.
Ruling F12 (Tasks 6, 11): a trashed app still blocks fleet removal (Trash keeps `placement`; restore would otherwise
place an app on a removed fleet), so the fleet door keeps counting it and C27 is unchanged; Task 11's "shop deleted;
fleets remove" case purges shop first — refuse-up-front over a restore that lands nowhere — cost if wrong: a member
must purge a trashed app before removing its fleet (UX follow-up for Paul, no new copy).

## Build

Ruling: Tasks 9 and 10 (host/group_maintenance.go, infra; no file overlap with Tasks 1-8) are built in side worktrees
~/.cache/managed-fleets-2c-t9 / -t10 (branches managed-fleets-2c-t9 / -t10 from cad1bb15) in parallel with Task 1,
then rebased onto the build branch after Task 8 so commits land in task order — cost if wrong: a rebase conflict.
Task 1: dispatched 2026-11-29 (BASE cad1bb15). Task 9, Task 10: dispatched 2026-11-29 (BASE cad1bb15, side worktrees).
Task 9: built 9518c932 (side wt, DONE; 5/5 mutations killed; root witness TestRootManagedBoxOwnershipRootRunner
compiled, runs at the tip). Astra + Fable R1 running.
Task 10: built 61a9b291 (side wt, DONE_WITH_CONCERNS; the landed managed policy renders 4,230-4,714 chars for the
first target's input shape, under 6,144: no split; separate boundary behind managed_fleets_legacy_boundary; 9/9
mutations killed). Astra + Fable R1 running.
Carry to Task 12 card (T10 concerns): (1) dev applies with managed_fleets_legacy_boundary = true first, else the plan
strips/deletes the boundary the standing drill-2b users are bound to; (2) the first target's first apply needs
managed_fleets_inline_retired = true (its root's own inline policies are invisible to the module precondition).
Task 9: Astra R1 READY AFTER FIXES (P2-1 only: root-runner evidence for TestRootManagedBoxOwnershipRootRunner +
2b-2's three R1 witnesses at the reviewed tip — controller, Task 11/landing). Fable R1 READY (P3-1 comment/census
consumer list: adopt reaches it, instance-control does not; P3-2 positive control; P3-3 two identity seams; P3-4 text
guard accepted; P3-5 runbook line: managed images keep fs.protected_hardlinks=1 → Task 12 runbook). P3-1..3 sent back
to the implementer (no re-review: rule 16, folds into the branch review).
Task 10: Astra R1 NOT READY (P1-1 plan-mandated: default managed_fleets_legacy_boundary=false strips existing fleet
users' S3 access on an upgrade that omits it; P2-1 hard-coded arn:aws:; P2-2 ARN overrides mask the fresh-plan
dependency). Fable R1 READY AFTER FIXES (P1-1 commit breaks internal/objstore TestTerminationProofCredentials
tripwire; P2-1 same silent strip; P2-2 evidence gap; P3-1..4).
Ruling: managed_fleets_legacy_boundary has no default; plan refuses when managed fleets are enabled and it is unset
(refuse up front, not a silent strip); the card's get-user boundary check gates the false apply — cost if wrong: every
root enabling managed fleets must state one more variable.
Ruling: managed fleets are aws-partition only (the file already assumes it; data.aws_partition is counted on group
mode); `arn:aws:` stays with a comment — cost if wrong: a GovCloud/China deployment needs a later change.
Fix round sent to the implementer (tripwire re-evaluation, explicit variable, fresh-enable test, P3-1..3).
Task 9: complete (commits cad1bb1..8b38ea1 on side branch managed-fleets-2c-t9, review clean; P3-1..3 fixed in
8b38ea13, P3-3 kept the fixed uid-0 loader and noted the seam pairing; root witness runs at the tip).
Task 10: complete (commits cad1bb1..3fbbb39 on side branch managed-fleets-2c-t10; R1 findings fixed in 3fbbb396:
tripwire re-evaluated — no boundary reaches control/terminations/, re-pinned incl. the new boundary block; legacy
switch null and refused at plan when fleets are on; fresh-enable test without ARN overrides; aws-only comment; 13/13
mutations killed; no re-review per rule 16, folds into the branch review).
Carry to Task 12 card (T10 fix concern 3): `managed_fleet_user_boundary_arn` names the new boundary from the first
apply; CARLOS_MANAGED_FLEET_BOUNDARY must not switch to it until every existing fleet user is moved, or the
console's drift check fails for them.
Task 1: built e313077e (DONE_WITH_CONCERNS; 10/10 mutations killed; one -race; TestManagedHoldRootRunner compiled,
runs at the tip). Ruling: C64 is approved (rule 24: C63/C64 approved unedited); the plan table's pending mark is stale
— cost: none. Astra + Fable R1 running.
Task 1: Astra R1 NOT READY (P1-1 symlinked instance .d dirs skipped by the coverage scan ⇒ a hold reported while an
instance stays startable; P2-1 malformed systemd rows parse as 0; P2-2 reload before signature check; P2-3 root
witness does not prove the stale-loaded-unit case; P2-4 unexplained code-health FAIL). Fable R1 READY AFTER FIXES
(P2-1 = Astra P2-2; P3-1 held_active on every GET incl. the join fast tick; P3-2..7).
Ruling: verify the hold (identity + signature, no write) before the reload; an already-held box returns its id with
no reload — cost if wrong: none (CommitHold re-verifies).
Ruling: held_active only on request (flag from ManagedHoldState) — keeps the join fast tick at zero systemd reads.
Ruling: Fable P3-2 (count reads the live declaration; a plainly active .timer/.path named unit would count forever ⇒
removal stops instances_running, the safe direction) carried to Task 4's brief; P3-3 (tunnelConnLost cc.State under
h.mu, mandated by F2) carried to the branch -race run; P3-4 (Linkat fallback double link ⇒ never held, safe direction)
and P3-7 (agent relays the id; rule 21 accepts) accepted — cost if wrong: P3-3 a lock-order bug found at -race.
Fix round sent to the implementer (P1-1, P2-1..4, P3-1, census additions).
Task 1: R1 fixes in 4221d921 (linked drop-ins refused, verify before reload, strict systemd rows, held_active on
request, witness split; 7/7 new mutations killed; code-health PASS unfiltered; the earlier FAIL was never saved,
unexplained). Root runner started at 4221d921 for the Task 1 + 2b-2 R1 witnesses (leftover check clean before).
Operator text added by Task 1 (Fable P3-6): "instance-control: managed hold: %v", "instance-control: managed hold:
workload units: %v", "agent: status tick: managed hold: root door: %v".
Task 2: dispatched (BASE 4221d921).
Root run 20261129T163810-5c567a at 4221d921 (i-0dce4d8a terminated; leftover check clean after): PASS
TestManagedRootAdmissionForgery, TestManagedControlCommitStrict, TestManagedHoldRootForgery; FAIL
TestManagedHoldRootRunner at the GET helper (answer lacked held/hold_id) after every systemd assertion passed (held
instance refused ConditionResult=no, running instance kept, maintenance unit starts, NeedDaemonReload yes→no across
the door's reload). Sent back to the Task 1 implementer (product vs witness wiring). TestManagedCloudInitRootOwnership
lives in internal/managedboot: run it in the tip run.
Task 1: R1 fix 2 in 3b0dd167 (witness mis-wired: GET lacked ?hold=1 and the ManagedAdmission hook; production
heartbeat path unaffected; `held` back on every answer via a cheap RootHeldMarker read). Root run
20261129T164833-8a6ddf at 3b0dd167 (clean detached worktree; i-0f0aa2b1 terminated; leftovers clean): --- PASS:
TestManagedRootAdmissionForgery, TestManagedControlCommitStrict, TestManagedHoldRootRunner (21.39s),
TestManagedHoldRootForgery. Rerun at the final tip with the rest.
Task 1: complete (commits cad1bb1..3b0dd16, R1 findings fixed; no re-review per rule 16, folds into the branch review).
Ruling: Task 4 runs beside Task 2 in the build worktree (console vs internal/host tests, no shared file; both stage by
name); Task 3 (touches console managedstore/managedworker/managedview) follows Task 4, so branch order is 1,2|4,3,5..
— cost if wrong: a commit-order deviation only (one squash merge at the end).
Task 4: dispatched (BASE 3b0dd167).
Task 2: built 4306f264 (DONE_WITH_CONCERNS; test-only; 5/5 mutations killed). World constructor is
newManagedFleetWorld(t, n) (newFleetWorld exists for the BYO harness) — Tasks 3 and 11 use it. Later boxes'
20-minute deadline counts from about w.now (launchAll runs its pass at min(latest pass, wall clock)) — Task 11 timings.
Incident: Task 2's mutation checks ran `git checkout --` on console files ~16:58 UTC while Task 4 was editing the
same worktree; Task 4 warned to re-check its diff. Ruling: from now on, at most one implementer per worktree whenever
any implementer does mutation checks with git checkout — cost if wrong: lost edits.
Task 2: Astra R1 running (base 3b0dd167; the commit sits on top of Task 1's fix 2).
Task 2: Astra R1 NOT READY (P1-1 hub routing proven by a replacement selector, not production TunnelHub/fleetChannelFor;
duplicated hold-door auth lacks freshness/replay; P2-1 startOn releases the single-writer lease before start, two boxes
run the same shop; P3-1 staticcheck evidence).
Ruling: the world either routes through the production hub (box-10 joining vs box-2 ready, all-held) or drops the
replacement selector and its claims, citing Task 1's edge tests — never a witness that survives removing production's
filter (production-wired witnesses) — cost if wrong: Review Focus 1 proven only at the edge unit level.
Fix round sent (mutation checks by hand edit only, never git checkout, host/edge files only, while Task 4 edits).
Task 2: R1 fixes in 50ec9a73 (world runs the production edge as hub on the console's registry, boxes connect through
the production tunnel client, held set changes only through the real reload; probe/hold through production doors incl.
freshness + replay; held box-1 sorts first vs ready box-2 (box-10 impractical: eight throwaway launches); leases held
until unit exit; fake S3 enforces conditional writes; 4/4 edge mutations caught by hand edit).
Task 2: complete (commits 3b0dd16..50ec9a7, R1 findings fixed; no re-review per rule 16, folds into the branch review).
Carry to Task 11: `dial` reloads the hub first (a box added while hubReloadErr is set cannot connect); the hub's 2 s
reload loop is not run; later boxes' deadline counts from about w.now.
Task 4: built b9d7c3f0 (DONE_WITH_CONCERNS; 19 new tests + existing TestManaged* pass; 13/13 mutations killed;
server.go record 4191→4192 with a raised: reason for one field). Astra + Fable R1 running.
Carry to Task 5/12: a plainly active .timer/.path named unit counts in held_active forever ⇒ every re-run stops
instances_running; C23's "try again" repeats; runbook line (Task 12) and the counts in the O02 log.
Task 3: dispatched in side worktree ~/.cache/managed-fleets-2c-t3 (branch managed-fleets-2c-t3, BASE b9d7c3f0), so
Task 4's fix round can edit the same console files in the build worktree; cherry-picked after — cost if wrong: a
cherry-pick conflict.
Task 4: Astra R1 NOT READY (P1-1 Terminate re-sent after a recorded attempt when the provider still reports running /
after restart; P1-2 an expired removal can terminate after a restart, 16 hold sends per run; P2-1 Terminate error
advances the schedule twice; P2-2 server.go +1 raise). Fable R1 READY AFTER FIXES (P2-1 a stopped removal's drain can
be cleared by finishManagedDrain when begun before DrainClearCompleted; P3-1..5).
Ruling (Review Focus 2 vs 2b-1's re-send on running): after a recorded attempt the removal is confirmation-only
through +1,+2,+5,+10; a re-send only at an hourly-phase check (>= 18 min) that still observes running/stopped on the
exact ID with matching tags, at most once per hourly check; restarts never add a dispatch — cost if wrong: a lost
Terminate costs up to an hour more running time.
Ruling: the deadline comes first; at or after WaitUntil the run stops before any send/read/transition; evidence after
expiry never counts; ≤15 sends per run — cost if wrong: a member re-runs once more.
Ruling: the server.go +1 raise (one field) is authorized by the controller — cost: none.
Ruling: the begin write sets DrainClearCompleted = true; finishManagedDrain never runs for a box with a Removal.
Carry to Task 5 (Fable P3-5): no door may clear a removal's drain (a drained box would sit in terminating on
managed_registry_mismatch with no re-run path).
Fix round sent to the implementer.
Task 3: built 8849a172 (side wt, DONE; 8/8 mutations killed). Astra R1 running.
Task 3: Astra R1 READY AFTER FIXES (P2-1 plan-mandated: summary picks C41 "no box became ready" from the closed op's
error even after an uncertain publication recovers to ready).
Ruling: the summary follows current readiness once publication resolves (C40 when any box is ready now) — cost if
wrong: none (copy ids unchanged). Fix sent to the implementer.
Task 4: R1 fixes in f22c72df (confirmation-only after a recorded attempt, resend only at an hourly check >= 18 min
on running/stopped; deadline first, ≤15 sends incl. the cap pass; one schedule advance; the removal owns the drain;
9/9 mutations killed). Implementer rulings: new removal field `running_reported` lets the cap pass name
instances_running without a heartbeat read; pending/stopping never trigger a resend.
Task 4: complete (commits 50ec9a7..f22c72d, R1 findings fixed; no re-review per rule 16, folds into the branch review).
Task 3: R1 fix in 6a93878a (summary follows current readiness; late-publication regression). Cherry-picked onto the
build branch as 47e29753 + cbf5d7f3 (clean); Task 3's targeted tests pass on the combined tip (awsmanaged, compute,
console, root). Side worktree removed (branch managed-fleets-2c-t3 kept).
Task 3: complete (commits f22c72d..cbf5d7f, R1 finding fixed).
Carry to Tasks 5/7 (T3 concern): a fleet whose only ready box was later removed shows C41 "no box became ready"
(removed boxes are left out of the counts as FinishManagedOp leaves them out).
Task 5: dispatched (BASE cbf5d7f3).
Amadan tasks 1501-1515 (T1-T12, branch review, root witnesses, merge go).
Pushed managed-fleets-2c at 7912f667 (Tasks 1-4, 3). CI failed: TestPlan14RootReadCensus (32 discrepancies) and
TestGroupNameClassCensus (internal/host) — census, expected until Task 11's one branch census proposal (rule 16);
TestEveryGenEventCarriesItsWakesToken/cancelled_by_an_intentional_stop (internal/activator, untouched by this branch;
main's own CI at 784f89e7 is red on TestReplicaConsoleSocketResults) — recheck at Task 11, treat as a flake only if
it passes on a rerun. Ruling: build continues with CI red on census until Task 11 — cost if wrong: a non-census
failure hides behind the census reds; Task 11 reads every failure.
Task 5: built 10f5dcec, 36858fe0 (golden re-record), f9cdee50 (DONE_WITH_CONCERNS; 9/9 mutations killed;
TestPlan9B8RecordWriteCensus now red on the routeDecls digest, for Task 11's census). drainBoxHeld skips the
enrolment-drain clear for a box with a removal (so `fleets drain` cannot clear it either); removal stamp gains
`last_report` for the O02 log. Copy notes for Paul's branch report: C41 after the only ready box is removed; C22
("its machine is terminated") shown for a reserved box removed before launch. Astra + Fable R1 running.
Task 5: Astra R1 READY AFTER FIXES (P2-1 log.Fatal via checkAccountID on the new verb; P2-2 null body accepted;
P2-3 managed_removed shown as LAST ERROR; P2-4 failed op outranks all-removed; P3-1 C22 for never-launched; P3-2
census inventory). Fable R1 READY AFTER FIXES (P2-1 plan-mandated: show/create/add follow forever while a removal is
on the hourly confirm; P3-1 member-level remove; P3-2 stuck-uncertain publishing box has no member path; P3-3 C20
early after a re-run; P3-4..8).
Ruling: follow ends once a removal is past the short confirm schedule; create/add follow only their own op — cost if
wrong: show stops following a box that is still terminating (show is re-runnable).
Ruling: C22 for a never-launched reserved box stays (approved copy, harmless) — for Paul's branch report.
For Paul at the branch report: member-level `boxes remove` (consistent with boxes add and drain; BYO detach-box is
owner-gated) — confirm intended.
Carry to Task 12 runbook: a publishing box stuck uncertain past 20 min answers C06 forever; operator path needed.
Fix round sent to the implementer.
Task 5: R1 fixes in 5e9b9814 (checkAccountIDErr; strict empty-object body; no managed_removed under LAST ERROR;
removed outranks a historical failed op; removal past the short schedule reports `confirming` and follow stops;
create/add follow their own op; C20 on this run's evidence; 6/6 mutations killed; log.Fatal ratchet lowered by 2).
Note: `confirming` is a new removal wire value (show prints the approved note, not the value) — check at the branch
review that no new member-facing string came with it.
Task 5: complete (commits 7912f66..5e9b981, R1 findings fixed; folds into the branch review).
Task 6: dispatched (BASE 5e9b9814).
Task 6: built af59ee93 + 30eaad61 (golden re-record) (DONE_WITH_CONCERNS; 4/4 mutations killed; tests after code,
mutations stand in for RED). Fixed a pre-existing red from Task 5: TestEveryClosedDoorRefusesAServiceCredential door
count 123→125. AdvanceManagedBox's terminating writes now run in a transaction on the unwrapped store handle. Copy
note for Paul: C53 says "lists no boxes" while show still lists terminated boxes. Astra R1 running.
Task 7: dispatched in side worktree ~/.cache/managed-fleets-2c-t7 (branch managed-fleets-2c-t7, BASE 30eaad61) while Task 6 is reviewed; cherry-picked after Task 6's fixes.
Task 6: Astra R1 NOT READY (P1-1 boxes already under a member removal, resumed stopped ones and stampless failed boxes
skip the fleet removal's placed-apps re-check before Terminate; P2-1 claimRawSetAppPlacement re-reads the gate and can
report success on a refused write; P2-2 failed gate clear hidden behind "nothing changed"; P2-3 gate-read error
reported as incarnation change; P3-1 duplicate O13; P3-2 census inventory; P3-3 C53 "lists no boxes").
Ruling: the placed-apps re-check keys on the durable fleet gate, not the removal reason — cost if wrong: none (one
extra SQL read per cleanup pass for boxes of a gated fleet, already in the budget row).
Ruling: copy corrections go to ONE batch for Paul's copy review before merge (no new strings during the build): C53
"lists no boxes" (show still lists terminated rows), C22 for a never-launched box, C41 after the only ready box is
removed — cost if wrong: approved-but-imprecise copy ships if Paul declines.
Fix round sent to the implementer.
Task 6: R1 fixes in 02a5afd7 (gate covers every box in cleanup; zero-rows ⇒ refusal, no re-read; failed clear
surfaces; gate-read error at the place door; O13 only on begin/resume; mutations killed). One gate SQL read per
cleanup pass for any box in cleanup (0 store; settled ready boxes unaffected). Operator code managed_apps_unreadable.
Task 6: complete (commits 5e9b981..02a5afd, R1 findings fixed; folds into the branch review).
Tasks 9 and 10 cherry-picked onto the build branch (211bf766, 1394961b, b7b9631a, 3beda12e; clean) ahead of Tasks
7-8 (ruling: independent files, earlier CI signal; one squash merge anyway). Their Go tests pass on the combined tip
(host TestRootManaged*/group maintenance, awsmanaged, objstore TestTermination). Side worktrees -t9/-t10 removed
(branches kept).
Task 7: built aeeec1fa + d76dfe7a on side branch (DONE_WITH_CONCERNS; 10/10 mutations killed). Astra + Fable R1 running.
Task 12: dispatched in side worktree ~/.cache/managed-fleets-2c-t12 (branch managed-fleets-2c-t12, BASE 24056a37), docs only; carries listed in its dispatch.
CI at 24056a37: only census reds (TestGroupNameClassCensus, TestPlan14RootReadCensus, TestPlan9B8RecordWriteCensus); the activator test passed (flake at 7912f667).
Task 7: Astra R1 NOT READY (P1-1 plan-mandated: a heartbeat after the suspicion permanently blocks operator
confirmation of a box that later died; P2-1 C55 for records no box can take; P2-2 clearing a loss stamp zeroes an
active removal's deadline; P2-3 heartbeat GETs uncounted; P3-1/2). Fable R1 READY AFTER FIXES (P2-1 unmovable records
hold a confirmed box ready forever with hourly whole-view reads; P2-2 a wrong NotFound on a live one-box box is
permanent; P2-3 = Astra P2-3; P3-1..8).
Ruling (rule 18 kept): the confirm-gone door judges "silent now": a heartbeat fresh now clears the unconfirmed stamp
(CAS, O04) and refuses C47; one newer than the suspicion but silent now moves Lost.Since in the confirming CAS; NotFound
is still never auto-confirmed — cost if wrong: an operator confirms a box whose last report came after the suspicion
(the fresh Lookup still must show gone).
Ruling: unmovable records do not hold a confirmed box; logged and left, as main does for a detached box; the hold is
only for movable records without a destination or a failed write — cost if wrong: an unmovable record names a gone box
until someone moves it (main's existing behaviour).
Ruling: copy batch for Paul adds C47 after a clear ("nothing changed" is then untrue) and "not reporting since" =
detection time for sweep stamps; full-date format in C34-C38 accepted; one-box fleets with labels are suspected by
heartbeat (harmless; C51's "within about an hour" inexact) recorded.
Fix round sent to the implementer.
Task 12: built 3e1c8340 on side branch (DONE_WITH_CONCERNS: card adds three steps beyond the plan — tie the 2b-2
instances to box-1, a static app for V2, confirm-gone on drill-2b-e's stale box — for Paul's card approval; dev keeps
managed_fleets_inline_retired = true (store_conversion refuses false at plan); V2/V3 proven by tests only (no SSH/SSM
on managed boxes); the card assumes the 2b-2 drill closes with box-1 ready (its log stops at P15); runbook to recheck
after Tasks 7-8). Astra R1 running.
Task 7: R1 fixes in 22dab5f0 (silent-now door; unmovables do not hold the detach; the dead box's own report no
longer pauses its moves; removal schedule kept on clear; budget asserts both counts; 6/6 mutations killed).
Implementer rulings: a fresh-now heartbeat clears the suspicion even if older than Lost.Since; a fresh heartbeat wins
over a failed Lookup; when another box's old release pauses moves, every record naming the dead box counts in C55's
number.
Cherry-picked as 8ca15e9c, 11eff330, f0473009 (clean); Task 7 tests + TestCLIGolden + Task 5/6 door and gate tests
pass on the combined tip. Side worktree -t7 removed.
Task 7: complete (commits 3beda12..f047300, R1 findings fixed; folds into the branch review).
Task 8: dispatched (BASE f0473009).
Task 8: built c683eb9e (DONE; 7/7 mutations killed). FleetRelabel/ManagedFleets/sweep starts moved into
startFleetWorkers (serve at its code-health limit). noteManagedLostFromSweep now fails the job on a read/stamp error
(and logs the right fleet/label). Copy batch adds: job label "Managed orphan sweep" (operator pages). O10 says
"missing" for a missing machine. One sweep runs at each console start. Astra R1 running.
Task 12: Astra R1 NOT READY (P1-1 I6 untargeted apply; P1-2 IAM rollback leaves migrated users mismatching the
console boundary ARN; P2-1 S3 makes a process instance, not a static route; P2-2 S4 expects C22 where C39 shows; P2-3
runbook says unmovables hold the detach (reversed by the Task 7 ruling); P2-4 runbook keeps the "since suspicion" rule;
P2-5 V3 heartbeat sampling; P2-6 timer/path recovery has no usable procedure; P2-7 no closing reconciliation). All sent
back to the implementer as Astra proposes.
Task 8: Astra R1 READY AFTER FIXES (P2-1 each console restart lists every region again; P2-2 job label not approved;
P3-1 startFleetWorkers reachability untested; P3-2 region union vs budget wording).
Ruling: the first sweep is scheduled from the job's last recorded run (restarts add no listings) — cost if wrong: a
fresh console waits up to an hour for its first sweep.
Ruling: the budget row reads "one listing per distinct configured-or-live-row region per hour" (keeps coverage of
boxes in a region since unconfigured) — cost: none.
Fix sent to the implementer.
Task 12: R1 fixes in 2d688d42 (targeted applies; coherent IAM abort state with recorded original boundaries; static
deploy for V2; C39/C37 then C22; runbook matches Task 7/8 as built; closing read-only reconciliation). Card open
questions O1-O5 go to Paul with the card approval.
Task 12: complete on side branch (3e1c834 + 2d688d4; R1 findings fixed); cherry-picked with Task 11.
Task 8: R1 fixes in b687ad37 (no durable job last-run record exists: the first sweep waits one interval after start,
so restarts add no listings; a console restarted more often than hourly never sweeps — accepted, report-only;
TestServeStartsTheFleetWorkers). Task 8: complete (commits f047300..b687ad3, R1 findings fixed).
Task 12 cherry-picked onto the build branch (docs). Side worktree -t12 removed.
Task 11: dispatched (BASE = tip after Task 12 cherry-pick).
Task 11: built aac798ad (acceptance, 14/14 world tests) + 0d491787 (branch census proposal) (DONE_WITH_CONCERNS; one
-race over the ten packages clean, incl. internal/edge for T1 Fable P3-3; code-health, vet, gofmt, builds, tofu 59/59;
the three census tests pass locally; copy check: all 64 strings byte-exact, none outside the table; 6/6 mutations).
Pushed 0d491787. Astra R1 on Task 11 running; root runner at the tip running (host managed witnesses + Task 9's +
managedboot TestManagedCloudInitRootOwnership; leftover check clean before).
Ruling: the branch review (Astra + Fable, round 1) starts at 0d491787 in parallel with Task 11's review — cost if
wrong: Task 11's test-only fixes land after the branch reviewers read them.
Root runner at the tip 0d491787 (runs 20261130T012848-4fb870 and 20261130T013103-6cf386; i-0fd96164, i-0dee9120
terminated; leftover check clean before and after), full logs from S3: --- PASS: TestManagedControlCommitStrict,
TestManagedHoldRootForgery, TestManagedHoldRootRunner (21.33s), TestManagedRootAdmissionForgery,
TestManagedUnitTrustRoot, TestRootManagedBoxOwnershipRootRunner (0.00s), TestManagedCloudInitRootOwnership. Rerun
only if a later fix touches internal/host, internal/managedboot or internal/instancectl root paths.
Task 11: Astra R1 READY AFTER FIXES (P2-1 restart test never sees delayed termination; P2-2 hold retry passes before
the original deadline (clock runs backwards); P2-3 cut assertion cannot tell terminating from removing; P2-4 no
placement attempt while the fleet gate is set; P2-5 no cut between drain and stamp; P2-6 gated handler can block
forever; P3-1 record serve's 361). Fix round sent (test-only; a production bug found stops the round).
CI at 0d491787: census reds gone; one failure TestFilesSeedSocketStaleRecoveryAndBoundedJoin (internal_host@5,
hostbox ErrChanged "selected authority changed"); passes locally alone (-count=3). Suspected world-test leak of
goroutines/global hostbox authority (fits Task 11 Astra P2-6); added to Task 11's fix round.
Task 11: R1 fixes in 5a7c1f9d (delayed confirmation across restarts, monotonic clock, persisted-state cut asserts,
placement refused while the gate is set — new TestManaged2CFleetRemovePlacementRefused, drain-before-stamp cut,
cancellation-aware gated handler; serve recorded at 361; 4/4 mutations) and cb2a0e15 (CI flake root cause: not the
world — a fork by a parallel test copies the seed test's just-closed listener into a child before exec; 21/300
reproduced, 0 after holding syscall.ForkLock from listen to close; world lease renewers now released at cleanup).
Note for the branch review: P2-2 sets the console's unexported clock through reflect+unsafe from internal/host (no
exported seam); P3-grade, a later exported test seam replaces it.
Task 11: complete (commits 2f52fa0..cb2a0e1, R1 findings fixed).

## Branch review

Round 1 at 0d491787 (Astra + Fable 5.2). Astra NOT READY: P1-1 removal accepts evidence that arrives during a hold/
heartbeat call crossing WaitUntil (deadline checked on the pass's start time; the in-flight remainder of Task 4 R1
P1-2); P2-1 a crash after setting the fleet gate but before the apps check leaves the gate set forever (retry answers
C27 and will not clear an inherited gate); P2-2 card/runbook promise a sweep at console start. Fable READY AFTER FIXES:
P2-1 = Astra P2-2; P2-2 restarts under an hour apart remove the only loss detection for one-box fleets; P2-3 the
fleet gate has no exit while a box cannot finish (stopped removal, absence-unconfirmed failed box, not_found lost box);
P3-1 unconfigured regions fail the sweep hourly; P3-2 stepManagedLostMove reads under the fleet lock; P3-3 C51
"keeps following"; P3-4 hung running box.
Ruling (fault family "removal deadline", second round after Task 4 R1 P1-2 — handoff rule: offer Paul refuse/cut/
invariant): the controller takes the INVARIANT now and flags it to Paul: the store guard refuses the terminating
transition (DrainedAt) at or after WaitUntil on a fresh clock read at the CAS, so no evidence from any in-flight call
can cross the cap; plus a re-read of the clock after the external calls. Strictly safer than today; Paul can still
pick another option — cost if wrong: a removal whose evidence lands in the last seconds stops and needs one re-run.
Ruling: a fleet gate whose request never began a removal (no box carries a fleet removal stamp) is provisional: a
refusing retry clears it; gates covering a begun removal are kept — cost if wrong: none (no box was touched).
Ruling: persist the sweep's last-run time (one SQL value, sweep bookkeeping, not a box mutation) and schedule from it;
restarts neither add listings nor postpone the sweep — supersedes the Task 8 fallback.
Ruling: the gate's no-exit cases get a runbook section with the escalation now; an operator door to clear the gate or
confirm a failed box gone is a follow-up after switch-on (no new copy now). C51 and C53 join Paul's copy batch.
P3-1, P3-2, P3-4 carried as follow-ups.
Round 1 fix wave (Opus): 90af60f0 (deadline re-checked after the external calls and refused by the store guard at
the CAS on a fresh clock read; provisional fleet gate cleared by a refusing retry), cbc5f1eb (sweep scheduled from
its persisted last run, new NonApp table managed_sweep_state written only by the sweep; a console on the new code
sweeps once at its first start), becbb8e5 (card + runbook: sweep schedule, fleet-gate section), 89bf793d (ticker not
sleep). 8/8 mutations caught; census tests pass locally. Card note for Paul: V6 may be recorded as not run if the TTL
comes first.
Round 2 at 2d7cdec1: Fable READY (all round-1 P1/P2 fixed as ruled; P3-1 a hold can still be sent after the
deadline when the inventory read crosses it — nothing drains; P3-2 an accepted fleet removal that stamped no box can
lose its gate on a failing retry; P3-3 two early refusals do not clear a provisional gate; P3-4 = Astra P2-1). Astra
NOT READY: R2 P1-1 a failed reload makes a begun removal's gate look provisional and a retry clears it; R2 P1-2
per-box reasons cannot tell that a fleet removal began (member-stamped boxes accepted by a fleet removal), so a
refusing retry clears the gate of an accepted removal; R2 P2-1 a failed sweep bookkeeping write lists again on every
restart. Round-1 Astra P1-1 (deadline) confirmed fixed by both.
Census (Astra, independent family) at 2d7cdec1: CENSUS APPROVED, seal
ebb3f059c8139133780191dd70d2ccf5afdd8c5e3809107806e28ea33af78be8 (27 units, 9 envelopes, record-write and group-name
layers incl. managed_sweep_state) — to record on #280.
STOP (handoff rule: two rounds in one fault family → Paul chooses refuse up front / cut / invariant): fleet-gate
family (round 1 Astra P2-1, round 2 Astra P1-1/P1-2) and sweep-schedule family (round 1 Fable P2-2, round 2 Astra
P2-1). Asked Paul 2026-11-30 together with the copy batch (serve.sh review, strings in
.claude/worktrees/mf2c-copy/copy-review/strings.json), the drill card approval and the merge question prerequisites.
Controller recommendation: gate = invariant (a durable accepted state for the fleet removal, written before any box is
touched, cleared only by the last terminating write; retries clear only a provisional gate; a failed read never
clears); sweep = refuse up front (no listing unless the last-run write succeeded; bounded retry).
Paul's answers 2026-11-30 (decisions.md rules 29-33): (1) fleet-removal gate: INVARIANT — a durable accepted state
recorded before any box is touched, cleared only by the last box's terminating write; a retry clears only a
never-started gate; a failed read never clears. (2) orphan sweep: REFUSE UP FRONT — no listing unless the last-run
write succeeded, bounded retry. (3) runbook copy: Luna (gpt-5.6-luna) style pass, applied; Paul spot-checks only the
flagged/rewritten strings. (4) 2c drill card APPROVED with defaults; runs on drill-2b only after the 2b-2 drill
(session 02e9dc32, ~/.cache/drill-2b/log.md) closes with box-1 ready. (5) defaults kept: any member may boxes remove;
a trashed app blocks fleets remove until purged. The 8-string copy batch is with Paul.
Fix wave 2 dispatched (gate invariant, sweep refuse-up-front, Fable R2 P3-1 hold-after-deadline, P3-3 early refusals
clear a never-started gate). Luna runbook pass in parallel on a scratch copy; applied by the controller after.
Copy deck (8 strings) relaunched 2026-11-30 from its own scratch worktree .claude/worktrees/mf2c-copy (first link died with its watch PID): http://docs-t1.tail5fd3ba.ts.net:37205/r/bbaik36iletxrki7l34jjplmnq/ — result.json lands in that worktree's copy-review/, never in the build worktree.
Runbook: Luna (gpt-5.6-luna) pass applied as 72560c0b (23 sentences rewritten; inline code, fences and every id
byte-identical; no em dashes; Luna's flags only note undefined terms: "since a time", "the member", HA/SSM/hold/
registry/relabel pass/orphan sweep — left as is). Spot-check deck of the 23 rewrites served from scratch worktree
.claude/worktrees/mf2c-runbook: http://docs-t1.tail5fd3ba.ts.net:42229/r/ftsyk7bwm2nxk677yw77tsxwta/
Fix wave 2: a198fc6b (fleet removal gate: durable accepted state via additive column removal_accepted, set just
before the first box is touched; cleared only by the last box's terminating write; retries clear only a provisional
gate; read failures never clear; no hold sent at or after WaitUntil) and 8831797a (sweep lists nothing without a
successful last-run read and write; 1, 2, 5 min then hourly retry). 7/7 mutations (M9-M15) caught; census tests,
2C worlds, removal/sweep/placement families pass. Runbook lines added in fb1c43b4. Behaviour by ruling: a fleet
removal whose first box fails keeps its gate. Copy note for Paul: after acceptance a failure answers C16 ("could not
start the removal. try again") though the removal is accepted and a re-run resumes.
Round 3 (last) + census re-confirm dispatched at fb1c43b4.
Round 3 (last) at e00f7822: Fable READY (no P1/P2; P3-1 runbook gate-read wording; P3-2 failed reads clear a
provisional gate, against the literal rule). Astra READY AFTER FIXES (P2-1 = Fable P3-2; P3-1 a hold can still post
after WaitUntil when the key fetch crosses it; P3-2 Luna turned "no supported way to stop" into "you cannot stop").
No P1 ⇒ the branch review stops here (rule: first round with no P1, max three). Census RE-CONFIRMED at e00f7822,
seal ebb3f059 unchanged.
Ruling: apply Paul's rule literally (no read failure clears any gate), a last clock check before the hold POST, and
the two runbook fixes as a final small fix wave without another review round (rule 16: no round 4); verified by
targeted tests and CI — cost if wrong: an unreviewed small diff (listed in the merge report).
Final fixes: 477f8bbd (failed placed-apps or box read never clears the gate, even a provisional one; refusals on the
merits and a failed accept write still clear a provisional gate; the hold sender re-reads the clock right before the
POST and caps the request by the remaining wait; mutations M16, M17 caught) and 07c59e42 (runbook: "no supported
way to stop" restored; gate-clearing paragraph matches the rule). Census tests, 2C worlds, removal/placement/probe/
sweep families, code-health pass. No non-test change under internal/host, managedboot, instancectl since the root
witnesses' run at 0d491787, so those PASS lines stand.
CI at 5a759e40: one deterministic failure, internal/console TestManagedReadinessBudget (store-guard deadline invariant from 90af60f0 refuses the test's drained removal: test clock ahead of the guard's clock). Fix wave 1/2 ran targeted tests that missed it. Sent to the fixer (fix the seam, never weaken the guard; run every test that drives a removal to terminating).
Fix d621ef19 (test seam only: the readiness fixture wrote a hold-proved drain with no CAS clock, which the guard refuses by design; new workerDrain helper gives it the fixture's clock; guard unchanged; production writers always install the clock). 103 console tests that drive a terminating transition pass by name; census + code-health pass.
CI PASSED at 12971972 (full suites on amadan hosted runners). Branch ready for Paul's merge go at 12971972510f46e2e43050fc337adb247676ccab (after this
note's commit the tip moves; merge with -expect on the tip shown in the report). Open with Paul, not blocking merge:
the 8-string copy deck (corrections to approved C22/C34/C41/C47/C51/C53 + operator job label and parity note) and
the runbook spot-check (23 Luna rewrites); their results land in a small follow-up branch if they arrive after merge.
