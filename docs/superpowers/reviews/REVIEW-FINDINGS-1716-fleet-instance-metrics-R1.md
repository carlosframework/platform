# #1716 fleet instance metrics: round 1 findings and what was done

Round 1 of 3, at 18e2c597a. Reviews: `REVIEW-1716-fleet-instance-metrics-R1-astra.md`
(NOT READY: one P1) and `REVIEW-1716-fleet-instance-metrics-R1-fable.md`
(READY AFTER FIXES: three P2s). Both approved the census (statusUsage and
envelope `.`).

Fault family for all three: untrusted fleet-box input (customer hardware
writes anything under `fleets/<fleet>/`) must not affect rows,
availability or cost outside its own fleet. This is the first round in
that family.

| finding | fix | test |
|---|---|---|
| Astra P1 = Fable P2-1: a CPU reading past float32's range is +Inf in the compact series and fails the whole JSON answer; memory and request sums can wrap int64 | `unitWindowStats` skips non-finite CPU and sums memory in float64 with a clamp; `statusRequestRates` sums in float64 and ignores negative counts | `TestAPIStatusInstancesSurvivesHostileFleetReadings` |
| Fable P2-2: sweep bounded by time only; box labels came from whatever keys exist; uncapped chunk bodies; one 15 s budget for every fleet in sequence; failures held for 60 s | Only the registry's ACTIVE boxes are listed and read, each under its own `raw/` prefix (`fleetSweepTargets`, `sweepFleet`); chunk reads capped at 4 MiB through `cappedChunkStore` (over the cap reads as an empty chunk); fleets swept 4 at a time, each with its own `metricsSweepTimeout`; a pass with an unread fleet is held for `boxReportFailTTL` (10 s) | `TestAPIStatusInstancesSweepsOnlyRegisteredFleetBoxes`, `TestAPIStatusInstancesOversizeFleetChunk` |
| Fable P2-3: unit names from a fleet box reach the terminal unescaped | Console: a fleet unit name that is not printable UTF-8 (or over 512 bytes) is listed unattributed, quoted in ASCII (`printableName`). CLI: every text cell that is not printable prints quoted (`textCell`) | `TestAPIStatusInstancesFleetUnitNameNotPrintable` (fails with the guard removed), `TestPrintStatusInstancesQuotesControlBytes` |
| Fable P3: overhead on a fleet with no account was Platform with an empty account | Now unattributed | covered by `fleetStatusRow` |

Also fixed: the record-write census (9B8) digest for
`Server.handleAPIStatusInstances` (`fleet_instance_metrics_1716_census_test.go`),
which CI flagged at 18e2c597a.

## P3 follow-ups (no round)

- `statusRequestRates` reads two usage days per (box, account, app) on every
  call, outside the 60 s cache. Bounded by awake attributed rows.
- `sweepFleet` has no early stop when one box fails.
- The 48h mean covers samples where the unit was present with the same tag,
  not 48 wall-clock hours; the code says so, the table note does not.
- A box can still write many raw keys under its OWN registered label; the
  per-box listing pages through them within its fleet's deadline.
