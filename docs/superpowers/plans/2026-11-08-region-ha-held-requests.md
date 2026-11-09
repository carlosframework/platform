# Region HA G5: held requests during a planned handover

Branch `design-region-ha-held-requests` from origin/main 9622c65a.
Spec: `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` §25 (rev 6.6, section r3 after Astra rounds 1 and 2).
**Not to be built before Paul approves §25.** Review budget: three Astra rounds for spec and plan together; rounds 1 and 2 are spent (NOT READY, 11 then 8 P1, all dispositioned in §25.12; four families repeated and are now invariants H1-H5 or refusals). Round 3 is final: a P1 there goes to Paul as options, with no round 4. Stop at the first round with no P1. A family that draws a P1 twice gets cut or becomes an invariant.

## Problem

A planned member replacement answers 503 for every awake HA host it held. systemd stops the tenants before the edge's SIGTERM, then the edge closes its listeners before any marker, and peers then refuse with `Retry-After: 10` until a re-read finds the marker (§25.1). The fix drains the member while it is alive and holds requests on it, then takes the provider action on a lock-free box (§25.2).

## Global constraints (binding on every task)

- **I1 unchanged.** Only `hafresh.DecideAcquire` authorizes an acquire. A take request and an `X-Carlos-Handover` answer are never inputs to it.
- **Unplanned paths unchanged.** A lost lease, a suspect holder, a hard kill and every refusal that exists today keep their answers byte for byte. A table test pins each one.
- **No unsafe replay (I9, H2).** Replay only from a whole copy (at most 64 KiB, read before the first send) after an `X-Carlos-Handover` answer on a first attempt, or under §6.5's existing rule.
- **No new polling.** The S3 work added is per drain (§25.10). Tests count store calls.
- **Census.** Tasks that touch census-pinned sites (the front door in `ServeHTTP`, the hop answer path, the roll tool, root verbs) carry a census card and cross-family approval on #280 before merge.
- **Local verification:** changed packages only, with `-run`. CI runs the full suite.

## Task 0: `errShuttingDown` gets a real answer (independent; can merge first)

In `serveWakeError` (`activator.go:~6534-6611`), map `errShuttingDown` to the admission "unavailable" 503 with `Retry-After: 10`, plus `X-Carlos-Holder: none` on a forwarded HA hop. Stop logging it as a wake failure. Test: a request waiting on a stopping entry during `Shutdown` gets that answer.

## Task 1: drain state, acknowledged withdrawal (§25.4 steps 1 and 4)

Files: `internal/host/edgesfile.go`, `internal/edge/wakeplacement.go`, `internal/activator/haplacement.go`, `internal/activator/hacache.go`, new `internal/edge/hadrain.go`.

1. A box-level drain state and `drained` in the edges file. Choose the field after a §24 reader table: it withdraws placement only, and name authority, admission and holder reachability are unchanged. The per-entry `draining` that db reads use keeps its meaning.
2. Placement on every box treats it as local-denied, including §6.3 rule 1. `drained` drops holder-cache entries naming the box. A draining box is never made suspect by `ForwardSilent`.
3. `/.carlos/ha-drain`: a signed hop. The receiver refreshes its fold of the asker's edges file and answers what it sees.
4. Tests: a clean marker naming a draining box sends the wake elsewhere; a failed fold refresh answers "not seen"; fixed and cross-region receivers.

## Task 2: `MoveState`, the one front-door decision (H1, §25.5)

Files: `internal/edge/edge.go` (`ServeHTTP`), new `internal/activator/handover.go`, `internal/edge/forwardha.go`.

1. `MoveState(route)` is memory-only and runs under the activator lock: loss latch first, then `holding` | `releasing` | `taken(holder, gen)` | none. One call site, right after route lookup and before `frontForwardHA`, admission, the gate, rate limits, recording and the held-stream branch.
2. Hold queue: 64 per host, 1,024 per box; 30 s for a client request, 25 s for a hop. The body is unread.
3. Release: a client request takes the ordinary front forward to the confirmed holder. A replayable first-attempt hop gets a full-duplex 503 `X-Carlos-Handover`. Any other hop gets today's answer.
4. Strip `X-Carlos-Handover` from app responses, and `X-Carlos-Replayable` from inbound client requests.
5. Tests: every route kind, gated routes with a gate cookie, marked streams, F-A at each phase, once-only accounting, every bound.

## Task 3: whole-copy replay and the attempt counter (H2, H3)

Files: `internal/edge/forwardha.go`, `internal/edge/backhaul_holder.go`, `internal/edge/backhaul_retry.go`.

