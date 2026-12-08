**Verdict: READY AFTER FIXES.** No P1. Four P2s, each a one-paragraph spec edit, and a P3 list. I read the code at fc99cd4c3 and ran no tests.

## Round 2 P1/P2 status

Astra:
- P1-1 denominator omits a box: lapsed with the cut (no fleet sum, §4.3).
- P1-2 clears a continuing outage, fires on a short one: resolved (rule 4, `replica_copies_sampled_at`).
- P1-3 removal on missing hub evidence: **partly**, see P2-1.
- P1-4 wrong app or missed final 5xx: lapsed with the cut; the 103 and upgrade cases are resolved by the served point.
- P1-5 byte bound: resolved (§3.4).
- P2-1 fleet in the member key: resolved.
- P2-2 expiry of an open member: resolved (§4.3 step 4).
- P2-3 scoped removal and delivery: resolved for the fleet scope; account scope is named for slice 2.
- P2-4 re-made app inherits: **partly**, see P2-3.
- P2-5 idempotent ingest: resolved.
- P2-6 memory arm source: resolved (stated unavailable on managed fleets).

Fable:
- P2-1 expected-box denominator: lapsed with the cut.
- P2-2 older-release root box: resolved (§4.3 last paragraph).
- P2-3 per-member reporter state: resolved (`alert_copy_listings`).
- P2-4 slice 2 engine changes: resolved (§5.2).
- P2-5 grouping: resolved (per-subject incidents), with a new consequence in P2-4.

## P2

**P2-1. §3.1/§3.3: a hub that is shutting down or has not yet synced writes a "complete and empty" snapshot, which removes every firing member.**
- **Family:** evidence required to remove a copy (Astra P1-3, carried at P2).
- **Evidence:**
  - `ReplicaSnapshots` answers an empty map both before the prober exists and after `Stop` empties it (`internal/edge/replicaprober.go:516-519`, `:452-457`).
  - `stopReplicaProbes` runs when the edge returns (`internal/edge/edge.go:5697`).
  - The agent then keeps shutting down for up to 90 s (`internal/host/agent.go:1485-1496`, `claimfilesseed_shutdown.go:10`).
  - `statusLoop` runs on `context.Background()` and is never cancelled (`agent.go:4812`).
- **Scenario:** a copy is a firing member. The hub is restarted for a release and its status tick lands in the shutdown window. The heartbeat says complete with no copies, so rule 3 answers gone and the incident closes with "no further reports". After the restart the copy is still dead, gets a fresh age and fires again N minutes later. The operator sees a false close and a second fire on an ordinary hub roll.
- **Fix:** define `replica_copies_complete` as true only when the prober has been synced by a successful Reload in this process and is not stopped. Add "heartbeat written during hub shutdown" and "before the first Reload" to §10's named cases.

