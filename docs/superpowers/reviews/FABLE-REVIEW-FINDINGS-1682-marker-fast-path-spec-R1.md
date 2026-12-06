**Verdict: NOT READY.** One P1, and the fix is small and does not change the shape of the design. I read the spec and the named code; nothing was run, and no files were edited.

## P1

**1. Eligibility and the marker come from different versions of the record, so the fast path can pick up a record reconcile would skip.**

- **Evidence:** the spec (§2 step 3) says import journal and trash are "the two eligibility rules that can change between passes". That is false. A record reaches `RunSeen` only after the scan's per-record gates, all of which a single record write can flip between passes:
  - host shape, `ValidateShape`, replica admission and empty channel (`internal/provision/reconcile.go:1367-1402`)
  - `inScope` (`reconcile.go:1423`)
  - `ownsRecord` (`reconcile.go:1444`)
  - duplicate host (`reconcile.go:1451`)
- **Why today is safe:** scope and marker are judged on the same snapshot. `RunAdmit` and `InteractiveAdmit` refuse while `rec.Move != nil` (`internal/provision/run.go:192`, `internal/provision/interactive.go:67`), so a queued run never sits on a record the source box still sees in scope.
- **Why the fast path is not:** `owned()` checks only `Provisioned`, account, app and activator-managed (`internal/host/runs.go:162-168`, `internal/host/interactive.go:243-249`). It does not check region, pool, fleet-box label or lifetime.
- **Failure scenario:**
  1. A host moves from region A to region B, or is relabelled to another fleet box.
  2. Box A's row is still there. A failed record read disables removal for the whole pass (`reconcile.go:1304`, doc at `1489-1491`), and in that same state the set only Merges, so the host never leaves it.
  3. A run is queued on the moved record. Box A's fast path reads it fresh, `owned()` passes, and A races B for the `queued → picked` CAS.
  4. If A wins, the run is launched against the source copy, or refused by the activator's wake guards (I did not trace which). Either way the right box never runs it.
- **Same gap, other triggers:** sessions take the same path. A fleet record written between passes creates a collision the set does not know about (`reconcile.go:1830-1838`), so the spec's "a collision can only appear or clear on a complete pass" is also wrong.
- **Fix:**
  - Export the scan's pure per-record gates as one predicate, used by both the scan and the fast path on the fresh record: shape, channel, replica admission, `inScope`, `ownsRecord`.
  - Have `EligibleHosts` store account, app and lifetime (`CreatedAt` or incarnation) per host, and require the fresh record to match.
  - Add tests: a region flip, a fleet-box relabel and an invalid shape between passes are each skipped, and a Merge-only box never acts on a moved-away host.
- **Fault family:** a decision and its evidence must come from one record version (check-then-act across snapshots).

## P2

**2. A stale pass snapshot can kill a newer session.**

- **Evidence:** dedupe is by session id only (`interactive.go:277`), and a new session cancels the host's current one (`interactive.go:327`, `417-426`).
- **Failure scenario:**
  1. Reconcile notes marker A, which is never picked up.
  2. The console replaces dead A with B (`provision/interactive.go:69-74`).
  3. The fast path starts B.
  4. The pass's interactive leg then considers A from its older snapshot. A is unseen, and if its grant is still valid it starts and cancels B with `errSessionReplaced`.
- **Why it is new:** today notes only move forward under `reconcileMu`; the fast path introduces the inversion. The spec's "interactive dedupes" does not cover A ≠ B.
- **Fix:** keep `consider` unchanged. In `pass()`, drop a noted record whose marker differs from, and has an earlier `PickupBy` than, the one `considerNow` last handled for that host. Add a test.
- **Fault family:** stale-snapshot ordering.

**3. The cost is understated and can defeat the goal on a large box.**

- **Evidence:** under a judge, each record read also reads the host's slot (`reconcile.go:1264-1268`; `ReadRecordJudged` calls `Observe`, `lifetime_judge.go:148-153`). That is at least two GETs per served host per console action, not one.
- **Failure scenario:** at 8 concurrent reads, a box with a couple of thousand hosts takes longer than one tick, so "within one fast tick" fails exactly where the pass is slowest.
- **Fix:** state the real cost. Then either pull the index-scoped read into this change for boxes with the change index armed, or set a host-count bound above which the tick logs and leaves the work to the pass.
- **Fault family:** cost bound.

**4. Fail-closed behaviour is unspecified for the fresh journal check and for the Replace condition.**

- **Evidence:** a `reg.ImportJournal` error is not covered; the tombstone case says "present or unreadable", the journal case does not. Separately, `Lifetimes` decides Replace or Merge before `journalPass` runs (`reconcile.go:1531` against `1885-1888`), where an unreadable journal sets `readFailed` late and returns an empty handled set (`seedreconcile.go:407-410`).
- **Failure scenario:** on a pass whose journal could not be read, "the same rule as `Lifetimes`" would Replace with import-in-flight hosts included.
- **Fix:** a journal error skips the host. The set uses the final `readFailed` (including `!journalOK`) and Merges in that case. Add a test for each.
- **Fault family:** fail closed on unreadable evidence.

## P3

- `considerNow` must check `booted` before taking `passMu`, or the fast path blocks for the whole boot walk instead of returning at once (`runs.go:137-157`).
- Bound the serial read and the tombstone reads. Only the record reads are bounded in the spec.
- `considerNow` holds `passMu` across a relay pickup that can wait (`runs.go:291`, `498-499`), so the pass's runs leg waits behind it. This matches today's worst case but should be stated.
- A joining box returns before the scan (`reconcile.go:1472-1475`), so its set goes stale. The P1 predicate covers it (`ownsRecord` is false when joining); add a test.

## Checked and sound

- **Double start for runs:** `passMu`, the `active` map check and the CAS together hold.
- **Lost pickups:** the pass set remains the backstop, and the serial bump follows the admission write (`internal/console/apiruns.go:670-673`, `internal/console/apiinteractive.go:352-356`).
- **Leaving `noted` untouched:** correct.
- **`WithDuty`, `holds`, `isUnfit` and the lifetime judge:** all still run inside `consider`.
- **The existing floor and fast-loop race on `pass()`:** real (`instancesfloor.go:82-84`, `changeindex.go:524-526`), and `passMu` closes it.
