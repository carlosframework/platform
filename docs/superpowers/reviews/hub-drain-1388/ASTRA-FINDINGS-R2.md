R1-1 (P1) — **Resolved.** Both generation failure paths require `appDelivery` evidence before allowing replay or advising a retry.
R1-2 (P1) — **Resolved by removal.** This branch introduces no new instance-start path. The separate #1981 guarantee remains outside this diff.
R1-3 (P1) — **Resolved.** The shutdown tests synchronize on the first failed dial without adding a sleep.
R1-4 (P2) — **Resolved by removal.** The new rollout refusal is gone.
R1-5 (P2) — **Resolved.** `holdsDone` closes after the shutdown hooks and tenant admission.
R1-6 (P2) — **Partly resolved.** A blocked attempt is interrupted, but an existing hold can start another uninterruptible attempt across shutdown.
R1-7 (P2) — **Resolved in code.** Both shutdown answers use `answerWithoutBody`. The incomplete-POST regression test remains missing.
R1-8 (P2) — **Resolved by removal.** The new scheduled-wake refusal is gone.

Reviewed `4c0dcc2ef22e6dab8743f03a1d05e7ae86880ad6..c2d784956ccf5d58dd85848f463b2a0531f8f195`.

## P1

None.

## P2

### 1. §§1, 3 — A retry can escape shutdown cancellation

**Fault family — Bounded shutdown latency. R1-6 carried forward.**

`internal/edge/localhold.go:183–197` checks shutdown before waiting. If the timer wins the select, the loop proceeds directly to another attempt at lines 157–160. `attemptUntilStop` deliberately installs no cancellation watcher when the signal is already closed (`localhold.go:122–134`).

`internal/edge/genproxy.go:135–152,89–92` has the same sequence.

**Failure scenario.** A request has already entered its hold following a refused dial. Its retry timer fires, then shutdown closes `holdsDone` before the next attempt installs its watcher. The retry sees a closed signal and runs with the remaining hold deadline. A stalled loopback connect can therefore consume the entire ten-second drain budget (`edge.go:6191–6197`). The TCP dialer's own timeout is 30 seconds (`upstreamdial.go:29–37`).

The new blocking-dial test at `shutdownhold_test.go:165–188` closes the signal during the first attempt. It cannot catch this transition.

**Fix.** Distinguish the initial attempt from retries when installing the watcher. Permit a fresh request's initial attempt after shutdown, as intended. For a retry, an already-closed signal should return `shutdownHoldError` with the previous failure immediately. An open signal should arm cancellation as today. Add a deterministic test covering shutdown between the retry timer and the next dial.

This is the second round in the same fault family. Under stopping rule 2, I recommend enforcing that invariant in one shared attempt helper with a guard test. The alternatives are refusing previously held requests at the retry boundary or cutting retries once shutdown begins.

### 2. §§1, 4 — The replay regression test can miss the new error path

**Fault family — Proof of non-delivery before replay.**

`internal/edge/restart_delivery_test.go:125–145,175–183` establishes partial delivery, observes a redial, and triggers shutdown. Its fixture closes the tunnel drain in the shutdown hook (`replica_drain_e2e_test.go:138–156`), before `holdsDone` closes (`shutdown.go:32–45`).

Consequently, `genproxy.go:132–146` can return the ordinary dial error through `holdEnded` or the tunnel drain case. The test can obtain its expected 502 without exercising the new shutdown-error branch at `edge.go:1006–1021`.

**Failure scenario.** A future change accidentally treats a generation dial failure as proof of non-delivery despite an earlier successful write. The existing drain test can keep passing through the ordinary error path.

**Fix.** Add a deterministic partial-delivery case that forces the redial to terminate through `errShutdownHold`. Assert that the resulting error carries no `appNotReachedError`, the response is 502 without retry advice, and no peer receives the request. Retain the existing tunnel-drain case.

### 3. §4 — Incomplete shutdown POSTs lack a regression test

**Fault family — Bounded cleanup of unread request bodies.**

`internal/edge/shutdownhold_test.go:29–48` sends a complete three-byte POST. Both the ordinary and generation tests use that helper at lines 121 and 141.

These requests do not exercise the stalled upload that motivated R1-7. The existing raw-client witness at `internal/edge/fleetwarm_test.go:526–574` covers warm-up expiry through a different handler.

**Failure scenario.** Removing `answerWithoutBody` from either shutdown answer would leave these new tests passing while reintroducing the incomplete-upload drain problem.

**Fix.** Adapt the raw POST witness to send headers with a declared body and no body bytes. Synchronize on `holdWaiting`, begin shutdown, and check prompt response delivery, connection closure and handler completion within the existing linger bound. Cover both the generation 503 and ordinary 502.

## P3

### 4. §4 — Pin the warm-up capacity independently

**Fault family — Regression coverage of operating limits.**

The spec now records 256 at `docs/superpowers/specs/2026-11-25-hub-ha-design.md:118`. `internal/edge/fleetwarm_test.go:192–205` still derives its expected capacity from the production constant.

A change back to 64 would leave the test passing. Keep the independent 256-admitted, 257th-refused witness on the existing R1-9 follow-up list.

## Other checks

- **Delivery proof.** I found no path through the changed generation code that grants replay authority after app writes. `genproxy.go:298–327,387–396,404–413,430–445` retains the delivery evidence across attempts and applies it to both shutdown exits. Ordinary pooled transports retain the conservative 502.
- **Shutdown ordering.** The atomic pointer and `handoffMu` protect lazy creation and closure correctly (`shutdown.go:39–65`). A request obtaining the channel after shutdown receives a closed channel.
- **Attempt lifetime.** Each completed attempt cancels its context. The watcher can exit through either signal, successful connections retain their existing handling, and unrelated peer or control-endpoint errors remain distinct (`localhold.go:122–141,158–177`, `genproxy.go:89–127`).
- **Warm-up capacity.** The per-host limit is 256 and the aggregate limit remains 1,024 (`fleetwarm.go:33–34,165–174`).

## Verification limits

`git diff --check` and `gofmt -l` on the changed Go files were clean. The read-only sandbox prevented the targeted Go tests, and network restrictions prevented reading discussions #1388, #1718 and #1981. Both escalation requests failed. I used the supplied incident evidence, checked-in design and local Go 1.26.10 sources. I could not independently verify the separate #1981 change or post the census ruling to #280.

## Census verdicts

Ruling `census-ruling-hub-drain-1388`, tip `c2d784956ccf5d58dd85848f463b2a0531f8f195`.

| Unit or envelope | Verdict | Evidence and basis |
|---|---|---|
| `internal/edge/edge.go` — `Edge.ServeHTTP` | **APPROVE** | Lines 2492–2496. Retains `legacy`, `accepted-legacy`. Adds process-owned shutdown state to the request context. All 42 existing read sites remain unchanged after accounting for the insertion. |
| `internal/edge` envelope | **APPROVE** | `edge.go:413–420,1000–1024,2492–2496`, `shutdown.go:32–65`, `localhold.go:73–141,155–198`, `genproxy.go:86–152,404–413,460–482`, `fleetwarm.go:25–35`. The changes affect in-memory synchronization, dial cancellation, error classification and request capacity. No new root input, filesystem operation, execution authority or weakened privileged check. |

I independently recomputed the changed unit digest, legacy fingerprint, 148-file edge envelope and both sides of the census seal transition. They match the proposal and chain.

**READY AFTER FIXES**