**P2-2. §4.1: the counter sits above the demo return, so demo traffic is counted.**
- **Family:** one count per served request for a real app; demo data leaves no trace (#527).
- **Evidence:** `demoUnrecorded` exists so "a demo leaves no keys a late flush could ship after its purge", and "no switch map or call site can undo it" (`internal/edge/analytics.go:54-58`). `observeRecords` returns on it at `reqrecords.go:65`. The addendum's stated reason for the placement covers only `ref == nil`.
- **Scenario:** demo apps appear in `app_windows` and in `alert_app_windows` for 2 hours after their purge. They can raise fleet-scope Errors incidents, and because rows sort by most 5xx first they can push real apps past the 300-row cap.
- **Fix:** count below the demo return and below the `fromTunnel` return (today's order is `ref == nil`, demo, then `fromTunnel`, `reqrecords.go:64-72`), and above only the `ref == nil` test. Routes with no account are not counted. Add a demo case to §10.

**P2-3. §4.3 step 5: a row whose app has no record is undefined.**
- **Family:** signals follow the app lifetime (Astra P2-4, carried).
- **Problem:** ingest drops a window "that starts before the app's record was made". A purged app that was not re-made has no record and no creation time to compare.
- **Scenario:** an app with traffic is purged at 12:02. Its last requests answer 502. The removal path deletes its rows. The 12:00 window arrives at 12:06, is ingested, and crosses. The result is an Errors incident for a deleted app, which nothing removes until expiry an hour later.
- **Fix:** ingest drops any row whose `(account, app)` has no live app record at ingest, and counts it in the job status. Say what a trashed app does. Add the case to the simulation.

**P2-4. §3.2: one dead box now sends one message per app, and the spec does not say so.**
- **Family:** new, noise bound for a common cause (parent §6 is binding).
- **Evidence:** per-subject rules are one incident per subject, each with its own fire and clear (`internal/console/alertengine.go:9`, `:130-147`).
- **Scenario:** a managed-fleet box with copies of 60 replicated apps dies. That is the rule's main real trigger. Sixty incidents open in one pass and 60 fire messages go out 5 minutes later, then 60 clears.
- **Fix:** either state this as accepted with a number, or bound it: when more than K incidents of one kind open in the same pass, send one message naming the count and the shared box. The second is an engine change and belongs in §5.2.

## P3 (follow-up list)

- **§3.3 "never comes up":** the copy fires at the first heartbeat after the 15-minute cap, not "N minutes after that". `not_running_since` runs from the job's start and `starting` is a non-running state (`replicaprober.go:161`, `:315-319`).
- **§3.3 coverage:** the prober skips HA rows, hibernating rows and duplicate hosts (`replicaprober.go:124-136`). Say which replica sets the rule covers.
- **§3.3 "fresh":** define it (`status.BoxStale` at 15 minutes?), and require the omitting heartbeat in rule 3 to be sampled after the listing row.
- **§3.4 all-or-nothing:**
  - In slice 1b, large `app_windows` rows drop the copy fields too.
  - A hub that stays over the bound leaves firing members stuck with daily reminders. Name such a hub on the rule page, as §4.3 does for old releases.
- **§4.1 other callers:**
  - `observeRecords` is also called from `assetcatch.go:1221` for far-edge answers a rule matched. That contradicts "far asset hits are not counted". Count at the `edge.go:2942` call site, or say which callers count.
  - For fleet-served apps the "box" is always the hub. Say so on the page.
- **§4.3 step 4:** an app that crosses every 61 minutes or more gets a fire and a clear each time for ever, because expiry bypasses the flap hold. This follows from ruling 9; state it.
- **§5 `enabled`:** say what a per-app row with `enabled` true means when the scope rule is off, and whether the closing message is sent when a whole rule is switched off. `alertEmitRows` drops it today (`alertengine_pass.go:347-350`).
- **§5.2 unnamed engine changes:**
  - Messages print member keys verbatim (`alertEmitNote`), so "`<host> on <box>`" needs a display mapping.
  - `alertSignal` has no expired variant (`alertengine.go:38-45`), and the "no further reports" wording keys on `alertCloseGone`.
  - `alertpages.go:742` and `alertRuleOrder` know rules by exact name.
- **§9:**
  - `WriteBox` uses `MarshalIndent` (`internal/status/snapshot.go:1537`), so 900 app rows cost roughly 100 KiB. State it.
  - Write `alert_copy_listings` only on change, and give it a retention.

## Brief questions without a finding

- **Q1, copy source:** the hub heartbeat is the right and sufficient source. Hub HA part 2 gives every hub a tunnel to every box, so no hub reads `down` permanently, and rule 1 with a single "last listed" hub holds for two hubs. Apart from P2-1, I found no restart, swap, eject, reconnect or assignment path that fires inside N, and no dead copy that stays in `unknown` or `starting` past the cap. I did not trace whether managed-fleet drain unassigns a copy before the box stops.
- **Q2, forged windows:** only root heartbeats are read, and the fleet store door confines a fleet box's writes to `fleets/<fleet>/` and its app families (`internal/edge/storedoor.go:864-875`). I did not check the direct-S3 fleet path's IAM scope. Missing, late and repeated windows can only miss a crossing. Replica re-sends, backhaul, held streams and websockets each count once at the serving box.
- **Q5, budget:** "no new requests" is honest (`alertsignals.go:429`, `alertHeartbeatEvery`). The size figures are deferred to the plan.
- **Q6, slice 1:** stands alone and is useful once P2-1 and P2-4 are in.
