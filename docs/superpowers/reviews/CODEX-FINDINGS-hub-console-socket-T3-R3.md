R2 P1 — **Partly resolved:** the real dial rejects a foreign listener surviving chown, but another socket path bypasses it; cached peer credentials also leave the requested UID-transition case open.
R2 P2-2 — **Resolved:** `readConsoleFleetDropInAt` validates the directory separately and treats symlinks/hard links as replaceable entries.
R2 P2-3 — **Resolved:** an inactive console with an existing directory is refused.
R2 P2-4 — **Resolved:** numeric `User=` values are parsed separately, with zero and nonzero coverage.

1. **P1 — The fallback can reach the fleet socket without checking its peer.**

   **Evidence:** [replicaconsole.go:363](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole.go:363) falls through after readiness fails. The scan accepts a socket route at line 372 and serves its existing proxy at line 395. [edge.go:1261](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/edge.go:1261) constructs that proxy using `unixProxy`, whose dial at [line 3863](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/edge.go:3863) does not call `dialConsoleFleet`.

   **Failure scenario:** A qualifying accountless `console.service` route names `/run/carlos-console/fleet.sock`. Readiness refuses a foreign-owned directory, a nonexclusive record, or a pending reload. The fallback nevertheless connects to that same listener and sends the box’s authorization header without `SO_PEERCRED`.

   **Fix:** Prevent the retained fallback from reaching the reserved fleet socket through an unchecked transport; cover this with a foreign listener and a qualifying socket route. This concerns the reserved socket specifically, not the settled decision to retain the route scan.

   **Fault family:** Live socket ownership must follow the console’s identity; every path to the reserved socket must enforce the same boundary.

2. **P1 — `SO_PEERCRED` does not establish the receiving process’s current UID after a privilege drop.**

   **Evidence:** [replicaconsole_peer_linux.go:26](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole_peer_linux.go:26) retrieves cached peer credentials; [replicaconsole.go:123](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole.go:123) accepts solely on that UID. Linux records these credentials at `listen`, rather than refreshing them when the listener changes UID. [Linux unix(7)](https://man7.org/linux/man-pages/man7/unix.7.html)

   **Failure scenario:** A legacy service listens as root, then drops to an app UID while retaining the listener. The console is configured as root—explicitly supported by [consolefleet.go:238](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/host/consolefleet.go:238). After the directory passes the ownership checks, the dial sees cached UID 0 and sends the token to the now-unprivileged service. A fresh connection does not refresh the listener’s cached identity.

   **Fix:** Refuse identity configurations where the recorded UID cannot distinguish such retained listeners, including this root-console case, unless an additional enforceable identity/lifetime guarantee is supplied. Add a subprocess regression that listens, drops UID, and retains the descriptor. Another `SO_PEERCRED` read alone cannot fix this.

   **Fault family:** The same live-socket identity family. Historical listening credentials are not current receiver credentials.

3. **P1 — The socket tests now fail on non-Linux systems.**

   **Evidence:** [replicaconsole_socket_test.go:1](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole_socket_test.go:1) has no platform constraint. `TestReplicaConsoleSocketSelected` requires HTTP 200 at line 124, while [replicaconsole_peer_other.go:13](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole_peer_other.go:13) always returns an error, causing HTTP 502. The direct-dial test also requires the Linux-specific mismatch message at line 389 and successful same-UID dialing at line 395.

   **Failure scenario:** Running these tests on Darwin fails even though the production stub correctly fails closed.

   **Fix:** Restrict Linux-success assertions to Linux and add non-Linux assertions for refusal without transmitted bytes.

   **Fault family:** Platform-specific security behavior and its test contract must agree.

The request context reaches the dial through `withForwardKey`, `ReverseProxy`, and the transport. Disabling keep-alives prevents reuse between calls. The chown regression exercises the real proxy and dial and would fail if peer validation were removed; it does not cover the fallback or UID-transition cases above.

Static review of the specified commit using `git show`; the checkout is at a later commit. No files edited, subagents spawned, or tests run.

The first two P1s share the existing socket-identity family; the third is independent. Upfront refusal of unchecked reserved-socket fallback and unverifiable identity cases removes the stated security scenarios. Cutting automatic socket selection alone would leave the fallback bypass. This is round 3: further review requires Paul, and the repeated family calls for his cut rather than another autonomous repair round.

**NOT READY**