# Review: #1716 fleet instance metrics, round 3 at b569592aa

## Round 2 findings

- **R2 P1 (fleet box can exhaust console memory): partly resolved.** A well-formed chunk past the limits is refused before any view is built, and `buildBoxView` is bounded (measured 48 MB retained per box at 48 × 120 × 512). Two chunk shapes still get past the token walk (P1 below), and the admitted worst case is about 12 times the ruling's figure (P2 below).
- **R2 P1, second half (two usage-day GETs per invented app name): resolved.** `statusRequestRates` skips a fleet row whose account has no record for the app (`fleetmetrics.go:552`).
- **R2 P2s:** none were recorded.

## P1

**P1-1. The token walk gives up on a shape it does not expect, and the decoder then builds the whole chunk.**

- **Section:** strict decoder (`fleetChunkTokens`, `sampleTokens`, `fleetChunkAdmissible`).
- **Problem:** when `samples` is not an array, or `units` is not an object, the walk consumes the opening token and carries on out of step, then returns nil. `json.Unmarshal` does not stop at a type error: it skips that field, decodes the rest, and returns the error at the end. `fleetChunkAdmissible` reads that error as "unparsable, the sweep skips it anyway" and admits the chunk without checking the limits.
- **Evidence:**
  - `fleetmetrics.go:326-327`: `samples` not an array → `continue`, now inside the nested object.
  - `fleetmetrics.go:371-372`: `units` not an object → `continue`, now inside the array.
  - `fleetmetrics.go:316-318`: the next non-string token ends the walk with nil.
  - `fleetmetrics.go:290-291`: an Unmarshal error admits the chunk.
  - `metricsview.go:721-724`: the sweep decodes the same body again.
- **Verified** with a scratch test through `go test -overlay` (nothing written to the tree), both bodies 4 MiB:
  - `{"samples":{"x":1},"samples":[{},{},… 1.4M]}` → admissible returns nil; Unmarshal builds 1,398,068 samples and allocates 731 MB.
  - `{"samples":[{"at":"…","units":["a",1]},{},{},… 1.4M]}` → admissible returns nil; 1,398,035 samples built.
  - The plain `{"samples":[{}, …]}` is refused, as intended.
- **Failure scenario:** a registered fleet box writes such chunks to its 48 hour keys. One operator `carlos status --instances` decodes each chunk twice, 12 at a time per box, 4 boxes per fleet, 4 fleets at once. I estimate 130–250 MB live per decode, so roughly 3 GB for one box and over 10 GB for four; that can OOM the shared console. The box is not listed in `fleet_boxes_refused`, and the empty result is cached under the chunk's ETag, so nothing reports it. Rewriting the keys repeats the cost on the next sweep.
- **Fix:**
  - Make the walk fail closed: `samples` must be `[` or null and `units` must be `{` or null, otherwise refuse.
  - Every early `return nil` after the opening `{` becomes a refusal.
  - In `fleetChunkAdmissible`, a `json.Unmarshal` error is a refusal, so the sweep never decodes a body the check did not fully decode.
  - Add both bodies above to the guard test.
- **Invariant:** untrusted fleet-box input must not affect availability or cost outside its own fleet (the round 1 and 2 family).

## P2

**P2-1. An admitted box costs about 410–460 MB retained, not the 35 MB the ruling was based on.**

- **Problem:** the limits bound the series in `buildBoxView`, but the parsed samples also stay in the per-fleet chunk cache for as long as the ETags hold, and each `map[string]UnitSample` entry costs about 130 B.
- **Evidence:** `fleetmetrics.go:267-271` (the comment's bound) and `metricsview.go:743-751` (the cache keeps `chunkEntry.samples`). Measured: 48 chunks of 120 × 512 minimal units (525 KB each, admitted) retain 412 MB; 48 chunks filled to 4 MiB retain 460 MB; the view adds 48 MB.
- **Failure scenario:** a fleet with 10 active boxes writing at the limits pins about 4.5 GB in the console. I found no cap on boxes per fleet in `internal/registry`.
- **Fix:** bound the parsed size, not only the counts. Either a per-chunk budget on samples × units (8,192 is still over 100 units a minute and brings a box to about 50 MB), or keep only the compact series for fleet boxes and not the parsed samples. Correct the comment at `:267` either way. The budget is a number for Paul or his delegate.
- **Invariant:** same family as P1-1.

## P3 (follow-up list)

- `statusRequestRates` applies `usageDayReadCap` after `st.Get` has read the whole object (`fleetmetrics.go:594-598`). A fleet box's 32 MiB usage day is held in memory before it is discarded, up to 10 at once. Stream it with a limit as `fleetChunkStore.Get` does.
- The request-rate reads are uncached: two GETs per box, account and app on every call, root rows included. This is bounded by rows with a record, but it is outside the #336 chunk cache.
- `fleetSweepTargets` lists every fleet's boxes from the registry on every call, before the cache is consulted.
- Carried from round 2: the tagged app name is not checked on the console, and the cache mutex wait is not context-aware. With many hung fleets the lock is held for about (fleets ÷ 4) × 15 s.

## Checked and sound

- **Trust boundary:** a fleet row gets an account only when the evidence names the fleet's own account. Overhead goes to the fleet owner, never ops. `--account` matches only that field (`apistatusinstances.go:296-305`, `usageattrib.go:154-169`).
- **No leak:** `LoadMetrics`, the dashboard, alerts and owner pages never read `s.fleetMetrics`. The root path through `sweepBoxIn` and `discoverChunksIn` is unchanged apart from the benign `ErrUnsupported` fallback.
- **Well-formed chunks:** key folding, duplicate keys and nulls cannot admit a chunk past the limits, because the second check is the sweep's own decode.
- **Refusals:** a refused chunk answers with no ETag, so it is re-read and reported on every sweep (`fleetmetrics.go:484`, `metricsview.go:701`).
- **Cache key:** it covers fleet, owner and box labels; a deleted fleet's chunk cache is dropped.
- **`unitWindowStats`:** NaN, Inf, -1 and overflow are handled.
- **Key safety:** fleet and box names pass `keySegment`; `InstanceDayKey` checks every segment.
- **Tests:** the console `TestAPIStatusInstances*` and `TestFleetChunk*` tests pass, as do the root `status --instances` tests and the provision census tests (the last two run with the sandbox off, because the Go build cache is read-only inside it).

## Census

- **`cli.go` `const statusUsage`: APPROVE.** Read `cli.go:3990-4005`. Help text only, no read added; the basis `root-input` still holds.
- **Envelope `.`: APPROVE.** Read every changed function in `status_instances.go`: `statusInstanceList`, `statusInstances`, `printStatusInstances`, `printStatusInstancesReport`, `statusInstancesAnswer`, `statusInstancesCopy`, `textCell`, `rateCell`. They decode the console's HTTP answer and print it. Nothing opens, runs, queries or follows a path that a tenant, app or box agent names, and box-chosen names are quoted before they reach the terminal.
- The 9B8 entry for `handleAPIStatusInstances` matches: reads only, no record write, and `TestPlan9B8RecordWriteCensus` passes.

## Verdict

**NOT READY**: one P1 (P1-1).

It has a single cause: the walk returns "admit" where it should return "refuse", and a type error does not stop `encoding/json` from building the rest. Refusing up front removes it; this is a hole in the ruled option 1, not a reason to change the option. Cutting to option 2 or 3 would not remove it on its own, because the newest chunk would still go through the same decoder. A fourth round needs Paul's go.
