# Hub drain #1388 — Round 1 of 3

Reviewed `origin/main..HEAD`, from `4c0dcc2ef22e6dab8743f03a1d05e7ae86880ad6` to `c8be6ed7535633d17def02e39cf4a099c06ecd39`.

**Three P1 findings and five P2 findings.** The most serious is a regression in the protection against replaying requests that have already reached an app.

This is a source review. The sandbox prevented the targeted Go tests and access to discussions #1388 and #1718. Both escalation requests failed. I used the brief’s incident evidence and the checked-in design. `git diff --check` and `gofmt -l` on the changed Go files were clean.

## P1

### 1. §2 — A failed redial can replay an already-delivered POST

**Fault family — Proof of non-delivery before replay.**

`internal/edge/genproxy.go:386–391,432–440` deliberately returns an unmarked dial error when `appDelivery` cannot prove zero writes and an unread body. `refuseUnreachedApp` respects that distinction at `genproxy.go:610–617`.

The new `defaultProxyError` at `internal/edge/edge.go:1000–1005` bypasses it. It finds `errShutdownHold` through the error chain and calls `RefuseBeforeApp` regardless of earlier delivery.

**Failure scenario.** A POST with an idempotency key uses a pooled connection. The app receives request bytes and closes without answering. Go redials, the socket is gone, and shutdown interrupts the redial. The new handler can refuse the stream as unprocessed. The hub then permits another copy to receive the POST (`internal/edge/replicaproxy.go:275–279,317–327`).

The existing `TestRestartDelivery/drain` exercises precisely this sequence and requires a 502 with zero peer attempts (`internal/edge/restart_delivery_test.go:95–99,115–145,175–183`). The new stop signal can win that test’s race.

The ordinary Unix and TCP transports also pool connections without tracking delivery (`edge.go:4235–4245,4264–4286`).

**Fix.** Require positive proof of non-delivery before refusing a tunnel stream or advising a retry. Preserve the existing 502 for uncertain delivery. Give pooled non-generation transports equivalent accounting or keep them out of the replay path. Extend the existing restart-delivery witness to force the shutdown-hold error.

### 2. §3 — An admitted wake can still launch a unit during the drain

**Fault family — Shutdown admission at the final launch boundary.**

The new flag belongs exclusively to `Service` (`internal/activator/group_admission.go:28–35`). `ExecBackend` checks a separate callback at lines 50–54 and installs no admission check when that callback is nil at lines 76–80. That is the hub configuration in question (`internal/host/group_admission.go:58–60,73–84`).

**Failure scenario.** An ordinary wake passes `Service.startGenExe` at `internal/activator/genservice.go:45–49`. Shutdown begins while the backend verifies the artifact, prepares sockets or writes the launch file. The backend’s final `runExecGate` has no shutdown predicate for this wake and calls `startRole` (`internal/activator/backend_exec.go:3094,3122,3155–3167`). The unit start can therefore queue behind the edge’s stop.

The pending-record recheck only checks the maintenance fence (`internal/activator/beforeexec.go:215–220`, `maintenance.go:305–309`). The unit-backed path also calls `systemctl start` after its own preparation without a final shutdown check (`backend_unit.go:157–168`).

**Fix.** Share the shutdown predicate with the final backend launch gates, including ordinary generation starts, unit-backed starts and seeds. Preserve existing admission and ownership checks. Use the existing `launchHook` to close starts during preparation and assert that no launch reaches instance control.

### 3. §8 — The new sleep fails the code-health gate

**Fault family — Deterministic tests and the CI ratchet.**

`internal/edge/shutdownhold_test.go:88` introduces `time.Sleep(300 * time.Millisecond)`. The scanner counts it at `internal/codehealth/scan_test.go:488–490`. There is no allowance for `TestLocalHoldEndsWhenShutdownBegins` in `.amadan/code-health.tsv`. An absent allowance counts as zero (`internal/codehealth/record_test.go:171–175`), and the gate fails on any excess (`internal/codehealth/codehealth_test.go:117–131`).

