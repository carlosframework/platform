Reviewed `9b4c07a23ce7f791b32957237174322f4da54b41` read-only. No tests run or files changed.

The revised steps address r1-1, r1-4 and r1-5. The generation check closes r1-2’s mint/revoke race; the shared lock closes r1-3’s creation/tombstone race. Those last two fixes introduce these defects:

1. **P1 — Task 9: the deletion lock introduces a billing deadlock.**  
   **Invariant:** account and billing locks must have one acquisition order.

   [Task 9:684](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/docs/superpowers/plans/2026-11-19-platform-accounts-1-platform-layer.md:684) says no existing caller takes billing while holding the account lock. But `startDomainPurchase` takes `planLock` at [domainbuy.go:131](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/internal/console/domainbuy.go:131), then `holdBilling` at line 165. With plans enabled, `planLock` **is** the account lock. Deletion holds billing while calling `deleteAccountNow` ([ownership.go:139](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/internal/console/ownership.go:139)); the proposed change then waits for the account lock.

   Reachable sequence: deletion passes its initial empty-account check and acquires billing; a concurrent app create completes; a domain purchase acquires the account lock and waits for billing; deletion waits for the account lock before reaching its second app check. Both requests remain blocked.

   **Fix:** enforce one lock order across retirement and deletion, or use a dedicated platform lifecycle lock shared by customer creation and platform deletion. Add a deterministic interleaving test covering domain purchase; the proposed tests cover only customer creation.

2. **P2 — Tasks 4, 7: ended generations remain “live” to credential management.**  
   **Invariant:** credential listing, rotation and name reuse must agree with authentication about ended credentials.

   [Task 4:391](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/docs/superpowers/plans/2026-11-19-platform-accounts-1-platform-layer.md:391) drops the token sweep without adapting the existing management queries. `ServicePrincipals` lists rows using only `revoked_at = 0` ([svcprincipal.go:456](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/internal/console/svcprincipal.go:456)); rotation uses the same condition and preserves the generation (line 491). Minting checks the old row’s name at line 422, backed by the [unique index](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-platform-accounts/internal/console/authstore.go:326).

   After revoke and re-grant, `cms` still appears live. Rotating it succeeds but returns a token that always gets 401; creating a replacement named `cms` fails as already taken.

   **Fix:** define management behavior for ended generations. Retain generation checks for authorization, but retire obsolete platform-role rows or explicitly handle them in listing, rotation and name reservation. Test revoke → re-grant → list/rotate/recreate with the same name.

NOT READY