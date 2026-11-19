Reviewed round 1 at `12671563b6c449b04149bc5c06a111a2b0254013`, against merge base `03ff5d17`.

1. **P1 — Sections 3–4: the CLI defeats the old-edge B-step refusal.**  
   [`counters()`](internal/host/edgetrust.go:193) converts absent `idle` to zero. [`trustStatusLine()`](internal/host/edgetrust.go:573) then serializes it through the unconditional [`json:"idle"` field](internal/host/edgetrust.go:114). After binary adoption, while the older edge still runs, the CLI therefore advertises `idle: 0`. The [B-step check](scripts/ppv2-step.py:767) accepts that target for both apply and reverify, although idle connections still increment `timeout`.

   **Fix:** preserve absence through CLI serialization, while continuing to accept older answers. Test an older socket response through the command’s actual JSON output and then the B-step check. The current tests exercise those halves separately and miss this conversion.  
   **Fault family:** capability evidence must describe the running edge, not the querying binary.

2. **P2 — Sections 1 and 6: the 5 ms probe can misclassify queued header bytes as idle.**  
   [`sentAnything()`](internal/proxyproto/conn.go:361) installs another short deadline, then reads. If the goroutine is descheduled past that deadline, Go can return a timeout before inspecting the socket—even with header bytes queued. The local runtime checks the deadline [before its socket read](/home/paulca/.local/go-dist/src/internal/poll/fd_unix.go:154). `sentAnything()` discards that error and returns false, causing [`parse()`](internal/proxyproto/conn.go:257) to count `idle`.

   This recreates the late-parse problem the helper intends to solve and makes `TestTrustedHeaderDeadlineFromAccept` vulnerable under load.  
   **Fix:** use a deadline-independent, nonblocking check for queued bytes, with conservative handling of errors. Add a deterministic test that pauses beyond the probe deadline with bytes already queued; increasing 5 ms only reduces the likelihood.  
   **Fault family:** absence of bytes must be established independently of scheduling delay.

3. **P2 — Section 3: mixed idle presence passes Go validation.**  
   [`statusShape()`](internal/host/edgetrust.go:243) sums counters after missing values become zero. For example, total `idle: 5`, listener 443 `idle: 5`, and listener 80 with no `idle` passes. The CLI supplies the missing zero, hiding the inconsistency from Python’s stricter parser.

   **Fix:** require `idle` everywhere or nowhere before conversion; retain acceptance of wholly older answers. Add mixed-presence cases, including zero-valued counters.  
   **Fault family:** counter presence and snapshot completeness.

No P3 findings.

Both timeout branches close the socket before the deferred deadline restoration. `Close` and `CloseTrusted` remain independent of the parse lock. Untrusted connections cannot enter the idle branch. The marker and no-client refusal paths, `STILL`, and the S3 metric remain unchanged. Restart detection includes idle decreases. The documentation’s old-edge refusal claim is not fulfilled because of finding 1.

The three new Python test bodies passed through `unittest.FunctionTestCase`, bypassing their unused temporary-directory setup. Two failed against the base implementation; the idle-movement case preserves existing behavior. Standard Python execution and targeted Go tests were blocked by the read-only filesystem before test execution. No files changed.

Census verdicts concern root authority; these approvals do not clear the functional findings above:

| Unit or envelope | Verdict and evidence |
|---|---|
| `Conn.parse` | **Approve.** [Lines 243–313](internal/proxyproto/conn.go:243): classification changes; trust, marker and barrier checks remain. |
| `Conn.sentAnything` | **Approve.** [Lines 354–378](internal/proxyproto/conn.go:354): reads one byte from the existing edge socket, then closes; no new root path or execution authority. `accepted-legacy` remains appropriate. |
| `internal/edge` | **Approve.** [Sum](internal/edge/proxyingress.go:332) and [journal](internal/edge/proxyingress.go:407) only propagate the counter. |
| `internal/host` | **Approve.** [Conversion and validation](internal/host/edgetrust.go:193), [root command handling](internal/host/edgetrust.go:534), and [serialization](internal/host/edgetrust.go:573) grant no root authority based on idle. Findings 1 and 3 remain required fixes. |
| `internal/proxyproto` | **Approve.** [Parse and close paths](internal/proxyproto/conn.go:243) and [atomic snapshot](internal/proxyproto/counters.go:69) add no root-controlled resource access. Finding 2 remains required. |

**NOT READY**