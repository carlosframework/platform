# Runs and console sessions right after reconcile (#1682 M2)

Status: rev 5, 2026-12-04 (round 4 P2 text fixes; see Review history). Discussion #1682. Revs 1–2 proposed a separate marker fast path; spec review rounds 1 and 2 (Fable 5.2, Astra) found the same two fault families twice, so stopping rule 2 applied. Paul chose option 3 (2026-12-04, via Tito's coordinator): build option 1 now (this spec), measure on IE, and build the independent fast path (option 2) only if pickup is still too slow.

## Problem

A box acts on a run or console-session marker only inside a reconcile-driven pass. Reconcile notes the record (`RunSeen`, `InteractiveSeen`), and the runs and interactive legs act on the notes later in the same pass.

Evidence, Tito IE, Pendulum Summit switch, 2026-12-04 11:28–11:40Z: 30 consecutive `carlos run` cycles, ~17.5 s from one pickup to the next. Every serial pass took 12.8–14.4 s: reconcile 1.5 s, build states 4.5 s, telemetry 2 s, plans 0 s, moves 1 s, runs, interactive, aliases 0.4 s, adopt 2.7 s. Every run was picked ~9.4 s into its pass. Build states, telemetry and moves produce nothing the runs or interactive legs read. Plans does: the disabled-host snapshot a wake checks, so it stays ahead of them (Change 1).

## Change

