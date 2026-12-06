# Review: #1716 fleet instance metrics, round 4 at 15c709aa2

No P1 and no P2 in the round-4 diff (`b569592aa..15c709aa2`); three P3s for the follow-up list.

## Round 3 findings

- **Fable P1 (token walk fails open): resolved.** Every unexpected shape and every decode error now refuses (`fleetmetrics.go:252-330`, `:335-390`).
- **Fable P2 (retained memory): resolved.** The 8,192-unit budget is enforced in the walk and on the decoded chunk (`:263-268`, `:312-315`), and no parsed chunk is kept between sweeps (`:208`).
- **Astra P2-1 (listing budget): resolved.** `sweepFleet` lists nothing, and `fleetChunkStore` no longer has `ListETags`.
- **Astra P2-2 / Fable P3 (usage day read whole): resolved.** `readUsageDayCapped` streams with a limit and refuses a store that cannot stream (`:627-641`).

## P1

None.

## P2

None.

## P3 (follow-up list)

- **Fail-open branch in `fleetChunkStore.Get`** (`fleetmetrics.go:467-469`): a key that is not a raw chunk key returns its body unchecked.
  - It is unreachable today: the sweep only builds `metrics.RawKey(label, HourOf(...))` from labels that pass `keySegment`, and `rawChunkKey` accepts every such key.
  - Fix: refuse there too, so a future caller cannot bypass the limits.
  - Family: untrusted fleet-box input.
- **Chunk reads can still fall back to a whole `Get`** (`fleetmetrics.go:456`): it uses `release.OpenObject`, not `OpenObjectStreaming`, so a store without `Open` buffers up to 32 MiB before the 4 MiB cap.
  - Every production store streams, so this does not bite today.
  - Switching would mean giving the test's `countStore` an `Open`.
- **Stale comment** at `metricsview.go:675-678`: it says a fleet sweeps "with that fleet's own cache". There is none now; `sweepFleet` passes a throwaway `&chunkCache{}` per box.

Carried from round 3, unchanged: request-rate reads are uncached, the registry's fleet boxes are listed before the cache is consulted, the tagged app name is not checked on the console, and the mutex wait is not context-aware.

## Checks

1. **The walk fails closed: holds.**
   - Every early exit in `fleetChunkTokens` and `sampleTokens` refuses, and trailing data refuses (`:326`).
   - Counts are cumulative across duplicate `samples` and `units` keys, so the walk bounds what `json.Unmarshal` can build.
   - The decoded counts and hours are then checked on the same bytes the sweep decodes (`metricsview.go:721-724`).
   - I ran 15 extra bodies through `go test -overlay` (nothing written to the tree), and all were refused. They covered duplicate `samples` arrays merging units, duplicate `units`, `ſampleſ`, upper-case keys, null and array samples, a string `units`, a null `at`, two `at` values with one outside the hour, 121 samples across duplicates, a BOM and an empty body.
   - `Sample`, `UnitSample`, `HostSample`, `DepartureSample`, `BackhaulShedSample` and `Owner` have no slice or map field other than `Units`, so nothing else amplifies inside the 4 MiB cap.
2. **No listing, bounded work: holds.**
   - `sweepBoxIn` with nil ETags makes exactly 48 named GETs per box and never touches the chunk cache (`metricsview.go:687-699`, `:742`).
   - The box set is the registry's active labels (`fleetmetrics.go:109-113`).
   - A box with no chunks yields an empty view and no rows (`apistatusinstances.go:213`).
   - `TestAPIStatusInstancesFleetBoxesNotListed` passes with 300 junk keys.
3. **`readUsageDayCapped`: holds.**
   - It reads through `io.LimitReader(rc, usageDayReadCap+1)`.
   - The streaming flag rides the context through `prefixStore.Open`, `mutationBoundary.Open` and `conditionalRecordStore.Open` to `S3Store.Open` or `DirStore`.
   - A store with no `Open` gets `errors.ErrUnsupported`, not a `Get` (`store.go:458-465`).

Targeted tests pass: `go test ./internal/console/ -run 'TestAPIStatusInstances|TestFleetChunk|TestStatusRequestRates'`.

## Census

Round 4 changed neither `cli.go`, `status_instances.go` nor `internal/provision`. I am an Anthropic model, so if the author is too, the cross-family verdict of record is Astra's, not mine.

- **`cli.go` `const statusUsage`: APPROVE.** Read `cli.go:3990-4005`. It is help text only, with no read added, and the `root-input` basis holds.
- **Envelope `.`: APPROVE.** Read `status_instances.go:50-208` and `:513-536`: `statusInstanceList`, `statusInstances`, `statusInstancesAnswer`, `printStatusInstances`, `printStatusInstancesReport`, `statusInstancesCopy`, `textCell` and `rateCell`. They decode the console's HTTP answer and print it; box-chosen names go through `textCell` before the terminal. Nothing opens, runs, queries or follows a path that a tenant, app or box agent names.

## Verdict

**READY**
