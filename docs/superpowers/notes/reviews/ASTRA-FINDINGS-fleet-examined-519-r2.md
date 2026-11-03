Round-1 P1 1: resolved by Paul's 2026-11-02 ruling; owner-named storage and pre-activation registry restores are accepted limits, stated in the code comment and spec section 3.
Round-1 P1 2: partly resolved; read-back handles an already committed write, but a write that commits after the read-back snapshot can still strand enrollment.

# fleet-examined-519 — review round 2 of 3

Reviewed `5394c7f958e4c10f93c94f923211c0814680ff4d..bc8c1e2701d619f00581182313b8a46b556b93f5`, including the round-1 fixes from `c01c5630`. References are to that tip. No repository files were changed.

## P1 findings

### 1. An old read-back value does not settle an outstanding mode write

**Problem and verified evidence:** `internal/console/hostsused.go:380–390` treats a read-back without the fleet in `Examined` as proof that the failed write did not land, then detaches its box through `undo` at lines 362–367. A transport error can leave the remote PUT outstanding. The GET can read the old value before that PUT commits, even with strongly consistent reads. The S3 implementation returns the client error without a completion barrier (`internal/release/store.go:992–1007`); `ReadHostsState` is one GET (`internal/provision/hostsused.go:152–167`). The mutex serializes console callers, but cannot finish an outstanding remote operation.

There is a related false-success path: lines 388–393 accept any active read-back containing the fleet name, without checking that its recorded targets cover the box being added. A delayed earlier enrollment can therefore be mistaken for the current enrollment.

**Failure scenario:**

1. Adding `classic/box-1` inserts the active box and sends the mode PUT with ETag E. The caller receives a transport error while the remote write is still outstanding.
2. Read-back takes its snapshot of the old mode. The outstanding conditional PUT then commits, recording `box-1`; the GET returns its old snapshot.
3. The handler caches that old snapshot, detaches `box-1`, and returns 503 without a token. Persisted state now examines the fleet but its only box is detached.
4. After a mode-cache reload, adding `box-1` returns 409/N9 at `hostsused.go:350–351`. Rotation returns a token but cannot restore active status: `SetFleetBoxToken` updates only the token and revision (`internal/registry/fleets.go:524`). The fleet requires offline recovery again.

Without a reload, adding a different label demonstrates the false success instead. The handler inserts `box-2`, loses its mode PUT against E, reads the committed recording of `box-1`, and returns 200 with `box-2`'s token because only fleet membership is checked. Coverage then refuses data-kind creation because `box-2` is absent from `FleetTargets` (`hostsused.go:261–267`).

**Verification:** A temporary Go overlay added `TestReview519LateModeCommit`, exercising the real fleet-create, add-box and rotate-token HTTP doors. Its store wrapper retained the first conditional mode PUT while returning a transport error. On the following GET it read the old bytes, committed that retained PUT using its original ETag, then returned the old bytes. This models the read preceding completion of the outstanding write; it requires neither a second console nor an eventually consistent store.

Both regression assertions failed as expected:

- `retry-after-reload`: initial add **503**, persisted fleet examined, **no active boxes**; retry after `hosts.reset()` and `LoadHostsMode` **409/N9**; rotate **200**, still **no active boxes**.
- `retry-different-label`: initial add **503**; adding `box-2` **200 with a token**, while persisted targets still named `box-1`; `gateDataCreate` returned **409/S4**.

This verifies the application's failure under the injected transport ordering. No live S3 fault experiment was performed.

**Concrete fix:** Treat an ambiguous PUT as pending even when one GET still returns the old value. Keep its box recoverable until the outstanding write is settled or prevented from committing; do not detach solely on that negative read-back. Before declaring an enrollment successful, check that the persisted targets cover the intended box and roster. Centralize this recovery invariant and guard it with delayed-commit, restart and different-label retry tests. The existing `landedButErrs` test commits before returning the error (`hostsused_coverage_test.go:401–407`); the read-back-failure case fails before the PUT commits (lines 458–487), so neither witnesses this ordering.

**Invariant / fault family:** Recoverable enrollment across the registry and mode-store writes: a transient storage response failure must not leave an examined fleet with an unusable first box. This is the same family as round-1 P1 2.

## P2 and P3 findings

None separate from the P1 above.

## Other checks and validation

- The requested `go test ./internal/console/ -run 'TestNewFleet|TestFleetGrowth' -count=1` passed. `git diff --check 5394c7f9..bc8c1e27` passed.
- Under the declared single-console/offline-activation model, activation enumerates every fleet, compares the current roster, and records each fleet as examined or closed (`hostsused_activate.go:105–141`, `349–364`, `447–461`). Adds while invalidated remain unrecorded until offline activation. Registry replacement and owner-supplied old storage were assessed under Paul's accepted limits, not raised again.
- Closed-fleet bucket sharing and missing closed-fleet target entries leave the new fleet unrecorded (`hostsused.go:356–360`). Examined targets retain their marks; the new path does not erase any marks or activate regions. Fleet box target names include both fleet and label (`hostsused_activate.go:172`).
- The mutex covers the registry addition, roster read and mode update. It serializes competing first-box additions with invalidation and its persistence loop. `Examined` is cloned and `FleetTargets` gets a new map; existing target slices are not modified. Successful writes and successful read-backs update the ETag. Recording a fleet does not set `verified`, so a pending start-up check continues to block data-kind admissions.
- The handler preserves the distinction between `ErrFleetBoxActive` and registry failures (`fleets.go:429–440`). A failed rollback can leave a tokenless active row, but while the fleet remains unexamined S4 still refuses data-kind admission.
- The added tests exercise the real add-box door and app-create door. Their data-admission assertions call `gateDataCreate` directly; their simulated restart sets `verified` manually. These are narrower witnesses than an instance-create request through a real start-up check.
- Changed production code is confined to `internal/console`; the other changes are its tests and Markdown. No changed file is in the root-binary census scope. No full suites, production access or subagents were used. Temporary overlay sources and logs were removed after recording their results.

## Stopping rule

Round 1 found the storage-provenance issue, now resolved by Paul's ruling, and the enrollment-recovery defect. Round 2 still finds the enrollment-recovery defect under an outstanding-write ordering. This is two consecutive rounds in the same fault family, so repository stopping rule 2 applies: stop incremental fixes and ask Paul to choose between requiring offline inventory up front, cutting automatic first-box recording, or enforcing recoverable enrollment in one place with a guard test or simulation. I recommend the third option if online first-box recording remains required. This review does not authorize another patch-and-review cycle; the round history remains 2 of 3.

NOT READY
