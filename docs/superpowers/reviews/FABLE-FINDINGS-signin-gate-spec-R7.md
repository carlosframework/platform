# Fable findings: sign-in gate spec, round 7

Reviewed: `docs/superpowers/specs/2026-12-07-signin-gate-design.md` (rev 7) at
`62aa57e2f5aa3d4e0633274b6251c2eb56ea4c0a`, against the code it names on that tip.
No tests were run. Every file:line below was read on this tip.

**Independence.** I did not open the other reviewer's round-7 file. One of my own
repository searches (for `rollback` and `prev`, made after I had found
`seedfloor.go`'s `prevOK` rule and was checking whether the spec or an earlier round
covered it) matched two lines of that file and printed them. They state that reviewer's
view of P2-1 below. The evidence under P2-1 is my own reading of the code; the rating is
mine. Weigh the two reports on that finding as less than fully independent.

## Disposition of my round-6 P2s

| R6 finding | Rev 7 | Note |
|---|---|---|
| P2-1, a box can serve a name of the app without advertising it | **Resolved** | §8 judges every edges file's box, whatever it serves or lists, by `lifetimesBoxFloor`'s evidence rules. The code agrees with every rule cited: the per-file loop and the duplicate-label and freshness guards (`internal/console/lifetimes_floor.go:77-114`, `:95-108`, `:119-122`), `ReadSnapshot` and `Complete` (`internal/edgesfile/snapshot.go:259-291`), `LoadBoxesComplete` (`internal/status/fleet.go:236`), ruling (A) (`snapshot.go:207-220`). The §10 test uses production-written files. What the new rule still reads too narrowly is P2-1 below; it is a separate gap, not a remainder of this one. |
| P2-2, a touch within 31 s of a removal or of activation can never pass | **Resolved** | The touch stops before any write at step (1) and again before the stamp at step (4), on the same comparison set makes (`>= t - 31` stops; set needs `< gate_since - 31`). Set answers 409 with `Retry-After` of at most 32 s. After N seconds `t_l - 31` is past the latest of the three times, so the next touch stamps. A note taken between step (4)'s read and the stamp is at or after `t - 31`, so set re-touches: safe. Tests are in §10. |

## Summary of round 7

No P1. Two P2s, both small text changes with a precedent in the code or in the spec's
own other sections. Five P3s.

P2-1 is fail-open, so, as in round 6, I say plainly why I rate it P2: it needs set to
land while some box's system apply across the floor is still open **and** that apply to
fail; the fix is one predicate the console already uses twice. If the coordinator weighs
"unsafe at any likelihood" as P1, the fix is the same sentence.

What I checked in rev 7's new parts and found sound:

- **The all-box floor (§8).** Platform heartbeats and customer-fleet heartbeats are
  separate prefixes (`internal/status/fleet.go:208-210`), so "every edges file's box"
  is platform boxes only. A retired box's edges file refuses set until someone deletes
  it. That is the platform's standing rule, not a new cost: `seedfloor.go:127-130` says
  the same, nothing deletes a retired box's file (`internal/edgesfile/snapshot.go:129-131`),
  and a terminated fixed box's file pages hourly until an operator removes it
  (`internal/host/hadepartures_scan.go:618-620`). A build that is not a release stays
  below every floor (`internal/release/layoutintent.go:396-407`), as the spec says.
- **Store and mode before the first write (§5.2 step 0, §6.1 step 0, §4.2).** Step 0
  reads only memory. The `on` and `off` cases, the transient "starting" case and the
  `cause` handling are consistent across §4.4, §5.2 and §10. The publish's step 0 comes
  before the SQL reserve, so a refused publish leaves no revision behind.
- **The SQL connection under the hold's deadline (§4).** The one connection
  (`internal/console/store.go:123`), `busy_timeout` (`:127`) and the context-free helpers
  (`internal/console/lifetimes_store.go:176`, `:357`, `:408`) are as cited; the three
  tables carry `account`, `app` and `state` (`store.go:517-553`). The cutover gate's
  mutex and the deletion note's are never held across I/O
  (`internal/console/lifetimes_cutover.go:140-275`, `remoteinstances.go:873-881`), so set
  cannot wait on one while it holds the connection. Reads and the commit on one held
  connection also close the gap between the pending-work check and the commit. 8 s plus
  5 s is 13 s, and 20 + 2 + 13 is 35 s. One hazard the guard test does not see is P3-2.
