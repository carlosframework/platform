Round-1 P1 — **resolved**: section 5 now explicitly preserves every pack quantity.
Round-1 P2 — **not resolved, intentionally held**: the public guide still describes seat billing; carry at P2 pending Paul’s copy review.

Reviewed round 2 of 3 at `06970e7430d323dbe91afd4b88e0d265336145f7`. No P1 findings.

1. **P2 — Published billing instructions remain obsolete (carried).**  
   [plans.md:239](/home/paulca/github.com/carlosframework/platform/.claude/worktrees/flat-plans/docs/site/plans.md:239) describes per-member pricing, charged joins and seat reconciliation. [plans.md:200](/home/paulca/github.com/carlosframework/platform/.claude/worktrees/flat-plans/docs/site/plans.md:200) requires removing members before closing `seats_unpaid`, whereas [billingstore.go:81](/home/paulca/github.com/carlosframework/platform/.claude/worktrees/flat-plans/internal/console/billingstore.go:81) permits closure while live. Owners could expect nonexistent charges or unnecessarily remove members. Apply the corrected guide after Paul reviews the draft in #1057.  
   **Fault family:** published billing instructions match implemented behaviour.

2. **P3 — §5’s verification comparison needs clearer expected values (new).**  
   [rollout.md:139](/home/paulca/github.com/carlosframework/platform/.claude/worktrees/flat-plans/docs/superpowers/plans/2026-11-14-flat-plans-rollout.md:139) says to compare every resulting price and quantity against the pre-update list. Every price intentionally changes, and the plan quantity may change. A literal comparison therefore flags a successful migration. Clarify: compare prices against the intended new-book mapping, plan quantity against `1`, and pack quantities against the saved quantities. The command itself is correct.  
   **Fault family:** migration verification distinguishes intended changes from accidental changes. Follow-up only.

The revised command preserves pack quantities while retaining the single update and `proration_behavior=none`. For the unchanged billing interval, Stripe documents that disabling proration defers the changed charge until renewal. [https://docs.stripe.com/api/subscriptions/update](https://docs.stripe.com/api/subscriptions/update)

**Census verdict — APPROVE `internal/plans` envelope at `06970e7430d323dbe91afd4b88e0d265336145f7`.** No package or census changes since round 1. Rechecked parsing and validation at [catalog.go:142](/home/paulca/github.com/carlosframework/platform/.claude/worktrees/flat-plans/internal/plans/catalog.go:142), effective limits at line 357, [export.go:105](/home/paulca/github.com/carlosframework/platform/.claude/worktrees/flat-plans/internal/plans/export.go:105), and record access at [record.go:46](/home/paulca/github.com/carlosframework/platform/.claude/worktrees/flat-plans/internal/plans/record.go:46). The prior approval stands: no new root authority or weakened trust-boundary check.

The runbook commit passes `git diff --check`. No tests or live operations ran; no files changed. Review stops here under the no-P1 rule. Apply the P2 after copy approval without another review round.

**READY AFTER FIXES**