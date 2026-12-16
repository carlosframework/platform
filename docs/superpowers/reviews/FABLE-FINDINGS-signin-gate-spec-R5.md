# Fable findings: sign-in gate spec, round 5

Reviewed: `docs/superpowers/specs/2026-12-07-signin-gate-design.md` (rev 5) at
`95ad3b26def732641d34b3c14415f63270727594`, against the code it names on that tip.
Independent read: I did not read the other reviewer's round-5 file. No tests were run.
Every file:line below was read on this tip.

## Disposition of my round-4 P2s

| R4 finding | Rev 5 | Note |
|---|---|---|
| P2-1, the serving set built from the cloud region | **Resolved** | §8 now feeds `BoxServesRecord` with `f.Placement`. The code agrees: the edges file writes `Placement` from `CARLOS_REGION` (`internal/host/edgesfile.go:1403-1410`), the reconciler scopes by the same variable (`internal/host/agent.go:3914-3917`, `internal/provision/reconcile.go:557-570`, `:613-616`), and the console's reader already carries the field (`internal/edgesfile/snapshot.go:37`). An empty set is a 409, the record ETag ties the judged set to the commit, and §10 has the home-boxed test with `Region` and `Placement` differing. One wrong sentence is left (P3-1). |
| P2-2, one renewal of slack and no retry | **Resolved** | §6.1 has the 15-second retry, the publish at console start, the schedule from the last successful `published_at`, and four accounts at a time. I re-did the arithmetic against an admission limit of `signed_at + 5 min`: 70, 45 and 20 seconds of slack for zero, one and two failures, as stated. `StartDoorKeyResign` does run its work before its first wait (`internal/console/apidoorkeys.go:357-376`). Tests are in §10. |

## Summary of round 5

No P1. Two P2s, both small text fixes that reopen no ruling. Nine P3s.

What I checked in rev 5's new parts and found sound:

- **`BumpChangeIndexPast` and `gate_index_gen` (R12.2).** The index has no incarnation
  and an absent object reads as empty (`internal/release/changeindex.go:110-113`); the
  bump is a read-modify-CAS on a `map[string]uint64` (`:33-38`, `:138-179`). The record
  view is the only reader that orders generations (`have < gen`,
  `internal/provision/recordview.go:147`). Every other reader compares for equality
  only (`internal/release/changewatch.go:134`, `:233`;
  `internal/host/changeindex.go:330-333`), so "no reader changes" holds, and a
  nanosecond clock value fits `uint64` and round-trips through `encoding/json`. A
  rebuild takes its applied values from the observation made before its walk
  (`recordview.go:264-297`), so the 65-minute argument holds as written. The record's
  scope covers every record of the app (`changeindex.go:61-66`).
- **Second-record rule and `settled_at` (R12.3).** `setState` is the one place a row
  leaves `pending` (`internal/console/lifetimes_store.go:131-140`), so the column can
  be set in that UPDATE. A normal retirement writes its tombstone before the row
  settles (`internal/console/lifetimes_retire.go:362-366`). The whole-second
  arithmetic of `settled_at < gate_since - 31` does put the tombstone before the
  touch's `t0`. A fleet cannot write or delete a record through the store door
  (`internal/edge/storedoor.go:864-875`, `:905-919`), so no tenant path removes one
  without a console row. The claim is worded more widely than the code supports
  (P3-2), with no consequence.
- **Sign-in on the sqid host only (R12.4).** The alias entry's `Host` is the record
  host (`internal/domains/namespacealiases.go:164-166`). A name can change hands
  after an hour (`internal/domains/namespace.go:226-231`); an account id is spent once
  (`internal/domains/mint.go:69-76`); a sqid-shaped name under seven letters is refused
  (`namespace.go:63`, `:96`). `__Host-` cookies are host-only, so a browser never
  sends the pass to the namespace-derived host. §3, §3.2 to §3.8, §4 and §9 agree
  with each other on this.
- **The 8-second hold and the 20-second floor reads (R12.6).** The claim read is one
  listing plus one GET per changed body (`internal/domains/claimcache.go:147-173`).
  Set reaches the exclusive hold only when every step-1 check passes, and then it
  commits `on`, so a member cannot loop it to stall other doors.
- **The worker's own serial read (R12.7), the bound.** The tick does sleep 2 s plus up
  to 1 s of jitter after its work (`internal/host/agent.go:2675`, `:3785`), and the
  work can be a full pass, a scoped pass or a sweep (`:3310`, `:3374`, `:3412`). The
  bound `2 s + g + 2·ceil(N/4)·g` is right. Its cost statement is not (P2-2).
- **Fleet ACL.** Unchanged: exact control keys only (`storedoor.go:732-745`).

---

## P2

### P2-1. The mode check at issuance refuses every sign-in for a minute after every console restart (§3.5 step 6, §4.4, §5.2, §7)