**Failure scenario.** The mandatory `.amadan/checks/code-health:27` check fails. The sleep also allows the test to pass without establishing that either request entered its hold before shutdown.

**Fix.** Synchronize on the first failed dial for each request through a test seam, then begin shutdown. Leave the ratchet unchanged.

## P2

### 4. §3 — A shutdown refusal can be recorded as a failed deployment

**Fault family — Rollout failure classification.**

The new error wraps `errShuttingDown` and `ErrTenantAdmission` (`internal/activator/group_admission.go:21`). Neither is recognized by `verdictOf` at `internal/activator/swap.go:279–306`.

**Failure scenario.** An overlap passes admission, then shutdown closes starts during preparation. Its final gate refuses through `swapadmit.go:67–72`. While the attempt context remains live, `classifyStep` falls through to `stepFailed` (`swap.go:165–193`), and the spawn-error path returns `SwapFailed` (`swap.go:808–813`). The scheduler can persist a failure against a build that never executed (`internal/rollout/scheduler.go:264–290`).

**Fix.** Classify the shutdown refusal as `gateNoOwnership`. Add an overlap test closing starts between admission and execution and assert abandonment without a failure record.

### 5. §§1–3 — Shutdown becomes observable before its refusal gates close

**Fault family — Ordering of shutdown publication.**

`internal/edge/shutdown.go:26–40` closes `e.stopped` before invoking `shutdownStarted` and closing starts. The host callback closes the tunnel drain only after `ingress.shutdownStarted()` (`internal/host/agent.go:1260–1264`).

**Failure scenario.** A held fleet request wakes immediately, finds the tunnel drain still open and receives a 503 because `RefuseBeforeApp` returns false (`internal/edge/tunnelrefuse.go:36–43`). The hub cannot fail over an HTTP response. A concurrent new wake can also pass the still-open start gate.

**Fix.** Establish the start refusal and tunnel drain before releasing local hold waiters. Preserve the existing handoff exclusion and shutdown-clock ordering. Test with a paused shutdown callback.

### 6. §1 — Shutdown cannot interrupt a blocked dial attempt

**Fault family — Bounded shutdown latency.**

`internal/edge/localhold.go:112–140` and `internal/edge/genproxy.go:90–138` check the stop signal only after an attempt returns. An attempt can retain the original 13-second deadline. Existing blocking-dial witnesses establish this behavior (`localhold_test.go:84–98`, `genproxy_test.go:512–549`).

**Failure scenario.** A loopback connect stalls instead of returning connection refused. SIGTERM arrives during the connect. The drain can still exhaust its ten-second budget.

**Fix.** Make the attempt context interruptible by shutdown, preserving successful connections and unrelated dial errors. Extend the blocking-dial witnesses to trigger shutdown while blocked.

### 7. §5 — An incomplete POST can still hold the drain open

**Fault family — Bounded cleanup of unread request bodies.**

The new path directly calls `AdmissionUnavailableResponse` (`internal/edge/edge.go:1004`). The admission helper writes the response without bounding unread-body cleanup (`internal/edge/group_admission.go:56–64`).

**Failure scenario.** An HTTP/1 client sends headers with a small declared body and then stalls. The upstream never receives a connection. Go may wait for the remaining body during response completion, consuming the drain budget. This is the exact condition already handled by `answerWithoutBody` at `internal/edge/replay.go:187–212`.

**Fix.** Use the existing bounded early-answer mechanism for shutdown refusals with unread bodies. Adapt the raw POST witness at `internal/edge/fleetwarm_test.go:532–568` to the local shutdown path.

### 8. §3 — Scheduled wakes continue to create failed wake events during shutdown

**Fault family — Shutdown refusal must preserve scheduled work without reporting app failure.**

