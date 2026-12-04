Reviewed plan `2b4d72bd0758f0c28c0c33e6f8ab13bcbadd97f2` against code at `e210550b1`. No files edited, subagents spawned, or test suites run. Citations below refer to those revisions.

1. **P1 — Tasks 3 and 5: route-test updates will fail the existing gates.**

   **Evidence:** Plan lines 112–113 prescribe `"/api/cli/shares/"` for `closedDoors` and `mintDoors`; lines 182–188 put the host-claim-gated stop door in `closedDoors`. These lists have different contracts:
   - `mintDoors` uses substring matching (`internal/console/svcroutes_test.go:695–698`).
   - `closedDoors` requires full `METHOD /path` entries (`svcroutes_test.go:1784–1787`) and pins exactly 121 entries (`svcroutes_test.go:1826`).
   - The configuration matrix removes only specified gated families from its expected registrations (`svcroutes_test.go:615–629`). The proposed stop door disappears when host claims are enabled (`internal/console/routedecls.go:45–56`).

   **Failure scenario:** Following the prescribed edits fails the closed-door walker; correcting only the pattern still leaves the count and host-claim matrix failing.

   **Fix:** Specify `POST /api/cli/shares/{account}` and `POST /api/cli/system/shares/stop` as exact closed-door entries, retain the prefix only in `mintDoors`, update the count, and exclude the stop entry from host-claim expectations. Include `TestEveryClosedDoorRefusesAServiceCredential` in targeted validation.

   **Fault family:** Credential-door registration and executable gate inventory.

2. **P2 — Task 5: identify the operator authorization helper explicitly.**

   **Evidence:** Plan line 183 says “the operator gate the demo takedown uses.” That handler calls `demoOperator` (`internal/console/apidemooperator.go:56–57`), which additionally requires `Demo.BoxMode()` (`apidemooperator.go:15–23`). Its underlying authorization helper is `apiSystemRoller`, admitting ops owners or configured system operators (`internal/console/apisystemupdate.go:144–161`).

   **Failure scenario:** Reusing `demoOperator` makes share takedown return 404 on a deployment that supports shares but has no demo configuration. The named non-operator refusal test would not catch this.

   **Fix:** Name `apiSystemRoller` explicitly, retain `gateNoHostClaim`, and test successful takedown by both authorized actor types with demo configuration absent.

   **Fault family:** Operator authorization versus unrelated feature availability.

3. **P2 — Task 7: `resolvedAccount` contradicts the error-returning CLI requirement.**

   **Evidence:** The plan requires returning errors at line 43 but explicitly selects `resolvedAccount` at line 233. That helper calls `log.Fatal` when default account resolution fails (`apimode.go:715–735`). `rawErr` merely wraps an error-returning handler (`commands.go:44–48`); it cannot intercept that exit.

   **Failure scenario:** Running `carlos share` without an explicit account when account resolution fails terminates the process inside the helper rather than returning an error. In-process CLI tests cannot exercise this failure safely.

   **Fix:** Use `apiAccount` and the error-returning `defaultAccount` through a helper in `share_cli.go`; propagate the error. Add a failed-account-resolution test.

   **Fault family:** CLI error propagation and testability.

4. **P2 — Tasks 5–7: the required integrated lifecycle witness is missing.**

   **Evidence:** Spec §11 requires a real console, hub and CLI handler, including termination and a killed CLI remaining offline until expiry (`docs/superpowers/specs/2026-11-28-public-share-design.md:549–562`). Task 6 instead seeds a hub scene; `newLinkScene` directly installs its channel and forward rows (`internal/edge/link_e2e_test.go:67–110`). Task 7 uses a loop seam, and Task 5 checks console/registry state separately.

   **Failure scenario:** These tests can pass despite incompatible mint/dial/publication wiring or a termination path that changes database state without stopping actual public traffic. No task carries the killed-without-unlink lifecycle witness.

   **Fix:** Add an integrated console-to-hub test using the minted credential and actual serving handler. Exercise public HTTP/WebSockets, the specified termination paths, and abrupt CLI loss followed by offline behavior and expiry cleanup.

   **Fault family:** End-to-end publication and termination coverage.

Task 4’s **one-publication argument is sound**: the primary key includes all rows, including trashed rows (`internal/console/store.go:860–881`); `CreateLinkedApp` preserves that uniqueness (`internal/console/links_store.go:383–390`); and the idempotent path reuses the same link/name row (`internal/console/apilinks.go:234–246`). With the immutable-name check before that path, no second name can pass. The omitted SQL clause is redundant for this invariant, though it remains an explicit implementation difference from spec §4.3.

**NOT READY**