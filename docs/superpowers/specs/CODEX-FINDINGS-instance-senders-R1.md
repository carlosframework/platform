# Review findings: instance senders spec, round 1 (Astra, gpt-6-astra, on cf3a28e4a)

Reviewed `cf3a28e4a2b0fe511fff6174f12dade0c422886c` against `43dce353f`. No files changed, subagents spawned or tests run.

1. **P1 — Decision 10 / §6: instance IDs are not valid SES message-tag values.**

   `InstanceID("alice.keymail.dev")` returns that hostname unchanged ([provision.go:3263](internal/provision/provision.go:3263)). Decision 10 puts it directly in `sender=<id>`, replacing the current literal `app` at [ses.go:83](internal/mailer/ses.go:83). SES message-tag values exclude periods. This is documented both in the pinned SDK’s `types.go:2065–2069` and [https://docs.aws.amazon.com/ses/latest/APIReference-V2/API_MessageTag.html](https://docs.aws.amazon.com/ses/latest/APIReference-V2/API_MessageTag.html).

   **Failure:** ordinary hostname-backed senders reach SES with an invalid tag and cannot send. Merely encoding the outgoing tag also breaks attribution: `SenderOfCaller` currently returns the tag unchanged as the sender record ID ([sender.go:513](internal/mail/sender.go:513)).

   **Fix:** define a collision-free SES-safe encoding and its inverse in the trusted-mailer attribution branch. Test short dotted hosts, long hashed IDs, malformed encodings and attribution back to the original record.

   **Fault family:** sender identity must survive transport and attribution unchanged.

2. **P1 — Decision 2 / §9 slice 1: enabling per-instance mode has no mailer-version precondition.**

   The existing mailer reads `PerInstance` into `SenderView`, but `admit` never branches on it: it selects the app sender, checks its grant and charges `…/app` ([policy.go:137](internal/mailer/policy.go:137), `:173–196`). The proposed switch checks submission and removal of the app IAM user, neither of which proves the running mailer understands instance senders.

   **Failure:** the console enables per-instance mode while a serving box still runs the current mailer. An instance without a sender—or with only one exact address—can continue sending through the app grant. This is additional to the explicitly accepted same-box residual.

   **Fix:** require verified deployment of a supporting mailer before enabling the switch, covering every eligible serving box and subsequent placement/rollback. Alternatively, specify a compatibility pause that makes old mailers refuse, with a rollout procedure that proves it is effective before enabling instance sends.

   **Fault family:** every serving enforcement point must understand the isolation switch.

3. **P1 — Decisions 7 and 9 / §5: the existing authority boundaries reject the new resource shapes.**

   Holding `ClaimMailStore`’s gate does not resolve these two incompatibilities:

   - A new instance-owned domain has empty `Apps`. The storage classifier reads only `Apps` ([mutation_classifier.go:295](internal/hostops/mutation_classifier.go:295)); `ownerUnion` rejects a `Put` with no owners at `:248`. The proposed `Senders` field therefore produces `ErrIdentity`.
   - `EnsureTenant` and tenant-resource associations resolve tenant names exclusively through `TenantName(account)` ([claim_backends.go:595](internal/console/claim_backends.go:595), `:604`). An instance tenant produced by `SenderNames` matches none of those names (`:493–504`), and the authorization boundary rejects the empty scope (`:55`).

   **Failure:** slice 2 cannot persist its first instance-owned domain; slice 3 cannot create or associate its first instance tenant through the prescribed production path.

   **Fix:** explicitly include the storage classifier, backend authorization and gate admission readers in these slices. Resolve `Senders` to validated app ownership, and authorize instance tenant names by exact forward derivation from their owning sender. Preserve the existing account-tenant path and add tests through the guarded production wrappers.

   **Fault family:** resource ownership must be understood by every authorization boundary.

4. **P1 — Decisions 6 and 8: address uniqueness uses a different equality rule from sending.**

   Decision 6 indexes the supplied `<address>`; decision 8 compares grants case-insensitively ([spec:96–98](docs/superpowers/specs/2026-11-30-instance-senders-on-submission-design.md:96)). No canonicalization is specified. The existing mailer also deliberately accepts case-insensitive envelope/header equality ([policy.go:283](internal/mailer/policy.go:283)).

   **Failure:** A claims `Paul@keymail.dev`; B claims `paul@keymail.dev`. Their create-only keys differ, but both grants authorize the same From address. Serializing the writes does not prevent this.

   **Fix:** define one validated canonical address representation before constructing any index key or grant. Use it for create, lookup, revoke and cleanup. Test conflicting case variants through both create-with-addresses and address-add.

   **Fault family:** uniqueness and authorization must use the same address equivalence.

5. **P1 — Decisions 9 and 13: domain removal does not account for instance-tenant associations.**

   The reused removal path disassociates only `TenantName(acct)`, then calls `DeleteIdentity` ([walk.go:1669](internal/mail/walk.go:1669)). Decision 9 adds associations to instance tenants, while decision 13 releases domains **before** deleting the instance tenant.

   **Failure:** removing an instance sender with an owned domain reaches identity deletion while its instance-tenant association still exists. SES refuses; claim release and tenant deletion remain unreached. Likewise, removing an app-owned domain used by address grants encounters associations belonging to those instance tenants. AWS explicitly requires removing associations before deleting the resource: [https://docs.aws.amazon.com/ses/latest/dg/tenants.html](https://docs.aws.amazon.com/ses/latest/dg/tenants.html).

   **Fix:** specify association ownership and removal order for owned domains and shared address identities. Disassociate the relevant instance tenant before deleting an owned identity. For app-domain removal, either refuse while address grants reference it or explicitly revoke those grants and associations first. Require retry-safe cleanup and tests with a fake that rejects deletion of associated identities.

   **Fault family:** resource deletion must account for every live association.

6. **P2 — Decision 5 / wire compatibility: existing shared domains have no migration policy.**

   Current code intentionally supports multiple apps on one domain: `EnsureDomain` adds the app at [walk.go:221](internal/mail/walk.go:221), and [walk_domain_test.go:117](internal/mail/walk_domain_test.go:117) pins that behavior. The claim’s `App` records its first claimant, not its complete owner set ([domainclaim.go:162](internal/mail/domainclaim.go:162)).

   **Failure:** adding an absent-as-`app` sender field does not establish exclusive ownership for existing `Apps=[A,B]` records. B’s formerly idempotent domain-add becomes a refusal, while its existing grant remains usable. App-local address indexes can also allocate the same address independently under those shared grants.

   **Fix:** state a grandfathering or migration policy. Refuse transition to exclusive instance ownership until legacy references are resolved, and define the address-uniqueness scope for shared legacy domains. Cover `claimDomain`, `takeLapsedClaim`, verification and release consistently.

   **Fault family:** ownership migration must preserve or explicitly retire existing authority.

7. **P2 — Decisions 3 and 9 / §6: the mailer’s wire projection is missing required additions.**

   `SenderView` has no `Scope`, `Host` or `TenantName`; `GrantView` has no `Addresses` ([mailwire.go:83](internal/mailwire/mailwire.go:83), `:99`). The spec explicitly extends `DomainView`, but does not give the corresponding sender-view changes.

   **Failure:** changing `mail.Sender` alone leaves the mailer unable to perform the specified scope/host checks, address authorization or tenant selection.

   **Fix:** list these projection fields and their exact JSON names, placing scope/host/addresses in slice 1 and tenant name in slice 3. Extend wire-parity tests to decode actual persisted sender JSON and verify legacy defaults.

   **Fault family:** persisted authority and enforcement projections must agree.

8. **P2 — Decision 13: deletion omits the caller-index reservation created by decision 9.**

   `ResolveSenderNames` writes a global caller index ([sender.go:458](internal/mail/sender.go:458)). These keys lie outside the app prefix and require explicit deletion (`:350–355`). Existing teardown deletes indexes through provisioned IAM users, environments and standalones ([walk.go:1760](internal/mail/walk.go:1760)); all three are empty for the proposed instance sender.

   **Failure:** sender deletion and app purge leave the instance sender’s global name reservation behind.

   **Fix:** explicitly delete the sender-owned caller-index entry after tenant cleanup, with ownership checks and persisted naming information sufficient for retries. Include it in purge/recovery coverage.

   **Fault family:** every global reservation needs an owner-scoped cleanup path.

**NOT READY**