**Section.** §3.5 step 6 and §7: authorize and the watch door require
`s.lifetimesOn()`. §5.2 step 3: the finisher's `on` predicate requires the lifetimes
mode, and "a failing `on` predicate other than a transient read sets `cause`". The
finisher runs at console start.

**Problem.** `lifetimesOn()` is false in two different situations, and the spec treats
them as one. The first is a console in another mode (claims, or legacy), which R12.8
is about. The second is a healthy lifetimes console that has just started: lifetimes
turn on only 60 seconds after the process started, and the watcher that turns them on
runs every 10 seconds.

**Evidence.**
- `internal/console/lifetimes_cutover.go:309-311`: `lifetimesOn` is
  `lifetimesGoverned() && s.cutover.current() == cutoverOn`.
- `:125`: the gate records `started` at process start. `:212-231`:
  `activateWhenDrained` refuses until `now >= max(marker time, started, lastDone) +
  lifetimeSettle` (`:222`, `:227`), then sets `onAt` (`:230`).
- `:45`: `lifetimeSettle = 60 * time.Second`. `:48`: `lifetimesWatchInterval = 10 *
  time.Second`.
- `:140-159`: until then the gate is `unknown` or `draining`, which the existing doors
  answer with "the console is starting. try again in a minute" (`:159`).

**Failure scenario.** The console is restarted for a release. For the next 60 to 70
seconds a member who clicks **Sign in** on the handbook reaches authorize step 6 and
gets the neutral refusal: "You're signed in as <address>, which can't open this
site." That is false and gives no reason to try again. The watch door answers 409 in
the same window. The finisher's start-up run evaluates the `on` predicate in that
window too, so a row it touches gets a `cause`, and a row with a `cause` is not
issuable (`issuable` needs `cause = ''`) until the 5-minute sweep looks again. The
spec does not say that a passing predicate clears `cause`. So each console restart
costs between one and five minutes of failed sign-ins with a misleading page. People
who already hold a pass are not affected: the edge needs only the renewed list.

**Fix.** Tell the two situations apart, from the gate's own state:
- **Another mode** (`s.cfg.HostClaim`, or the cutover state is `before`): as rev 5.
  Authorize answers the neutral refusal, the watch door 409, and the finisher sets
  `cause`.
