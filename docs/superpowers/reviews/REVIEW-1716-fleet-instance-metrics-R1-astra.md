1. **P1 — Check 5: a fleet CPU reading can break the entire instances response.**  
   **Evidence:** [metricsview.go:872](/home/paulca/.cache/platform-1716/internal/console/metricsview.go:872) converts the decoded `float64` CPU reading to `float32`. [apistatusinstances.go:308](/home/paulca/.cache/platform-1716/internal/console/apistatusinstances.go:308) rejects NaN but accepts infinity, returning it in the new mean/peak fields. [authcli.go:619](/home/paulca/.cache/platform-1716/internal/console/authcli.go:619) commits HTTP 200 before JSON encoding fails.

   **Failure scenario:** customer hardware publishes a valid JSON reading of `1e100` under its fleet prefix. This fits `float64` but becomes infinity in the compact series. The unfiltered operator request then returns an empty, unencodable response instead of any fleet or platform rows. No cross-account tag is needed.

   **Fix:** exclude non-finite values from summary calculations, including infinities introduced by conversion. Add a handler regression test with this fleet reading that verifies a decodable response containing the unaffected rows.

   **Fault family:** untrusted fleet telemetry must not disable the shared operator listing.

Census verdicts:

- **APPROVE — `cli.go const statusUsage`.** Read [cli.go:3992](/home/paulca/.cache/platform-1716/cli.go:3992)–4002. Help-text changes only; no additional read or weakened authority check.
- **APPROVE — envelope `.`.** Read the changed wire fields and functions in [status_instances.go:50](/home/paulca/.cache/platform-1716/status_instances.go:50)–191 and [status_instances.go:500](/home/paulca/.cache/platform-1716/status_instances.go:500)–508, including `statusInstanceList`, `statusInstances`, both table functions, and `rateCell`, plus the changed CLI test. The API destination and escaped account parameter remain unchanged; added response fields affect decoding and display only. No new root file, command, or query authority is introduced.

Verification limits: targeted Go tests could not start because the filesystem is read-only. Network restrictions prevented reading discussion #1716. Findings are based on the verified local diff at `18e2c597a` against `1693bf61c`; no files were edited.

**NOT READY**