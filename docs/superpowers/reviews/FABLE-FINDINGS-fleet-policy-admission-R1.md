**Verdict: NOT READY** — two P1s. Reviewed spec rev 1 at 9ca5b9bf2 against the code it names; nothing edited, no tests run.

## P1

**P1-1 · §6.3 step 1: the required revision has no path to the gate**
- **Problem:** the spec takes the revision from "the pointer the attempt came from", but a fleet box's attempt does not come from a pointer.
- **Evidence:** rollout derives the desired build from the registry row's `Version` (`internal/rollout/manager.go:566`). `resolve` builds the `Attempt` from the dispatch and the staged identity (`manager.go:1322-1325`). The pointer is in hand only in adoption (`internal/release/adopt.go:1466`, which writes `SetVersions` at `:2243`). Rollout's only pointer reader is `Deps.Pointer` (`manager.go:73`, `:905`), a store GET.
- **Failure:** built with no carrier, the gate never has a revision and the fix does nothing. Built with `Deps.Pointer` in `resolve`, every attempt costs a GET, including each 15-second retry, which breaks goal 3 and ruling 11.
- **Fix:** adoption writes the pointer's `policy_rev` to a row column in the same write as `Version`; rollout copies it into `Attempt`. Add `internal/registry`, `internal/rollout` and `release/adopt.go` to §7.
- **Family:** the gate's input is unspecified.

**P1-2 · §6.4: a reconcile pass in flight reverts the hook's converge**
- **Problem:** nothing orders the hook's `SetPolicy` against a running pass.
- **Evidence:** a pass reads its policies once at the start (`internal/provision/reconcile.go:1744`), lists routes at `:1967` and converges much later (`:2283`, `SetPolicy` at `:1181`). A hold's pinned wake reads the row fresh (`internal/activator/activator.go:2727`), and root reads the egress column from the row.
- **Failure:** the pass reads the old policy, the hook writes the new one and the gate passes, then the pass writes the old columns back. The hold has already stopped its incumbent and starts at the old size, silently; an overlap successor gets the old egress allow. Later attempts get `errPolicyBehind` until the next pass, because the remembered `want` suppresses the read.
- **Fix:** the pass skips its policy write for an app whose cache entry changed since the pass read it, or `SetPolicy` refuses to lower `policy_rev`. Add a test with a pass straddling the hook.
- **Family:** two writers of the policy columns with no ordering (brief item 2).

## P2

1. **§6.1 locking deadlocks as written.** `beginCopiesMutation` already holds the policy lock: `lockAppNames` (`copiespublication.go:96`) locks the same mutex as `AppPolicyLock` (`apppolicy_names.go:64`, `:92`). Taking `policyLock` inside it hangs every promotion. Fix: read the stamp under the existing hold. The order "app lock, then policy lock" is already documented at `apipolicy.go:513-515`.
2. **§6.1 "latest Synced revision" is not recorded.** `AppPolicyRow` holds one `Revision` plus `Pending` (`apppolicy_store.go:54-61`). While a newer revision is pending, the last published one is unknown. A failed Synced mark (`apipolicy.go:661-665`) also leaves `Pending` set although the bucket holds the revision. Fix: a last-synced column, which is a console storage change the spec puts out of scope.
3. **§6.1 lists three pointer doors; there are more.** Rollback (`apicli.go:1395`), canary create (`server.go:6663`), fast-track and resign each build a fresh pointer (`release.go:1099`, `:1565`, `:1630`), so the field is dropped. A rollback after a size change swaps unstamped, and a fast-track during a wait un-gates it. Fix: stamp in the release signers, or list every door and state the rule.
4. **§6.1 restart requests are unsigned.** `restart-gen.json` is "never trust this content" (`restartgen.go:6-8`, `:34-37`) and sits under the app prefix. A forged high `policy_rev` holds restarts forever; recorded via §6.2 or the remembered `want`, it switches the gate off for later signed stamps. Fix: for restarts, one refresh then proceed on any non-transient outcome, and never persist or remember an unsigned number.
5. **§6.2 and §6.4 can hold a swap forever.**
   - Passes also write the columns, and the spec does not say what `policy_rev` a pass writes for a fail-closed read. If it writes zero, the next stamped attempt waits forever, since the remembered `want` blocks the read.
   - §6.3 step 3 says an older object retries every 15 seconds; §6.4 says no re-read unless transient.
   - Fix: the hook returns applied, settled or transient; the row holds only verified revisions and is never lowered; "settled for N" lives in memory.
6. **§6.3 step 4: `NoteSize` does not update the size view.** It only sets `sizeDirty` (`size.go:166-172`); `pendingSize` is written only by the asynchronous `sizePass` (`size.go:286`). Admission reads it at `swap.go:681`, after `releaseBeforeSwap` (`swap.go:470`) may have run a whole release. A `sizePass` with an older read or an owed write can overwrite it in that window. Fix: carry the confirmed size in the attempt and use it at `:681`.
7. **§6.5 and §7 omit the registry.** The new column goes through `SetPolicy`'s remote dispatch (`registry/remote_dispatch.go:394`) and the forward table (`registry/forward.go:129`, `:189`). Agent and registry-owner version skew is not covered.

## P3

- The signature question can be closed now: the box verifies the raw payload and unmarshals leniently (`release.go:660-668`), so no floor is needed.
- `ReplaceWorker` bypasses `Swap` (`scheduler.go:226`, `workerswap.go:40`). This is harmless because sidecars get no policy (`apppolicy_reconcile.go:17-18`), but "every swap" should say so.
- A hold sizes from the fresh row, not from `pendingSize`; §6.3 step 4 describes only the overlap.
- `RefreshApp`'s `listed` edit is dead on a fleet box: the watch is nil, so rule 4 never reuses a listing.
- The hook needs each row's `Record` (host, created-at, demo) for `policyColsFor`; name its source.
- Check that the 2026-12-05 copy was a swap and not a cold wake. Wakes are a non-goal, and a waiting instance that sleeps wakes on the new build at the old size.
- `policyColsFor` is at `apppolicy_reconcile.go:114-139`, not `:97-138`.

## Brief items

| Item | Answer |
|---|---|
| 1. Gate placement | Sound: no instance swap path skips it, and it precedes tier selection, reservation, raise and the hold's stop. |
| 2. Size the gate confirmed | Fails: P1-2 and P2-6. |
| 3. Pointer stamp | Signature is fine; lock, Synced source and door coverage fail: P2-1, P2-2, P2-3, P2-4. |
| 4. `policy_rev` per failure class | Can hold forever or pass stale: P2-5. |
| 5. `RefreshApp` and ruling 11 | Backstop accounting is safe; ruling 11 holds only once P1-1 has a carrier that makes no read. |
| 6. Non-goals | Nothing beyond the P3 wake note. |
