# Code review findings: never saved, round 3 (#1969)

Reviewed: `origin/main...c03389307`. Astra 6.3 (high): code NOT READY, 4
findings; root-read census APPROVED. No finding breaks INV (an instance never
starts empty after a tie or move unless its release keeps no database).

This was the last of the three rounds. The four fixes below came after it.
Each has a test that failed before the fix. No reviewer has read them.

| # | Finding | Answer |
|---|---|---|
| 1 | A rescue can start its build past a hold on another build that root reports failed | **Fixed.** `keptOnAnother` is now the one rule for which build a rescue may start: not under a record pin to another build, and not while root holds the instance on another build (failed included) or cannot say. The first attempt and the second one's final check both ask it. |
| 2 | Detach of a label used again goes ahead without `--terminated` | **Fixed.** When records name the box, both detach handlers refuse until the machine is confirmed terminated, before they ask about saved copies and before anything is written. The answer is the existing one for a labelled box. |
| 3 | The first pass counts rows the sweep never checks | **Fixed.** It filters the rows first, so its limit counts only the instances it asks about. |
| 4 | `--accept-no-saved-copy` forgets its first list after a shorter one | **Fixed.** The first accepted list stays for the whole command. |

Fix 1 was not whole at first, which Astra saw while it checked the census
afterwards: the second attempt's pre-exec record names the rescue's build as
the last one executed, so a hold that appears between the attempts on a build
root reports failed reads as a hold on the rescue's build by the time of the
final check. The record itself now refuses a rescue (`WithRescue`) while the
state read for that write holds the instance on another build, and writes
nothing. `TestTheRecordRefusesARescueOffTheHeldBuild` failed before that.

After the review `doWakeChangingMode` moved to `stateless.go`, and the part of
`doWakeOnce` that answers a failed restore became `restoreFailed`, to stay
within the code-health record. Neither changes what they do.

## Astra 6.3

## Part 1 — Round 3 findings

### P1 — Blocking

**1. A rescue can still bypass a failed held target.**

`internal/activator/wakecheck.go:119–123,259–263`  
`internal/activator/activator.go:2840,2891–2896,3123–3128`  
`internal/host/rolloutdeclined.go:114–120,229–235`

**Invariant — A held instance is rescued only on its own build.**

A box that declined overlap swaps has a non-nil planner because it retains failure records. That planner returns an empty plan for an unrestricted live build.

Between rescue attempts, the instance becomes held on v1, which root reports failed. The captured stateless build is v2. `wakeCheck` discards the held target because a planner exists. The retry then uses its synthetic plan without consulting that planner. `heldIdentityOK` accepts the empty target, and `HeldExecStale` also exempts failed targets (`internal/release/heldwake.go:148–150`).

With a manual or major hold and no record pin, the new final pin check cannot prevent v2 from starting. No planner chose that recovery.

**Smallest fix:** Refuse a failed held target on a rescue retry, even when `a.Planner != nil`. Preserve the existing exemption for genuine planner recoveries. Extend the rescue test with a non-nil planner returning `WakePlan{}` and a failed held target appearing between attempts.

This is another finding in the held-build selection family from rounds 1 and 2. I recommend enforcing that invariant in one place, with a guard test.

**2. The restored labelled mark enables a move without confirmation of termination.**

`internal/console/fleets.go:661–675,1882–1903`  
`internal/console/nosavedcopy.go:273–287`  
`internal/console/fleetrelabel.go:155–178,463–473`

**Invariant — A box holding labelled records requires confirmation that its machine has terminated.**

Reactivate a detached label whose records still name it. Its `LabelledAt` is zero. Detach it without `--terminated`, with a known saved copy or an accepted warning.

Both detach handlers run `detachHeld` before the new gate reconstructs the mark. The gate then writes the mark, detaches the box and enables the immediate move to the sole survivor.

The new evidence since round 1 is that the round 2 fix now actively enables the previously stranded move. The replacement machine may still be running, and its latest writes may not have reached storage. Accepting the saved-copy warning establishes nothing about termination.

