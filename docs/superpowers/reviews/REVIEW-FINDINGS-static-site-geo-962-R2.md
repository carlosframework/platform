R1-1 (P1): **Resolved.** Demos now answer after serving refusals and before accounting or app dispatch.
R1-2 (P2): **Partly resolved.** HA front forwarding, HA ingress and regional-name endpoint tests remain missing.

Reviewed `f2cf2828..07a813d8`, including fixes `565cbe67..07a813d8`, in the worktree at `f5bceb83`. No files changed.

1. **P2 — Missing dispatch regression coverage** — brief items 1 and 5; carried forward from R1-2.

   The added tests cover rejected hops, tunnel-client adoption, linked requests, wildcard domains, demos and forward rows, starting at [geoanswer_test.go:424](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/geoanswer_test.go:424). They do not exercise the endpoint through HA front forwarding, HA ingress or regional-name routing.

   Those paths make distinct decisions before the endpoint: [forwardha.go:181](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/forwardha.go:181), [haingress.go:46](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/haingress.go:46), and [edge.go:2431](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/edge.go:2431).

   **Failure scenario:** A regression could lose ingress geo during HA forwarding, answer using the receiving box’s lookup, or incorrectly refuse a valid regional endpoint while all endpoint tests remain green.

   **Fix:** Extend the existing HA and regional fixtures with `/.carlos/geo` requests. Assert ingress-derived JSON, zero receiving-edge lookups and app requests, preserved cache-prevention headers, and correct regional admission/refusal.

   **Fault family:** Geo provenance and endpoint ownership must survive every dispatch arm.

No P1 or P3 findings.

Census verdicts:

- **Approve `Edge.ServeHTTP` — body, read sites unchanged.** The return at [edge.go:2739](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/edge.go:2739) consumes the existing geo context after routing, door scope, import and lapse checks. It adds no resource access or tenant-execution authority.
- **Approve `Edge.serveDemoTraffic` — body, read sites unchanged.** Reviewed the complete function, including serving and retirement checks, geo selection, the observer exemption at [demo_traffic.go:208](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/demo_traffic.go:208), and the answer after refusals at [demo_traffic.go:266](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/demo_traffic.go:266). Existing expiry, cancellation and output checks remain effective; no new root reads or authority are introduced.
- **Approve the re-pinned `internal/edge` envelope.** Reviewed all changed functions and tests. The helpers in [geoanswer.go:29](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/geoanswer.go:29) only normalize paths and serialize existing context. The exclusion at [assetcatch.go:1054](/home/paulca/.cache/tmp/claude-1001/geo-962/wt/internal/edge/assetcatch.go:1054) prevents far-cache lookup and fill, including replay of older entries.

`git diff --check` passed. Targeted tests could not start because the read-only sandbox blocked Go’s build directory; no full suites ran. Fix the remaining P2 without reopening the review.

**READY AFTER FIXES**