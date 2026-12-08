## Verdict: READY

No P1 and no P2. Five P3s for the follow-up list; none needs another round.

**What I ran.** Targeted tests only: the new `internal/status` and `internal/edge` tests pass, and so do the copy rule, engine-pass, pages and store tests in `internal/console`. `go vet` is clean on host, edge, status and replicas. `TestPlan9B8RecordWriteCensus` passes. `TestPlan14RootReadCensus` and `TestCensusScopeIsTheRootBinary` could not run here (the sandbox's Go cache is read-only), so the seal `89e2d07f…` is unverified locally and CI is the check. The same cache error failed two unrelated console tests that my `-run` pattern picked up (`TestScanCopyPathsFindsEveryForm`, `TestCopySincePathInventory`).

## Findings

### P3-1: an oversize hub is silently never judged
- **Area:** heartbeat tiers and Rules-page diagnostics.
- **Problem:** when the legacy heartbeat is itself over 768 KiB, the marker tier is larger still, so `WriteBox` falls to the last tier with no marker (`internal/status/snapshot.go:1559-1565`, `1626-1637`). `copyDiagOf` then leaves a hub on a release at or above `copyFieldsSince` that lists copies with no sample time unclassified (`internal/console/copyhealth_pass.go:76-83`).
- **Failure scenario:** a hub with a base heartbeat between 768 KiB and 1 MiB. Its firing members never clear, new failures never fire, and the page says nothing.
- **Fix:** classify "fresh, lists copies, no `replica_copies_sampled_at`, release ≥ `copyFieldsSince`" as a dropped hub. A hub on such a release always writes the sample time when it has a source (`internal/host/agent.go:4759-4772`), so the test is exact.
- **Family:** heartbeat readability / diagnostics.

### P3-2: a box alert object naming a console kind with a subject is never gone
- **Area:** by-kind lookups (check 5).
- **Problem:** `boxAlertSignals` skips only the copy kind (`internal/console/alertsignals.go:407-410`). A box-reported `box_silent@x` or `seal_key@x` was a box rule before; `withGone` now treats it as a console rule (`alertsignals.go:346-349`), where `covered` is never set for it.
- **Failure scenario:** the box drops that rule from its object and the incident stays open with reminders. No shipped box rule has such a name, so this needs a malformed or hostile root-box alert object.
- **Fix:** skip every rule whose kind is in `alertConsoleRules` in `boxAlertSignals`, not only `copy_unhealthy`.
- **Family:** behaviour neutrality of by-kind lookups.

### P3-3: three console.db reads on every pass
- **Area:** engine pass.
- **Problem:** `copyStep` reads `LiveApps` (a full apps join), `CopyListings` and `AppRuleSettings` on every pass (`copyhealth_pass.go:144-161`). Four passes in five have no copy evidence, and usually no open copy incident.
- **Failure scenario:** none for correctness and no store request; just a wasted apps scan per pass on a large deployment.
- **Fix:** return after `keepCopyMembers` when `!sig.copyRead` and no open incident is of the copy kind.
- **Family:** efficiency.

### P3-4: a row the hub stops routing closes its copies as "no further reports"
- **Area:** hub table completeness (check 1).
- **Problem:** `Reload` hands the prober only rows that end up on the replica arm (`internal/edge/edge.go:1723-1727`). A row that is refused or not `ready` (`internal/edge/fleetforward.go:343-356`) has its jobs cancelled (`internal/edge/replicaprober.go:155-159`) while the table still reads complete.
- **Failure scenario:** a firing member leaves as gone, and when the row returns a new job restarts the N-minute run. This is within §3.3's letter (the listing hub's complete omission). I did not establish how often a live replicated row goes non-ready or refused.
- **Fix:** none needed for slice 1; add the case to the spec's "other cases, said plainly" list.
- **Family:** copy evidence.

### P3-5: the draft-copy comments cite a file that does not exist
- **Area:** copy.
- **Problem:** `internal/console/alertnotify.go:275` and `internal/console/alertpages.go:206` point at `docs/superpowers/notes/copy-app-alerts-1.md`, which is not in the tree.
- **Fix:** drop the comments when the approved strings land, or point them at the review.
- **Family:** docs.

## Checks with no finding