1. **Leg order.** In the serial pass set (`passLegs.run`, `internal/host/changeindex.go`): reconcile, the new routes' config (`newConfigFirst`, which a run on a just-minted route needs), plans, then the runs leg and the interactive leg, then build states, telemetry, moves and the rest. In the 5-minute instances floor (`instancesFloorPass`): reconcile, plans, runs, interactive, then the rest. Plans stays ahead of the legs because it publishes the disabled-host snapshot the activator checks before a wake (`plans_pass.go`, `activator.go`), and a pickup can wake (Astra R3 P1-2). It took 0 s on IE. Scoped passes never ran plans, and still don't. The legs act on the same reconcile notes as today: same snapshot, same gates, no cache.
2. **Per-worker lock, taken before the notes.** Each worker gets `passMu`. `pass()` takes it before it takes the noted map and holds it until every note is considered. The runs worker's `bootPass()` holds it too. Today the pass set and the floor call `pass()` from two goroutines with nothing serializing them. One could take older notes, the other take newer ones and consider them first, and the older session, considered after, would replace and cancel the newer. Interactive's `isSeen`/`markSeen` is also check-then-act.
3. **Session order follows reconcile order.** Reconciles are serialized (`reconcileMu`) and all write the one noted map (a later note for a host replaces an earlier). Taking the notes and considering them under one lock therefore considers each host's records in note order, the order the serialized reconciles noted them. Two passes can no longer take and consider notes out of that order. This guarantees processing order, not record freshness: a reconcile that reads an older snapshot than the one before it (the record view's fallback, Astra R4 P3, pre-existing) can still note an older session later. That is a follow-up for the record view, not for this change. No timestamp is compared. (Rev 3 compared the markers' `PickupBy`, which is console wall-clock and can invert; Astra R3 P1-1. Rev 4 drops it.) Guard test: in both workers' `pass`, the lock comes before taking the notes, with a deferred unlock, and `interactive.go` calls `consider` only from `pass`. Runs need nothing more: a stale `queued` fails the `queued → picked` CAS, and `picked`/`cancel` are bound to the run id.
4. **Bounded store calls under the lock.** The run request read in `pickupOwned` and `closeInterrupted`'s store reads and writes are each bounded by `runReadBound` (30 s). The bucket pickup CAS (`bucketRunSink.Pickup`) is bounded by `pickupCASBound` (= `runReadBound`). Its read-back (`pickedAnyway`) runs on the caller's context, with each read bounded, because it recovers a CAS that landed but whose answer stalled (Fable and Astra R3 P1/P2). With the read-back inside the CAS's deadline, a stalled-then-landed pickup would be forgotten, picked with nothing executing. `finishStranded` and the interactive grant read were already bounded. The launched run and session run on contexts detached from the pass, so the bounds never touch them. A relay box's sink is left as it is, since its connection outlives the pickup.

## Effect

IE: a run is picked ~1.5 s into a pass instead of ~9.4 s, so a cycle drops from ~17.5 s to ~10 s. Fleet boxes (after 0ed99fd): ~1 s into a ~7 s pass. A marker that lands mid-pass still waits for that pass to end and the next pass's reconcile; that remainder is option 2's to remove, if measurement says it matters.

## Safety

- **Moves.** The moves pass now runs after the runs and interactive legs in each pass. Runs: `RunAdmit` refuses while a move is set, and move admission refuses an open run (`MoveRequest`), so a run and a move exclude each other both ways. A run picked earlier in the same pass is open when moves looks, which blocks the move exactly as a run picked in an earlier pass does today. Sessions: `InteractiveAdmit` refuses while a move is set, but move admission does not refuse a session marker (Astra R3 P2-4, Fable R3 P3-3). A session and a move can coexist today. With the reorder, a session can start before the same pass's moves leg installs a cutting fence. That is the same state as a session started a pass earlier, which can happen today, and the cut's own fences are unchanged. Making move admission refuse open sessions is a separate change (follow-up), not this one.
- **Still unbounded under the lock** (Astra R3 P2-5, Fable R3 P3-2): `WithDuty`'s wake classification can fall back to a record read, and `recheckReplicaPickup` reaches a record callback. Neither carries a whole-call deadline. They ran unbounded before this change too, on the pass's goroutine. What changes is that the floor's legs now wait behind them instead of running beside them. Bounding them means touching the activator's wake path; follow-up.
- **Config, build states, plans.** The run and session spawn read the instance's installed release and config. New routes' config is delivered before the legs. Build states feed adopt only. Plans and telemetry publish box-wide snapshots that the previous pass already published.
- **Fences, pools, HA.** `consider` is unchanged: `owned`, `WithDuty`, the HA refusal, `holds`, `isUnfit` and the lifetime judge context all run as before.

## Tests (TDD)

- Leg order (source guard): in `passLegs.run` and `instancesFloorPass`, reconcile < plans < runs < interactive < build states, telemetry, moves; in `passLegs.run`, new config < runs.
- `passMu`: consider is never reached with the lock free, from `pass()` (runs and interactive). A probe in the routes seam tries the lock.
- Order guard: in both workers' `pass`, `passMu.Lock()` comes before taking the notes, with a deferred unlock, and `interactive.go` calls `w.consider` only from `pass`. Plans before runs, in both callers.
- Pickup recovery: a CAS that lands and then stalls past `pickupCASBound` (store reads honour their context, as S3's do) is read back and launched once.

## Census

`internal/host` changes (root-binary package). No root reads change; agent code only. Card and overlay per AGENTS.md "The census".

## Coordination

#1678 part 2 (concurrent sessions, session cfa7b601) builds on `consider(ctx, rec)` unchanged and `passMu` held around taking and considering the notes. There is no `dispatch` wrapper. Its same-person replacement rule is ordered by `Grant.IssuedAt`.

## Review history

- Round 1 (rev 1, separate fast path): Fable NOT READY (1 P1, 3 P2), Astra NOT READY (4 P1, 2 P2). Findings in `docs/superpowers/reviews/*-1682-marker-fast-path-spec-R1.md`.
- Round 2 (rev 2): Fable NOT READY (1 P1, 3 P2), Astra NOT READY (3 P1, 3 P2). Repeated families: cached eligibility (a decision and its evidence from different record versions or records) and session ordering. Stopping rule 2. Findings in `*-R2.md`.
- Rev 3 removed the first family: no cache, the legs act on reconcile's own notes. It enforced the second in one place: dispatch, with a guard test.
- Round 3 (rev 3): Fable READY AFTER FIXES (1 P2: the read-back inside the CAS deadline). Astra NOT READY: P1 the same read-back, P1 plans after the legs (disabled-host gate), P1 `PickupBy` ordering inverts; P2 move/session exclusion overstated, P2 unbounded reads in the wake path. Census: Fable approved the unit and envelope; Astra approved the unit and rejected the envelope on the P1s. Findings in `*-R3.md`.
- Round 4 (rev 4, Paul's go): Astra READY AFTER FIXES. P2: spec passages contradicted rev 4's order and overstated the ordering guarantee (fixed in rev 5). P3: record-view fallback can supply an older snapshot later (pre-existing; follow-up). Census: unit, envelope and both record-write sites approved.
- Rev 4: read-back outside the CAS deadline (with a test); plans before the legs; the timestamp rule replaced by the lock-before-notes structure (guard test); safety text corrected; the unbounded wake-path reads stated as a follow-up. Round 3 was the last in budget, so a round 4 needs Paul's go.
