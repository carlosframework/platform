**Verdict: NOT READY.** One new P1: as written, the digest can never match a record that has just had a marker written, so the fast path would not fire. Reviewed at b5511edfe by reading only; nothing was run and no files were edited. The working tree also holds uncommitted `internal/host/markerfast.go`, `markerfast_test.go` and an `agent.go` change, which I did not review.

## Round 1 status

| Finding | Status |
|---|---|
| Astra P1-1 / Fable P1 (eligibility and record from different versions) | Resolved on the safety side by the digest; the liveness side is new P1-1. Fable's collision side note is new P2-2. |
| Astra P1-2 (duplicate host) | Resolved: account and app are in the digest. |
| Astra P1-3 (Merge keeps a seen-and-skipped host) | Resolved: `decide`, `markers_eligible.go:140-153`, with a test. |
| Astra P1-4 / Fable P2-2 (older session cancels newer) | Resolved: `stale`, `interactive.go:213-217`, with a test. |
| Astra P2-5 (unbounded reads under the lock) | Resolved: `runs.go:281`; the other reads are bounded in the spec. |
| Astra P2-6 / Fable P2-3 (cost and latency at scale) | Partly: slot reads and the 512 bound are fixed, the sweep cost is still not quantified. Carried as P2-1. |
| Fable P2-4 (journal error, Replace condition) | Resolved: `finish` uses the final `readFailed`, `reconcile.go:1890-1893` and `2425`. No test for the unreadable-journal case (P3). |

## P1

**1. The digest includes `record_seq` and `run_keys`, which the marker write itself changes.**

- **Evidence:**
  - `MarkerlessDigest` clears only `ActiveRun` and `Interactive` (`markers_eligible.go:83-91`).
  - `RecordSeq` is a record field (`provision.go:51-52`), and `WriteRecord` advances it on every write once it is present, or when the context is sequenced (`record_sequence.go:153-168`).
  - `RunAdmit` and `InteractiveAdmit` go through `updateRecord` → `WriteRecord` (`run.go:84`, `interactive.go:53`, `provision.go:1212`).
  - The box's own pick, finish and clear run under `WithLifetimes`, which arms the sequence (`provision.go:1157-1161`), so any host that has ever run something carries the counter.
  - `RunAdmit` also rewrites `rec.RunKeys` on every admission, adding an entry for a keyed one (`run.go:174-213`).
- **Failure scenario:** a pass stores the digest at `record_seq` N. The console admits a run, writing the marker and N+1. The fast path reads N+1, `Matches` is false, and `lastSerial` advances. Every run and session falls back to the pass set, so the change ships with no effect on the 17.5 s cycle.
- **Why the tests miss it:** `TestEligibleMatchesOnlyTheSameRecordApartFromMarkers` sets the markers in memory on a copy and never writes through `SetRecordRun` or `SetRecordInteractive`.
- **Fix:** also clear `RecordSeq` and `RunKeys` in `MarkerlessDigest`. Keep it a deny-list so a new field fails closed. Add a test that admits through the real writers on a sequenced record: keyed run, unkeyed run, session, then pick → finish → admit again, each asserting `Matches`. Add the end-to-end test against a record created the way the console creates it.
- **Fault family:** the "unchanged apart from markers" identity must exclude everything a marker write touches.

## P2

**1. (Carried) The sweep cost is not quantified.**
- **Evidence:** every serial move makes every box read every eligible host. The spec prices only the serial GET (spec lines 56-58). `bumpSerial` has 145 call sites in `internal/console`.
- **Failure scenario:** cost is bumps per day × eligible hosts across all boxes. At 5,000 bumps and 2,000 hosts that is 10M GETs a day, and on fleet boxes those reads go through the console door.
- **Fix:** measure the bump rate on IE and flagship and put the figure in the spec. If it is material, pull the index-scoped read into this change or rate-limit sweeps.
- **Fault family:** cost bound.

**2. Gates that depend on other records or box config are not bound by the digest, and the set has no age limit.**
- **Evidence:** a fleet collision (`reconcile.go:1835-1843`) or a duplicate host listed first (`1455-1462`) can appear without this record changing. A pass that returns early on error (`1523`, `1876`) never reaches `finish`, so the old set stands indefinitely.
- **Failure scenario:** the fast path acts on a host a fresh pass would give to neither record, for as long as passes keep failing. The spec's "never act on a marker reconcile would skip" overstates what the digest gives.
- **Fix:** say so in the spec. Stamp the set at `finish` and have the fast path stand aside when the stamp is older than a few minutes.
- **Fault family:** cached authorization needs a freshness bound.

**3. The 512-host bound is not checked against the box that motivated the change.**
- **Evidence:** above `markerFastMaxHosts` the tick stands aside (spec line 32). The spec gives no route count for Tito IE or flagship.
- **Failure scenario:** if IE serves more than 512 provisioned activator-managed routes, the fast path never runs there.
- **Fix:** record the real counts in the spec and set the bound from them.
- **Fault family:** acceptance against the reported case.

## P3

- A mismatch is never retried: `lastSerial` advances, so a marker on a record changed since the last pass waits for the runs leg rather than the next set refresh. A generation counter bumped by `finish` could trigger a re-sweep.
- `considerNow` still calls `consider` on a record `stale` rejects (`interactive.go:228-234`). Fast-path reads are monotonic, so this is harmless today; a comment or a `continue` would make it explicit.
- `stale` orders sessions by `PickupBy`, which is console wall-clock time. Skew between consoles larger than the gap between two admissions inverts the order.
- There is no whole-tick deadline: 512 hosts, 16 at a time, 30 s each is up to 16 minutes in a stall.
- No test covers a partial pass caused by an unreadable journal.

## Checked and sound

- **Double start:** `passMu` covers `pass`, `bootPass` and `considerNow` on both workers. The lock order is `passMu` then `mu`, and `note` takes only `mu`.
- **Stale run snapshots:** queued fails the CAS or hits the `active` check; picked and cancel are bound to the run id.
- **Moves, fences, HA:** `WithDuty`, `holds`, `isUnfit` and the judge context all still run inside `consider`.
- **Partial, dry-run and joining passes:** `decide`, the dry-run no-op and `Replace(nil)` are correct. A stale set fails closed, apart from P2-2.

**NOT READY**
