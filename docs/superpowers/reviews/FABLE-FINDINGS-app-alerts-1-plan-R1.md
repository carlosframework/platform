**Verdict: NOT READY** — one P1 (a named Task 2 test contradicts the tier rule and spec §3.4), plus ten P2s. All checked against code at 8e21cd88f; no tests were run and no files edited.

## P1

**P1-1. Task 2: `TestWriteBoxKeepsLegacyHeartbeatNearCap` asserts the opposite of the tier rule.**
- **Problem:** the test expects an 800 KiB legacy body to be written "with `CopyFieldsDropped` set". 800 KiB is over the 768 KiB bound, so the marker tier is over it too, and the last tier (no marker, today's bytes) must be written. `…JustUnderReadCap` says "the same" and inherits the error.
- **Evidence:** plan lines 136, 141-142 and 146 against spec §3.4 and §10 ("a base heartbeat of 800 KiB … written exactly as today"); `WriteBox` at `internal/status/snapshot.go:1536`.
- **Failure:** a correct `heartbeatTiers` fails the named test. An implementer who makes the test pass writes a marker into an over-bound heartbeat, which breaks Review Focus 3.
- **Fix:** both tests assert the bytes equal `json.MarshalIndent(b.withoutCopyFields())` with no marker. `TestWriteBoxMarksDroppedCopyFields` already covers the marker tier.
- **Family:** heartbeat readability.

## P2

**P2-1. Tasks 4 and 5: a listed hub whose heartbeat was not read gets no `hubReport`, so rule 3 says gone.**
- **Problem:** Task 5 gives an entry to "every root box label read this pass"; Task 4 says only a box "absent from the root listing" has none. These disagree for a listed but unread box.
- **Evidence:** `boxesUnder` puts failed, oversize, corrupt and past-cap keys in `unread` and returns no box (`alertsignals.go:214-223`). `activeStatusRows` also drops rows (`statusrows.go:19-33`).
- **Failure:** one failed GET of the hub's heartbeat closes every member it listed as "no further reports", and they re-fire five minutes later. The Task 4 simulation builds `hubs` itself, so it cannot catch this.
- **Fix:** build `hubs` from `reads.listedBoxes`; unread or filtered labels get `{Fresh: false}`. Add an engine test for an unread hub.
- **Family:** copy evidence.

**P2-2. Tasks 4 and 5: rule 0 and rule 3 count only complete heartbeats; the spec counts fresh ones.**
- **Problem:** readings come only from rows with `ReplicaCopiesComplete`. A fresh hub that is incomplete (old release, over the bound, starting, stopping) still lists the copy in legacy `replica_copies`, but is invisible to both rules.
- **Evidence:** plan lines 190-194 and 222 against spec §3.3 invariant and rules 0 and 3, ruling R3-1.
- **Failure:** the real hub is on the old release or over the bound; a stray armed root box on the new release reads every copy `down` past N. That is one complete reading, so every copy fires (Review Focus 4). Rule 3 likewise removes a copy another fresh hub still lists.
- **Fix:** pass `copySignal` the number of fresh root heartbeats listing the copy, complete or not. Rule 0 when it is above one; rule 3 only when it is zero. Add both table tests.
- **Family:** copy evidence.

**P2-3. Task 1: the completeness flags and the snapshot are read under different locks.**
- **Problem:** `replicaSynced` and `replicaStopping` sit under `e.replicaMu`; the snapshot is taken under `p.mu`. `Stop` empties `jobs` and `routes` under `p.mu` (`replicaprober.go:450-458`).
- **Failure:** `ReplicaSampled` reads "not stopping", then `stopReplicaProbes` runs, then the snapshot comes back empty with `Complete` true. Every member that hub listed goes gone during a release roll (Review Focus 1).
- **Fix:** decide `Complete` inside the same `p.mu` section as the snapshot, using `p.stopped` and a `p.synced` set in `Sync`. Add a test that interleaves `Stop`.
- **Family:** copy evidence.

**P2-4. Task 5: the switch-off clear is dropped by the plan's own emit and drain rule.**
- **Problem:** `alertEmitRows` drops an emit whose members are all off, and the drain does the same. On the closing pass every member is off.
- **Evidence:** plan lines 226 and 232; spec §5.1 owes the clear if a fire was sent. Today's drain drops clears for an off rule too (`alertnotify.go:567`, `:578-587`).
- **Failure:** `TestCopyUnhealthyAppOffRemovesMember` expects a clear the Interfaces block forbids.
- **Fix:** the members-off filter applies to fire, update and reminder only. A clear from a notified incident is queued and sent with the members it had. Say that the drain reads member keys from the incident row, since the note carries labels.
- **Family:** effective setting.

**P2-5. Task 5: administrative gone is gated on `sig.copyRead`.**
- **Problem:** `copySignals` runs only on heartbeat passes (every fifth, `alertengine_pass.go:197`) and not at all when the listing fails.
- **Evidence:** spec §5.1 and Review Focus 5 say "at the next pass".
- **Failure:** switching an app off leaves its member for up to five minutes, or indefinitely while `status/boxes/` cannot be listed.
- **Fix:** run the off check every pass over open `copy_unhealthy@` incidents; it needs only settings. Only the `copySignal` half waits for `copyRead`.
- **Family:** effective setting.

**P2-6. Task 5: the flap-hold bypass is not specified.**
- **Problem:** "removes the member even from a flapping incident" is what `Gone` already does (`alertengine.go:195-198`). What is missing is the close.
- **Evidence:** a flapping incident with no members is held for an hour (`alertengine.go:218-222`).
- **Failure:** the test's "the last one leaving closes it" cannot pass from the Interfaces text alone.
- **Fix:** state it: if a pass has an Admin gone and leaves no firing or kept member, the incident closes now with `alertCloseGone`.
- **Family:** effective setting.

**P2-7. Task 3: deleting listings at purge can strand a member.**
- **Problem:** a member with no listing and no reading falls to rule 6 and is kept for ever. The spec deletes listings only on gone (§3.2).
- **Failure:** an app is purged or unlinked inside the five minutes before its copies' gone is judged, with the fleet rule on. The box incident never closes and sends daily reminders.
- **Fix:** do not delete listings at purge and let rule 3 remove them, or have `copySignals` send an Admin gone for a member whose app row is missing.
- **Also:** put the `alert_app_rules` delete inside `forgetAppTx` (`store.go:2451`, called by both paths, already resolves the sqid). "Their own transactions" can leave rows for a re-made app.
- **Family:** app lifetime.

**P2-8. Task 4: the simulation skips the engine and has no liveness check.**
- **Problem:** spec §3.3 and §10 say the simulation runs "through the engine step" with console restarts. The plan feeds `copySignal` and a toy membership model.
- **Failure:** P2-1, P2-2 and P2-5 are wiring faults it cannot see. All three assertions are safety only, so a `copySignal` that always answers keep passes.
- **Fix:** drive `copySignals` → `stepIncidents` → listings (all pure or in-memory) and add console restarts. Add a liveness assertion: a copy continuously not running for N plus two heartbeats, reported by one fresh complete hub, is firing.
- **Family:** copy evidence.

**P2-9. Task 6: C17's test names every healthy upgraded hub.**
- **Problem:** `not_running_for` is `omitempty` and zero while a copy runs, so "has `replica_copies` without `not_running_for`" is true for a new hub whose copies are all running.
- **Fix:** an old hub is fresh, has `replica_copies`, and has neither `replica_copies_sampled_at` nor `copy_fields_dropped`. Have Task 2 write `sampled_at` even when incomplete, and say so.
- **Family:** page evidence.

**P2-10. Task 5: a named test does not exist and the full-package gate fails.**
- **Problem (a):** there is no `TestAlertEnginePassStoreCalls`. The request-count test is `TestEnginePassFiveCycleRequests` (`alertengine_pass_test.go:171`); Step 2's `-run` matches nothing for it.
- **Problem (b):** adding `copy_unhealthy` to `alertRuleLevels` in Task 5 fails `TestAlertRuleOrderCoversEveryRule` (`alertpages_test.go:550-560`) until Task 6 adds the order entry and `rules.when` copy. Task 5 Step 4 runs the whole package.
- **Fix:** name the real test. Move the `alertRuleLevels` entry to Task 6; `alertRuleLevel` already defaults to warning (`alertsignals.go:877-882`).
- **Family:** plan mechanics.

## P3 (follow-up list)

- **Task 1:** `record`'s stale-evidence branch returns early (`replicaprober.go:270-274`); name it as a `noteRunning` site. Otherwise the listed sites cover every `State` assignment.
- **Task 1:** `current.sample = c` copies a remote box's JSON (`:286`), so `snapshotLocked` must overwrite both new fields unconditionally.
- **Task 1:** the fake clock holds one `time.Time` (`replicaprober_test.go:86-98`); say how it models a separate monotonic reading.
- **Task 2:** `Box.Metrics` is a pointer (`snapshot.go:1131`). `withoutCopyFields` must deep-copy it and the copies map, or tier 1 is stripped too.
- **Task 4:** say which hub the listing records while rule 0 holds. Add the §10 cases for a swap inside N and the same box name in two fleets.
- **Task 5:** `firingMember` must come from `in.firingMembers()`, not `Members`, because a quiet flapping incident lists members that left. Say whether apps that are off get listing rows.
- **Task 5:** copies always run on fleet boxes (`replicaprober.go:124`, `:161`), so real rules are `copy_unhealthy@<fleet>/<box>`; use that in test examples.
- **Task 6:** existing alert form routes have no method in the pattern and 404 a non-POST in `alertOperatorForm` (`routedecls.go:133-137`, `alertpages.go:481-494`); match that. Say where C17, C20 and C21 get their data after a console restart.
- **Task 7:** the census file lives in `internal/provision/testdata/`, not `testdata/`.

## Checked and sound

- **Task 1 completeness against Reload:** the first Reload in `New` runs before tunnels are enabled, but the heartbeat source is published only from the ready hook (`agent.go:1420`), after the tunnel Reload. A failed Reload returns before `syncReplicaProbes` (`edge.go:1722`).
- **Task 2 writers:** `WriteBox` is the only writer of box heartbeats, root and fleet (`agent.go:5160`, `dryrun.go:430`).
- **Task 6 gates:** `alertOperatorForm` runs POST, operator, CSRF in that order, and the new two-segment routes do not collide with `/fleet/alerts/rules/{rule}`.
- **Task 7 census:** `internal/console` is out of scope, so the four packages named cover every root-binary change.
- **Missing tasks:** none beyond the findings above.
