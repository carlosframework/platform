Reviewed `origin/main...9eba959e78c3c83c24956e0e12eb80199afb9d41`, including merged #415. Later working-tree edits are excluded.

All ten record-write census entries are **approved**. Their digests match the pinned function bodies, their `record-writer` classes are unchanged, and each retains its original provision call and write arguments.

| Unit | Verdict | Evidence |
|---|---|---|
| `createRecordMarked` | Approve | `internal/console/hostsused.go:168–174`: lock covers mark and create |
| `createSidecarMarked` | Approve | `internal/console/hostsused.go:180–185`: lock covers mark and create |
| `attachDomainAs` | Approve | `internal/console/domainattach.go:259`: create under record’s app lock |
| `handleAPIInstanceChannel` | Approve | `internal/console/channelmove.go:177–178`: channel update locked |
| `executePendingRouteChannel` | Approve | `internal/console/channelmove.go:215–220`: proposal checks retained; update locked |
| `handleAPIInstanceUpdate` | Approve | `internal/console/apiinstances.go:2427`: update locked |
| `handleAppGate` | Approve | `internal/console/appsettings.go:1122`: update locked |
| `handleAppRateLimit` | Approve | `internal/console/appsettings.go:1249`: update locked |
| `applyUpdates` | Approve | `internal/console/updatescore.go:178`: update locked |
| `requestInstall` | Approve | `internal/console/updatescore.go:218`: each conditional update locked |

**P1: None found.**

**P2 — The witness can accept an unlocked follower write.**  
Evidence: `internal/console/record_write_lock_test.go:43,95–97,104–115`. `witnessLockHeld` accepts a lock held by any goroutine on any registered server. While retirement holds the app lock, an unlocked sidecar create or another omitted writer would therefore pass this check—the exact overlap it should reject. The dedicated concurrency test covers only ordinary instance creation and direct channel changes (`:171–180`).

Fix: check ownership by the writing goroutine, using the existing test-only tracking pattern in `internal/console/lifetimes_create_test.go:2310–2350`. Add a negative probe with another goroutine holding the same app lock.  
Fault family: **lock-ownership evidence**.

**P2 — Rejected conditional writes can produce false violations.**  
Evidence: `internal/console/view_test.go:76–83` invokes the witness before knowing whether the store accepts the write; `internal/console/record_write_lock_test.go:78–82` compares its body against independently read current bytes.

For example, a permitted region-only update (`internal/console/fleets.go:694`) reads channel A, then a locked channel change writes B. The region update attempts its old body with its old ETag. The witness reports an unlocked channel change, although the store rejects that stale write and the update retries (`internal/provision/provision.go:1097–1110`). No follower was added.

Fix: evaluate accepted writes against the predecessor they actually replaced, and add a regression covering this losing-write interleaving.  
Fault family: **committed-write evidence**.

**P3: None.**

I found no live follower-writing bypass or newly introduced lock-order inversion in the production paths inspected. Retirement holds the app lock through its final listings and pointer deletion; the newly locked store operations receive deadline-bound contexts. The root-read census has no production-source change in scope.

By source inspection, the concurrency test distinguishes main’s unlocked writers from this implementation. Execution remains unverified: the focused Go test could not start because the sandbox denied its build directory. No full suites ran, and I edited no files.

READY AFTER FIXES