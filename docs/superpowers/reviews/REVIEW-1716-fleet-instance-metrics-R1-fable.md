**Verdict: READY AFTER FIXES.** No P1; three P2s, all on what a fleet box (customer hardware) can make the operator door do. Attribution itself holds.

Targeted tests pass at 18e2c597a: `TestAPIStatusInstances*`, `TestLoadMetricsLeavesFleetBoxesOut`, `TestPrintStatusInstances*`, the CLI golden and `TestPlan14RootReadCensus`. `go vet ./internal/console/` is clean. No full suites run.

## P2

**P2-1. One overflowing reading from a fleet box blanks the whole listing** (check 5, `unitWindowStats`)
- **Problem:** readings are held as `float32`, and the stats loop skips only NaN. A CPU value above float32's range becomes `+Inf`, which the JSON encoder refuses.
- **Evidence:** `internal/console/apistatusinstances.go:308` (NaN-only test), `metricsview.go` `unitRawCPU` (the `float32(*u.CPUFrac)` conversion), `authcli.go:615-621` (`writeJSON` sends 200, then logs the encode error and writes no body). I confirmed with a scratch program that `1e39` decodes, converts to `+Inf` and fails `json.Marshal` with "unsupported value: +Inf".
- **Failure scenario:** a fleet box writes `cpu_frac: 1e39` for any unit in its latest sample. Every operator's `carlos status --instances` then fails with "unreadable response", platform rows included, until that sample leaves the 48h window.
- **Fix:** skip non-finite values (`math.IsInf`) alongside NaN, and add a test with a fleet sample at `1e39`. Consider bounding the memory sum too: hostile values can overflow `memSum` into a negative mean.
- **Invariant broken:** fleet-box input must not affect rows or availability outside its own fleet.

**P2-2. The fleet sweep is bounded by time only, and one fleet can starve the rest** (checks 3 and 4)
- **Problem:** box names come from whatever keys exist under the fleet's prefix, not from the registry. Chunk bodies are read and cached whole, and all fleets share one 15s budget in name order.
- **Evidence:**
  - `internal/edge/storedoor.go:716` admits any key under `fleets/<fleet>/`; `storedoor.go:70` caps a PUT at 32 MiB.
  - `metricsview.go` `discoverChunksIn`/`boxNamesOf` take every listed label, and `sweepBoxIn` (`st.Get` at `metricsview.go:718`) has no size cap.
  - `sweepBoxIn` calls `chunks.set` before returning an error, so the chunk cache grows even on a failed pass.
  - `fleetmetrics.go:91` sets one `metricsSweepTimeout` for the sequential loop at `:100-122`; `:128` stamps the cache whatever was unread.
- **Failure scenario:** a fleet writes chunks under many invented box labels. Each operator call reads up to 15s of them into the console's memory, cumulatively. Every fleet later in name order reports "could not read readings for fleet …" on every call. The benign version: after a console restart, several cold fleets exceed 15s and the failure is held for 60s.
- **Fix:**
  - Sweep only labels from `reg.ListFleetBoxes(fleet)` that are active. This also drops detached boxes whose last sample is hours old.
  - Cap the chunk body size for fleet stores.
  - Give each fleet its own timeout, or sweep fleets with bounded concurrency.
  - Do not hold a pass with timed-out fleets for the full TTL.
- **Invariant broken:** per-call cost bounded by registered state, and one tenant's hardware must not degrade another's view.

**P2-3. Unit names from a fleet box reach the operator's terminal unescaped** (check 1, display side)
- **Problem:** a unit name is a JSON map key the box chooses. The door's control-byte check covers store keys (`storedoor.go:582`), not sample bodies.
- **Evidence:** a unit that is not an instance unit is classed as platform, and the CLI prints `r.Unit` as the host cell (`status_instances.go:143`, printed at `:151`). An unattributed row prints the host cut from the unit (`markUnattributed`). The table code in `color.go:210` does no cleaning. Read, not run.
- **Failure scenario:** a unit name containing `\n` and tabs draws a forged row showing any account and app. One containing `ESC[` sequences rewrites the operator's terminal. The JSON stays correct; the table does not.
- **Fix:** in the fleet loop, drop or mark unattributed any unit with bytes below 0x20, 0x7f or invalid UTF-8, and clean every cell in the CLI as a second layer.
- **Invariant broken:** a fleet box cannot make a row appear under an account that does not own the fleet.

## P3 (follow-up list)

- **Uncached request rates:** `statusRequestRates` does two GETs per (box, account, app) on every call. It is bounded by awake rows but not by the 60s cache. The body is read whole before the `usageDayReadCap` test (`fleetmetrics.go:222-226`).
- **Fleet with no valid account:** `fleetStatusRow` gives overhead rows `Platform` with an empty account. Unattributed would be clearer.
- **No early stop:** `sweepFleet` lacks `sweepAll`'s stop-on-first-failure, so a failing fleet still finishes every other box's reads.
- **Mean is over awake samples:** the 48h mean covers only samples where the unit was present with the same tag, not 48 wall-clock hours. The code comment says so; the table note does not. Copy is fixed, so no action unless Luna wants it.

## Checked and sound

- **Attribution (check 1):** `fleetStatusRow` gives an account only when the evidence names the fleet's own account. The ops account appears only if ops owns the fleet. `--account` is an exact compare on that field.
- **Request-rate keys (check 5):** rates are read only for attributed rows, under the row's own fleet prefix. `usage.InstanceDayKey` rejects unsafe segments, and `DecodeInstanceDay` checks the body against its key.
- **No leak (check 2):** `LoadMetrics`, the dashboard, alerts, owner pages and economics read nothing new. The fleet cache and per-fleet chunk caches are separate objects.
- **Root refactor (check 2):** `sweepBoxIn`, `discoverChunksIn` and `discoverBoxesIn` are the old bodies with the store and cache passed in. The `ErrUnsupported` branch only turns a former hard error into the pre-#336 full read.
- **Cache (check 3):** owner change or fleet add/delete changes the key. Deleted fleets' chunk caches are pruned. The mutex is released by defer. The sweep is detached from the request and bounded at 15s.

## Census

- **`cli.go` `const statusUsage`: APPROVE.** Read the changed paragraph (`cli.go:3992-4002`). It is help text only, no read added, consistent with accepted-legacy / root-input.
- **Envelope `.`: APPROVE.** Read every changed function in `status_instances.go`: `statusInstanceList`, `statusInstances`, `printStatusInstances`, `printStatusInstancesWith`, `rateCell` and the `statusInstancesCopy` literal. They decode two more fields of the console's JSON and print more cells. Nothing new is opened, run, queried or followed. P2-3 is terminal output, not a root read, so it does not change this verdict.
- I have not recorded these on #280. Tip is 18e2c597a.
