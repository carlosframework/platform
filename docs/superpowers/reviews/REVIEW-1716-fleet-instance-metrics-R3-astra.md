- **Round 2 Astra P1 — resolved.** Admitted chunks now bound `buildBoxView` to 5,760 samples and 512 latest-sample units per box.
- **Round 2 Fable P1-1 — resolved.** Structural limits prevent the reported allocation explosion; invented apps no longer trigger usage-day GETs.
- **Carried Fable P2-2 — partly resolved.** Two resource-budget gaps remain below. Round 2 introduced no separate P2.

**P1: none.**

**P2-1 — Check 4: listing work still depends on arbitrary fleet objects.**

At [fleetmetrics.go:222](/home/paulca/.cache/platform-1716/internal/console/fleetmetrics.go:222), the sweep lists the entire registered box’s `raw/` prefix and retains every returned key. [store.go:1466](/home/paulca/.cache/platform-1716/internal/release/store.go:1466) paginates through every matching object without a page or entry cap. Fleet credentials can write arbitrary keys beneath that prefix ([storedoor.go:829](/home/paulca/.cache/platform-1716/internal/edge/storedoor.go:829)).

**Failure scenario:** a box uploads many irrelevant objects under its registered label’s `raw/` directory. Each expired-cache sweep pays to enumerate them before reading the 48 relevant chunks. The deadline bounds elapsed network time, but there is no explicit request-count or retained-entry budget. The strict chunk decoder never sees these objects.

**Fix:** bound listing pages and entries before accumulating them, and report refusal when that budget is exceeded. Preserve ETag reuse for admitted listings. Add a test showing excess irrelevant keys cannot increase enumeration beyond the budget.

**Fault family:** untrusted fleet-box input must not affect availability or cost outside its own fleet.

**P2-2 — Checks 3–4: usage-day size refusal happens after buffering.**

[ fleetmetrics.go:594 ](/home/paulca/.cache/platform-1716/internal/console/fleetmetrics.go:594) calls `st.Get`; the `usageDayReadCap` check follows at line 598. Consequently, the 8 MiB limit does not bound bytes fetched or allocated.

**Failure scenario:** a fleet box supplies a valid row for a recorded app, then uploads a 32 MiB usage object—the store door’s permitted body size ([storedoor.go:70](/home/paulca/.cache/platform-1716/internal/edge/storedoor.go:70)). Every operator call downloads and buffers the whole object before discarding it. Ten reads may run concurrently, and these reads are not covered by the fleet sweep cache.

**Fix:** stream usage objects through a reader limited to `usageDayReadCap+1`, close the stream, and reject oversized bodies before decoding. Require streaming support so a wrapper cannot silently fall back to full buffering. Test bytes consumed from an oversized stream.

**Fault family:** untrusted fleet-box input must not affect availability or cost outside its own fleet.

**P3: no new findings.** The previous app-name and mutex-wait follow-ups remain.

The strict decoder’s final typed decode checks the actual sample and unit counts, covering duplicate-key merging and case-folded fields. Nulls cannot produce an oversized admitted view. Refused chunks return an empty ETag, preventing chunk-cache reuse; cached sweep responses retain their refusal reports. Fleet attribution remains restricted to the fleet owner, and fleet data does not enter the root metrics cache or other readers.

**Census verdicts:**

- **APPROVE — `cli.go const statusUsage`.** Read the changed paragraph at [cli.go:3992](/home/paulca/.cache/platform-1716/cli.go:3992). Help text only; no added read or weakened authority check.
- **APPROVE — envelope `.`.** Read all changed functions and fields in [status_instances.go:50](/home/paulca/.cache/platform-1716/status_instances.go:50), including response decoding, command dispatch, both table functions, refusal reporting, and `textCell`/`rateCell` at [status_instances.go:519](/home/paulca/.cache/platform-1716/status_instances.go:519), together with their called sanitization and API helpers. The changes introduce no new root path, execution, or authority. The console findings do not alter this verdict.

Reviewed `b569592aa` against `1693bf61c`. Targeted tests could not start: the read-only sandbox denied Go’s work-directory creation. No files were edited, and no full suites or subagents were run.

**READY AFTER FIXES**