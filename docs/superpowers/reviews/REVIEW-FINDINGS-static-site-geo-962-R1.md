Reviewed `f2cf2828..2edc14b3`, round 1 of 3. No files changed.

1. **P1 — Demo sites never reach the geo endpoint** — brief items 1, 3, 4 and 7.

   `ServeHTTP` returns through `handleDemoRequest` at [edge.go:2250](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/edge.go:2250), before the new handler at line 2739. [demo.go:128](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/demo.go:128) dispatches to `serveDemoTraffic`, which computes geo but ultimately calls the app at [demo_traffic.go:343](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/demo_traffic.go:343).

   **Failure scenario:** A live demo requests `GET /.carlos/geo`. It receives the app’s response—potentially a 404 or its own route’s content—instead of country JSON. The request also passes through demo accounting and can reach the activator. This contradicts the endpoint’s reservation and accounting contract, plus “Every site” and “isn’t counted in analytics” in [cli.md:1792](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/docs/site/cli.md:1792).

   **Fix:** Add the geo answer to the demo dispatch path after geo selection and applicable serving refusals, before accounting and activation. Preserve demo response protections. Add a real demo-route test asserting country JSON, required headers, no app request, no wake and no accounting.

   **Fault family:** Every supported site dispatch path must enforce the reserved endpoint before tenant execution.

2. **P2 — Important endpoint dispatch and trust cases lack regression tests** — brief item 5.

   The backhaul test covers a verified hop, while [geoanswer_test.go:373](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/geoanswer_test.go:373) deliberately answers at the tunnel hub and asserts that the receiving edge sees nothing. It therefore does not test the endpoint’s tunnel-side adoption.

   Missing endpoint cases include rejected hops, tunnel-client delivery, HA front forwarding and HA ingress, `IsForward` rows, catch-all domains, regional names and the linked-request exception. The demo omission is demonstrated above.

   **Failure scenario:** An alternate ingress answers using its own lookup, or a pinned request is intercepted, while the current endpoint tests remain green.

   **Fix:** Extend the existing fixtures to exercise these paths. Assert ingress-derived JSON without a receiving-edge lookup, nulls for rejected hops, and app delivery for pinned requests.

   **Fault family:** Geo provenance and endpoint ownership must survive every dispatch arm.

No P3 findings.

Census verdicts for the reviewed diff:

- **Approve `Edge.ServeHTTP` — body, read sites unchanged.** Read the complete function, including geo selection at [edge.go:2418](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/edge.go:2418), door/import/lapse checks and the new return at line 2739. The change consumes existing request context and adds no root file, registry or bucket read.
- **Approve the `internal/edge` envelope.** Reviewed all new functions in [geoanswer.go:29](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/geoanswer.go:29), the tests and the exclusion at [assetcatch.go:1055](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/assetcatch.go:1055). These add no new authority to open, execute or follow tenant-controlled resources. Ordinary requests bypass local cache reads and writes; the far exclusion also prevents replay of existing asset entries.

`git diff --check` passed. The targeted Go tests could not start because the read-only sandbox prevented creation of Go’s build directory. No full suites were run.

**NOT READY**