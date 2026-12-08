# Round 2 review: app alerts slice 1, `56b403790`

**Verdict: READY AFTER FIXES.** No P1. One P2, introduced by the fix for Astra P2-2, plus two P3s.

## Round-1 findings

| Finding | Status |
|---|---|
| Astra P1, Slack section over 3,000 characters | Resolved. `slackSections`/`slackCut` (`internal/console/alertnotify.go:446`, `:477`) keep each section at or under 2,900 bytes and the message at or under 50 blocks; the cut always makes progress and keeps escapes whole. |
| Astra P2-1, failed admission read queues a fire | Resolved. `hold` removes copy incidents and signals from the step (`copyhealth_pass.go:208`); the drain is untouched. |
| Astra P2-2, clear with no fire queued | **Partly.** The stated scenario is fixed; the fix drops clears that are owed (P2-1 below). |
| Astra P2-3, `MoveApp` leaves the source override | Resolved (`store.go:2841`, same transaction). |
| Astra P2-4, socket projection grew | Resolved (`replicaprober.go:581-590`). |
| Astra P2-5, shutdown signal before incomplete | Resolved (`shutdown.go:13-31`). |
| Astra P3, roll notes overstate the diagnostic | Resolved. |
| Fable P3-1, unmarked last tier unclassified | Resolved, with a new side effect (P3-1 below). |
| Fable P3-2, box object naming a console kind | Resolved. No box code emits any console kind, so the cutover change is neutral. |
| Fable P3-3, three reads every pass | Resolved (`copyhealth_pass.go:179`). |
| Fable P3-4, unrouted row closes as "no further reports" | Resolved (spec bullet added). |
| Fable P3-5, draft-copy comments cite a missing file | Not resolved. Ruled to Task 0; it stays a merge gate, not a finding. |

## New findings in the fix diff

### P2-1: a connector that was told by an update or reminder never gets the clear
- **Area:** copy incident clears (`copyStepOut.owed`).
- **Problem:** `owed` drops every clear of a copy incident with no `kind = 'fire'` outbox row (`copyhealth_pass.go:222-226`, `alertappstore.go:193-204`). Updates and reminders are still queued for such an incident (`alertengine.go:281-289`) and go to any connector confirmed since (`alertengine_pass.go:379-388`). The filter also covers ordinary recoveries, not only administrative removals.
- **Failure scenario:**
  1. The rule's only Slack connector is unconfirmed when the grouping period ends, so the incident is marked notified with no rows.
  2. The connector is confirmed.
  3. Forty minutes later a second copy on the box stops, and Slack gets "now also affected". After 24 hours it would get a reminder instead.
  4. The copies recover. The incident closes and no clear is sent, so Slack shows the outage as still open.
  
  The same happens when the sole connector holding the unsent fire is deleted and replaced. Round 1's code sent this clear.
- **Fix:** count `kind IN ('fire','update','reminder')` in `AlertIncidentsFired`, and reword its comment and `owed`'s. Add a test: unconfirmed at NotifyAt, confirm, a second copy joins after 30 minutes, recover, expect one clear.
- **Family:** notification history. This repeats Astra P2-2's round-1 family (stopping rule 2).

### P3-1: a wrong `copyFieldsSince` now mislabels hubs
- **Area:** Rules-page diagnostics.
- **Problem:** the ledger ruled a wrong constant harmless ("hubs read unclassified"). After the Fable P3-1 fix, a hub at or above the constant that lists copies without a sample time reads as dropped (`copyhealth_pass.go:83-91`).
- **Failure scenario:** v0.55.0 is cut before this branch merges (the latest tag is v0.54.0). Every v0.55.0 hub is then named as over the size bound instead of as on an older release.
- **Fix:** none in code. Add this consequence to the merge-time re-check of `copyhealth_pass.go:27`.
- **Family:** diagnostic accuracy (round-1 family).

### P3-2: one query per open copy incident
- **Area:** engine pass.
- **Problem:** `AlertIncidentsFired` runs a `COUNT` per id (`alertappstore.go:195-201`), on every pass while incidents are open.
- **Fix:** one `SELECT DISTINCT incident_id … WHERE incident_id IN (…)`.
- **Family:** efficiency.

## Checks with no finding

- **Lock order.** `beginShutdown` takes `replicaMu` then `p.mu`, releases both, and only then takes `handoffMu`; nothing nests the other way.
- **Other rules.** On a held pass every non-copy incident steps as before, and `openAfterStep` still uses the full open list.
- **App lifetime.** Every single-app delete goes through `forgetAppTx` or `forgetAppAlertRulesTx`, and the move now does too.
- **Ledger.** No other deferred or parked item needs fixing before merge.

## What I ran

- The fix wave's new console and edge tests pass here.
- `TestPlan9B8RecordWriteCensus` passes.
- `TestPlan14RootReadCensus` and `TestCensusScopeIsTheRootBinary` could not run: the sandbox's Go cache is read-only. The `internal/edge` digest `c708db29…` and the seal are therefore unverified locally; CI is the check.

## Census verdicts

The fix wave changes no root-read unit. `internal/host`, `internal/replicas` and `internal/status` are untouched in `27158c3dc..HEAD`.

| Unit or envelope | Verdict | Lines read this round |
|---|---|---|
| `replicaProber.Sync` | Approve | `replicaprober.go:126-181` |
| `replicaProber.reset` | Approve | `:186-196` |
| `replicaProber.snapshotLocked` | Approve | `:374-394`; each `Copies` slice is built afresh and both timing fields are overwritten |
| `replicaProber.snapshotsLocked` (new, accepted-legacy) | Approve | `:400-406` |
| `replicaProber.snapshots` (quiet, retired) | Approve | `:395-399` |
| `Edge.syncReplicaProbes` | Approve | `:555-574` |
| `statusLoop` | Approve | `agent.go:5014-5016`, `4755-4772` |
| `replicaProber.record` | Approve, on the round-1 reading | Not re-read; unchanged since round 1 |
| `CollectBox` | Approve, on the round-1 reading | Not re-read; unchanged since round 1 |
| Envelope `internal/edge` | **Approve; round-1 approval confirmed** | `ReplicaSnapshots` `replicaprober.go:581-590`, `beginShutdown` `shutdown.go:13-36` |
| Envelope `internal/host` | Approve | Unchanged; `consolefleet.go:444`, `agent.go:1356` |
| Envelope `internal/replicas` | Approve | Unchanged |
| Envelope `internal/status` | Approve | Unchanged |

On the two re-read `internal/edge` functions:
- `ReplicaSnapshots` zeroes two fields on a detached in-memory copy; it reads nothing new.
- `beginShutdown` only reorders two existing critical sections. It adds no read, path, query or wake, and weakens no check; the handoff refusal still precedes `shutdownStarted` and `closeTenantAdmission`.

**9B8: approve.** No pinned site moved. `MoveApp`'s added delete is a console.db statement inside its existing transaction.

**READY AFTER FIXES**