1. HA forwards and HA backhaul read a body of at most 64 KiB whole before the first send, and set `X-Carlos-Replayable: 1`. Larger or unknown-length bodies stream as today and are never replayed.
2. One attempt counter is shared by the forward, backhaul and retry paths. A handover answer is followed only on attempt 1, after validating the ref against view and name authority. A ref naming this box serves locally.
3. Tests: a POST up to 64 KiB, and over it; chunked with trailers; `Expect: 100-continue`; no replay after a reset; a second-attempt handover answer gets today's answer; cross-region and alias requests.

## Task 4: the take endpoint (§25.7)

Files: new `internal/edge/hatake.go`, `internal/activator/hatake.go`, `internal/host/edgesfile.go` (`ha_take`).

`/.carlos/ha-take` is hop-signed and carries the host, its lifetime and the marker generation. Its refusals are those §25.7 lists. It runs the HA acquire, never forwards, wakes H within the wake bound, and answers the owner from `lock.json`. Tests: no marker; another generation; a third box winning the race; each refusal. A mutation in which take bypasses `DecideAcquire` must fail a test.

## Task 5: the drain driver and verb (§25.4, H5)

Files: `internal/host/group_maintenance_verbs.go` (`drain`, `drain --cancel`), new `internal/host/hadrain.go`, activator hooks.

1. Steps 1 to 5 of §25.4: withdrawal acknowledged by every live box that views the region; quiescence of starts, wakes, acquires, recovery workers, stops and marker obligations; moves up to 4 at a time; the connection drain; the report with the agent's incarnation.
2. The failures of §25.4: unclean releases, missing acknowledgements and the deadline. A failed drain keeps the drain state until `--cancel`, and release work keeps its owner.
3. Tests: the whole driver against two in-process boxes and MinIO; a wake restoring when the drain starts; an acquire paused before its PUT; a renewing unproven stop; Finish failing while the marker succeeds; files Final incomplete; an agent restart between report and action.

## Task 6: roll tool transactions (§25.6, §25.9, H4)

Files: `scripts/region-group-roll.py` and its tests.

1. `replace`, `remove` and the changed `roll` share one shape: preflight and floor, lower minimum, `EnterStandby` with decrement, verify deregistration, `drain`, lock re-read and incarnation check, the action, restore, watch, report.
2. H4: the provider adapter refuses any call that lowers desired other than A's `EnterStandby`. Test it with a fake provider that terminates a different instance whenever desired is lowered any other way. Confirm against the AWS docs that terminating a Standby instance without decrement leaves desired unchanged.
3. Floor: `ha_take` on every live box that views the region, and on the pinned template's release. First install falls back to DR-4 and says so.
4. `remove`: refuse it when a pool would be left unserved or fewer than 2 members would remain.
5. Fakes and argv tests in the existing style. One attended live call on dev, with the real transport, before any window.
6. Runbook text for resize and scale-in in `docs/region-ha-runbook.md`, on its own docs branch, with Paul's copy review.

## Task 7: simulation (§25.10)

Add the §25.10 actions, the invariants I9 to I11 and the mutations. Run one 3,000-seed sweep per revision, serially, at nice 19.

## Task 8: integration witness, spec, census and CI

The integration test of §25.10. Update §25 with anything the build changes. Census cards, CI, then the branch review (Opus, cross-family against Astra implementers).

## Dev witnesses (a dated card for 8a3d302 after a release; not part of the build)

W0 to W5 as §25.10 states, on the dev IE group. DR-4's lock-free rule stays in every card until W1 to W4 pass on a release at the floor.

## Order

Task 0 first (independent). Then 1; then 2, 3 and 4 in parallel (one implementer for 2 and 4, which share activator state); then 5; then 6 and 7; then 8. Release, then the card.

## r4 amendments (Paul approved 2026-11-08; binding on Tasks 2, 3, 5, 6; spec §25.15)

- **R3.1 fence:** Task 5 adds a root-owned, transaction-bound start fence that the agent's start gate reads, kept across agent restarts. Task 6 stops the edge under the fence and proves the process gone before replace and remove; for roll, the restarted agent starts behind the fence until ExitStandby. Witness: a restart after the tool's last check while the provider call is delayed.
- **R3.2 tickets:** Task 2 has `MoveState` register an admission ticket under the lock that starts holding. The move waits for tickets within the 10 s drain. The hook runs after route resolution, on the primary identity. Pause-point tests: after `MoveState` returns none, after `ForwardTarget` returns local, and while `begin` waits on a stop. The alias, metadata and gate-login routes are covered explicitly.
- **R3.3 bounded exits:** Tasks 2 and 3 get one full-duplex, connection-close response path for every handover exit, and non-replayable hops are refused before queueing. Tested on real HTTP/1.1 with an unfinished chunked body and a stalled fixed-length body.
- **R3.4 redirect:** Task 2 keeps `taken` for the whole drain. Each answer is checked by one coalesced lock read, at most one per host per 5 s, and names the current owner or the placement choice. Tested with a peer that still caches A 31 s after a move, and with the successor sleeping and a third box acquiring.
