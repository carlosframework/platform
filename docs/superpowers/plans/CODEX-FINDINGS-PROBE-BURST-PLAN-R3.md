**1 new P1, 1 new P2, and 1 unresolved P2. Round 3 of 3; reviewed `bec821d38de5b02ad958622fb1407c8cc2326ac0`.**

Dispositions concern the plan, not implemented fixes.

| Previous finding | Disposition | Evidence |
|---|---|---|
| R1-1: burst watch suppresses hard/probe enforcement | **Fixed** | Shared verdict precedence and resolved-file regression test: [plan:22](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:22), [plan:131](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:131). |
| R1-2: record-only misses far asset edges | **Fixed** | Remote asset owners enter settings resolution; both guard sites consume it: [plan:186](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:186). |
| R1-3: CLI lacks a read interface | **Fixed** | GET endpoint, client method, dispatch, docs and binary tests specified: [plan:189](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:189). |
| R1-4: protection-only writes omit serial bump | **Fixed** | API serial bump, audit and response explicitly extended: [plan:188](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:188). |
| R1-5: timestamp storage unbounded within one counter | **Fixed** | Fixed 60-entry ring, no counting during cool-down, flood test: [plan:85](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:85). |
| R1-6: slow peer stalls healthy peers | **Fixed** | Per-peer workers and three-second total deadline: [plan:154](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:154). |
| R1-7: trip reference absent from record interface | **Fixed** | Explicit `Trip.Ref`, minted once and shared with notices: [plan:115](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:115). |
| R2-1: asset fills erase browser exemption | **Fixed** | Home fills no longer count; far counting uses original headers: [plan:18](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:18). A separate counting-placement conflict remains below. |
| R2-2: sender budget counts trips rather than transmissions | **Not fixed — remaining P2** | Task 4 now reserves messages, but only **before enqueueing**: [plan:154](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:154). Backlogged messages reserved in minute A can drain alongside 120 newly reserved messages in minute B. **Fix:** enforce one box-wide budget at dispatch, with explicit reservation expiry/revalidation, and test backlog recovery across a minute boundary. **Invariant:** at most 120 actual outgoing notices per minute, as [spec:135](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/specs/2026-10-31-probe-burst-limit-design.md:135) requires. |
| R2-3: incoming bodies lack a read-time bound | **Fixed** | Receiver deadline, failure closure and stalled-connection test specified: [plan:155](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:155). |

1. **P1 — Task 4: mixed-version rollout delivers platform notices to tenant applications.**

   [Plan:152](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:152) selects an arbitrary served hostname and sends the client’s `/32` or `/64`, sender box and trip reference. [Plan:154](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:154) sends to every eligible peer without establishing receiver support.

   During a rolling upgrade, an older receiver has no notice interceptor. `acceptHop` lets this non-hop request continue ([homemap.go:1277](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/homemap.go:1277)); the hostname selects an ordinary route ([edge.go:1908](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/edge.go:1908)); an admitted POST reaches its application ([edge.go:2438](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/edge.go:2438)). That tenant receives another app’s client key and trip reference. TLS and the notice MAC do not prevent delivery to the wrong application layer.

   **Fix:** use a platform-owned endpoint whose fallback cannot reach tenants, or specify a receiver-first deployment gate that prevents sending to unsupported or rolled-back receivers. Add a mixed-version test asserting that no notice body reaches an app.

   **Invariant / fault family:** platform-wide protection evidence stays inside the platform trust boundary; another tenant must not receive it. See [spec:148](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/specs/2026-10-31-probe-burst-limit-design.md:148) and [spec:157](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/specs/2026-10-31-probe-burst-limit-design.md:157).

2. **P2 — Task 3: the specified far-edge placement excludes the fills it must count.**

   The revised global rule assigns asset-fill counting to the far edge, but [plan:118](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/docs/superpowers/plans/2026-10-31-probe-burst-limit.md:118) still says to count “under its records condition.”

   That condition is `billed || !reached.Load()` ([assetcatch.go:1088](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/assetcatch.go:1088)). Sending fill headers sets `reached=true` ([assetcatch.go:1110](/home/paulca/.cache/tmp/claude-1001/design-probe-burst-491/internal/edge/assetcatch.go:1110)); a normal fill does not set `billed`. Following this placement therefore skips scanner 404 fills at the far edge, while the revised home rule skips them too. The scanner half of the new two-edge test would fail.

   **Fix:** give burst counting its own explicit ownership condition, separate from record/Protection-count ownership. Count completed fills at far, and ordinary forwarded requests at home; cover fill fallback and reforwarding to prevent double counting.

   **Invariant / fault family:** each eligible visitor response contributes exactly once to the burst counter.

No P3 findings. Citations checked against the requested commit. No files changed; no tests run.

The sole P1 concerns mixed-version notice routing. Refusing unsupported receivers up front, or cutting cross-edge sharing, removes it. For the recurring sender-budget family, recommend the stopping rule’s single-enforcement-point option: one dispatch budget with a boundary test. This concludes round 3.

**NOT READY**