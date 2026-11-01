**1 new P1 and 2 new P2 findings. Round 2 of at most 3; reviewed `f128c9532f941c80ca292856f0aa252c1c42cc06`.**

| Round 1 finding | Disposition | Revised plan |
|---|---|---|
| R1-1: burst watch suppresses hard/probe enforcement | **Fixed** | Explicit replacement precedence and regression cases for fleet and static rewrites: [plan:22](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:22), [plan:131](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:131). |
| R1-2: record-only misses far asset edges | **Fixed** | Adds remote asset owners to settings resolution and both guard sites: [plan:184](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:184). |
| R1-3: CLI lacks a read interface | **Fixed** | Specifies GET endpoint, client method, dispatch, documentation and binary tests: [plan:187](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:187). |
| R1-4: protection-only API writes omit serial bump | **Fixed** | Explicitly extends serial bump, audit and response: [plan:186](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:186). |
| R1-5: timestamp storage unbounded within one counter | **Fixed** | Fixed 60-entry ring, no counting while cooling, flood test: [plan:85](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:85). |
| R1-6: slow peer stalls healthy peers | **Fixed** | Per-peer queues/workers, three-second deadline, dispatch-time signing and expiry checks: [plan:153](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:153). |
| R1-7: trip reference absent from record interface | **Fixed** | Adds `Trip.Ref`, mints once, shares with notices and tests lookup: [plan:115](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:115). |

These dispositions concern the revised plan, not implemented fixes.

1. **P1 — Task 3: asset fills erase the browser exemption before counting at home.**

   [Plan:118](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:118) excludes requests carrying `Sec-Fetch-Mode` at the counting site. But `assetFillRequest` creates fresh headers and copies only `User-Agent` and `Accept`, dropping that header ([assetcatch.go:651](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/assetcatch.go:651), [assetcatch.go:664](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/assetcatch.go:664)). The fill reaches home through a signed hop ([assetcatch.go:1213](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/assetcatch.go:1213)); the visitor’s address survives forwarding and is used by `clientIP` ([edge.go:4006](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/edge.go:4006), [analytics.go:76](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/analytics.go:76)). Home fills explicitly remain inside protection observation ([edge.go:2192](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/edge.go:2192)).

   A tenant page can therefore make a visitor request 60 distinct missing assets through a far edge. Home sees 60 headerless 404s attributed to that visitor and starts a platform-wide cool-down. This recreates the attack the browser exemption was introduced to prevent.

   **Fix:** carry the original browser-exemption signal through authenticated asset fills and consume it before home counting. Add a two-edge test: browser-generated missing-asset fills never trip; otherwise identical scanner fills do.

   **Invariant / fault family:** browser-originated requests cannot initiate a platform-wide cool-down, including after internal request reconstruction ([spec:80](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/specs/2026-10-31-probe-burst-limit-design.md:80)).

2. **P2 — Task 4: the sender budget counts trips rather than outgoing notices.**

   [Plan:153](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:153) enqueues one notice per peer but caps **120 trips** per minute. Its test likewise measures trips ([plan:161](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:161)). With three peers, that permits 360 outgoing notices. The approved spec caps **120 notices sent per box per minute**, with excess trips staying local ([spec:135](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/specs/2026-10-31-probe-burst-limit-design.md:135)).

   **Fix:** define the budget in outgoing messages across all peer queues. Specify how a broadcast reserves that budget and how deferred sends respect the per-minute limit. Test multiple recipients and count actual transmissions, not calls to `sendBurstNotices`.

   **Invariant / fault family:** fan-out must remain within the approved box-wide message budget.

3. **P2 — Task 4: incoming notice bodies have a byte bound but no read-time bound.**

   The notice endpoint accepts public POSTs before route lookup and authenticates a MAC covering the body ([plan:151](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:151), [plan:154](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:154)). Its 512-byte limit does not stop a caller sending those bytes indefinitely slowly. The public listener deliberately has no `ReadTimeout` ([edge.go:4370](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/edge.go:4370)). Neither the sender’s three-second deadline nor the receiver’s accepted-notice cap bounds unauthenticated body reads.

   **Fix:** specify a short receiver-side body deadline, including failure/drain handling. The bounded login-body reader provides an existing pattern ([edge.go:2046](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/edge.go:2046)). Test a real connection that sends valid-looking headers and then stalls its body.

   **Invariant / fault family:** unauthenticated notice processing must consume bounded time and resources.

No P3 findings. All citations checked at the requested commit. No files changed; no tests run.

**NOT READY**