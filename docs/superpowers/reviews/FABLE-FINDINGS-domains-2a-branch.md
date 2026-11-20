# Review: plan-domains-2a whole branch, round 1

Reviewed `40d7a9cf..58830d44`; the worktree tip is af95f0c5, which only adds the brief. Nothing was edited. Census skipped as instructed.

Targeted tests pass for `internal/zonehost/...` and for `internal/console` (`-run 'Domain|SavedContact|Point|ReleaseApp|PurgeApp|DeleteAccount|Registrant|Backfill'`, 85 s). The root-package CLI tests did not run: the sandbox's Go build cache is read-only for that package (`[setup failed]`), so the CLI is reviewed by reading only.

## P1

None found.

## P2

**1. Unpointing batch deletes the apex A sets before the www alias that targets them.**
- **Where:** `internal/zonehost/route53zones/route53.go:264-267`. Deletes are emitted in listing order, and Route 53 lists the apex before `www`.
- **Would Route 53 reject it?** I could not confirm either way. Two doc searches found no referential check on deleting an alias target, and batches are documented as atomic, which suggests order does not matter. `DeleteZone` already emits the same order (`route53.go:~322-328`), but I found no recorded witness of it against a pointed zone.
- **Failure if it does reject:** `finishPurchaseUnpointed` (`domainbuy.go:825`) fails on every pass. A paid purchase whose app is gone stays `captured` forever, alerting at attempt 10.
- **Fix:** emit alias deletes before non-alias deletes in `SetManaged`, and the same in `DeleteZone`. Add a test on batch order, then witness one unpoint on dev before release.
- **Invariant:** a captured purchase always finishes.

**2. App purge frees a bought domain's claims but leaves its zone pointing at the edge.**
- **Where:** `lifetimes_purge.go:100` and the three lifetimes-off branches release the claims; nothing calls `SetManaged(empty)`.
- **Failure:** `CONSOLE_DOMAIN_PROOF` is off by default (`domainpolicy.go:297-302`), and attach admission never reads `domain_registrations`. After a purge, any other account can attach `example.com` and serve on a domain this account registered and pays for. Before this branch the stale claim blocked that.
- **Fix:** in purge, unpoint the zone when a released host is the apex or `www` of one of the account's registrations. That matches §11.4's "no apex or www records until pointed" and the app-gone path. Alternatively, refuse attaching a host under another account's registration.
- **Scope note:** a manual Detach leaves the same state and predates this branch, so I am not reopening the attach door. This is only about what the new purge release adds.

**3. A malformed purchase `details` row stops the console booting (ledger line 64).**
- **Where:** `domainstore.go:256`, in `newestPurchaseContact`, called from `migrateDomains` on every boot while any registration has registrant `'{}'`.
- **Failure:** one bad row is a console crash loop, where it should be one skipped backfill.
- **Fix:** log and skip the row.
- **Invariant:** a data backfill never gates boot.

**4. No test for a first-route claim in purge or in app-gone cleanup (ledger lines 85, 109).**
- **Where:** `releaseDomainHostHeld` has the record-before-claim ordering (`domainattach.go:465-490`) and the `record=false` shortcut under lifetimes.
- **Risk:** this is the only place a route record could outlive its claim, for a host anyone may then claim. Only alias claims are tested.
- **Fix:** add a first-route case to each, including a record-retirement failure that leaves the claim in place.

**5. Two controller-written copy joins have not been through copy review (ledger line 183).**
- The merged buy help line for `--not-yet` and the `cli.md` attach/detach sentence. §11.8 requires review before they ship.

## P3

- **Unpaid domains can be pointed.** `pointBoughtDomain` (`domainpoint.go:129`) needs only a registration row, so a domain whose purchase ended `unpaid` can be pointed and shows as bought. The attach door already allowed this; decide in Plan 3.
- **Personal data outlives its owner's removal.** `domain_contacts` rows stay after the backfill (`domainstore.go:189`), invisible and unremovable. `DeleteAccount` (`ownership.go:842-847`) leaves `domain_saved_contacts`. Delete both. `Store.DomainContact` and `SetDomainContact` now have only test callers.
- **Each purge and demo retirement now lists the whole claims prefix** (`lifetimes_purge.go:338`, `demo_expiry.go:336`). Not steady-state and not per-box, so it passes item 7. At demo volume, list once per pass.
- **Members see the registrant's name** (`accountdomainspage.go:455`). This is the line-132 ruling and §11.6 does not forbid it; noted because the brief's item 4 says registrant data is owners only.
- **Old purchase URLs answer members differently.** `handleAppDomainPurchaseRedirect` gives a member 303 for a real purchase ID and 404 otherwise; the target then 404s. Harmless.
- **Wrong refusal variable.** `buyPayAgain` renders `ref` where it means `qref` (`accountdomainbuy.go:~424`).

## Checked and sound

- **Money flow:** purchases start under the plan lock and billing hold, with the account re-read. Capture happens only from `registered`; registration only after `requires_capture`. Ambiguous answers stay indeterminate. `Unpointing` is durable before the first release. Auto-renew is unchanged from Plan 1 (`AutoRenew: true` on the registration row, cleared on `unpaid`); no renewal code exists yet, and §11.4 says "auto-renew on", so the brief's "auto-renew off" needs your reading.
- **R12:** the contact is frozen in purchase details. `EnsureContact` is always called with an empty handle. Handle write-back is conditional on version and empty handle. Legacy purchases keep their own copy.
- **Account deletion:** the obligations check runs under the billing hold before the tombstone, and again inside the `DeleteAccount` transaction.
- **Security gates:** every new API door calls `apiPerson` with an empty service-role set. Browser POSTs check CSRF. Non-owners get 404. Foreign contact and purchase IDs are indistinguishable from unknown ones. Redirect targets are built from escaped path parts.
- **SQL gate:** the classifications for the two new tables and `FreeWhenNoApp` are correct.

## Minor triage

**Fix before merge:**
- Line 71: Route 53 delete order (P2-1).
- Line 64: backfill failing boot (P2-3).
- Lines 85 and 109: first-route tests (P2-4).
- Line 183: Luna check on the two joins (P2-5).
- Line 135: "in 1 days" / "in 0 days". User-visible and a one-line fix.

**Fix soon, not blocking:**
- Line 111: log when `ReapAccount` reaps an account holding registrations. Needed before renewals.
- Line 114: confirm a demo-claim target cannot hold custom claims.
- Line 110: legacy-branch retry subtest.
- Line 153: the no-app purchase card should link to the domain page.
- Line 156: stale app rows on the purchase card.

**Defer:** every other "minor (deferred)" line: 46-53, 62-63, 65-66, 72-74, 89-90, 96-98, 112-113, 117-118, 126, 136-145, 151-152, 159, 169-172, 184-185.

Sources for the Route 53 question:
- [ChangeResourceRecordSets API reference](https://docs.aws.amazon.com/Route53/latest/APIReference/API_ChangeResourceRecordSets.html)
- [AliasTarget API reference](https://docs.aws.amazon.com/Route53/latest/APIReference/API_AliasTarget.html)
- [Deleting records](https://docs.aws.amazon.com/Route53/latest/DeveloperGuide/resource-record-sets-deleting.html)

**READY AFTER FIXES**