- **Starting** (lifetimes governed, state `unknown` or `draining`): authorize answers
  503 with `Retry-After: 60` and the existing copy ("the console is starting. try
  again in a minute"), checked before step 2 so it says nothing about any app, and
  before step 8 so the attempt is not spent and a reload works. The watch door answers
  503 the same way. The finisher treats it as a transient: no `cause`, and it runs
  again when the gate turns on.
- State in §5.2 that a finisher run whose predicate passes clears `cause`.

Add to §10: a restart of a lifetimes console; authorize in the first minute answers
503 and spends nothing; the same attempt succeeds after activation; no row has a
`cause` afterwards.

**Why P2, not P1.** Nothing is unsafe and it heals without action. But it happens on
every console restart and the page it shows is wrong.

**Fault family.** One predicate standing for two states (not yet, and never).

### P2-2. The worker's own serial read runs on almost every tick, not "only while the tick is not supplying one" (§6.3, §10)

**Section.** §6.3 "Refresh worker": the worker reads the serial itself "whenever 2 s
have passed with no serial observation ... That costs at most one serial GET per 2 s
per box, and only while the tick is not supplying one". §10 "Latency": "the worker
makes no serial read of its own while the tick supplies one every 2 s".

**Problem.** The tick never supplies a serial every 2 seconds. Its interval is the
sleep plus the previous tick's work, and the sleep alone is 2 to 3 seconds. So "2 s
with no observation" is true before nearly every tick read, on an idle box as much as
a busy one. The worker's read is then the normal case, not the exception. The spec
also does not say the read stops on a box with no sign-in target.

**Evidence.** `internal/host/agent.go:2675`: `fastTickEvery = 2 * time.Second`.
`:3785`: `time.Sleep(fastTickEvery + rand.N(time.Second))`, after the previous
`fastTick` returns (`:3790`). The tick's own read is one `release.ReadSerial` per tick
(`:3259`).

**Failure scenario.** No access fault: the bound holds. The cost is wrong. Each box
makes a second serial GET about every 2 seconds, around 40,000 extra requests a day
per box, for as long as it runs. Read literally, that is every platform box of every
deployment, with or without a sign-in gate. The §10 assertion can pass only against a
test tick that fires every 2 seconds exactly, which production never does, so the
test would show nothing about the real cadence.

**Fix.** Three sentences in §6.3 and one in §10:
- the worker reads the serial itself only while this box's registry holds at least
  one sign-in target;
- its threshold is 4 seconds with no observation, above the tick's longest idle gap
  (3 s plus the read), so an idle agent supplies every observation and the worker
  reads only while a pass or sweep holds the tick. The bound becomes `4 s + g +
  2·ceil(N/4)·g`, still seconds;
- state the cost as one GET per 4 s per box with a sign-in target, only while the
  tick's work runs longer than that;
- §10: with the real tick cadence (2 to 3 s) and an idle agent, the worker makes no
  serial read; with a slow pass it reads every 4 s; a box with no sign-in target
  makes none.

If Paul prefers the 2-second figure, keep it and state the cost plainly instead: one
extra serial GET per 2 s on every box with a sign-in target. Either way the sentence
"only while the tick is not supplying one" and the §10 assertion must change.

**Fault family.** A request budget stated for a cadence the code does not have.

---

## P3

1. **A current box can publish no `placement` key (§8).** The spec says "every writer
   since v0.26.0 writes the key, so such a box is far below the floor and refuses by
   name". The field is `omitempty`, and its comment says a box with no
   `CARLOS_REGION` "publishes no key at all" (`internal/host/edgesfile.go:365-373`).
   The rule itself is right and safe: an absent key counts as serving, and the box is
   then judged by its heartbeat's release. Delete the parenthetical. Two details for
   the plan: `PlacementView.Placement` is a plain string
   (`internal/edgesfile/snapshot.go:37`), so `ReadSnapshot` has to carry whether the
   key was present; and a file whose `served_pools` is `[]` (a box that serves no
   pool, `internal/provision/reconcile.go:3765-3779`) must not be handed to
   `BoxScope.Pools` as an empty slice, which `poolServed` reads as the shared pool
   (`reconcile.go:3757-3763`). Counting it as serving is the safe answer; say so.
2. **"Every record removal by the console is a retirement row" is wider than the code
   (§4.2).** Lifetimes-mode code also deletes bodies with no row: a stale or corrupt
   body the slot does not vouch for (`internal/console/lifetimes_retire.go:218`,
   `lifetimes_create.go:420`, `:428`, `:470`, `lifetimes_migrate.go:238`), and a
   sidecar record, which goes to `provision.RetireRecord` in every mode
   (`internal/console/hostclaimops.go:32-44`). None of them matters to the argument: a
   box skips a stale or corrupt body (`internal/provision/reconcile.go:1387`, `:1403`),
   and a sidecar host publishes no asset block (`internal/host/assetpolicy.go:319`).
   Say that in §4.2 so the claim matches the code.
3. **The continuity exception list is one case short (§4.2).** The finisher's floored
   bump also runs for an `off` change that wrote nothing: set commits, clear arrives
   before the converge, and the record keeps its password and its `gate_since`. A
   recreation before that bump is then hidden from the next set. It is harmless: the
   first set passed the continuity check, so no recreation happened in its 65
   minutes, and by then every armed view had rebuilt. Add the sentence.
4. **A floored scope and a later recreation (§4.2).** After a recreation, ordinary
   `+1` writes to a scope that was floored can never pass an armed view's applied
   value (`recordview.go:147`), so the view sees the app's later writes only at its
   next backstop rebuild, which resets the applied values (`recordview.go:287-297`).
   The same was true before in kind, for as many writes as the old counter held. Note
   it in the runbook: after recreating the index, restart the agents or wait one
   backstop.
5. **The closed name is a dead end (§3, §3.8).** A person who bookmarked the
   account-name URL gets a page with no link and no hint. Have the page name the
   record host as plain text (the alias entry carries it,
   `namespacealiases.go:164-166`). Also define a closed name as any name that
   resolves to the row other than the row's `Host`, which is what §3.7 and §9
   already enforce, not only the namespace-derived one.
6. **`splitUnderApps` is unexported (§3.5 step 4).** It lives in `internal/domains`
   (`namespacealiases.go:38`) and the console is another package. Export it or name
   the exported function authorize will call.
7. **The start-up publish could bump the serial once (§6.1).** After an outage
   longer than the slack, each edge reopens only at its next 30-second backstop
   read. One `release.BumpSerial` after the start-up round brings that to seconds.
8. **A console restart restarts the wait (§4.2).** `onAt` is per process (`:230`), so
   a console release inside the 65 minutes sends the owner back to the start, and
   they learn it only at set. §15 lists the durable fix. Until then have the refusal
   say the console restarted, and note in the runbook to set a gate when no console
   release is due.
9. **`gate_index_gen` is above 2^53 (§5.1).** Say that API views do not expose
   `gate_since` and `gate_index_gen`, or expose the generation as a string, so no
   JavaScript reader rounds it.

---

## Verdict

**READY AFTER FIXES**: no P1. The P2s to fix without another round:

- **P2-1.** Authorize, the watch door and the finisher read "lifetimes not on yet"
  (the first 60 to 70 seconds after every console start) as "another mode": answer
  503 "starting" there, set no `cause`, and state that a passing finisher clears
  `cause`.
- **P2-2.** The worker's own serial read fires on almost every tick because the tick
  sleeps 2 to 3 seconds: limit it to boxes with a sign-in target, raise the threshold
  to 4 seconds (or state the real cost), and correct the §10 assertion.
