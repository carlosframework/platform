- **r2.1 P1 — Resolved:** forwarding before asset handling preserves the visitor request and puts delivery accounting on the holder.
- **r2.2 P2 — Partly:** placement removes duplicate observers, but the prescribed tests omit watched/404 records and rate-limit counters.
- **r2.3 P2 — Partly:** the response mapping is consistent now, but some activator refusals bypass its proposed implementation.
- **r2.4 P2 — Resolved:** the commands select the named tests; regional exclusions are covered by `TestFrontForwardSkips`.

1. **P1 — Tasks 2–3: A cached holder’s existing “not served here” answer never invalidates the cache.**

   **Evidence:** [The planned invalidation rules](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:135) drop entries on connection failure, exclusion from view, or `Holder: none`. A verified hop whose route is absent exits through [the lookup-miss branch](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/edge/edge.go:1731). Its [existing response](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/edge/homemap.go:1351) is 503, `Retry-After: 2`, without `X-Carlos-Holder`.

   **Failure scenario:** A caches B. B stops serving H and releases its lease, while continuing to publish a fresh edges file for other hosts. A forwards to B, receives that headerless 503, and reports `{ForwardDone, ""}`. Nothing drops the entry. Requests through A continue failing for up to an hour instead of discovering the released lock and waking locally. Removing a route already retires its instance through [the existing activator path](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/activator/activator.go:5646).

   **Fix:** Preserve the existing no-route response, but carry sufficient response information into the cache decision to invalidate this case. Conservatively dropping the holder on a headerless 503 would suffice. Add a two-edge test where B loses H but remains in view.

   **Fault family:** A stale holder must not prevent rediscovery.

2. **P1 — Task 1: The view test permits forwarding across different data stores.**

   **Evidence:** [The plan’s view rule](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:60) compares age, region and placement. [Spec §4.3](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md:145) also requires the same data bucket and deployment secrets-key fingerprint. Both are [already published](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/host/edgesfile.go:1030), but the proposed reader gains only `Generation`.

   **Failure scenario:** A retains B as holder while B restarts with a different hibernation bucket. B’s fresh file still matches region and placement, so A forwards. B acquires against [its own configured bucket](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/activator/hawake.go:318), where H’s lock and data can be absent, and starts H from an empty store rather than A’s authoritative replica.

   **Fix:** Decode and validate the published bucket and fingerprint evidence before accepting a peer. Reject missing or mismatched evidence. Add mismatch tests to `TestHolderViewRules`.

   **Fault family:** Forwarding peers share the authoritative storage and configuration boundary.

3. **P2 — Task 3: The diagnostic mapping misses early refusals and changes legacy hops.**

   **Evidence:** [Task 3](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:139) changes `serveWakeError` whenever `HopVerified` is true. However, [the initial fence refusal](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/activator/activator.go:5966) calls `maintenanceResponse` directly. That [response helper](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/activator/maintenance.go:344) supplies no holder diagnostic. Conversely, the proposed condition lacks an HA check.

   **Failure scenario:** A forwarded HA request refused by the initial fence lacks the promised `Holder: none`, retaining its sender’s stale entry. A legacy held-lease hop receives the new one-second retry despite the HA-only scope.

   **Fix:** Scope the mapping to HA hops and enforce it consistently across activator refusal exits, preserving cancellation behavior. Add fenced-HA and legacy-hop regression cases.

   **Fault family:** Forwarded refusal semantics are consistent.

4. **P2 — Task 2: The regression test specification does not prove the earlier accounting fixes.**

   **Evidence:** [The proposed test](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:116) specifies a gated route, request counts, and HEAD/range asset requests. [Asset catching explicitly excludes gated routes](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/edge/assetcatch.go:267). It also omits delivered-byte assertions, conditional responses, coalesced fills, watched/404 records and observe-mode rate-limit counters.

   **Failure scenario:** The test passes without exercising asset catching or detecting duplicate Match records and rate-limit counts.

   **Fix:** Use a separate ungated asset route with catching enabled. Assert aggregate requests and delivered bytes for HEAD, range, conditional and coalesced requests. Add watched/404 record and observe-mode limiter assertions.

   **Fault family:** One request has one accounting owner.

The `ServeHTTP` audit confirms that, before the insertion point, the forwarding box has already:

- Split the host and captured GeoIP headers.
- Checked reserved door, steering, tunnel and store-door branches.
- Accepted or rejected the hop and scrubbed internal asset headers.
- Computed GeoIP metadata and attached the forwarding-proof key.
- Resolved the route and evaluated regional, exact-home and lookup-miss branches.

For a request reaching the new forward, login parsing, policy gates, observers, guards, assets, compression, caching and rate limits have not run. The shared backhaul path preserves Host, cookies and the unread body, carries the client address, and sends the GeoIP result for adoption by the holder.

Separate transports can preserve the existing five-second backhaul behavior while providing the new two-second dial timeout. The existing HTTP/1.1 proxy path supports WebSocket upgrades. A positive cache hit avoids discovery GETs; a discovery miss costs one GET. The extra acquire GET for a local cold wake is explicitly accepted by N-HA10.

Task 5 is mechanically runnable as a crash/restart drill: `carlos-edge.service` specifies `Restart=always` and `RestartSec=1`. Live dev configuration was not checked, and the short connection-failure window may escape sampling.

No P3 findings. Reviewed the requested commit; no files changed, subagents spawned, or tests run.

The two P1s have separate causes: incomplete peer qualification and incomplete cache invalidation. Rejecting mismatched peers up front removes the first storage hazard. Dropping cached targets on the existing no-route refusal removes the cache failure. Cutting inter-box forwarding removes both exposures. This is round 3 of 3; no fourth round is proposed.

NOT READY