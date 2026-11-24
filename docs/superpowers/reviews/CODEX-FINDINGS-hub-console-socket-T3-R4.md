R3 P1-1 — **Partly resolved:** direct paths and aliases to an absolute-bound listener are blocked; a relative-bound listener bypasses the filter.
R3 P1-2 — **Resolved:** root refuses exclusivity for UID 0; the nonzero UID check meets the agreed identity boundary.
R3 P1-3 — **Resolved:** success assertions are Linux-only; non-Linux coverage asserts refusal without transmitted bytes.

Round 2’s P2s remain resolved: invalid drop-in entries are replaceable, inactive consoles with existing directories are refused, and numeric users resolve separately.

**P1 — The fallback still reaches a reserved listener without checking its UID.**

**Evidence:** [replicaconsole.go:100](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole.go:100) performs a lexical absolute-prefix check. [replicaconsole_peer_linux.go:48](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole_peer_linux.go:48) obtains the listener’s stored address, and [replicaconsole.go:124](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole.go:124) returns the connection when that address lacks the reserved prefix. Linux stores the supplied bind address and copies it back in `unix_getname`; it does not canonicalize it against the listener’s working directory. [Linux implementation](https://github.com/torvalds/linux/blob/master/net/unix/af_unix.c)

**Failure scenario:** A legacy app owning `/run/carlos-console` changes into that directory and binds `"fleet.sock"`. A qualifying route names an outside symlink pointing to `/run/carlos-console/fleet.sock`. When readiness refuses the socket, the fallback accepts the route’s outside pathname. `getpeername` returns `"fleet.sock"`, which also passes the filter. The proxy sends the fleet bearer token to the foreign listener without calling `dialConsoleFleet`.

**Concrete fix:** For Paul’s decision, refuse Unix-socket routes in the fallback, or require those connections to pass the same recorded-UID authentication before sending bytes. Merely rejecting relative peer names does not establish filesystem identity: absolute bind names can also contain directory aliases. Add a regression with a relative-bound foreign listener reached through an outside symlink.

**Fault family:** The existing live-socket identity boundary: every path to the reserved listener must authenticate its UID before transmitting fleet credentials.

The regression at [replicaconsole_scan_rootrunner_linux_test.go:36](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole_scan_rootrunner_linux_test.go:36) binds only the canonical absolute pathname, so it misses this case. By inspection, removing the peer-name refusal would fail its symlink case; removing only the route-path skip would remain masked by the dial refusal. Removing the UID-zero gate would fail the host assertions, and restoring Linux-success tests to the common file would restore the non-Linux failure. These are static assessments, not executed mutation tests.

Reviewed the specified tip; the scoped files match the later checkout. No files edited, subagents spawned, or tests run.

This single P1 continues the same fault family. Refusing socket fallback upfront, or cutting that fallback capability, removes the bypass. Cutting automatic socket selection alone does not. Round 4 stops here for Paul; no fifth round.

**NOT READY**