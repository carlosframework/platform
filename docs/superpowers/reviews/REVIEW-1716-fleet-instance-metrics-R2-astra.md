Round-1 findings:

- **Astra P1 — resolved.** `unitWindowStats` now excludes infinite CPU values; memory aggregation no longer overflows `int64`.
- **Fable P2-1 — resolved.** Same overflow fix; request counts also use non-overflowing aggregation.
- **Fable P2-2 — partly resolved.** Registered-box selection, streaming byte limits, separate fleet deadlines and shorter failure caching are implemented. Decoded telemetry can still exhaust shared console memory; carried forward as P1 below based on the newly identified failure scenario.
- **Fable P2-3 — resolved.** Nonprintable fleet unit names are quoted and unattributed; CLI text cells escape control characters.

**P1 — Checks 3–4: a chunk below the byte cap can exhaust the console’s memory.**

**Problem and evidence:** The fleet limit checks encoded bytes only ([fleetmetrics.go:261](/home/paulca/.cache/platform-1716/internal/console/fleetmetrics.go:261)). The sweep accepts arbitrary sample counts and passes them into `buildBoxView` without structural limits ([metricsview.go:730](/home/paulca/.cache/platform-1716/internal/console/metricsview.go:730), [metricsview.go:759](/home/paulca/.cache/platform-1716/internal/console/metricsview.go:759)). For every unit in the latest sample, it allocates CPU and memory arrays covering **every sample**, then another owner array ([metricsview.go:843](/home/paulca/.cache/platform-1716/internal/console/metricsview.go:843), [metricsview.go:867](/home/paulca/.cache/platform-1716/internal/console/metricsview.go:867), [metricsview.go:878](/home/paulca/.cache/platform-1716/internal/console/metricsview.go:878), [metricsview.go:803](/home/paulca/.cache/platform-1716/internal/console/metricsview.go:803)). These loops do not observe the fleet deadline.

**Failure scenario:** A registered fleet box writes one current-hour chunk containing 999,999 empty samples followed by one dated sample with 10,000 distinct units. That valid JSON occupies **3,108,940 bytes**, below the 4 MiB cap. The resulting CPU and memory arrays require **120 GB**, with another **40 GB** for owner arrays, before other allocations. An operator listing can therefore cause prolonged allocation pressure or terminate the shared console through memory exhaustion. The fleet’s write permission admits this key ([storedoor.go:829](/home/paulca/.cache/platform-1716/internal/edge/storedoor.go:829)). I verified the payload-size and allocation arithmetic without executing the destructive allocation.

**Concrete fix:** Enforce one fleet telemetry admission budget before caching or constructing views: bound samples, units, and the aggregate sample-by-unit expansion across the complete box window. Reject an over-budget box with an operator-visible report. Add a bounded regression test proving rejection occurs before series allocation and unaffected fleets remain readable.

**Fault family:** Untrusted fleet-box input must not affect availability or cost outside its own fleet.

This is the **second consecutive round in that fault family**, triggering stopping rule 2. Stop iterative fixes and choose between refusing over-budget telemetry up front, cutting the fleet sweep, or enforcing the resource invariant centrally with a guard test. I recommend the centralized admission gate.

Census verdicts:

- **APPROVE — `cli.go const statusUsage`.** Read [cli.go:3992](/home/paulca/.cache/platform-1716/cli.go:3992)–4002. Help text only; no added read or weakened authority check.
- **APPROVE — envelope `.`.** Read the changed fields, `statusInstanceList`, `statusInstances`, both table functions and copy literal in [status_instances.go:50](/home/paulca/.cache/platform-1716/status_instances.go:50)–191, plus `textCell` and `rateCell` at [status_instances.go:499](/home/paulca/.cache/platform-1716/status_instances.go:499)–519 and their called sanitization code. The API destination and escaped account parameter remain unchanged. The changes decode and display data; they introduce no new root read, execution or path authority.

Verification limits: reviewed commit `1fb11f78b` against `1693bf61c`. Targeted Go tests could not start because `go.mod` is read-only. Network restrictions prevented reading discussion #1716. No files were edited; no full suites or subagents were run.

**NOT READY**