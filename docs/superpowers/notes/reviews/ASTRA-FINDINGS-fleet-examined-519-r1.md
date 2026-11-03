# fleet-examined-519 — review round 1 of 3

Reviewed `5394c7f958e4c10f93c94f923211c0814680ff4d..c01c563008a4b92eed63982042f6045c2bac5923`. No earlier rounds were supplied. References below are to the reviewed tip. No repository files were changed.

## P1 findings

### 1. A new fleet identity does not establish that its storage is new or inventoried

**Location:** `internal/console/hostsused.go:338–368`; the new paragraph in spec section 3.

**Problem and verified evidence:** The only eligibility checks are absence from `Examined`/`Closed` and absence of a shared bucket with a recorded closed fleet. `rosterFleet` merely lists the bucket name and every non-detached box (`internal/console/hostsused_activate.go:161–175`); the caller then records all of them as examined. Fleet creation accepts a caller-supplied bucket after a name-shape check (`internal/console/fleets.go:214–259`), and `CreateFleet` inserts a registry row, not a newly provisioned empty bucket (`internal/registry/fleets.go:253–277`). Box registration also inserts or reactivates a logical identity; it does not prove that the machine or its data directory is new (`internal/registry/fleets.go:441–501`). Thus even a genuinely post-activation fleet can point at pre-existing storage absent from the activation roster.

**Failure scenario:** A bucket outside the activation roster contains a current replica for a deleted, pre-history hostname H, with no surviving record or mark. After activation, create fleet F naming that bucket and add its first box. The bucket is not in `Closed`, so this change declares it examined without importing H. Creating H on F now succeeds. The reader still restores from the configured bucket and hostname prefix (`internal/activator/backend_exec.go:1001`; `internal/activator/activator.go:150–153`), so the new record can read the earlier replica. The closed-bucket exclusion does not cover this case.

The stronger claim that an unrecorded fleet must itself be new is also unsupported across registry changes. For example, activation can run against an older registry snapshot that omits F, followed by restoration of a snapshot containing F and its old boxes. Activation compares its roster with the registry visible during that command (`hostsused_activate.go:349–355`), but the start-up tripwire checks records and marks, not registry continuity (`hostsused_tripwire.go:44–87`). Adding one box then records every old non-detached box too. Previously S4 kept such a fleet unavailable.

**Verification:** An additional local Go-overlay witness exercised the real fleet-create, add-box, app-create and instance-create HTTP doors. With a bucket absent from the activation roster and no inventory import, the instance door returned **201** and persisted `old.go.tito.io` on `fleet/classic`. This verifies the admission path; the old-replica read consequence above was checked in source, not against a live bucket.

**Concrete fix:** Keep unproven targets unexamined and require the existing offline inventory. An online exception needs positive evidence that the actual readable storage is fresh or completely inventoried, bound to the fleet and activation; absence of a fleet name, its creation timestamp, or a new box label is insufficient. Add regression cases for an existing bucket and an old fleet reintroduced by a registry restore.

**Invariant / fault family:** Inventory coverage before admission: no new data-kind record over earlier data that a box can still read.

### 2. A committed mode write with a lost reply permanently strands the first-box operation

**Location:** `internal/console/hostsused.go:350–372`.

**Problem and verified evidence:** Any error from `WriteHostsState` detaches the new box, while retaining the old cached mode and ETag. A store error does not prove the PUT failed to commit: the S3 implementation returns the client error without resolving the stored outcome (`internal/release/store.go:992–1007`). `loadHostsLocked` does not refresh an already loaded mode (`hostsused.go:104–107`).

**Failure scenario:** The mode PUT commits F into `Examined`, but its response is lost or the request times out. The handler detaches F's only box and returns 503 without its token. A retry reactivates the row, attempts the mode PUT with the stale ETag, receives a CAS conflict, and detaches it again. Subsequent new-fleet recordings in this process also use that stale ETag. Restarting reloads the committed state, but now N9 refuses reactivation because F is recorded (`hostsused.go:338–339`). Token rotation cannot repair the detached status (`internal/registry/fleets.go:524`). Recovering F requires the offline invalidate/inventory cycle that this change was intended to avoid.

**Verification:** An additional Go-overlay witness wrapped the real store so the first mode PUT committed and then returned `context.DeadlineExceeded`. Through the real add-box HTTP door, the initial request returned 503, retry after the transient fault cleared returned **503/CAS conflict**, and retry after a mode-cache reload returned **409/N9**. The box was detached although the persisted mode examined its fleet. The witness failed its recovery assertion as expected.

**Concrete fix:** Resolve an indeterminate mode write before detaching. Read back the state and ETag under the lock; if the intended recording committed, reconcile the cache and complete the operation without detaching its box. If read-back cannot establish the outcome, retain a recoverable pending operation rather than converting uncertainty into an irreversible N9 state. Cover committed-but-error, read-back failure and subsequent retry. The existing failure test only injects an error before the PUT (`hostsused_coverage_test.go:372`; `lifetimes_create_test.go:87–93`).

**Invariant / fault family:** Recoverable enrollment across the registry and mode-store writes; a transient storage response failure must not leave an examined fleet with an unusable first box.

## Other checks and validation

- No separate P2 or P3 findings.
- The requested targeted tests passed: `go test ./internal/console/ -run 'TestNewFleet|TestFleetGrowth' -count=1`.
- The mutex serializes first-box recordings with each other and with in-process invalidation. The copied `Examined` slice and replacement `FleetTargets` map avoid mutating the cached state's containers; the carried target slices are not modified here. The ordinary successful-write path updates the cached ETag.
- A pending start-up check still blocks data-kind admission through `admitDataCreate`; recording a fleet does not itself set `verified`. Recorded fleets still receive N9. Invalidated-mode additions are not marked examined by this function.
- The added tests exercise real add-box requests, but call `gateDataCreate` directly for data admission and manually set `verified=true` after reset; they do not exercise a real start-up tripwire. The extra HTTP witness above checked the actual instance-create path.
- No full test suite, production access or subagents were used. Temporary overlay sources and logs were removed after recording their results here.

NOT READY
