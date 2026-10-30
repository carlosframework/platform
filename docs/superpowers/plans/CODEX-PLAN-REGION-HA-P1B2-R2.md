- **r1.1 P1 — Resolved:** capture before gate admission and restore on the outbound hop preserves the visitor’s cookie.
- **r1.2 P1 — Partly:** ordinary forwarding avoids duplicate usage and analytics, but asset fills still produce incorrect billing; request records also remain duplicated.
- **r1.3 P1 — Resolved:** forwarding requires `stamp=true`.
- **r1.4 P1 — Resolved:** regional requests explicitly retain today’s refusal.
- **r1.5 P2 — Resolved:** separate transport caches preserve timeout isolation.
- **r1.6 P2 — Resolved:** the instructions explicitly include same-box held leases.
- **r1.7 P2 — Resolved:** wiring requires `svc != nil`.

1. **P1 — Tasks 2–3: Holder-owned accounting bills internal asset fills as visitor deliveries.**

   **Evidence:** The plan unconditionally suppresses the forwarding edge’s accounting ([plan:115](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:115)). However, `serveAssetLocal` reaches the activator through `fillFromApp` ([assetcatch.go:318](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/edge/assetcatch.go:318), `:586`). The fill inherits the original outcome through its context (`:534`, `:627`), but constructs a new GET without the visitor’s Range or conditional headers (`:644`). A buffered visitor receives its eventual answer separately (`:553`).

   **Failure scenario:** A receives a cold-cache `HEAD` for an asset while B holds the lease. A constructs a GET and forwards it to B. B bills one GET and the full asset body. The forwarded marker suppresses A’s accounting, although A delivers no body to the visitor. A conditional request answered with 304 or a range request has the same problem. `TestForwardHABillsOnlyTheHolder` does not exercise this path.

   **Fix:** Distinguish an internal fill from a visitor delivery before assigning accounting ownership. Add two-edge tests asserting aggregate request counts and actual delivered bytes for HEAD, conditional and range requests, plus coalesced fills.

   **Fault family:** **One request has one accounting owner**, continuing r1.2. This family has findings in two consecutive rounds, so stopping rule 2 applies. The choices are an admission refusal for the unsupported case, cutting HA asset catching, or enforcing the delivery-accounting invariant in one place with guard tests. I recommend the invariant and tests; another isolated observer patch is insufficient.

2. **P2 — Task 2: The forwarding marker leaves request records duplicated.**

   **Evidence:** The plan lists usage, analytics and edge-error emission as the observers to suppress. The same defer also calls `observeRecords` ([edge.go:1909](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/edge/edge.go:1909)). That function excludes tunnel deliveries, but does not exclude forwarding ([reqrecords.go:57](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/edge/reqrecords.go:57)).

   **Failure scenario:** One forwarded 404 produces two request counts and two not-found records. A watched guard match produces two Match records. A can also claim knowledge of a wake that happened elsewhere.

   **Fix:** Include request recording in the ownership decision. Assert one aggregate Response/Match for ordinary, watched and 404 forwarding, while retaining A’s record when A answers locally. Also cover observe-mode rate-limit counters: `noteRateLimited` updates usage immediately on both boxes ([ratelimit.go:145](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/edge/ratelimit.go:145)).

   **Fault family:** One request has one accounting owner.

3. **P2 — Task 3: Non-held refusals contradict the forwarded-response contract.**

   **Evidence:** Global Constraints require an unservable forwarded request to receive 503, `Retry-After: 1`, and a holder diagnostic ([plan:58](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:58)). Decision step 4 instead preserves today’s answer and adds only `X-Carlos-Holder: none` (`:153`). Today’s config refusal returns 30 seconds; lease refusal returns 10 seconds ([activator.go:6046](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/internal/activator/activator.go:6046)).

   **Failure scenario:** A forwarded request reaches B, whose acquisition is refused. It receives `Holder: none` with the wrong retry interval and body.

   **Fix:** Specify one response mapping for unservable HA hops, preserving cancellation behavior. Test config refusal, lease refusal and wake timeout.

   **Fault family:** Forwarded refusal semantics are consistent.

4. **P2 — Task 3: Both prescribed test commands omit two required regression tests.**

   **Evidence:** Neither expression at [plan:169](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/region-ha-p1b2/docs/superpowers/plans/2026-10-29-region-ha-p1b2-forwarding.md:169) or `:171` selects `TestScheduledTickNeverForwards` or `TestRegionalRequestNeverForwards`.

   **Failure scenario:** Both commands pass while the tests protecting r1.3 and r1.4 never run.

   **Fix:** Add both names to the targeted expression.

   **Fault family:** Required regression witnesses execute.

The remaining request-path audit is:

| Path between lookup and activator | Effect on forwarding |
|---|---|
| Regional gate; exact-home and lookup-miss branches | Existing hop refusals remain intact. The activator’s additional hop check prevents onward forwarding. |
| Login POST parsing and password gate | Login answers return before forwarding. Admitted visitor requests retain their cookies under the revision. |
| Door ownership and signed door exemption | Rechecking ownership is safe; the shared backhaul path preserves the receiving limiter’s door exemption. |
| Import and plan-disabled gates | Recheck local policy without waking anything. Their refusals return before the activator. |
| Guard checks and request recording | Blocking returns locally; watched matches reach both observers. Duplicate records are finding 2. |
| Upgrade tracking and admission | Both edges can track their own connection leg. The existing HTTP/1.1 proxy and hijackable writer path support upgrades. |
| Plan throttle and instance rate limit | Each edge consults its separate local limiter. Refusals stop forwarding; observe-mode counters need the ownership treatment in finding 2. |
| Local assets and generated fills | Internal request conversion breaks delivery accounting: finding 1. Verified-hop context survives conversion, so it does not open a forwarding loop. |
| Compression and shared response cache | Existing encoding prevents double compression. Local hits return before forwarding; generation-managed forwarded responses lack local generation provenance and are refused storage by `maybeStore`. |
| Usage, analytics and edge errors | Ordinary relayed responses are covered by the proposed marker; locally answered failures remain observable. |

The view rules use the retained files’ generation timestamps, so carrying a last-good file forward does not refresh its age. The specified region, placement, self-exclusion and reader-specific dial checks are consistent with the existing fold. Cache invalidation permits a later acquire after dial failure or `Holder: none`; an uncontended held-lock miss retains today’s one GET.

Task 5 is mechanically a dev crash/restart drill. The unit restarts automatically after one second, so two-second probes may miss the dial-failure window. Recovery can still wait for the previous lease’s expiry. Record those times explicitly; no live dev state was checked.

Reviewed commit `50a843dfa2a3a3ec1c4fedc32ea3ffbedf374bc4`. No files changed, subagents spawned, or Go suites run. No P3 findings.

NOT READY