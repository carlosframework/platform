# Task 3 review, round 1 of 3

Reviewed `39266bed..25eab9396d6d6d11942d177e5f7f1908f4607059` against the task brief, spec rev 5, plan rev 4 (including its admission table and Global Constraints), and the controller's rulings in `progress.md`. The implementer's report was treated as unverified. This verdict covers Task 3; the later restore proof and door are outside this diff.

## Findings

- P1: none.
- P2: none.
- P3: none.

## Risks checked

- **Origin authority leaking to another create path.** The only production call to `withOriginEligible` is at `internal/console/apiinstances.go:2517`, guarded by absent `From` and `Import`. Those requests already leave through their own handlers at `internal/console/apiinstances.go:2359` and `internal/console/apiinstances.go:2364`. The derived context is passed to one call at `internal/console/apiinstances.go:2519`; the handler's original context is unchanged. Inspected the other production callers: seed/import (`internal/console/apiinstanceseed.go:84`), attach (`internal/console/domainattach.go:698`), demo publication (`internal/console/demo_publish.go:216`), and demo claim (`internal/console/demo_claim_seed.go:187`). None sets the flag. The core requires it alongside data kind, fresh mark, active mode, lifetimes on, and nil Seed/Demo/DemoClaim at `internal/console/lifetimes_create.go:153`, before `BeginAllocation` at line 155.

- **Mistaking an existing or failed mark for a fresh origin.** `internal/console/hostsused.go:613` derives both observations from the same mode read and mark write used by the existing decision. `internal/provision/hostsused.go:73` returns fresh only when this call's create-only PUT succeeds; a CAS conflict returns false, and other errors propagate. Mode-read and mark-write errors still return S2, invalidation still returns S5, and an active conflicting mark still returns S1 (`internal/console/hostsused.go:614`, `internal/console/hostsused.go:642`). No new read failure is interpreted as absence.

- **Changing ordinary create answers or lock order.** Compared the mark helpers with the base: the pass condition remains `fresh || mode != active`; `markBeforeCreate` retains its duplicate, absent-record and read-error branches (`internal/console/hostsused.go:659`). The lifetime core retains its checks and mark position. The leftover rail at `internal/console/apiinstances.go:2295` is unchanged. App then hostname locking remains at `internal/console/lifetimes_create.go:47`. The added `lifetimesOn` check reads the cutover mutex briefly (`internal/console/lifetimes_cutover.go:271`, `internal/console/lifetimes_cutover.go:309`); its holders do not acquire app or hostname locks, and the on state is latched (`internal/console/lifetimes_cutover.go:188`).

- **Recovery manufacturing provenance.** `BeginAllocation` persists the flag in the original INSERT (`internal/console/lifetimes_store.go:114`). Recovery reuses the persisted allocation and calls `allocRecordLocked` directly (`internal/console/lifetimes_recovery.go:231`); it does not rerun the origin calculation. Committing the allocation updates only its state (`internal/console/lifetimes_store.go:130`).

- **Tests bypassing the changed wiring.** `TestOriginOnFreshActiveCreate` (`internal/console/restore_origin_test.go:43`) posts through the real handler using `ltOn.create` (`internal/console/lifetimes_create_test.go:283`), then reads the persisted lineage. Its assertion at line 50 fails without this change because the allocation's origin remains false. The seed and import cases use the real HTTP fixture builders (`internal/console/hostsused_writers_test.go:116`). The new tests cover all six cases named in the task brief, plus the door flag and mark-observation matrix. The context helper and allocation comment correction support this task; no later restore behavior was implemented.

## Verification

One focused invocation passed with the default GOCACHE:

```sh
nice go test ./internal/console -count=1 -run '^(TestOriginOnFreshActiveCreate|TestNoOrigin.*|TestMarkStepUnchangedForCreates|TestMarkHostObservations|TestMarkErrorRefusesInIncomplete|TestModeReadErrorRefuses|TestUsedHostRefusedEverywhereWhenActive|TestUnexaminedTargetRefusedAtEveryDoor|TestFailedInvalidationStillRefuses|TestCreateRefusesLeftoverReplica|TestCreateRefusesLeftoverMoveStaging|TestLockOrderIsRespected|TestEveryCreateWriterMarksFirst)$'
```

Result: PASS, `53.581s`. `git diff --check 39266bed 25eab939` also passed. No full suite or mutation runs were performed during this review.

**READY**
