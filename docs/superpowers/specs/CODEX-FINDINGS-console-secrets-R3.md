- **R2-1 — Partly resolved.** Unsupported TCP processes now receive an honest manual-restart outcome. The replacement sidecar path still has classification and request-shape defects.
- **R2-2 — Resolved.** The spec adds explicit sources and visibility limits, distinguishes remote records from local routes, and removes the fleet-wide “unused” claim.

The recurring family **“restart scope must cover the saved bundle’s consumers” remains open**. The family **“incomplete visibility must not become a claim of absence” is closed** by the revised visibility rules.

1. **P1 — Managed sidecars already restart on config delivery.**

   The [authority table and bucket 2](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/docs/superpowers/specs/2026-11-08-console-secrets-design.md:121) classify sidecars as requiring an explicit restart because nobody restarts them on delivery. That is true only for the legacy path.

   With the rollout manager armed, [`SyncExec` deliberately preserves the delivery callback for managed sidecars](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/appconfig/syncexec.go:635). [`ConfigDelivered`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/rollout/manager.go:1221) schedules their config update. The existing [guard test](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/host/rollout_test.go:925) explicitly covers this behavior.

   Once the proposed narrowed restart reaches those sidecars, Save can schedule both operations. If the config update finishes before the explicit request arrives, the latter schedules another cycle: restart identities are independent of config revisions. Installing the sidecar arm on every box does not resolve this distinction. The classifier and its guards must account for the box’s delivery mode, including unknown mode.

   **Fault family:** one save must not independently schedule duplicate process cycles — **recurs from R1-3**.

2. **P2 — One existing host scope cannot request all bucket-2 hosts.**

   [Save step 3](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/docs/superpowers/specs/2026-11-08-console-secrets-design.md:191) requires one narrowed request naming bucket 2’s hosts. But [`writeRestartScope`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/console/apirestartscope.go:291) accepts one selector, and [`RestartScope`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets/internal/release/restartscope.go:109) contains one host or environment—not a host set.

   Two affected sidecars already require multiple appends. If the first succeeds and the second fails, step 5’s “restart not requested” result is false for the first host. Retrying the same scopes creates fresh request IDs and can restart that host again. An environment selector would also include routes excluded from bucket 2.

   Specify a bounded batch operation with defined partial-failure and retry behavior, or cut bucket 2. The current helper cannot provide the stated contract.

   **Fault families:** restart scope must cover the saved bundle’s consumers; one save must not independently schedule duplicate process cycles — **both recurring**.

There is **one P1**, caused by treating sidecar shape as sufficient evidence of restart ownership. Keeping bucket 2 empty removes Save’s duplicate-restart path and the multi-host request defect. Sidecar guidance must still acknowledge automatic delivery when managed; unknown cases can direct the person to Running to check and restart if needed. Alternatively, refuse explicit restart before dispatch whenever its necessity cannot be established.

Reviewed `8ef4189a55364f7caada5894046e485649e8efea`; cited implementation matches local `origin/main`. No files changed, subagents used, or tests run.

NOT READY