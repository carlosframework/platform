# Edge image resizing, plan 2 Task 6 — Astra R3

Reviewed `07dfe6035..13f8933cc` against round 2 and Paul’s Task 6 ruling. I also read the requested helper contract test at `2b3ab54cd`. Static review only. No builds, tests or live systemd checks.

## P1

None.

## P2

### P2-1 — Engine mismatches drop completed jobs from both usage meters

**Fault family — §10, count every worker that took an image. New in Task 6.**

The helper has read the source and produced an output before it replies (`image-helper/src/main.rs:48-60`). The edge correctly returns busy for `errImageEngine` (`internal/edge/imagehelper.go:96-104,170-172`). But `internal/edge/imageserve.go:234-240` counts a busy job only for `assetcache.ErrBusy`. Plan 1 lines 516 and 525 count every worker that took the image, including discarded results.

In `internal/edge/image_local_test.go:616-630`, two mismatches followed by a successful resize and a hit would record just one transform and its duration. All three transforms ran. `wantWork` checks the stub and origin counters only (lines 140-146).

**Fix.** Include `errors.Is(err, errImageEngine)` in the meter condition, update the busy comments and add `{imagewiretest.OtherEngine, 503}` to `TestEveryHelperJobIsMetered` (lines 1025-1051). That checks one request, one job and positive wall time. Keep the 503.

### P2-2 — A stray group marker skips helper maintenance on a verified managed box

**Fault family — group maintenance authority. R1 P1-5 and R2 P2-2.**

`internal/host/units/carlos-image-ensure.service:13-21` assumes managed boxes never carry `group.json`. The repository explicitly covers a valid managed identity with a stray live marker, including this installer (`internal/host/rootmanaged_test.go:121-144,177-192`). Root ignores that marker after verifying identity (`internal/host/group_maintenance.go:67-80`, `internal/host/rootmanaged.go:23-47`). The agent refuses workloads separately (`internal/host/managedstartup.go:14-20,42-48`). The installer remains a maintenance unit (`internal/managedboot/units.go:95-99`).

On such a box, disable resizing and restart the edge. The condition skips the installer on every start while the marker remains. The old helper stays on disk even across reboots because cleanup at `internal/host/imageensure.go:125-135,146-167` never runs. The same condition prevents replacing a retired pin. This persists independently of the short listener window in R2. The unit test at `internal/host/imageunits_test.go:120-126` checks only the literal condition.

**Fix.** Use the existing verified group decision before creating state. One option is a separate preflight oneshot with no state directory that must succeed before the installer starts, using the same root identity check. Keep the installer’s Go guard. Cover a real group marker with no valid identity through the older copier, and a valid managed identity plus stray marker with cleanup due. Mere existence of a managed identity file cannot grant the exception.

## P3

### P3-1 — The mismatch test cannot detect a reservation that was later aborted

**Fault family — Paul’s engine invariant, R1 P1-3 and R2 P1-1. New test coverage gap.**

`internal/edge/image_local_test.go:620-626,148-154` checks the store after each request has settled. Moving the comparison below a successful reservation and aborting on mismatch would still pass. Under pressure, reserving can already evict entries (`internal/assetcache/fill.go:124-145`).

**Follow-up.** Run `stubJob(t, imagewiretest.OtherEngine)` with the existing free-space counter (`internal/edge/imagehelper_test.go:106-116,433-444`). Assert zero additional samples, busy, `errImageEngine` and no fill.

## Round 2 dispositions

- **P1-1 resolved under Paul’s ruling.** Info and resized replies use the same constant (`image-helper/src/main.rs:46-57`, `image-helper/src/wire.rs:68-78`). The wire rejects missing or invalid engines (`internal/imagewire/wire.go:112-118,176-184`). The edge arms once (`internal/edge/imagearm.go:40-54`), so the key and job use the same engine across both state loads (`internal/edge/imageserve.go:168-188,198,235`). The comparison precedes the only output reservation (`internal/edge/imagehelper.go:166-181`). A mismatch gives the leader and waiters a busy outcome without an entry, with no-store and a retry delay (imageserve.go lines 176-193,245-258,275-284). Removing the comparison makes the first mismatch return 200. Omitting the Rust field fails the contract test on reply decoding when run with the helper (`internal/imagehelper/contract_test.go:77-80,116-131`). Removing wire validation admits the otherwise valid engine-less frame at `internal/imagewire/wire_test.go:91`.
- **P2-1 resolved.** Bootstrap preserves only the independently parsed slots on fallback (`internal/host/bootstrap.go:532-540,706-714`). The continued line triggers the refusal and the test checks six slots and the legacy control unit (`internal/host/imageunits_test.go:266-293`). An unreadable or absent file still renders one (`internal/host/claimunit.go:86-97,189-199`).
- **P2-2 partially resolved.** On a group box the unmasked unit now skips before state creation. systemd 257 [checks the condition at start](https://github.com/systemd/systemd/blob/v257/src/core/unit.c#L1742-L1747) before [setting up execution directories](https://github.com/systemd/systemd/blob/v257/src/core/exec-invoke.c#L4396-L4402). A managed box without a marker passes. The verified managed exception remains open above.
- **P3-1 resolved.** `internal/host/units/carlos-image@.service:21-26` now distinguishes worker runtime from the earlier edge deadline.

**READY AFTER FIXES**
