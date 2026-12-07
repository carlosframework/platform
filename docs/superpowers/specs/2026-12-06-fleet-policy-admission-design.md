# Fleet policy admission: a fleet box reads the app policy when it adopts a new build

Rev 3, 2026-12-06. Discussion: carlos/platform #1717. Split out of #1743
(Paul, 2026-12-06, "#1743 Go with R"). Builds on the instance sizes design
(`2026-10-21-instance-sizes-and-egress-design.md`, "the sizes spec").

History: rev 1 and rev 2 carried a policy revision from the console through
signed pointers into a per-row requirement and a gate in `Swap`. Round 1
(`*-FINDINGS-fleet-policy-admission-R1.md`) and round 2 (`...-R2.md`: Astra
NOT READY with 10 P1, Fable READY AFTER FIXES) found that design's cost
(console doors and locks, a scoped-signer trust boundary, registry version
skew, waits with no exit). Under stopping rule 2 Paul chose the smaller
design below (2026-12-06, "happy with both recommendations"). Round 3 is the
last without his go.

## 1. Intent

`carlos apps set shop --size 12g` at 12:07, a deploy at 12:09: on a fleet
box the new copy can start at the old size, because fleet boxes have no
change index (`internal/host/changeindex.go:56-71`) and the policy cache's
30-to-33-minute backstop is their only periodic read of the app policy
(`internal/provision/apppolicy_cache.go:40-41`). On 2026-12-05 one of three
copies started at 8 GiB instead of 12.

On a platform box a promotion moves the app's generation in the change
index, and that triggers a policy read. A fleet box has no change index, so
**adopting a new build stands in for it**: the box reads that app's policy
once and applies it before it switches anything to the new build.

## 2. Goals

1. A deploy promoted after a policy change applies that change (size and
   egress allow) on fleet boxes, through the existing tier rules (an overlap
   takes the larger of incumbent and successor size, the sizes spec §5.4).
2. Reads scale with deploys: at most one policy read and one record read per
   app instance per new build per fleet box. None per wake, crash, retry or
   idle period.
3. An older observation never overwrites a newer one in the policy columns.
4. A swap never uses an expired size.
5. Nothing changes on platform boxes or for apps with no policy.

## 3. Non-goals

- A policy changed *after* a box adopted the build, before a later copies
  permit or a restart, applies at the next reconcile, as today.
- Config-change and restart swaps of the same build: as today.
- Live memory changes (ruling 12).

## 4. What Paul decided

2026-12-06: the smaller design. Adoption-time policy read before writing the
new version; the swap's tier from the fresh route read, with expiry; one
per-app ordered policy write path with a guard test; no stamp.

## 5. How it works

### 5.1 The refresh at adoption

`adoptHost` (`internal/release/adopt.go:1466`) runs in the agent's fast
converge loop and hourly adopt loop (`internal/host/agent.go:3439`, `:1929`),
the same process as the policy cache and the reconcile
(`armPolicyCache`, `:1131`), and in root's `carlos adopt` (`RunAdopt`,
`:6100`), a separate process with no cache.

- A new pass option, `release.WithPolicyRefresh(func(ctx, rt registry.Route)
  error)`, nil by default. The agent sets it in `fastPassOpts` (`:2876`) and
  the adopt loop's options **only on a fleet box**
  (`shouldSkipPublisherElection`, `agent.go:4665-4667`). Root's `RunAdopt`
  never sets it (root writes no policy columns and has no cache).
- `adoptHost` calls it once a new build is chosen and admitted, after the
  floor and proof checks (`consoleFloorAdmits || bindProof`, `adopt.go:1808`)
  and **before** the capability converge (`:1832`), `PointLive` (`:1927`),
  the bounce that starts the swap (`restart(rt.Host)`, `:2029`) and
  `SetVersions` (`:2243`). It is skipped when no new version is adopted
  (the `cur == ver` short-circuit, `:1552`, and the unstamped repair), and
  for sidecar and demo rows.
- The callback (host side, so `release` keeps no `provision` import):
  1. reads the app's policy with a new `PolicyCache.RefreshApp` (always one
     GET; §5.3);
  2. reads the instance's record with `provision.GetRecord` (one GET; the
     fleet door grants it, `storedoor.go:640`, and the wake fence already
     makes the same call, `activator/wakeidentity.go:374`), because
     `policyColsFor` needs the record's `CreatedAt` and `Demo`;
  3. projects the columns with `policyColsFor` and the keep-while-valid rule
     (`forRow`, `apppolicy_reconcile.go:213`): a missing or mismatched record
     is "unknown" and keeps the row's columns while they are unexpired;
  4. writes them through the ordered write path (§5.2).
