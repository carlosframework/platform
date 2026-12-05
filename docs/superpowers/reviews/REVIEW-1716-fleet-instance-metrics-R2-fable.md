**Verdict: NOT READY** — one P1, in the same fault family as round 1.

Targeted tests pass at 1fb11f78b: `TestAPIStatusInstances*`, `TestLoadMetrics*`, `TestPrintStatusInstances*`, the CLI golden, `TestPlan14RootReadCensus` and `TestPlan9B8RecordWriteCensus`. `go vet` is clean on both packages. No full suites run.

## Round 1 status

- **Astra P1 / Fable P2-1 (non-finite reading blanks the listing): resolved.** `unitWindowStats` skips NaN and Inf, sums memory in float64 and clamps the mean; request counts are summed in float64 and negatives ignored.
- **Fable P2-2 (sweep bounded by time only): partly.** Registered active boxes only, per-box `raw/` listing, 4 MiB streamed cap, per-fleet deadline and the 10 s failure TTL are all in. The invariant it named, per-call cost bounded by registered state, still fails; carried forward as the P1 below.
- **Fable P2-3 (unit names reach the terminal): resolved.** `printableName` on the console and `textCell` on every text cell in the CLI.

## P1

**P1-1. A fleet box can run the console out of memory through sample and unit counts** (checks 3 and 4; carries Fable P2-2)

- **Problem:** the only bound on a fleet chunk is 4 MiB of bytes. Nothing bounds how many samples a chunk holds, how many units a sample holds, or whether a sample's time falls in its chunk's hour. The view then allocates per unit × per sample.
- **Evidence:**
  - `internal/console/fleetmetrics.go:66` and `:261-268` are the byte cap, the only limit.
  - `internal/console/metricsview.go:759-764` concatenates every sample from all 48 chunks, with no count or time filter.
  - `metricsview.go:836-847`, `:867-887` and `:800-818` build, for each unit in the latest sample, a CPU, a memory and an owner series as long as the whole sample list.
  - `buildBoxView` takes no context, so the 15 s deadline at `fleetmetrics.go:174` does not stop it, and the cache mutex is held throughout.
  - Measured with a scratch test (via `-overlay`, since removed): 500,000 samples × 20 units retained 118 MiB, about 12 bytes per sample × unit. A minimal sample is 29 bytes, so 48 capped chunks hold about 6.7 million samples; one capped sample holds about 113,000 minimal unit entries.
- **Failure scenario:** one registered fleet box uploads 48 chunks of 4 MiB (192 MiB in total), 47 packed with empty samples and one whose latest sample names 1,000 units. The next `carlos status --instances` by any operator asks the console for roughly 80 GB. The console is OOM-killed, for every tenant, and again on each retry. Platform boxes are not a comparable risk because they are our hardware.
- **Second effect, same cause:** every tagged unit can name a different app under the fleet's own account, so `statusRequestRates` (`fleetmetrics.go:298-303`) issues two uncached GETs per invented app, and the response carries one row per invented unit.
- **Fix:** give fleet chunks a strict decoder instead of the trusting root one. Reject a chunk (treat it as empty) unless it has at most about 120 samples, each sample's time is inside the chunk's hour, and each sample has at most a few hundred units. Add a test with a dense chunk and a wide sample.
- **Invariant broken:** untrusted fleet-box input must not affect availability or cost outside its own fleet.
- **Severity note:** Fable rated the round-1 form of this P2. I rate the remainder P1 because a single call and a 192 MiB upload now suffice to kill the shared console; that is a judgement call on "unsafe".

**Stopping rule 2 applies.** This is the second round running in this fault family, so the next step is Paul's choice, not a third patch:
- **Refuse up front (my recommendation):** the strict decoder above, which is a gate before any work is done on the chunk.
- **Cut:** drop the 48h mean/peak for fleet boxes and read only each box's newest chunk, with the same unit cap.

## P2

None.

## P3 (follow-up list)

- **App name from a tag is not checked on the console:** `fleetStatusRow` copies `who.owner.App` into the JSON as the box wrote it. The CLI quotes it and `usage.InstanceDayKey` rejects unsafe values, so only other JSON consumers see it raw.
- **Mutex wait is not context-aware:** with many hung fleets a second operator waits `ceil(fleets/4) × 15 s` on `fleetMetricsCache.mu`, and the pass repeats after 10 s.

## Checked and sound

- **Trust boundary (check 1):** a fleet row gets an account only when the tag or namespace names the fleet's own account. Overhead goes to the fleet owner, or unattributed when the fleet has no account. The ops account appears only if ops owns the fleet. `--account` is an exact compare, and unattributed rows have no account.
- **No leak (check 2):** `LoadMetrics`, the dashboard, alerts, owner pages and economics read nothing new. `sweepBoxIn`, `discoverChunksIn` and `discoverBoxesIn` are the old bodies with the store and cache passed in, so the #336 ETag cache is unchanged for the root. The `ErrUnsupported` branch only turns a former hard error into the pre-#336 full read.
- **Cache (check 3):** the key covers fleet, owner and box labels; deleted fleets' chunk caches are pruned; `keepOnly` gets sorted names; the lock is released by defer.
- **`unitWindowStats` and `statusRequestRates` (check 5):** tag filtering, NaN/-1 handling and the clamp are correct. The window is never under 24 hours, keys are validated by `InstanceDayKey`, and bodies are checked against their key.

## Census

- **`cli.go` `const statusUsage`: APPROVE.** Read `cli.go:3992-4002`. Help text only, no read added, consistent with accepted-legacy / root-input.
- **Envelope `.`: APPROVE.** Read every changed function in `status_instances.go`: `statusInstanceList`, `statusInstances`, `printStatusInstances`, `printStatusInstancesWith`, the `statusInstancesCopy` literal, `rateCell`, and the round-1 addition `textCell` with the `cleanConsoleText` it calls (`region_labels.go:23-33`). They decode more fields of the console's JSON and quote cells; nothing new is opened, run, queried or followed. The overlay seal passes `TestPlan14RootReadCensus` at this commit.
- The P1 is console-side, so it does not change either verdict. Not recorded on #280.

**NOT READY**: P1-1.
