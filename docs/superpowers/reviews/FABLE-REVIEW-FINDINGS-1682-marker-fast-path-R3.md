**Verdict: READY AFTER FIXES.** No P1, one P2, six P3. Reviewed at 1262cb971 against 1f8c8874a by reading the spec, the diff and the code it names.

Tests run: the new guard, lock and dispatch tests plus `TestInteractiveWorker*` and `TestRunsWorker*` pass, `go vet ./internal/host` is clean, and `TestPlan14RootReadCensus` passes at the tip. My first census run used `GOFLAGS=-mod=mod`, which rewrote `go.mod`; I restored it with `git checkout -- go.mod` and the tree is clean again.

## Round 2 findings against rev 3

| Finding | Status in rev 3 |
|---|---|
| Fable P1-1 / Astra 1 (digest broken by the marker write) | Gone: no digest. |
| Astra 2 (delayed fast-path read replaces a newer session) | Gone: no fast-path read. The remaining pass-versus-floor order is covered by `dispatch`. |
| Fable P2-2 / Astra 3 (collision through another record, no age limit) | Gone: the legs act on the same reconcile's notes. |
| Astra 4 (store calls hold `passMu` unbounded) | Fixed for the named calls; see P2-1 and P3-2. |
| Fable P2-1, P2-3 / Astra 5 (sweep cost, 512-host bound) | Gone: no sweep. |
| Astra 6 (joining dry run changes eligibility) | Gone. |
| Fable P3 (`PickupBy` is console wall clock) | Still applies; carried as P3-1. |

## P2

**1. The pickup read-back shares the CAS's 30 s deadline, so it cannot run in the case it exists for.**
- **Evidence:** `internal/host/runrelay.go:72` wraps the whole of `bucketRunSink.Pickup` in one `runReadBound` context. `pickedAnyway` (`runs.go:379-399`) derives its reads from that context and returns nil on `ctx.Done()`.
- **Failure scenario:** the `queued → picked` write lands but its answer stalls past 30 s. The read-back starts on an expired context and returns nil, so `pickupOwned` forgets the run (`runs.go:300-303`). The record names it as picked by this box and boot, with nothing executing. Later passes reach `finishStranded`, find no result and leave it, so the run holds the instance until the sweep ends it as lost. On main the read-back had three fresh 30 s reads and launched the run.
- **Fix:** bound only the `SetRecordRun` call with its own `WithTimeout`, and call `pickedAnyway` on the caller's context (it already bounds each read). Add a test where the store lands the CAS and then blocks until the context ends.
- **Fault family:** a bound that covers a recovery path together with the call it recovers from.

## P3

1. **`dispatch` can refuse the record's current session if `PickupBy` order inverts.** `PickupBy` is the admitting console's wall clock plus 60 s (`console/apiinteractive.go:419-420`), and a console treats another console's marker as dead (`interactivehub.go:196`). If a second console, or one whose clock stepped back, replaces a marker with an earlier-or-equal `PickupBy`, the box refuses it until the entry expires, when the session can no longer be picked. On one console with a monotonic clock the order is sound. The spec should say so until #1678's `IssuedAt` rule replaces it.
2. **`passMu` is also held across calls the spec does not list.** These are `WithDuty`'s wake (`activator/haduties.go:373`), `recheckReplicaPickup`, `dutyStillOwned`, and the relay grant read, dial and pickup wait. The relay calls are bounded by `runReadBound` and `openWait`; I did not trace bounds for the others. None re-enters `pass`, and the lock order is `passMu` then `mu` throughout, so there is no deadlock. The new cost is that the floor's later legs wait behind a pass-set wake.
3. **The spec's moves sentence is wrong for sessions.** `MoveRequest` refuses an open run (`provision.go:1577`) but not a session marker, so a session marker and a move can coexist. The reorder is still safe: `consider`'s fences are unchanged, and a session started before the moves leg is the same state as one started a pass earlier.
4. **Stale comment at `runs.go:261-262`** names "the marker fast path", which rev 3 does not have. The body is census-sealed, so fixing it needs a re-propose.
5. **The guard test is narrower than its claim.** `TestInteractiveConsiderOnlyThroughDispatch` counts `w.consider(` in `interactive.go` only, so a caller in another file or with another receiver name passes. `bootPass` has no lock-probe test.
6. **The floor has no new-config step before the runs leg**, while the spec says a run on a just-minted route needs it. The floor never had one; the runs leg just reaches such a route sooner.

## Checked and sound

- **Reorder:** build states feed root's registry copy, and a wake reads its own build state from the bucket. `RunAdmit` refuses while a move is set and `MoveRequest` refuses an open run, so a picked run blocks a move as before. Reconciles are serialized under `reconcileMu`, and `passLegs.run` and the floor are the only leg callers apart from boot.
- **Session ordering:** `dispatch` is the only caller of `consider`. The same id passes through to `isSeen`, a newer one passes, and an expired entry cannot admit an older session because `consider` refuses past `PickupBy`.
- **Bounds:** none reaches the launched run (`context.Background()`, `runs.go:310`) or session (`WithoutCancel`, `interactive.go:357`). The relay sink is untouched. `closeInterrupted` under one 30 s bound is retried on the next pass.
- **Changed test:** faithful. The replacement is now built after the first session, as the console would admit it, and the assertions are unchanged.

## Census

- **`runsWorker.pickupOwned` (body): approve.** The same `runs.ReadRequest` on the same key and store, now under a timeout; no read added and no check weakened. It still meets its accepted-legacy basis.
- **Envelope `internal/host`: approve.** The changes are leg order, two mutexes, the `dispatch` filter (which only refuses) and timeouts. None lets root read anything new from a tenant, app or agent input. P2-1 is a liveness regression, not a census matter, but its fix touches `runrelay.go` and will need the envelope re-pinned.

I am the same-family reviewer, so the recorded verdict on #280 must come from Astra.

**READY AFTER FIXES**
