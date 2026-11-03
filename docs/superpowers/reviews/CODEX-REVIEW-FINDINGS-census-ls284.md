# Census ls284, round 1 findings (gpt-6-astra, high, read-only)

Proposal 67042203, brief e75eaa5a. Verbatim reviewer output.

| Unit or envelope | Verdict | Lines read |
|---|---|---|
| `carlos-litestream.service:external` | approve | [carlos-litestream.service](internal/host/units/carlos-litestream.service:15), 15–50 |
| `ops.go:runLitestream` | approve | [ops.go](internal/ops/ops.go:93), 93–201 |
| `restartwatch.go:loadRestartWatch` | **reject** | [restartwatch.go](internal/host/restartwatch.go:147), 147–212 |
| `restartwatch.go:platformUnitRestarts` | approve | `internal/host/restartwatch.go`, 215–269 |
| `litestream_memory.go:configDBCount` | approve | [litestream_memory.go](internal/ops/litestream_memory.go:149), 149–155; `internal/ops/litestream.go`, 165–175, 596–607 |
| `litestream_memory.go:writeMemoryDropIn` | approve | `internal/ops/litestream_memory.go`, 26–145; `internal/safefile/file_linux.go`, 15–42, 120–198 |
| `ops.go:systemdDaemonReload` | approve | `internal/ops/ops.go`, 203–218 |
| Envelope `internal/alerting` | approve | [ruletext.go](internal/alerting/ruletext.go:28), 28–70 |
| Envelope `internal/host` | **reject** | `restartwatch.go`, 1–269; [metrics_loop.go](internal/host/metrics_loop.go:526), 526–709, 849–957; [alertsink.go](internal/host/alertsink.go:355), 355–511 |
| Envelope `internal/host/units` | approve | `carlos-litestream.service`, 1–50 |
| Envelope `internal/metrics` | approve | [alert.go](internal/metrics/alert.go:14), 14–158, 170–461 |
| Envelope `internal/ops` | approve | `ops.go`, 93–218; `litestream_memory.go`, 1–155; [flock_unix.go](internal/ops/flock_unix.go:1), 1–15; [flock_windows.go](internal/ops/flock_windows.go:1), 1–18 |

**P1 — Root-run agents follow agent-controlled restart-state paths.**

Unit: `loadRestartWatch`; also rejects the `internal/host` envelope through `metricsLoop` and `saveRestartWatch`.

Evidence:

- Bootstrap assigns `/data` to `carlos` at [bootstrap.go:676](internal/host/bootstrap.go:676).
- `metricsLoop` unconditionally loads and saves the watch at [metrics_loop.go:920–924](internal/host/metrics_loop.go:920), including when its effective UID is zero.
- `loadRestartWatch` follows the path with `os.ReadFile` at [restartwatch.go:158](internal/host/restartwatch.go:158). Validation happens afterward.
- `saveRestartWatch` writes through the predictable `restarts.json.tmp` path with `os.WriteFile` at [restartwatch.go:208–209](internal/host/restartwatch.go:208).

Failure scenario: an actor with the box agent’s filesystem permissions plants a symlink at `restarts.json`, or at `restarts.json.tmp`. When an agent runs as root with monitoring enabled, it reads the selected target; the save can also truncate a root-owned target through the temporary-file symlink. The normal service’s `User=carlos` does not exclude root-run agents, which the existing code explicitly accommodates.

Concrete fix: gate restart-history persistence on nonzero effective UID **before any filesystem access**. A root-run agent can retain an in-memory watch. Add a guard test proving root invokes neither loading nor saving. The existing refusal at [enginebeat.go:76–83](internal/host/enginebeat.go:76) establishes the same boundary.

Fault family: **root must not follow paths writable or nameable by the box agent**. Parsing only alert data does not protect the preceding filesystem operation. The proposed frozen `accepted-legacy` disposition for `loadRestartWatch` therefore cannot be approved.

**P2:** None.  
**P3:** None.

The remaining approvals rest on these checks:

- Drop-in selection comes from operator arguments or the fixed `/etc/systemd/system` default; the default applies only with the default `--out`. The marker is derived from that path. No tenant or registry value selects either path.
- `configDBCount` rereads the generated configuration and uses only the entry count for sizing; it does not open the database paths it parses.
- Both systemctl calls have fixed arguments and no shell. The service pattern is passed literally.
- Litestream’s execution, user, sandboxing, configuration path and credentials path remain unchanged.
- Alert text and metrics evaluation add no filesystem reads or command execution. Restart-history contents affect alert state, not command arguments or operational paths.

Reviewed proposal `67042203fb9f30c71fbe0682058c56f35d70eef9` under the brief at `e75eaa5aa81e96f1be4b66ac9815944783e1c76b`, round 1 of 3. No files were edited, no subagents were spawned, and no tests were run. Recording on #280 was blocked by sandbox network restrictions.

**NOT READY**