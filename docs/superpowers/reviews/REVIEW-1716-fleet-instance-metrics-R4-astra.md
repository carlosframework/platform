- **R3 Fable P1-1 — resolved.** Unexpected shapes, malformed JSON and typed decode errors now refuse the chunk. Counts accumulate across duplicate fields; the decoded result is checked again.
- **R3 Fable P2-1 — resolved.** Both checks enforce 8,192 total units per chunk, and fleet sweeps retain no parsed chunk cache.
- **R3 Astra P2-1 — resolved.** Fleet sweeps perform no bucket listings; each registered active box has at most 48 chunk reads.
- **R3 Astra P2-2 — resolved.** Usage days stream through a `usageDayReadCap+1` limit; unsupported streaming cannot fall back to `Get`, including through prefix wrappers.

**P1: none.**  
**P2: none.**  
**P3: no new findings.** Earlier follow-ups remain outside this round’s scope.

Verified the admission checks at [fleetmetrics.go:252](/home/paulca/.cache/platform-1716/internal/console/fleetmetrics.go:252), including shape checks, duplicate fields, nulls, timestamps and trailing data. Refused bodies become `null` before the sweep’s decode. The fleet path at [fleetmetrics.go:196](/home/paulca/.cache/platform-1716/internal/console/fleetmetrics.go:196) passes nil ETags, so neither listing nor chunk-cache reuse occurs.

The usage reader at [fleetmetrics.go:627](/home/paulca/.cache/platform-1716/internal/console/fleetmetrics.go:627) limits bytes consumed and closes the stream. [store.go:453](/home/paulca/.cache/platform-1716/internal/release/store.go:453) propagates the streaming requirement through wrappers and rejects whole-read fallback.

**Census verdicts:**

- **APPROVE — `cli.go const statusUsage`.** Read lines 3992–4002 at [cli.go:3992](/home/paulca/.cache/platform-1716/cli.go:3992). Help text only; no added read or weakened authority check.
- **APPROVE — envelope `.`.** Read all changed functions and declarations in `status_instances.go`, including lines 50–209 and 519–535, and their API and sanitization helpers. [Response handling and rendering](/home/paulca/.cache/platform-1716/status_instances.go:65) and [cell formatting](/home/paulca/.cache/platform-1716/status_instances.go:519) introduce no new root path, execution or authority.

Reviewed `b569592aa..15c709aa2`, with base `1693bf61c`. Targeted tests could not start: Go attempted to update `go.mod`, which the read-only sandbox denied. No files were edited; no full suites or subagents were run.

**READY**