1. **§3.3 invariant.**
   - Hub: every write to a job's sample is followed by `noteRunning` (reset, connection, record's defer, both ejects), and the duration is `Since` on a monotonic start under `p.mu`. A probed box's own JSON cannot set the two fields, because `snapshotLocked` clears them first (`replicaprober.go:383-389`).
   - Console firing: only `copySignal` rule 2 fires, on a single fresh complete reading. N is bounded 3 to 60 at both doors and defaults to 5.
   - Console leaving: a member leaves only by rule 3 or an admin gone. A failed LIST, a failed db read, an unread, stale or incomplete hub, and a pass between heartbeats all make no signal, and `keepMissing` holds every copy rule out of `withGone`.
2. **§3.4.** The last tier is byte-identical to today's heartbeat (new fields are `omitempty`, the sample-only block is dropped). `WriteBox` is the only place the bound is applied.
3. **Locks.** The order is `e.replicaMu` then `p.mu` in `ReplicaSampled` and `beginShutdown`; `syncReplicaProbes` and `stopReplicaProbes` release `replicaMu` before taking `p.mu`, and nothing takes them in reverse. `copyDiag` is an atomic pointer to a value never mutated after publication.
4. **Request budget.** `copyStep` touches console.db only, evidence comes only from `r.boxes` (root `status/boxes/`), and `TestEnginePassFiveCycleRequests` now covers a judged copy with a managed fleet present.
5. **Other rules.** `alertEmitRows`, the drain check, `SetAlertRule`, cutover and `feedAlertsNow` are unchanged for every non-copy kind, apart from P3-2.
6. **Doors.** POST only, then operator, then CSRF. They are unregistered on a host-claim console and cannot fall through to `/rules/{rule}`. Both parity files carry the two routes.
7. **App lifetime.** Every single-app delete of an `apps` row forgets its settings in the same transaction: purge, linked delete, claim purge, demo purge, demo claim abort, and rename for both names. `LiveApps` keeps a removed or trashed app out. `ReapAccount` is the accepted exception.
8. **Strings.** All 25 new strings match the open copy review's `strings.json` byte for byte. The 400 text is an existing string.

## Census verdicts (root-read card `census-proposal-app-alerts-1.md`)

I approve all of these. Nothing lets root open, run, query or follow anything new, no check is weakened, and every change is in-memory state in the agent (user carlos).

| Unit or envelope | Verdict | Lines read |
|---|---|---|
| `replicaProber.Sync` | Approve | `replicaprober.go:126-181`: same routes and job keys; adds `notRunningSince` and `synced` |
| `replicaProber.record` | Approve | `:271-353`: deferred `noteRunning` only; Healthy, Select and routing untouched |
| `replicaProber.reset` | Approve | `:186-196`: ends with `noteRunning` |
| `replicaProber.snapshotLocked` | Approve | `:374-394`: clears then writes the two fields from the prober clock |
| `replicaProber.snapshotsLocked` (new, accepted-legacy) | Approve | `:400-406`: the body of `snapshots` moved unchanged; the disposition fits its three Route reads |
| `replicaProber.snapshots` (quiet, retired) | Approve | `:395-399`: takes the lock and delegates; its reads are carried by the new row |
| `Edge.syncReplicaProbes` (+whole:Route) | Approve | `:555-574`: the added site is `len(routes)` on the slice Reload already supplies |
| `statusLoop` | Approve | `agent.go:5003`, `5014-5016`, `4759-4772`: reads the in-memory sample; no store request |
| `CollectBox` | Approve | `snapshot.go:1462-1474`, `1517-1521`: copies two probe values; the gate is widened only by them |
| Envelope `internal/edge` | Approve | `edge.go:143-147`, `shutdown.go:21-28`, `replicaprober.go:202-222`, `472-499`, `543-600` |
| Envelope `internal/host` | Approve | `agent.go:4673`, `4748-4773`; `consolefleet.go:441-445` |
| Envelope `internal/replicas` | Approve | `health.go:25-31`: two `omitempty` fields |
| Envelope `internal/status` | Approve | `snapshot.go:180-184`, `884-897`, `1551-1637` |

**9B8 re-pin** (`internal/provision/app_alerts_1_census_test.go`): I approve it. `WriteBox` keeps its key, its CAS path and its class (nonrecord); only the body selection changed. `finishDemoClaimAbort` adds one console.db delete in the same transaction. `routeDecls` adds two gated operator routes. Classes are unchanged and the test passes.

## Ledger items

None of the deferred minors or parked items (b, d, e, f, h, i, j, and the unguarded forget in `finishDemoClaimAbort`) must be fixed before merge. Two existing gates still apply at merge and are not findings:
- Replace the draft strings with the approved text (Task 0).
- Re-check `copyFieldsSince = "v0.55.0"` against the tags (`copyhealth_pass.go:27`).
