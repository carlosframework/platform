Review: Task 8, round 2 of 3  
Commit: `7b96965f72a157576a6f7354a77e15db4273d1ec`  
Read-only review. No builds, tests, or edits performed.

1. **P1 — An errno does not prove that the dial never connected.**

   **Evidence:** `internal/edge/imagehelper.go:118` treats every error containing `syscall.Errno` as proof of non-connection. Lines 91 and 69 consequently release the slot as proven. `internal/unixdial/unixdial.go:60` passes through `DialContext` errors.

   Verified against the locally installed Go 1.26.12 sources, matching `.amadan/go-toolchain.sh:23`: `src/net/fd_unix.go:50` handles successful `connect`, then calls poller initialization at line 56, which can fail. `src/internal/poll/fd_poll_runtime.go:42` returns that failure as an errno; `src/runtime/netpoll_epoll.go:68` obtains it from `EPOLL_CTL_ADD`. `src/net/sock_posix.go:70` closes the socket on this error.

   **Failure scenario:** The Unix connection succeeds and activates a worker, but registering the connected socket with epoll fails, for example with `ENOSPC`. Go closes the socket and returns the errno. `neverConnected` reports true, freeing admission while the worker may still be starting or terminating. The round-one P1 remains open.

   **Concrete fix:** Make proof of non-connection explicit at the dial boundary. Accept only demonstrably pre-connect failures; treat poller initialization and other uncertain errors as unproven. Add a witness for an errno returned after successful connection, asserting one `release(false)`.

   **Fault family:** Admission slots require affirmative worker-exit proof.

2. **P2 — The shared exit deadline is not checked against elapsed time.**

   **Evidence:** `internal/edge/imagehelper.go:242` establishes the exit deadline, but the post-EOF check at line 265 compares only the context deadline. `awaitExit` at lines 148–154 accepts EOF or reset without checking when it was observed.

   **Failure scenario:** The worker’s exit grace expires before the 10-second job deadline. A delayed deadline callback or a read resumed after its deadline check allows terminal EOF to return late. `requireImageEnd` accepts the reply because the context remains valid. Depending on the subsequent read, settlement either reports late exit as proven or reports unproven while still returning a successful reply. Neither satisfies the Built paragraph’s requirement that a worker lingering beyond the grace fails the job and reports unproven.

   **Concrete fix:** Enforce the absolute exit deadline at the terminal observation in both paths. Preserve proof observed within the deadline; reject late completion and report it unproven. Add a controlled late-EOF witness that does not depend on scheduler timing.

   **Fault family:** Cancellation and exit deadlines must remain authoritative.

Round-one findings 3–6 are closed by inspection. Finding 1 remains open; finding 2 is partially closed: cancellation checks and one shared grace are present, but elapsed-time enforcement remains incomplete. No P3 findings.

These two fault families have findings in consecutive rounds. Stopping rule 2 applies: stop further fixes pending Paul’s choice between refusing uncertain cases up front with an operator report, cutting the affected feature, or enforcing each invariant in one place with guard tests. I recommend the third option.

**NOT READY**