- **Failure:** a transient read is retried once within the call. If it still
  fails, adoption proceeds with the row's columns, as today, and logs
  `policy refresh for <app> failed; the next pass applies it`. A policy read
  never blocks a deploy (author's call, §8).

**Root adoption.** When the agent's stage is blocked, root's `carlos adopt`
can adopt a build without a refresh. The activator therefore keeps a memo of
the build each row was last refreshed for, and `Swap` on a fleet box calls
the same callback (through a host hook) when the target build is not in the
memo: once per host and build, never per retry. This is the only refresh
outside adoption.

### 5.2 One ordered write path for the policy columns

Writers of `size`, `egress_allow` and `policy_expires_at` today, all in the
agent process: `SetPolicy` from `convergeOwned`
(`internal/provision/reconcile.go:1181`); the mint paths (`reconcile.go:2216`,
`mintHeld` `:2950`, `swapImport` `seedswap.go:192`); and `Upsert` of a
provisioned row (`registry.go:1664-1669`). Rev 3 adds the refresh. A pass
takes its observations at its start (`reconcile.go:1744`) and writes much
later, so a pass can write an older observation over a newer refresh.

- **Observation sequence:** the policy cache numbers every observation per
  app (a pass's read of the app, or a `RefreshApp`), monotonically within the
  agent process. `appPolicyCols` carries the number it was projected from.
- **One writer function:** `provision.writePolicyCols(app, seq, write
  func() error)`, under a per-app mutex: if `seq` is older than the last
  sequence applied to that app, it does not write (a mint re-projects the
  columns from the app's newest observation instead of skipping); otherwise
  it writes and records `seq`. Every writer above goes through it.
- **Guard test:** a source test fails if `SetPolicy`, or an `Upsert` or mint
  that sets any of the three columns, is called outside `writePolicyCols`.
- An agent restart starts the sequence afresh with an empty memo, which is
  safe: nothing older survives the process.
- The registry child (`registrychild_unix.go:35`) serializes requests over
  one pipe, so the per-app mutex held across the write orders the writes the
  registry sees. Root never writes these columns.

### 5.3 `PolicyCache.RefreshApp`

`read` (`apppolicy_cache.go:~140`) forgets every app not in its call, so a
one-app read through it would make every other app cost a GET on the next
pass. `RefreshApp(ctx, s, pub, sqid, app, now)`:
- holds the cache mutex for the call (as `read` does for a pass), with a
  short context deadline;
- resets the cache if the release key changed, as `read` does;
- takes the app's generation before the read, GETs the policy, classifies it
  (`classifyPolicyGet`), and stores the entry with the same ETag rule as
  `readDue` (empty for transient or refused), applying the same expiry
  projection;
- leaves every other entry and `next`, `failed`, `listed`, `listSnap`
  untouched, and assigns the observation its sequence (§5.2).

### 5.4 The swap's size: the fresh route read, with expiry

`Swap` already reads the row fresh (`internal/activator/swap.go:384-391`),
but `swapOverlap` takes its size from the size pass's cache
(`sizedRouteLocked`, `:681`, from `pendingSize`, `size.go:155`, `:286`),
which can lag the row.

- `swapOverlap` receives the fresh route from `Swap` and uses its size for
  tier selection, the reservation and the parent raise (`:698-753`).
  `e.route` is not changed (`activator.go:754-763`).
- A hold's pinned wake already re-reads the row (`activator.go:2726-2749`,
  `swaphold.go:540`).
- **Expiry in one place:** `SizedLimit` (`size.go:26`) gains the row's
  expiry rule: a non-demo row whose size is set and whose
  `policy_expires_at` is missing or past (`rowPolicyExpiry` semantics) is
  sized by its fallback, exactly what the next reconcile would write. Every
  tier decision goes through `SizedLimit`, so overlap, hold and wake all
  apply it. Demo rows keep `small`.

### 5.5 Seeing it

- The refresh's failure line (§5.1).
- `carlos status --layout` keeps `in>want` (`internal/host/sizestatus.go`).
- `carlos apps set --size` on a fleet app says: applies at each copy's next
  deploy; a shrink at a cold start.

## 6. Census and review

In scope: `internal/release` (the pass option and its call), `internal/host`
(wiring, the hook), `internal/provision` (`RefreshApp`, the sequence,
`writePolicyCols`, the guard), `internal/activator` (`SizedLimit`, the fresh
route into `swapOverlap`, the per-build memo), `internal/registry` only if a
writer moves. No console change. `make census-card`, CLAIMS, an Astra census
verdict on #280. The ordered write path guards the egress allow, so its task
gets its own review.

## 7. Tests

- Fake fleet store: size set, promote at once; adoption refreshes before the
  bounce; the overlap selects, reserves and raises at the new size; a hold
  starts at it.
- A transient refresh: retried once, then adoption proceeds; the next pass
  applies the size.
- A reconcile pass that observed revision 11 cannot write over a refresh
  that applied 12, including a clear (expired or absent) racing a valid
  policy in both directions.
- A mint during a refresh writes the newest observation.
- Root-adopted build: the first swap refreshes once; its retries do not.
- Crash loops, wakes, config and restart swaps of the same build make no
  policy read.
- An expired, revision-current row is sized by its fallback in overlap, hold
  and wake.
- The guard test fails on a direct `SetPolicy` call.
- Platform boxes: no refresh option set, behaviour unchanged.

## 8. Calls I made (check these)

1. A failed refresh never blocks a deploy; the next pass applies the policy.
2. The fallback refresh in `Swap` covers root-adopted builds, memoized per
   host and build.
3. Expiry is applied inside `SizedLimit`, for every tier decision on every
   box, matching what reconcile would write.
4. The record GET per adopted host is accepted as part of the read budget.