The new regression test at `internal/console/nosavedcopy_test.go:338–363` supplies `terminated:true` throughout.

**Smallest fix:** Treat outstanding records discovered by the gate as evidence requiring termination confirmation at both detach handlers, before writing the mark. Test the unconfirmed request with and without a known copy. Both must leave the registry and records unchanged.

### P2 — Should fix

**3. The first-pass budget counts routes the sweep never checks.**

`internal/activator/savedcopy.go:243–268,290–297`  
`internal/host/savedcopy.go:25–32`

**Invariant — Startup inventory work is bounded by the instances being surveyed.**

`SavedCopyFirstPass` budgets batches using every registry row. `SavedCopySweep` filters those rows independently and can revisit previously checked hosts once their backoff expires.

With 1,000 eligible instances and 9,000 excluded routes, five-second negative answers allow 100 consecutive batches instead of ten. A simulation of the implemented scheduling rules gives 10,000 checks and almost fourteen hours before refreshing the route list. Every eligible instance had already been checked after the first ten batches.

The infinite loop is fixed. The excess work remains.

**Smallest fix:** Freeze the eligible hosts for the startup pass and consume each once. Retain the ordinary due-time scheduling for subsequent ticks. Add excluded routes to the advancing-clock test.

### P3 — Follow-up

**4. Flag acceptance forgets previously accepted identities when a retry returns a subset.**

`nosavedcopy_cli.go:134–146`

**Invariant — The flag retains the first accepted identities for the command.**

If the first list contains A and B, a later response contains only A, and the original A and B subsequently return, the command refuses B because line 146 replaced the original acceptance with the subset.

This fails safely. It cannot accept a recreated instance.

**Smallest fix:** Assign `flagAccepted` only when it is nil. Add an A+B → A → A+B regression case.

### Round 2 disposition

| Finding | Result |
|---|---|
| 1. Rescue recovery exemptions | Partly resolved. Failed held targets remain exposed. |
| 2. Reactivated label stranded | Movement fixed. Termination confirmation remains blocking. |
| 3. Unbounded first sweep | Infinite loop fixed. Mixed inventories still cause excess work. |
| 4. Lost managed-add response | Recreated identities correctly refused. Subset handling is a follow-up. |
| 5. Future-dated survivor | Resolved. An undecided move now treats the evidence as incomplete. |
| 6. Incorrect upgrade advice | Resolved. The revised wording also covers oversized heartbeats and silent boxes. |

**Checked and sound within this round's scope**

- **1, partially** — Ordinary planner recoveries retain their existing behavior. Rescue carries its verified declaration, requires lease release, checks the final record pin and retries only once.
- **2–3** — No new issue in the stateless exemption or storage identity changes.
- **4–5** — Known destinations and incomplete or future-dated heartbeat evidence.
- **6–8, partially** — Managed growth, accepted trash behavior and lock ordering. Detach has the exception above.
- **9, partially** — The first pass terminates and prioritizes unseen hosts.
- **10, partially** — Changed creation times are refused across transport retries.

I found no violation of the empty-start invariant itself. The two P1s concern separate decisions about which build may run and when a box may be removed. Both can be refused up front without cutting stateless rescue or saved-copy reporting.

**NOT READY**

## Part 2 — Root-read census

Reviewed `origin/main...c03389307dc9d49a315b4afc814468e4bdc9ae30` against the proposed card and overlay.

### Existing dispositions

