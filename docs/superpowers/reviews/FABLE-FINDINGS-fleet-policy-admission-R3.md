**Verdict: NOT READY.** Two P1s, four P2s, at 7ace84e24. Read-only review: nothing edited, no tests run.

## P1

**P1-1 · §5.1: on a production box the adoption-time refresh is never reached, and the `Swap` fallback only covers swaps.**
- **Evidence:**
  - The agent runs as `User=carlos` with `ProtectSystem=strict` and `ReadWritePaths=/data /run/carlos` (`internal/host/units/carlos-edge.service:58-67`), so it cannot write `/opt`.
  - `adoptHost` stages at `internal/release/adopt.go:1696`; a blocked stage relays to root and returns at `:1704-1716`. That is before the spec's refresh point after `:1808`.
  - Root then stages, repoints and stamps; the agent's next pass returns at `cur == ver` (`:1552`). `internal/activator/activator.go:4089-4096` describes this as what a real box does.
  - The cold-wake install is a fourth agent adoption path the spec does not list: `coldWakeInstall` (`internal/host/agent.go:1832-1841`) calls `MaterializeHost`, which runs `adoptHost` without `fastPassOpts`.
- **Failure:** size 8g to 12g at 12:07, deploy at 12:09, the instance asleep. Root adopts and no swap runs. The 12:10 wake reads the row (`activator.go:2726-2742`), which still says 8g, and memory cannot change live (ruling 12). The same holds for the adopt bounce when rollout is not armed (`agent.go:5522-5537`).
- **False witness:** §7's first test passes on a fake with a writable `/opt`, a path production does not take.
- **Fix:**
  - Call the refresh before the stage attempt, after `cfg.proof.admit` (`:1662`).
  - Guard it with the per-host-and-build memo, so a blocked stage retried every 2 to 3 seconds reads once.
  - Set the option in `coldWakeInstall` too.
  - Either consult the same memo at the first wake of a build, or state cold rows after root adoption as a non-goal.
  - Run the §7 test with a read-only version store.
- **Invariant:** the refresh precedes every start of the new build, not only swaps.

**P1-2 · §5.4: expiry inside `SizedLimit` reads whatever route it is handed, and an awake entry hands it the wake-time expiry.**
- **Evidence:**
  - `e.route` is never changed while awake (`internal/activator/size.go:151-161`), and `Lifetime` is 72h (`internal/apppolicy/signed.go:37`). Re-signs extend only the registry row.
  - So every tier computed from `e.route` flips to the fallback within 72h of wake, on platform boxes too. That contradicts goal 5.
  - Sites that compute from `e.route`: `SizeState` (`size.go:145`), the overlap's incumbent tier and max test (`swap.go:698`, `:712`), and a sidecar restart (`activator.go:6285`, through `backend_exec.go:620-627`).
  - Root rewrites the slice's `MemoryMax` on a sidecar start unless it names a staged exe on a populated slice (`internal/instancectl/server.go:1031-1033`, `:918-920`).
- **Failure 1:** an always-on copy awake four days, with a valid row. The implementer copies only `Size` from the fresh row, as `sizedRouteLocked` does. `SizedLimit` sees the wake-time expiry and returns the fallback, so the successor starts at max(fallback, 8g) = 8g. That is the §1 incident again.
- **Failure 2:** a live-link sidecar restart on that instance sends the fallback tier, and root lowers a running 12g slice. I verified this chain to root's handler, not which production rows take the live-link arm.
- **Fix:** keep `SizedLimit` pure. Apply the expiry projection only where a row is freshly read, on the copy: `Swap` (`swap.go:384`), the wake (`activator.go:2742`) and the size pass (`size.go:253`). Say that size and `policy_expires_at` travel together from the same read.
- **Invariant:** a tier decision never mixes a fresh size with a stale expiry, and never re-derives a running generation's tier.

**The two P1s do not share a cause.** P1-1 is placement and no cut removes it. P1-2 goes away if goal 4 is cut: a pass already clears an expired row (`apppolicy_reconcile.go:213-233`), so the exposure is one pass interval, as on main today. Neither needs a case refused.

## P2

