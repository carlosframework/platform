Reviewed `a63af377e49f811d7bf2a16732b4135e63114c7b` read-only. No tests run or files changed.

The planned fixes address r1-1’s failed mint, r1-2’s stale authority, r1-3’s platform/customer race, r1-4’s premature manifest write, r1-5’s isolation witness, and r2-2’s credential management. R2-1 removes the billing lock inversion but introduces the first finding below.

1. **P1 — Task 9: changing the customer-deletion lock allows app creation during retirement.**  
   **Invariant:** an account cannot be tombstoned while a concurrent create adds an app.

   [Task 9:698](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/docs/superpowers/plans/2026-11-19-platform-accounts-1-platform-layer.md:698) replaces the customer’s account lock with the lifecycle lock. App creation still takes only `planLock` ([apicli.go:555](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/internal/console/apicli.go:555)), which is the account lock with plans enabled.

   Pause customer deletion after `AppCount == 0`; complete an app create using its Publish credential; resume deletion. The manifest is tombstoned, then `DeleteUnclaimedCustomer` refuses because the app exists. On restart, [materialize.go:125](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/internal/console/materialize.go:125) reaps the account, including its app rows ([store.go:1903](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/internal/console/store.go:1903)). The previous account lock prevented this interleaving with plans enabled.

   **Fix:** enforce retirement versus app creation through one shared exclusion, with account liveness rechecked before creation writes. Preserve lifecycle → account → billing ordering. Add deterministic witnesses for both interleavings, with and without a plan catalog.

2. **P2 — Task 9: the billing-deadlock witness cannot reach its pause point.**  
   **Invariant:** a regression test must exercise the conflicting lock acquisitions.

   [The proposed test:730](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/docs/superpowers/plans/2026-11-19-platform-accounts-1-platform-layer.md:730) starts with an account holding an app, then waits for `deleteBeforeTombstone`. Browser deletion checks `deletionRefused` before acquiring billing ([ownership.go:136](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/internal/console/ownership.go:136)); its app check immediately refuses ([ownership.go:167](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/internal/console/ownership.go:167)). The test times out without exercising the lock order.

   **Fix:** start empty, pause deletion after acquiring billing but before its second app check, then create the app and start the purchase. Resume deletion and assert it refuses without tombstoning, releases billing, and lets the purchase finish. Place the pause before the former account-lock acquisition so restoring the faulty implementation makes the witness fail.

NOT READY