# Census ls284, round 2 findings (gpt-6-astra, high, read-only)

Proposal 7120ca15, brief 86f6278c. Verbatim reviewer output.

Round 1’s P1: **resolved** — root-run agents now bypass restart-history path construction, loading and saving.

| Unit or envelope | Verdict | Lines read |
|---|---|---|
| `carlos-litestream.service:external` | approve — unchanged, approved in round 1 | `internal/host/units/carlos-litestream.service:15–50` |
| `ops.go:runLitestream` | approve — unchanged, approved in round 1 | `internal/ops/ops.go:93–201` |
| `restartwatch.go:loadRestartWatch` | approve | `internal/host/restartwatch.go:145–249`; `internal/host/metrics_loop.go:899–951`; `internal/host/restartwatch_test.go:281–321` |
| `restartwatch.go:platformUnitRestarts` | approve — unchanged, approved in round 1 | `internal/host/restartwatch.go:252–306` |
| `litestream_memory.go:configDBCount` | approve — unchanged, approved in round 1 | `internal/ops/litestream_memory.go:149–155`; `internal/ops/litestream.go:165–175,596–607` |
| `litestream_memory.go:writeMemoryDropIn` | approve — unchanged, approved in round 1 | `internal/ops/litestream_memory.go:26–145`; `internal/safefile/file_linux.go:15–42,120–198` |
| `ops.go:systemdDaemonReload` | approve — unchanged, approved in round 1 | `internal/ops/ops.go:203–218` |
| Envelope `internal/alerting` | approve — unchanged, approved in round 1 | `internal/alerting/ruletext.go:59–70` |
| Envelope `internal/host` | approve | `restartwatch.go:1–306`; `metrics_loop.go:526–645,689–710,849–961`; `alertsink.go:355–490`; `restartwatch_test.go:281–321` |
| Envelope `internal/host/units` | approve — unchanged, approved in round 1 | `internal/host/units/carlos-litestream.service:1–50` |
| Envelope `internal/metrics` | approve — unchanged, approved in round 1 | `internal/metrics/alert.go:14–75,110–158,227–253,421–461` |
| Envelope `internal/ops` | approve — unchanged, approved in round 1 | `ops.go:93–218`; `litestream_memory.go:1–155`; `flock_unix.go:1–15`; `flock_windows.go:1–18` |

**P1:** None.  
**P2:** None.  
**P3:** None.

The prior failure’s trust boundary is now enforced before filesystem access. At `restartwatch.go:163–183`, effective UID zero produces an empty `restartWatchFile`; its methods return without calling either persistence function. The production caller supplies `os.Geteuid()` at `metrics_loop.go:899,921`. Both the startup load and subsequent saves use that guarded object. No other production caller bypasses it.

The guard test at `restartwatch_test.go:284–321` checks that root never requests the path, gets an empty watch, and leaves a planted symlink’s target unchanged when saving. It also checks that non-root persistence round-trips. I inspected this test; I did not execute it.

All five new `legacy`, `accepted-legacy`, frozen dispositions are approved. The revised `loadRestartWatch` basis correctly states the non-root restriction. The other four retain their round-1 approvals: operator-selected configuration and drop-in paths, count-only configuration parsing, and fixed systemctl arguments without a shell. Service execution, user, sandboxing and input paths remain unchanged. Alert formatting and evaluation introduce no filesystem reads or command execution.

Reviewed proposal `7120ca1555ad7e1f4ae1ff48bc6cf4b2ab49a36e` under brief commit `86f6278c503572fc9f86de53ce83f98aa354a67c`, round 2 of 3. The requested diff used local `origin/main` at `56940c872a21ed9814b79b1a0f9ec84966cfd20a`. Remote verification and recording on #280 remain blocked by DNS failure for amadan.net. No files were edited, no subagents were spawned, and no tests were run. This round has no P1, so review stops here.

**READY**