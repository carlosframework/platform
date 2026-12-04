# Review findings: instance senders spec, round 3 (Astra, gpt-6-astra, on 456201938)

- **R2 P1-1 — Partly resolved:** tenant-association writes are gone, but the existing domain-removal admission closure still exceeds `(account, app)`. Carried below.
- **R2 P1-2 — Resolved:** removing `Tenants` preserves today’s account-tenant disassociation.
- **R2 P1-3 — Resolved:** decision 15 retains durable reservation and release information until cleanup finishes.
- **R2 P1-4 — Resolved:** `InstancesPause` removes the instance-list dependency from plan enforcement; switches and teardown require strict reads.
- **R2 P2-5 — Resolved:** the app-domain removal guard moves into slice 1.
- **R2 P2-6 — Resolved:** cutting instance tenants removes the migration requirement.

Reviewed `4562019385474245a043cb15a364beee70175847`, limited to revision 3 and outstanding findings, against main `43dce353f`. No files changed, subagents spawned or tests run.

1. **P1 — Decision 14 / sender deletion: single-app admission still cannot execute the existing domain-removal path.**

   **Evidence:** the spec declares `(account, app)` complete at lines 125 and 161–163, and retains `RemoveDomain`’s removal rules at line 124. However, `RemoveDomain` requests `Apps: [app], Domain: domain, Refresh: true` at `internal/mail/walk.go:2365`. The refresh closure includes other verified domains belonging to that app and all their members (`internal/mail/claim_gate.go:302–357`). Nested admission refuses any additional app at `claim_gate.go:389–395`. Removal also explicitly calls `RefreshPolicies` at `walk.go:2042`.

   **Failure scenario:** app A shares an existing verified domain with B, which decision 5 still permits. A’s instance owns a separate, exclusive domain. Deleting that instance sender under A-only admission invokes the removal path, whose refresh closure includes B. It fails with `ErrClaimMailPending`. Neither the tenant cut nor refusing address grants on shared domains prevents this case.

   **Fix:** specify an instance-owned domain removal path that does not invoke app IAM-policy refresh or its admission closure, and test it through production wrappers with A also holding an unrelated shared domain. Alternatively, refuse that app configuration before creating instance-owned domains.

   **Fault family:** resource ownership must be understood by every authorization boundary. **Carries R2 P1-1.**

2. **P2 — Decisions 3 and 9 / §6: preserving tenant selection requires an explicit change to the send path.**

   **Evidence:** instance `TenantARN` is always empty (spec line 114), while the selected instance becomes “the sender” for subsequent steps (lines 195–199). Today `admit` returns that selected record in `decision.sender` (`internal/mailer/policy.go:227`), and `sendInput` includes `TenantName` only when `d.sender.TenantARN` is nonempty (`internal/mailer/ses.go:86–87`).

   **Failure scenario:** following the new selection logic while retaining today’s send construction omits `TenantName` for every instance send, despite decision 9 promising the app sender’s tenant.

   **Fix:** explicitly carry tenant selection from the app sender separately from the instance record used for authorization and limits. Add a fake-SES assertion that an instance with empty `TenantARN` sends with the app’s account tenant.

   **Fault family:** transport must preserve the selected enforcement resources.

3. **P2 — Decisions 6 and 15: the sharing refusal omits pending reservations.**

   **Evidence:** decision 6 refuses another app’s domain addition only when an address **grant** exists (spec line 117). Decision 15 introduces durable `Reserving` state and completes it during recovery (line 126). The domain-removal refusal expressly covers grants, reservations and releases (line 124); the sharing refusal does not. Existing app-domain addition adds membership at `internal/mail/walk.go:221`.

   **Failure scenario:** A persists a reservation but does not finish granting it. After recovery of the failed operation permits further work, B adds the domain because no completed grant exists. A’s specified reservation recovery can then publish the grant on a now-shared domain.

   **Fix:** make the sharing guard inspect `Grant.Addresses`, `Reserving` and `Releasing` using a strict inventory under the gate. Include domain sharing in decision 15’s failure-injection scenarios.

   **Fault family:** exclusive ownership must hold throughout recoverable transitions.

No P3 findings. The sole P1 has one cause: the existing refresh admission closure. Refusing apps with shared-domain dependencies up front, or cutting instance-owned domains while landing the address-only slice, removes that case. No fourth review round is authorized.

**NOT READY**