| Unit | Verdict | Evidence |
|---|---|---|
| `cli.go` `runShip` | APPROVE | 2529–2533. Passes existing flag values to the release-copy command. |
| `activator.go` `type Service` | APPROVE | 1492–1495. Two in-memory reporting structures. Existing authority retained. |
| `backend_exec.go` `ExecBackend.restorePlainStaging` | APPROVE | 1223. Adds an error classification while retaining the refusal. |
| `plannedselection.go` `recoverySelection` | APPROVE | 58–64. Narrows the recovery exemption. |
| `startrule.go` `ExecBackend.startAllowed` | APPROVE | 353–392. Same checks, marker requirements and empty-start refusal. |
| `stateless.go` `Service.statelessFinalRecord` | APPROVE | 372–428. Adds a restriction using the existing record read. |
| `wakecheck.go` `heldIdentityOK` | APPROVE | 259–263. Narrows the good-build exemption. |
| `agent.go` `runAgent` | APPROVE | 1190–1195. Starts an agent-side reporting loop. Existing authority retained. |
| `agent.go` `statusLoop` | APPROVE | 4905–4912. Copies agent observations into private probes. |
| `dryrun.go` `DryRun` | APPROVE | 491–496,595–607,691–697. Extends private-field leak checks. |
| `dryrun.go` `dryRunFixtures` | APPROVE | 298–307. Fixture data only. |
| `snapshot.go` `CollectBox` | APPROVE | 1536–1545,1594–1601. Copies supplied observations into private metrics. |
| `activator.go` `Service.doWakeOnce` | APPROVE | 3082–3087,3111–3137. Reuses the existing placement read and established staged-launch machinery. |

### New and retired dispositions

| Unit | Verdict | Evidence |
|---|---|---|
| `activator.go` `Service.doWakeChangingMode` | APPROVE | 2658–2693. Existing retry body, retaining cleanup and lease-release checks. |
| `savedcopy.go` `Service.SavedCopyFirstPass` | APPROVE | 293–297. Iteration over supplied routes. |
| `savedcopy.go` `Service.SavedCopySweep` | APPROVE | 222–287. Agent-side record and replica observations using existing clients. |
| `savedcopy.go` `Service.noteStartRefusal` | APPROVE | 76–126. Classifies refusal evidence and optionally lists the existing replica prefix. |
| `savedcopy.go` `savedCopies.answer` | APPROVE | 306–327. In-memory answer and backoff bookkeeping. |
| `savedcopy.go` `savedCopyRow` | APPROVE | 211–214. Pure route filtering. |
| `stateless.go` `Service.refusedStartRescue` | APPROVE | 331–352. Existing live-identity, storage-declaration and execution-gate interfaces. |
| `host/savedcopy.go` `savedCopyLoop` | APPROVE | 19–40. Existing agent registry listing and sweep. |
| `activator.go` `Service.doWake` | APPROVE | 2648–2654. Quiet disposition justified. The former route-reading body is separately inventoried. |

The eight new `accepted-legacy` dispositions and the quiet retirement are appropriate.

### Re-pinned envelopes

| Envelope | Verdict | Evidence |
|---|---|---|
| `.` | APPROVE | `ship_from_release.go:92–130,261–263,363`, `nosavedcopy_cli.go:68–164`, `instances_cli.go:778–819`. CLI flag handling, API requests and presentation. |
| `internal/activator` | APPROVE | `activator.go:2658–2693,3123–3137`, `stateless.go:92–158,331–352,372–428`, `wakeplan.go:56–59`. Existing staged identity verification and launch interfaces remain. |
| `internal/host` | APPROVE | `agent.go:1193,4908–4910`, `savedcopy.go:19–62`. Reporting runs as the existing `carlos` agent, confirmed by `units/carlos-edge.service:29,58`. |
| `internal/lease` | APPROVE | `storeid.go:32–80`. Existing region resolution and storage configuration, normalization and hashing. |
| `internal/startwords` | APPROVE | `words.go:48–161`. Pure formatting. No execution or external reads. |
| `internal/status` | APPROVE | `dryrun.go:595–607`, `snapshot.go:1536–1601,1635–1666`. Private reporting and size fallbacks. |

The Part 1 held-target finding is an agent selection error. The root executable validator still independently checks the account, app, exact staged path and digest (`internal/instancectl/stagedexe.go:46–79`). The detach finding is confined to the console. Neither expands root's accepted inputs or weakens its validator.

Read-only review as instructed. Tests and census overlays were inspected, not executed. No files changed and no network calls made.

**APPROVED**
