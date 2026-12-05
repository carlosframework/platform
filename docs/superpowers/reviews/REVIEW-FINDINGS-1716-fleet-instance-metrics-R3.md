# #1716 fleet instance metrics: round 3 findings, fourth round needs Paul

Round 3 of 3, at b569592aa, after Paul's ruling (option 1, refuse up
front). Reviews: `REVIEW-1716-fleet-instance-metrics-R3-astra.md` (READY
AFTER FIXES, two P2s) and `...-R3-fable.md` (NOT READY, one P1). Both
approve the census.

Round 2's P1 (memory through sample and unit counts): resolved for
well-formed chunks (Astra; Fable: partly, see P1 below). Invented app
names no longer cost usage-day reads: resolved.

**P1 (Fable):** the token walk fails open. When `samples` is not an
array or `units` not an object it loses step and returns admit; and an
Unmarshal error is read as admit, though encoding/json skips a mistyped
field and still builds the rest. Verified: 4 MiB bodies
`{"samples":{"x":1},"samples":[{},…]}` and a sample whose `units` is an
array both admit about 1.4 million samples (731 MB a decode). Single
cause, a hole in option 1, not a reason to change it.
Fix: the walk refuses any shape it does not expect (`samples` and
`units` must be their type or null; every early exit after the first
`{` refuses), an Unmarshal error refuses, both bodies in the guard test.

**P2 (Fable):** an admitted box retains about 410–460 MB (parsed samples
stay in the chunk cache), not the 35 MB the ruling assumed. Fix: a
per-chunk budget on samples × units, e.g. 8,192 (still over 100 units a
minute), bringing a box to about 50 MB. The number is Paul's.

**P2 (Astra):** listing a registered box's `raw/` prefix has no page or
entry budget; a box can fill it with irrelevant keys. Fix: list only the
48 window keys' prefix pages, or cap entries and refuse past it.

**P2 (Astra; Fable P3):** usage days are read whole before the 8 MiB
cap. Fix: stream with a limit, as fleet chunks are.

P3 follow-ups: request-rate reads are uncached; the registry's fleet
boxes are listed before the cache is consulted; the tagged app name is
not checked on the console; the cache mutex wait is not context-aware.

Round 4 would check only this diff: the fail-closed walk, the
samples × units budget, the listing budget and the streamed usage read.

## Paul's ruling and what was done (round 4)

Paul (2026-12-05, through carlos-infrastructure-e7): round 4, a budget of
8,192 samples x units per chunk; any unexpected shape or decode error
refuses the chunk; the listing budget and the streamed usage read, each
with a test; merge if clean.

| finding | fix | test (each fails with its fix reverted) |
|---|---|---|
| Fable P1: the walk fails open | Every unexpected shape refuses: the top level and each sample must be objects, `samples` an array or null, `units` an object or null, `at` a string; trailing data refuses; a decode error refuses | `TestFleetChunkStrictDecoderFailsClosed` (both of Fable's bodies, and seven more) |
| Fable P2: retained memory | `fleetChunkMaxUnits = 8192` across a chunk, in the walk and on the decoded chunk; and no parsed chunk is kept between sweeps (no fleet chunk cache at all) | `TestAPIStatusInstancesFleetChunkUnitBudget` |
| Astra P2: listing budget | Nothing under a fleet's prefix is listed: each registered active box's 48 window keys are read by name, so keys beside the chunks cost nothing. ETag reuse is given up for fleet boxes: at most 48 GETs per box per sweep, behind the 60 s cache | `TestAPIStatusInstancesFleetBoxesNotListed` |
| Astra P2: usage day read whole | `readUsageDayCapped` streams (`release.OpenObjectStreaming`) and reads at most `usageDayReadCap` + 1 bytes; a store that cannot stream is not read whole instead | `TestAPIStatusInstancesUsageDayOverCap`, `TestStatusRequestRatesNeedStreaming` |
