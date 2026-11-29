- **R1-1 — Partly resolved:** operator stop now checks publication ownership, but its existing test still expects unpublished grants to be stoppable.
- **R1-2 — Resolved:** the ten new CLI golden cases are present and consistent with the command registrations and `FallbackErr`.
- **R1-3 — Resolved in source:** the census overlay, chain entry, proposal card and record-write inventory are present. Census execution and the external approval record were not verified.
- **R1-4 — Resolved:** `server.go` has the 4,208-line allowance with the required explanation.
- **R1-5 — Partly resolved:** both triggers now use the elapsed-time guard; the requested boundary regression test is still missing.

1. **P1 — Task 5: `TestShareOperatorStop` fails before exercising the new regression cases.**  
   At [shares_test.go:552](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/console/shares_test.go:552), the test mints `alpha` and `bravo` without publishing either. It then requires a successful stop at [line 558](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/console/shares_test.go:558). The corrected [shares.go:422](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/console/shares.go:422) requires the app row to belong to that grant; without publication, it returns no match and the handler answers 404. The test therefore reaches `Fatalf`, and neither the duplicate-name nor ordinary-app regression case runs.

   **Fix:** publish both grants and assert successful publication before testing their stops. Keep the ownership check intact.  
   **Fault family:** operator takedown must target the publication serving the hostname; its test must establish that publication.

2. **P2 — Task 6, R1-5: the status-check test does not exercise competing triggers after a check.**  
   [share_test.go:246](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/share/share_test.go:246) configures every status response as `ErrStopped`. After testing triggers inside the initial minute, it advances the clock and sends one tick at [line 277](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/share/share_test.go:277). That first permitted check ends `Run`. The test never verifies suppression of a second trigger immediately after a permitted check—the scenario identified in round 1.

   **Fix:** return success from the first permitted check; deliver reconnect and ticker triggers at the same controlled time, testing both orders. Assert exactly one request until another minute passes.  
   **Fault family:** status requests remain at most one per minute across all triggers.

No additional findings from the authorization, target routing, ending paths, home-link compatibility or inventory changes inspected. The integration tests do drive a real hub.

No files changed or full suites run. The targeted operator test and census-supporting `go list` could not execute because the read-only sandbox denied Go’s temporary/cache writes. The P1 failure above is established from source at the requested commit.

**NOT READY**