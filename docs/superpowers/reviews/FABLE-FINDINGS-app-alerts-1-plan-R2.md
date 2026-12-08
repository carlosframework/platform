**Verdict: READY AFTER FIXES.** No P1. Three P2s, one carried from round 1 and two new, both in round-1 families. Checked against code at 06e42b056; no tests were run and no files edited.

## Round 1 status

Astra P1:
1. Unread hub closes an incident: resolved (`hubs` from `listedBoxes`, `copyRead`, `TestCopyUnhealthyUnreadHubKeeps`).
2. Mixed-version two hubs: resolved (`listers` counts listings, complete or not).
3. Switch-off waits four passes: resolved (`copySignals` every pass).
4. Owed clear and who was told: resolved (`alertConnectorTold`).
5. Drain rechecks by member: partly. Keys are kept in the note, but see P2-1 and P2-2.
6. Purge strands a member: resolved (listings kept, `liveApp` admin gone).
7. Tier tests contradict the bound: resolved.
8. Signatures break callers: resolved (budget test migrated, `CommitAlertStep` wrapper).
9. Gate order: resolved (registration all in Task 5, parity in Task 6).

Astra P2:
1. Stale-evidence and shutdown paths: resolved.
2. Simulation can pass "always keep": resolved (model equality plus liveness).
3. Threshold inheritance: resolved.
4. C17, C20, C21 data source: resolved (`copyDiag`).
5. Message arguments and raw keys: partly; carried as P2-1.
6. Wrong test name: resolved.
7. Methodless routes: resolved.
8. Pre-build checks: partly; carried as P2-3.

Fable P1-1: resolved. Fable P2-1 to P2-10: all resolved.

## P2

**P2-1. Task 5: messages print raw member keys, and a one-copy message may not name the app at all.**
- **Problem:** the plan keeps keys in `alertNote.Members` and puts only the box in "what" (`rule.copy_unhealthy.what` has one `%s`). The senders are not in the task's file list, and they print the note's subject and members as they are.
- **Evidence:** `alertHeadline` prints `n.Subject` (`alertnotify.go:343`). The members line prints `n.Members` and only when there is more than one (`:363-364`, `:457-459`). The subject is `in.Members[0]` (`alertengine_pass.go:404`).
- **Failure:** a fire reads "Copies not running (r10r/b1): acct/shop/shop.example.com", and a two-copy fire lists raw keys under Affected. If the implementer swaps the subject for the box instead, a one-copy message names no app.
- **Fix:** after the drain filters by key, render from a copy of the note whose `Subject` and `Members` are `copyMemberLabel` values; keep the key for the snooze token (`:764`). Add a one-member render test through every sender. Extend `TestAlertEmitNoteHasNoFormatErrors` with `copy_unhealthy@r10r/b1` and keyed members; it already feeds bare `copy_unhealthy` with `box-1` (`alertcopy_test.go:15`), so `copyMemberLabel` must tolerate a non-key.
- **Family:** operator-visible incident identity. Repeats round-1 Astra P2-5.

**P2-2. Task 5: a dropped fire leaves an open, "notified" incident whose remaining members are never announced.**
- **Problem:** `TestCopyUnhealthyAppOffQueuedFire` asserts that the held `shop` fire is dropped after `blog` joins. Nothing then tells anyone about `blog`.
- **Evidence:** the step sets `Notified` when it emits the fire, not when it is sent (`alertengine.go:260-267`). A join in the first 30 minutes sends no update (`:273-276`). The plan's clear rule then drops the clear too, because no fire was sent.
- **Failure:** a connector is retrying; `shop` fires, is switched off, and `blog` joins on the same box inside 30 minutes. `blog`'s copy is down with the rule on, and operators get nothing until the 24-hour reminder.
- **Fix:** at the drain, a fire for a `copy_unhealthy@` incident renders the incident's current members that are on, and is dropped only when there are none. Change the test to expect a fire naming `blog`.
- **Family:** identity of a queued notification. Repeats round-1 Astra P1-5.

**P2-3 (carried, Astra R1 P2-8). Global Constraints and Task 7: the measured heartbeat size is still deferred to the roll notes.**
- **Evidence:** spec §9 (lines 467-469) says the plan states the largest live hub heartbeat today. The plan gives the worst case only and leaves the measurement to Task 7 Step 2.
- **Fix:** run the read-only `head-object` now and put the number in Global Constraints. The per-copy figure is also low: about 100 bytes indented for a copy that is not running, not 75.
- **Family:** missing acceptance evidence.

## P3 (follow-up list)

- **Task 1:** `beginShutdown` is in `internal/edge/shutdown.go:13` and `syncReplicaProbes` in `replicaprober.go:501`, not `edge.go`.
- **Task 2:** `CollectBox` attaches `Metrics` only when a listed probe is set (`snapshot.go:1441-1448`). Add the sample time to that test, or the complete-and-empty case in `TestReplicaCopiesCompleteMarker` writes nothing.
- **Task 5:** name `liveApp`'s source (`HasAppIn`, `store.go:2232`). Say that a failed lookup keeps the member, and whether a trashed app counts as live.
- **Task 3:** a rename leaves `alert_app_rules` rows under the old name (`RenameAppIn`, `store.go:2863`), so a later app of that name inherits them.
- **Task 5:** "held while one is still pending" needs a per-row defer. `HoldConnectorOutbox` moves every row of the connector (`alertstore.go:632`).
- **Task 5 simulation:** add direct safety assertions from ground truth (no member before N on one job; no leave without the listing hub's later complete omission), so a model sharing a wrong rule cannot pass. 200,000 engine passes in the console package needs a `-short` cut.
- **Task 6:** on a deployment with two armed hubs every copy is listed in `rules.copy.note.multihub`. Cap the names.

## Checked and sound

- **Task 1 `noteRunning` sites:** `reset`, `connection` (including the `:191` branch), the stale return (`:273`), the final state (`:307-318`), `Eject` and `EjectConn` are every `State` assignment.
- **Task 1 completeness:** a failed tunnel reload is fatal before the source is published (`edge.go:5718`, `agent.go:1420`). A prober made at `edge.go:1279` by a reload that then fails stays unsynced, so it reads incomplete.
- **Task 2 writers:** `WriteBox` is the only heartbeat writer (`agent.go`, `dryrun.go:430`).
- **Task 4 rules:** 0 to 6 match spec §3.3 in order, and `starting` never fires.
- **Task 5 drain:** `AlertIncidentRuleOff` joins on the full rule name (`alertstore.go:1052`), so it never drops a `copy_unhealthy@` row. Sent outbox rows are kept, so `alertConnectorTold` has its evidence.
- **Task 6 routes:** the two new patterns do not collide with `/fleet/alerts/rules/{rule}`; gate order is POST, operator, CSRF.
- **Task 7 census:** the four packages cover every root-binary change.
- **Missing tasks:** none.
