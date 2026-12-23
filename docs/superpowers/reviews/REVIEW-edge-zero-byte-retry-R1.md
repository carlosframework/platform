## Round 1 findings

Reviewed `origin/main...031af8f86c1b3d5c94e1014a32655a856aef9aba` against Go 1.26.10.

### P1

None found. The new retry path preserves the zero-byte and unread-body requirements.

### P2

**1. The log counts resends that never happened.**

- **Evidence** — `internal/edge/genproxy.go:421–438, 473–491, 720–738`.
- **Failure scenario** — A stale connection takes nothing. The proxy increments `moved`, then the replacement dial fails, the visitor leaves, or the replacement attempt encounters a broken request body. The log still claims the request was sent again. Multiple dead connections can also count one request multiple times.
- **Fix** — Track the move on the request and record its final outcome once. Exclude cancellation and body failures. Add tests covering a failed replacement dial and a broken body after moving.
- **Fault family** — Accurate request outcome accounting.

**2. The Expect test never requires the visitor to receive `100 Continue`.**

- **Evidence** — `internal/edge/gen_deadconn_test.go:163–175, 190–207, 246`. Go's `net/http/server.go:939–953`.
- **Failure scenario** — The test releases the body at the first connection checkout, before the stale connection is discarded. A regression that leaves a real visitor waiting for permission to upload could pass this test.
- **Fix** — Add a raw client that sends only headers, waits for an actual `100 Continue`, then sends the body. Run it against both healthy and stale connections and verify one complete delivery.
- **Fault family** — Preservation of the request-body handshake.

**3. The retry ceiling and the new connection-error refusal path lack direct coverage.**

- **Evidence** — `internal/edge/gen_deadconn_test.go:498–513`, `internal/edge/gen_delivery_test.go:97–135`, `internal/edge/genproxy.go:474–500`.
- **Failure scenario** — The bounded-retry test encounters one reused connection and one fresh connection. Removing `dead < genDeadConns` would leave it passing. The refusal test stops the listener, so the subsequent failure takes the existing dial-error path. Removing `notReached` at line 500 could also leave those tests passing.
- **Fix** — Force successive reused connections to fail unread through the retry ceiling. Separately, exercise a successful fresh dial followed by a zero-byte connection failure during drain, outside stop and retirement. Verify that the peer receives the POST exactly once.
- **Fault family** — Bounded retries and proof of non-delivery across the hub boundary.

### P3

**4. The memory claim needs qualification.**

- **Evidence** — `internal/edge/genproxy.go:410–414, 455–465, 630–638`.
- **Failure scenario** — Each unread failed attempt allocates another `heldBody` and request copy, including when the error will be returned immediately.
- **Fix** — Describe the two small structures as the normal-path cost and document the bounded additional allocations on failure.
- **Fault family** — Accurate resource accounting.

## Delivery and closure checks

- **Write completion** — Go's `net/http/transport.go:2236–2248, 2905–2964` waits for the writer on the applicable error paths. The response-header timeout bypasses that wait, but this transport leaves it disabled, and the timer can start only after a successful write.
- **Body ownership** — `genproxy.go:599–678` serializes the first read against handoff and preserves a held close. Go's `transfer.go:208–248` confirms the asynchronous probe. Ordinary streaming bodies flush headers first (`transfer.go:99–108`, `request.go:736–762`).
- **Generation and refusal** — The retry chooses the generation again. The existing checked dial and hold remain in force. The tunnel refuses only an unwritten stream, and the hub requires a reproducible body after consumption (`internal/tunnelclient/refuse.go:125–146`, `internal/edge/replicaproxy.go:147–157, 269–280, 320–328`).
- **Scheduled delivery** — `internal/host/schedule_wiring.go:403–409, 569–591` and `internal/schedule/runner.go:739–754` establish a bodyless POST using separate pools without a fleet refusal capability. I found no new duplicate-delivery path there.

`git diff --check` and formatting checks passed. The sandbox prevented the targeted race tests and CI lookup. Escalation requests failed, so runtime verification remains outstanding. No files were edited.

## Census verdicts

**APPROVE — `internal/edge/genproxy.go:heldBody.Read`**

Lines 410–414, 599–614 and 630–638 retain the original incoming request body as the sole read source. The mutex prevents a superseded attempt from reading it. The recorded `legacy / accepted-legacy` disposition remains appropriate.

**APPROVE — `internal/edge` envelope**

`genproxy.go:87–112, 197–211, 239–282, 306–343, 421–512, 616–678, 681–815` preserves generation selection, delivery evidence and refusal checks. `internal/unixdial/unixdial.go:53–68, 85–96` retains the control-endpoint and peer-path checks. No new root input or authority was introduced.

Recording these verdicts on amadan discussion #280 was blocked by the failed approval request.

**READY AFTER FIXES**
