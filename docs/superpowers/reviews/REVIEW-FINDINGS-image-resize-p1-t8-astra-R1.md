Review: Task 8, round 1 of 3  
Commit: `de6ee7b6f9691ba5af1d5ed9d1ef001390c3bdef`  
Read-only review. No builds, tests, or edits performed.

1. **P1 — A failed dial can release a slot as proven while its worker still runs.**

   **Evidence:** `internal/edge/imagehelper.go:64` calls `release(true)` for every startup error. Its dialer uses `unixdial.Checked` at line 30, which connects at `internal/unixdial/unixdial.go:60`, then closes and returns an error when peer verification fails at lines 64–66.

   **Failure scenario:** A helper socket path is redirected to another bound path. Connecting can activate a worker before peer verification rejects it. The edge closes first and immediately frees the slot without observing worker exit. Task 9 would admit another job while the first worker remains alive.

   **Fix:** Distinguish definite pre-connect failures from connected or uncertain failures. Only definite non-connections may release as proven. Preserve the connection for orderly termination where possible; otherwise release as unproven and drain admission. Keep peer verification intact.

   **Fault family:** Admission slots require affirmative worker-exit proof.

2. **P2 — The terminal read can overwrite cancellation, and exit waiting receives a second grace period.**

   **Evidence:** The cancellation hook sets an expired deadline at `internal/edge/imagehelper.go:131`, but `readImageOutput` replaces the read deadline at line 192. Neither its success return at line 202 nor the exchange’s return at line 181 checks cancellation or elapsed time. After a terminal-read timeout, line 76 calls `awaitImageExit`, which starts another full grace period at line 258.

   **Failure scenario:** Cancellation completes while the final output write is finishing. Line 192 then replaces the expired deadline; a subsequent EOF permits a successful resized result despite cancellation. Separately, a worker that exceeds the first exit window but exits during the second is reported proven, contrary to the Built paragraph’s requirement that lingering beyond the grace reports unproven. A late deadline callback also has no explicit elapsed-time check to catch late success.

   **Fix:** Coordinate deadline updates with cancellation, reject completion after cancellation or expiry, and carry one absolute exit deadline through terminal validation and release accounting.

   **Fault family:** Cancellation and exit deadlines must remain authoritative.

3. **P2 — Panic cleanup does not cover the reservation or startup resources.**

   **Evidence:** `internal/edge/imagehelper.go:173` acquires a fill, but its only abort is the ordinary error branch at line 178. The release defer is installed only after startup, at line 72; the source opened at line 105 has no deferred cleanup while `h.dial` executes at line 109.

   **Failure scenario:** A panic during an output read after reservation leaves the temporary file, reservation and fill slot behind. A panic during dialing leaves the opened source reader and admission slot unsettled. These paths violate the brief’s explicit panic requirement.

   **Fix:** Install ownership guards as resources are acquired, transferring ownership only on successful return. Add panic-injection witnesses during dialing and after reservation, checking release count, source lease, temporary files and reserved bytes.

   **Fault family:** Every acquired resource needs cleanup during unwinding.

4. **P2 — Bodyless replies accept trailing bytes.**

   **Evidence:** `internal/edge/imagehelper.go:161` immediately accepts `passthrough`, `too-large` and `invalid`. Their remaining connection bytes are discarded by `awaitImageExit` at line 261. `internal/imagewire/wire.go:114` checks the declared length, not whether bytes actually follow.

   **Failure scenario:** A worker sends a valid `passthrough` frame with zero length, appends arbitrary bytes, then exits. The job succeeds as passthrough instead of rejecting the protocol violation.

   **Fix:** Validate that bodyless replies are followed immediately by EOF, using the same bounded terminal validation as resized replies. Any trailing byte must produce invalid.

   **Fault family:** A trusted reply must contain exactly its declared payload.

5. **P2 — Exit tests depend on completing startup within 50–100 ms.**

   **Evidence:** `internal/edge/imagehelper_test.go:259`, `:400` and `:416` shorten the entire job deadline. The assertions at lines 261, 403 and 422 require reaching particular reply-reading stages.

   **Failure scenario:** On a loaded two-core CI worker, source opening, dialing or request transmission consumes the short deadline. The tests fail with a startup/write error instead of their expected reply error, despite correct termination behavior.

   **Fix:** For cancellation and exit-accounting tests, synchronize on the worker having read the request before triggering cancellation. Test the actual timeout separately with a controlled seam or a suitably generous startup allowance.

   **Fault family:** Tests must establish execution stages through synchronization.

6. **P2 — The tests do not prove reservation ordering.**

   **Evidence:** `TestHelperResizedIsReadIntoAReservation` checks reserved bytes only after the job returns (`internal/edge/imagehelper_test.go:206`). The over-cap test checks the error, duration and final cleanup at lines 350–357.

   **Failure scenario:** An implementation that buffers the output before reserving would pass the resized test. An implementation that reserves before checking `MaxOutput`, then aborts, would pass the over-cap test. Both violate explicitly required ordering.

   **Fix:** Observe reservation state at the client’s first payload read, and instrument reservation attempts to assert that an over-cap declaration makes none.

   **Fault family:** Tests must witness cap-before-reservation and reservation-before-read ordering.

**NOT READY**