The sweeper checks `a.shuttingDown` (`internal/activator/activator.go:5913–5921`), which is set later by `Service.Shutdown`. During the edge drain, due and always-on entries are still created and dispatched at lines 6374–6421 and 6438–6455.

**Failure scenario.** `doWakeOnce` refuses those entries at lines 2661–2666. The schedule remains due, and ordinary unpinned wakes can emit member-facing failure events through lines 2300–2312 and `swaphold.go:473–479`. Subsequent sweeps repeat the attempt.

**Fix.** Skip creating new due and always-on wakes once starts close. Suppress member-facing wake-failure events for shutdown refusals already in flight. Preserve the outstanding schedule.

## P3

### 9. §§6,8 — Pin the intended warm-up capacity independently

**Fault family — Regression coverage of operating limits.**

`internal/edge/fleetwarm_test.go:192–205` derives its expected capacity from `fleetWarmPerHost`. Reverting the constant to 64 would leave the test passing.

**Fix.** Add a witness that admits 256 requests for one host and rejects the 257th. Update the old 64-request figure in `docs/superpowers/specs/2026-11-25-hub-ha-design.md:118`.

## Remaining checks

- **Recoverable requests.** A successful dial still wins. An already-connected request is unaffected. A socket or generation that becomes available after shutdown interrupts its wait can lose a previous 200 opportunity. The shutdown signal applies to ordinary local services too. The new tests establish recovery only without shutdown.
- **HTTP response.** For an asleep host with no admission callback, the shutdown error reaches the existing closed-admission response before the ordinary tenant-admission branch (`internal/activator/activator.go:7083–7098`). Completed GET and browser POST requests receive the intended body, `Retry-After: 10` and `no-store`.
- **Accounting.** `MarkAnswered` suppresses the edge-error record while the usage observer still records the request and response bytes (`internal/edge/edge.go:3343–3349`). The wrapped dial cause remains classifiable.
- **Exempt routes.** I found no dependency on starting an exempt platform unit to complete the drain. Existing ingress draining already refuses these starts.
- **Warm-up capacity.** Each hold retains its request handler, request state and one timer. Body preparation follows the wait. The aggregate cap remains 1,024, with at most four hosts now able to consume it entirely (`internal/edge/fleetwarm.go:121–174`). The separate sender-side limit of 64 remains independent (`internal/edge/backhaul_hold.go:51–56`). No additional capacity dependency found.

## Census verdicts

Tip `c8be6ed7535633d17def02e39cf4a099c06ecd39`, ruling `census-ruling-hub-drain-1388`.

| Unit or envelope | Verdict | Evidence and basis |
|---|---|---|
| `internal/activator/activator.go` — `type Service` | **APPROVE** | Lines 1295–1306. Retains authority disposition B,C,D,F,J4. The atomic flag is in-memory lifecycle state with no added read. |
| `internal/activator/group_admission.go` — `Service.tenantStartRefusal` | **APPROVE** | Lines 21–44. Retains accepted-legacy disposition. Adds a refusal before the existing exemptions and admission checks. No existing root check is weakened. |
| `internal/edge/edge.go` — `Edge.ServeHTTP` | **APPROVE** | Lines 2476–2485. Retains accepted-legacy disposition. Carries the process-owned shutdown channel in the request context. No new external input or root read. |
| `internal/activator` envelope | **APPROVE** | `activator.go:1304–1306,6579–6581`, `group_admission.go:17–44`. The added operations store and inspect a process-local flag. No new execution authority, filesystem access or tenant-controlled root input. |
| `internal/edge` envelope | **APPROVE** | `edge.go:992–1008,2476–2485`, `localhold.go:71–95,109–146`, `genproxy.go:86–146,399–408,455–475`, `shutdown.go:13–40`, `fleetwarm.go:25–35`. The changes affect request handling, in-memory admission and waiting. No new root read, path, command or privileged input. |

These approvals cover the census trust boundary. The replay and shutdown defects remain merge blockers. The verdicts have not been posted to #280 because amadan access was unavailable.

**NOT READY**