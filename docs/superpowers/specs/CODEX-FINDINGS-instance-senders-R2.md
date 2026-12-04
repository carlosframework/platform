# Review findings: instance senders spec, round 2 (Astra, gpt-6-astra, on 6bb283e9a)

Reviewed `6bb283e9a3f23be359c15ca0acc68b598c936980` against `origin/main` `43dce353f9c1e3ca6b28f0abb2091e4e61fd0fab`. No files changed, subagents spawned or tests run.

Round 1 disposition:

- **P1-1 — Resolved:** decision 11 specifies SES-safe encoding and attribution decoding.
- **P1-2 — Resolved:** the atomic per-instance flag and persistent pause make the existing mailer refuse after its normal cache expiry.
- **P1-3 — Partly resolved:** classifier and tenant resolution are addressed; shared-domain admission remains incomplete. Carried as P1 below.
- **P1-4 — Resolved:** decision 6 uses the same canonical address for uniqueness and authorization.
- **P1-5 — Partly resolved:** new associations have an explicit removal order, but legacy associations lack a compatible reading. Carried as P1 below.
- **P2-6 — Resolved:** app sharing is preserved, with account-wide address uniqueness.
- **P2-7 — Resolved:** §6 names the required projection fields and parity tests.
- **P2-8 — Resolved:** decision 13 explicitly removes the caller-index reservation, with an ownership check.

1. **P1 — Decision 14 / §5: holding the mail gate does not admit every owner of a shared identity.**

   **Evidence:** §5 specifies scope `(account, app)` at spec lines 146–148. The backend resolves every domain member plus the claim’s original app at `internal/console/claim_backends.go:440–449,468–476`. `internal/hostops/mutation_classifier.go:372–379` requires authority for **each** resulting scope. Nested admission cannot widen the original set: `internal/mail/claim_gate.go:389–400`.

   **Failure:** apps A and B share a domain, which decision 5 expressly preserves. Creating or adding an address grant for A’s instance in slice 3 associates A’s tenant with that identity and updates its `Tenants`. Admission for A alone cannot authorize the operation involving A and B. The revised name resolver does not fix this.

   **Fix:** specify the complete admission set before effects: all persisted domain members, the claim app, and the sender’s app, across every identity touched by create, address-add and delete. Exercise shared-domain operations through the production wrappers, including nested teardown.

   **Fault family:** resource ownership must be understood by every authorization boundary. **Carries R1 P1-3.**

2. **P1 — Decisions 7 and 13: `Tenants` has no legacy default, so existing domains cannot be removed.**

   **Evidence:** decision 13 replaces account-only disassociation with iteration over `Tenants` (spec line 110). Existing `RegionState` has no such field (`internal/mail/domain.go:43–55`), yet existing provisioning associates the account tenant (`internal/mail/walk.go:354–374`). Removal currently explicitly disassociates that tenant before deleting the identity (`walk.go:1669–1676`).

   **Failure:** an existing domain decodes with empty `Tenants`. The proposed removal performs no disassociation, then SES refuses identity deletion because the account association still exists. Claim release remains unreached. AWS documents that associations must be removed before deleting associated resources: [https://docs.aws.amazon.com/ses/latest/dg/tenants.html](https://docs.aws.amazon.com/ses/latest/dg/tenants.html).

   **Fix:** define a backward-compatible effective association set that includes legacy account associations, or require a verified migration before changing removal. Preserve that inventory when `EnsureDomain` rebuilds `RegionState` at `walk.go:345–349`. Test removal of actual pre-change JSON and an ordinary domain re-ensure followed by removal.

   **Fault family:** resource deletion must account for every live association. **Carries R1 P1-5.**

3. **P1 — Decisions 6 and 13: address cleanup loses its retry information before deleting the reservation.**

   **Evidence:** decision 6 creates the account-level index **before** the grant (spec line 103); decision 13 removes the grant **before** deleting its index and retries by walking the remaining grants (line 110). Sender records lie inside the app prefix, while the proposed address index lies outside it (`internal/mail/sender.go:146–153`).

   **Failure:** removal persists the grant deletion, then index deletion fails. On retry, the address is no longer among the sender’s grants. Cleanup can delete the sender record while leaving an account-wide reservation that permanently refuses another sender. Creation has the corresponding gap if index creation succeeds but grant persistence fails.

   **Fix:** retain a durable pending-address inventory until both operations finish, or perform a strict owner-scoped index sweep during recovery and sender deletion. Specify ownership-checked deletion and recovery for both create-before-grant and revoke-before-index failures.

   **Fault family:** every global reservation needs a durable owner-scoped recovery path.

4. **P1 — §4’s existing-reader claim: `ListSenders` does not reliably return every instance sender.**

   **Evidence:** the spec says the plan pause reaches every instance through existing `ListSenders` (lines 119–121). That function silently skips a non-app sender whose read fails or whose JSON cannot decode (`internal/mail/mail.go:337–346`). The plan pause relies on this listing (`internal/console/planmail.go:95–109`).

   **Failure:** after the account reaches its plan limit, a transient read failure for one instance sender makes enforcement omit it without reporting an incomplete inventory. That sender remains unpaused and can continue sending from a mailer with a readable or cached record. The same listing is unsuitable for the proposed “any sender exists” and exhaustive teardown checks.

   **Fix:** require a strict sender inventory for account enforcement, mode transitions and teardown. A listed-but-unreadable sender must prevent a successful completeness result. Add a test injecting a read failure for one non-app sender.

   **Fault family:** decisions requiring complete ownership or enforcement inventories must fail closed on incomplete reads.

5. **P2 — §9: slice 1 defers an address dependency guard to slice 2.**

   **Evidence:** slice 1 enables address grants (spec lines 290–298), but the app-domain removal refusal is assigned to slice 2 (lines 299–302). Existing removal checks only the app’s declared From (`internal/mail/walk.go:2006–2013`) before detaching the domain.

   **Failure:** during slice 1, an instance uses an address on a secondary app domain. Removing that domain succeeds and breaks the instance’s sending, contrary to decision 13’s dependency refusal.

   **Fix:** move the app-domain removal guard into slice 1, together with the address grant and revoke operations.

   **Fault family:** each shipped slice must preserve the dependencies it introduces.

6. **P2 — §9 slice 3: existing instance senders have no tenant migration.**

   **Evidence:** slices 1 and 2 deliberately use the account tenant. Slice 3 specifies association on create, verify and address grant, but no transition for existing senders (spec lines 295,303–308). Decision 9 creates the tenant at sender creation (line 106).

   **Failure:** the canary sender created in slice 1 can reach slice 3 without another create, verify or grant operation. Its existing grants never acquire the promised tenant associations or tenant selection.

   **Fix:** specify an idempotent migration for existing instance senders. Reserve and create the tenant, associate all current resources, then publish `TenantName` only after those operations succeed. Define interruption and retry behavior.

   **Fault family:** rollout must migrate existing authority before selecting its new enforcement resources.

The authorization and association families now recur across rounds 1 and 2. Under stopping rule 2, choose a narrower supported case—such as refusing shared-domain instance associations—or centralize the ownership and association invariants with guard tests before another fix round. No P3 findings.

**NOT READY**