**P2-1 · §5.2: "a pass's read" misses the entries the cache creates without a read.**
- **Evidence:** listing-derived absence and refusal (`internal/provision/apppolicy_cache.go:191`, `:243`, `:263`) and the in-place expiry flip (`:213-216`). Entries are deleted at `:165-169` and cleared at `:154`.
- **Failure:** a policy is deleted and the backstop marks it absent with no new number. The clear looks older than an earlier refresh and is skipped, so the revocation never lands.
- **Fix:** every entry creation or state change takes a number. The counter and the last-applied memo live outside the entries.
- **Invariant:** only the current observation sets or clears the columns.

**P2-2 · §5.2: the writer and the guard do not cover every mint.**
- **Evidence:** `writePolicyCols(app, seq, write)` cannot re-project a mint as the parenthesis says. `CreateSeedRoute` and `ReplaceReplicaAssignment` (`internal/provision/reconcile.go:2251`, `:2255`) insert rows carrying the columns, and the guard names neither.
- **Failure:** a mint through either door writes columns projected at pass start over a newer refresh, and the guard test stays green.
- **Fix:** give mints their own entry that projects under the per-app mutex, and name both doors in the guard.
- **Invariant:** nothing writes the three columns outside the one path.

**P2-3 · Goal 2: the read budget is not true as written.**
- **Evidence:** only `Swap` consults the memo. A pass that fails after the refresh point, such as a refused `PointLive` (`adopt.go:1927-1972`), re-enters every fast tick.
- **Failure:** each such tick costs two GETs. The retry doubles a transient read, and the in-memory memo is empty after an agent restart, so the first restart or config swap per host reads.
- **Fix:** one memo for both callers. State "plus one retry" and "once per agent process".
- **Invariant:** ruling 11, reads follow deploys.

**P2-4 · Goal 4 and §7: "sized by its fallback in overlap" contradicts the sizes spec §5.4.**
- **Evidence:** the successor takes max(own, incumbent tier) (`swap.go:712-714`; sizes spec lines 492-494).
- **Failure:** an overlap keeps an expired size by rule, so the test as written fails.
- **Fix:** restate the goal as "the successor's own size is the fallback; an overlap never lowers", and test that.
- **Invariant:** a swap never lowers memory.

## P3

- §5.2 cites `registrychild_unix.go:35`; the file is `internal/host/registrychild_unix.go`.
- §7 still says "revision 11", "12" and "revision-current"; rev 3 has no revisions.
- §5.3: a context deadline cannot bound the wait for the cache's `sync.Mutex`, which a pass holds for its whole read (`apppolicy_cache.go:150`).
- §5.3: say the refresh uses the passes' key and `freshStore`, or `:153` resets the cache on every call.
- §5.4: `swapOverlap` has two call sites (`swap.go:451`, `:472`), and the hook must run before the read at `:384`.
- §5.2: `SetPolicy` is keyed by host alone (`registry.go:2637`), so a write can still land on a recreated host. Carried from round 2.

## Round 2 disposition

| Round 2 finding | Rev 3 |
|---|---|
| Astra P1-1 stale writer | Resolved by §5.2, subject to P2-1 and P2-2 |
| Astra P1-2 demo lock, P1-3 stale stamp, P1-4 signer, P1-5 same-version stamp, P1-6 scoped signer, P1-8 settled bit, P1-9 behind forever, P1-10 registry skew | Removed: no stamp, gate, console change or new registry method |
| Astra P1-7 expired fast path | Still has it, in a new form: P1-2 |
| Astra P2-1 retry budget owner | Removed; the budget is now P2-3 |
| Fable P2-1 lock, P2-2 signer, P2-4 behind, P2-5 back-off | Removed |
| Fable P2-3 clears unordered | Resolved by §5.2, subject to P2-1 |
| Fable P2-6 record reads | Resolved: one `GetRecord`, accepted in §8 call 4 |
| Fable P2-7 expiry | Still has it: P1-2 |

## Brief items

| Item | Answer |
|---|---|
| 1. Refresh placement | No. It sits after staging, which fails on sandboxed boxes. The fallback closes root adoption for swaps, once per host and build, but not for wakes: P1-1. |
| 2. One write path | The sequence and mutex stop the 11-against-12 race in both directions, clears included. Gaps: P2-1, P2-2. |
| 3. `RefreshApp` | Keeps backstop and listing semantics; the stored ETag makes the next listing a no-read. |
| 4. Fresh, expiry-projected size | No: P1-2, and P2-4 for the overlap. The hold and the wake do re-read the row. |
| 5. Read budget | Not as written: P2-3. A deploy-triggered read is within ruling 11. |