- **The renewal worst case (§6.1).** Re-done: `published_at <= s + 10 s`, due by
  `s + 3:10`, ended by `s + 3:20`, read by `+30 s + 16 s`: 4:06, 4:31, 4:56, 5:21. The
  slack figures (54, 29, 4 s) and the three-failure case are right. The bound is
  conservative: a round in flight when the backstop fires started after the PUT and reads
  the new list itself.
- **"Too recent" (§4 step 1, §4.2).** Covered in the disposition above.
- **Citations added in rev 7:** `emailsignin.go:392-397`, `:434`;
  `server.go:3077-3086`; `hostclaimops.go:16-44`; `doorkeys.go:49`;
  `edgesfile.go:365-373`, `:723`, `:762-764`, `:1397-1410`. All as described.

---

## P2

### P2-1. The floor reads the release a box runs, not the release a failed update can put back (§8, §4 item 8, §10)

**Section.** §8 "Every box judged": the heartbeat's `Metrics.Release` "must parse at or
above `SigninGateFloor`". §8 "Channel judge": "while any gate is protected no box of the
deployment is moved below the floor". §5.2 step 3: "The floor is not re-checked".

**Problem.** A box can go below the floor with no channel publication: an unfinished
system apply that fails restores `carlos.prev`. The heartbeat that carries `release`
also carries what is needed to rule that out, and the console already has the rule for
two other floors. Rev 7 does not read it.

**Evidence.**
- The heartbeat reports `Release`, `PrevRelease` and `ApplyFinished` together
  (`internal/host/agent.go:4957`, `:4961`, `:4965`; fields at
  `internal/status/snapshot.go:752-754`).
- `ApplyFinished` is false while root's apply journal exists, and "a failed one may
  still put carlos.prev back" (`internal/host/systemprobe.go:53-62`). The journal is
  written before the swap (`internal/host/systemapply.go:784-788`); a failed step rolls
  back to `carlos.prev` (`:789-791`, `rollback`, `:2092-2102`); a cut-off apply found at
  the next run goes "before the gate → back" (`recoverIfNeeded`, `:2364-2375`).
- The rollback is recorded against the promote that failed (`:2402-2410`), so the box
  stays on the restored binary; the channel pointer never moved, so the channel judge
  saw nothing.
- The existing rule: `RollbackAtReplicaFloor` (`internal/console/fleetbox.go:88-94`,
  `:135`) and `fleetSizesRollbackAtFloor` (`internal/console/fleetsize.go:52-60`):
  `PrevRelease == "none" || at the floor(PrevRelease) || ApplyFinished`, with "an
  unknown prev and a missing apply_finished are neither". The seeds floor has its own
  form (`internal/console/seedfloor.go:93-96`).

**Failure scenario.** The operator rolls the deployment to the first release at
`SigninGateFloor`. Box B, coming from a release below it, restarts on the new binary;
its apply journal is open until the gate step passes. B's heartbeat now says the new
release, `apply_finished` absent. An owner whose handbook has been password-gated for
65 minutes sets the gate at that moment, which is the first moment the floor can pass.
Every box reports the floor; set commits; the finisher converges the record. B's apply
then fails its gate (or B is cut off and recovers) and restores `carlos.prev`. B now
runs a binary that does not know `signin`: it shows a password page nothing passes but
admits a `v1` `carlos_gate` cookie that any reader of the record's hash can mint (§8's
own residual list), and if `carlos.prev` predates #1760 it serves a static app's canary
rows open. Nothing brings it back: completion does not re-check the floor, and no
publication happened for the judge to refuse. §8 files this under "a box that slips
past both after set (R6)", but no operator did anything.

