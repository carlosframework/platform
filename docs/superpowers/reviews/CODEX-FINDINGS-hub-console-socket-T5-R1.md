**P2 — `OPTIONS *` bypasses the fleet socket’s 404 filter.**

- **Authority:** Spec §5; Task 5’s requirement that non-box-door requests receive 404.
- **Evidence:** [main.go:981](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/cmd/console/main.go:981) installs the restriction only as a handler wrapper. [httpserver.go:16](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/console/httpserver.go:16) leaves `DisableGeneralOptionsHandler` false. Go’s `serverHandler.ServeHTTP` intercepts `OPTIONS *` before invoking that wrapper and returns an empty 200 response.
- **Failure scenario:** A client sends `OPTIONS * HTTP/1.1` with a valid Host header over `fleet.sock`. It receives 200, although this is not a box door. The direct-handler tests cannot detect this bypass.
- **Fix:** Disable automatic general OPTIONS handling for this server and explicitly preserve the existing TCP behavior while rejecting it on Unix. Add a real-socket regression test covering both listeners.
- **Fault family:** Fleet listener request restriction. This is a response-contract defect; it does not expose another console endpoint.

No P1 found. The shared server closes and drains both registered listeners; fleet listener errors do not determine the exit status. Directory validation, stale-path removal, and missing-directory fallback match the design. The listen-to-chmod interval introduces no impersonation opportunity under the approved directory ownership model. TCP readiness and stop budgets remain unchanged.

The focused tests could not execute because the read-only sandbox denied Go’s temporary build directory. No files were edited or full suites run.

**READY AFTER FIXES**