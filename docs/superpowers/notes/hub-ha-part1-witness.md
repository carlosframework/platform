# Hub HA part 1: dev witness card

Operator checklist for a booked dev window on #421. Source: spec
`docs/superpowers/specs/2026-11-25-hub-ha-design.md` section 3.9 (bounds) and
section 3.1 (guarantee). Not product copy.

Prerequisite, not Paul's GO: the census request on #280 (posted by the
controller) and its independent verdict are required before the branch
merges. They happen at the whole-branch review, before any release or witness.
Do not start the window until the branch is merged.

Paul gives the GO only for the witness window and for every release. Nothing
here rolls anything by itself. Book the window on #421 first and ask before
starting.

## What is being measured

A planned restart of the hub's edge (sophie's edge on dev) must give a fleet
request no error. The request waits about T, the time from the listener
closing to the new process serving the request through a live tunnel and copy.

The hold budget is 20 s at the sender plus 10 s at the hub, inside the hop's
30 s response-header timeout. On dev, T is expected to be 2 to 4 s.

The guarantee does not cover: a request already in flight through a tunnel
when the old process exits (10 s drain, then cut, never retried); a fleet box
that disconnects around the restart; an unplanned hub death; a POST (or any
request with a body) that a sender writes onto a pooled keep-alive connection
just as the hub closes it, on a hub without the W6 ingress drain. HTTP/1
cannot safely send that request again, so it gets a 502 at once. A GET in the
same spot is retried and held. The window is about one network hop's latency
after SIGTERM.

Only the hub keeps its ports in systemd's descriptor store (ruling R16). On
every other box, leo included, a dead edge still refuses connections at once.

## Pass bar (verbatim from the spec)

0 non-2xx, 0 timeouts, longest request under 10 s on dev, every POST landed
exactly once.

## Setup

1. Dev fleet app with two copies, healthy before you start (check both copies
   serve). A forward-row app as the second target.
2. A probe host in the same region as the hub. One address per probe, never
   two (RELEASE-ROLL-CARD rule).
3. Probe load: each probe sends 20 requests a second to each of the two
   apps (fleet app and forward-row app), 40 a second in all, half GETs and
   half POSTs with a unique id each. The server side counts POSTs by id, so
   "landed exactly once" can be checked. Send open-loop: start each request
   on its schedule whether or not earlier ones have returned, from a pool of
   at least 200 concurrent workers per probe. A restart then builds a real
   backlog of rate times T (40 a second times 2 to 4 s is 80 to 160 requests
   in flight per probe), which is what the caps below are tested against. A
   sequential probe never reaches a cap and proves about one request per
   restart; do not use one. Record the tool, workers and rate on #421.
4. Probes:
   - P1: through leo's edge (backhaul).
   - P2: through the IE NLB.
   - P3: straight at sophie's EIP. Needs S4, see the note below.
5. Confirm the Part 1 release is not yet on dev. Record the version running.

## Control run (current release, first)

6. Start P1, P2 and the forward-row app's equivalent. Let them run clean for 1 minute.
7. Restart sophie's edge three times, about 2 minutes apart.
   (`systemctl restart carlos-edge`, as the roll does.)
8. Per probe and per restart, record: non-2xx count, timeouts, longest request, POSTs lost or doubled.
   This is today's gap. It is the baseline, not a pass or fail.
9. Run P3 in the control too if it connects at all, and record it. Without
   S4 it is expected to fail during each restart.

## Part 1 run

10. Paul's GO to release Part 1 to dev. Roll order: dev boxes, then the dev
    console box (the hub), as in spec 3.10. Senders roll before the hub.
11. S4 note: S4 uses systemd's file-descriptor store, so it takes effect from
    the SECOND edge restart onto the release. The first roll is applied by the
    old binary and drops its own restart. After the roll, restart sophie's
    edge once, with no probes counted, so the store holds the ports.
    Measure P3 only after that.
12. Start P1, P2 and P3 (with the forward-row app too). Run clean for 1 minute.
13. Restart sophie's edge three times, about 2 minutes apart. Keep the
    probes running throughout and for 1 minute after the last.
14. Apply the pass bar to each probe and each of the three restarts, for the
    fleet app and the forward-row app.
15. Record the sheds for each restart (see "Sheds" below). A shed is a
    non-2xx, so it fails the bar; record it all the same, because it decides
    step 16.
16. Decide on `CARLOS_BACKHAUL_MAX_INFLIGHT` for dev senders (ruling R17;
    the caps are unchanged in code). If P1 saw any `backhaul-busy`, leo's
    in-flight cap toward sophie (64 by default) was below the restart's
    backlog. Write on #421 the peak in-flight count you reckon (rate times
    the longest request) and a proposed value for leo's host.env, and ask
    8a3d302 before setting it. Setting it needs an edge restart on leo. Then
    rerun steps 12 to 14 once. If P1 saw no `backhaul-busy`, record "cap not
    reached" and the peak. This decision must be made before any flagship roll.

## Sheds

Each probe tallies its non-2xx answers by the `X-Carlos-Answer` header. That
header names where the edge refused the request:

| Answer | Where | Means |
|---|---|---|
| `backhaul-busy` (503, Retry-After: 2) | sender (leo) | in-flight cap toward the hub's box reached (`CARLOS_BACKHAUL_MAX_INFLIGHT`, default 64). Also counted in leo's metrics sample as `backhaul_sheds.requests` (under `metrics/boxes/<box>/raw/`; it feeds the `backhaul_shed` alert) and logged once per burst as `backhaul to <box> (<eip>) is at its in-flight cap (64); answering 503 with Retry-After: 2`. |
| `backhaul-unreachable` (503, Retry-After: 5) | sender (leo) | the sender hold gave up: 20 s passed, or the hold's cap (64 per host, 1,024 per edge) was full. leo logs `backhaul hold: <dest> refused; held <n> request(s) for up to 20s` when the run of holds ends. |
| `fleet-unreachable` (503, Retry-After: 2) | hub (sophie) | a forward-row request found no channel after the warm-up hold: its 10 s bound passed, or the warm-up's cap (64 per host, 1,024 per hub) was full. The request record's cause is `fleet_dark`. |
| `replica-unavailable` (503, Retry-After: 2) | hub (sophie) | the same for the fleet app's replica set: no live copy after the warm-up hold, or the cap was full. Cause `fleet_dark`. |

The warm-up and hold caps have no counter of their own: the probe's tally of
these answers is the measure. Read leo's `backhaul_sheds` before the first
restart and after the last, and record the difference.

## Record on #421

- Release versions before and after, probe host, region, start and end times.
- For control and Part 1 run, per probe (P1, P2, P3) per restart: requests,
  non-2xx, timeouts, longest request, POSTs sent vs landed (lost, doubled).
- The journal lines for each restart (drain start, listener close or fd store
  hand-over, first accept) so T can be read.
- Any request that failed: its time, path, and the status or error.
- The probe settings: tool, workers, rate per app.
- Sheds per probe per restart by answer (table above), and leo's
  `backhaul_sheds` difference.
- The `CARLOS_BACKHAUL_MAX_INFLIGHT` decision (step 16).
- Pass or fail against the bar. A single miss is a fail; stop and report, do
  not retry the run to get a clean one. The one exception is step 16's
  single rerun after the cap is raised.

## After

- Stop the probes and remove test apps and scratch you created.
- Tito repeats P1 and P3 on staging before production (Tito rolls its own).
  On Tito T is about 2 to 4 s with S4 and about 12 s without it.
- The flagship, Tito staging and Tito production rolls follow Paul's GO
  separately.