**Fix.** One clause in §8 "Every box judged", and in §4 item 8: besides its release, a
box's heartbeat must show that no automatic rollback can put it below the floor:
`prev_release` is `"none"` or parses at or above `SigninGateFloor`, or `apply_finished`
is true; an unknown `prev_release` with no `apply_finished` refuses. The refusal is a
409 naming the box ("box <b> is still finishing an update"), and it clears by itself
when the apply finishes. Add to §10: a fresh heartbeat at the floor with an open apply
and a previous release below the floor refuses by name; the same with the apply
finished, with `prev_release: "none"`, and with a previous release at the floor, pass.
Add one sentence to the channel-judge paragraph: after set, an apply started from a
running release at the floor backs that release up as `carlos.prev`
(`decidePrev`, `internal/host/systemapply.go:1022-1062`), so later rollbacks stay at
the floor. (`decidePrev` leaves an older `carlos.prev` in place when the running binary
is not one `applied.json` names, `:1049-1057`; that is the same residual the replica and
fleet-size floors accept, and belongs in §8's residual list.)

**Fault family.** The floor judged on what a box runs now, not on what it can become
without anyone publishing anything.

### P2-2. §20 says an empty serving set is no longer refused; §4, §8 and §10 say it is (§20, §4 item 12, §8, §10)

**Section.** §20, the row for Astra P1.2: "an empty serving set is no longer a refusal:
the cap passes trivially ... Test: ... an empty set passes the cap and set still follows
the floor".

**Problem.** Four other places say the opposite, and they follow the ruling. The review
history: "an empty serving set is still refused (R12.1 kept ...)". §4 item 12: "When no
box serves the record, set is refused (R12.1)". §8: "**An empty serving set is refused
(R12.1, kept).**" §10, Floor: "**an empty serving set** is refused (409, R12.1),
whatever the floor". R12.1 itself (§0) reads "an empty set refused". §20 is the map the
brief sends a reader to first, and its row describes a different door and a test that
asserts the opposite outcome.

**Evidence.** The spec's own text, as quoted. No code is involved.

**Failure scenario.** An implementer who works from §20's row writes set to pass an
app no box serves and a test that pins it, against R12.1. A reviewer who reads the row
judges a design the spec does not contain.

**Fix.** Rewrite the row's second and third sentences: "`served_pools: []` no longer
counts as serving, so a single such candidate leaves the serving set empty, and an
empty set is refused (409, R12.1 kept). The floor no longer depends on the serving set.
Test: a single `[]` candidate is not in the set and set refuses."

**Fault family.** One behaviour stated two ways in one document.

---

## P3

1. **Clear's and the finisher's exclusive holds have the wait rev 7 removed from set's
   (§4.3).** "Clear and the finish: SQL only" is given as the bound, but with one
   connection (`internal/console/store.go:123`) a context-free statement waits for
   whoever holds it, with every door behind the shape lock. No door that holds the
   connection waits on the shape lock, so it is a delay, not a deadlock. Take the
   connection with `s.db.Conn(ctx)` under a short deadline there too, and extend the
   guard test to those two holds.
2. **A helper that reaches `s.db` inside set's hold never returns (§4, §10).** Once set
   holds the only connection, any call that goes through the pool waits for a
   connection that the same goroutine holds, with the exclusive lock held. The guard
   test looks for context-free `Query`, `QueryRow` and `Exec` in the hold's code; it
   would not see a call to a `Store` method. Say that the hold's SQL lives in one
   function that takes the `*sql.Conn` and no `*Store`, and let the test pin that.
3. **What step 3 answers when item 9 fails under the exclusive hold (§4).** A deletion
   noted between step 1 and step 3 fails the re-check. The touch needs the shape lock
   shared, so it cannot run there. Say that set releases both locks and answers 409, and
   that the next set's step 1 touches.
4. **The touch and the converge as lifetimes units (§4.2, §5.2).** Set is "admitted as a
   mutating lifetimes unit". The spec does not say the same for the touch (also made by
   the password doors) or for the finisher's converge, whose record writes should run
   under `recordCtx` (`internal/console/lifetimes_cutover.go:301-306`) like every other
   console record write on a lifetimes console. One sentence.
5. **Leftover wording.** §10, Set and clear: "a stale serving box" should read "a stale
   box". §8: say which freshness rule "a fresh heartbeat with no edges file" uses
   (`lifetimesBoxReportFresh`, 10 minutes; `JoinLive` itself uses `BoxStale`, 15).
   §4.2: "too recent" with `onAt` unset has no N; say set has already refused on item
   10, so only the password doors' skipped touch reaches it.

---

## Verdict

**READY AFTER FIXES**: no P1. The P2s to fix without another round:

- **P2-1.** The all-box floor reads only the running release, so a box whose update
  across the floor is still open at set can roll back to `carlos.prev` below the floor
  with no publication: also require `prev_release` at the floor or `"none"`, or
  `apply_finished`, as the replica and fleet-size floors do.
- **P2-2.** §20's row for Astra P1.2 says an empty serving set now passes; §4, §8, §10
  and R12.1 say it is refused: correct the row.
