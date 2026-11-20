Reviewed `d6352683aeb241bbd716327f0f2b06fad49272af`, round 1 of 3. Both authorities are ancestors of this commit. No files changed; no tests run.

1. **P1 — Tasks 2 and 4: bind each purchase to an immutable contact version.**

   Task 4, line 131 takes `Registrant` from the saved contact *at registration time*, although registration uses the previously stored `OwnerHandle` ([domainbuy.go:698](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainbuy.go:698)). Editing the contact between Checkout and registration therefore records a different registrant from the one submitted to the registrar. Removing it leaves no specified way to finish.

   There is also a race: `EnsureContact` starts for contact A; an edit replaces A with B and clears its handle; `UseSavedContact` then installs A’s handle on B because the handle is empty. The next purchase silently registers using A.

   **Fix:** freeze the contact and its version in the purchase before Checkout, persist the corresponding handle there, and build the registration snapshot from that purchase. Make handle writeback conditional on the saved contact still having the same version. Test edits and removals while registration or contact creation is paused.

   **Fault family:** R12, contact data and registrar-handle identity must remain bound.

2. **P1 — Tasks 2 and 4: existing purchases have no migration or fallback for `ContactID`.**

   Task 2, line 86 migrates saved contacts and selected registration snapshots, but never populates existing purchases’ new `ContactID`. Existing journals contain `Contact` and `OwnerHandle` ([domainstore.go:36](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainstore.go:36)). Task 4 nevertheless requires saved-contact lookup during Checkout and registration.

   A purchase awaiting contact creation or registration when this ships cannot follow that instruction. Existing registration rows in `registered` or crash-interrupted `registering` states are also excluded from the snapshot backfill; retrying `registeredPurchase` accepts the existing row without updating it ([domainbuy.go:738](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainbuy.go:738)).

   **Fix:** specify a legacy-journal path using its frozen contact and handle, plus backfill for every existing registration with matching purchase evidence. Test migration and completion from each non-terminal state, including the insert-before-state-update crash window.

   **Fault family:** persisted purchase compatibility across deployment.

3. **P1 — Task 6: releasing claims after deleting the app’s rows is not retryable.**

   Line 183 places claim cleanup after the app’s rows disappear. Today `purgeAppWithLifetimes` finishes by sweeping the bucket, including the trash marker ([lifetimes_purge.go:94](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/lifetimes_purge.go:94)); its caller deletes the app row afterwards ([ownership.go:605](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/ownership.go:605)). A subsequent purge requires that marker and returns `ErrNotTrashed` without it ([trash.go:178](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/release/trash.go:178)).

   If claim deletion fails at the proposed point, the retry has lost its admission evidence and name reservation.

   **Fix:** retire serving records first, release the matching custom-domain claims while retaining the trash marker and app row, then remove the marker and row. Specify the ordering for every caller and test failure after one successful claim deletion.

   **Fault family:** purge must retain durable retry evidence until cleanup completes.

4. **P1 — Tasks 4 and 6: account deletion can race purchase creation.**

   The new refusal checks existing purchases, but `startDomainPurchase` releases the billing hold before inserting its purchase ([domainbuy.go:207](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainbuy.go:207)). Account deletion holds that billing lock through deletion ([ownership.go:139](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/ownership.go:139)) and writes the bucket tombstone before its final SQL check ([ownership.go:202](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/ownership.go:202)).

   With app-less purchases, an otherwise deletable account can pass both count checks in the gap. The purchase can then be inserted after deletion, or make the final SQL refusal happen only after the account was tombstoned.

   **Fix:** hold retirement exclusion through durable purchase creation, rechecking account validity under that exclusion. Keep the transaction-level refusal. Add an interleaving test paused immediately before purchase insertion.

   **Fault family:** account retirement must exclude new financial obligations.

5. **P1 — Tasks 3 and 7: added addresses cannot complete ownership proof.**

   Task 7 adds an alias and calls attach, but does not specify publishing that address’s challenge TXT. Attach checks proof for the exact hostname ([domainpolicy.go:300](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainpolicy.go:300)). The current adapter explicitly rejects TXT records other than apex and `www` challenges ([zonehost.go:89](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/zonehost/zonehost.go:89)).

   With `DomainProof` enabled, `docs.example.com` stays pending indefinitely. Merely adding its TXT to Task 7 would instead make `SetManaged` fail validation.

   **Fix:** extend validation and managed-record ownership to the supported extra-name challenges, publish them before attach, and preserve existing names and proofs on subsequent replacements. Specify how adding an address to an unpointed zone obtains the apex targets required by Task 3. Test both cases with proof enabled.

   **Fault family:** managed DNS must supply the proof required by attach.

6. **P1 — Task 7: reject an unsuitable destination before detaching working addresses.**

   Line 204 checks only that the target belongs to `AppsIn`, then detaches the old claims before invoking attach. `AppsIn` excludes Trash but includes linked and temporary apps ([store.go:2060](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/store.go:2060)); attach refuses those destinations ([domainattach.go:134](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainattach.go:134)).

   Pointing a working domain at such an app therefore removes its working bindings and then returns a predictable refusal.

   **Fix:** specify shared destination admission before any detach or DNS write, with lifecycle revalidation under the appropriate locks. Define recovery for failures after destructive work starts. Test that linked and temporary destinations leave existing claims and DNS untouched.

   **Fault family:** a refused move must not destroy the current working binding.

7. **P1 — Tasks 4 and 7: the proposed mutex excludes the purchase worker.**

   A registration becomes visible before capture ([domainbuy.go:738](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainbuy.go:738)). Task 7 allows pointing any registration and locks only pointing/address calls. The purchase worker subsequently attaches using its stored app ([domainbuy.go:579](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainbuy.go:579)).

   An owner can point the domain at B while its purchase still targets A. Completion then repeatedly conflicts with B. If A goes away, Task 4 instead clears the zone after the successful point to B.

   **Fix:** define one authority for the desired binding. The smallest change is to refuse pointing/address changes while the purchase is non-terminal, checking that condition under exclusion shared with purchase completion. Test a paused `registered` purchase and a concurrent point request.

   **Fault family:** purchase completion and manual pointing must not issue conflicting changes.

8. **P1 — Task 4: the journal still depends on an app that may have disappeared.**

   Line 133 retains the app mutation for non-empty `App`, including the transition that clears a gone app. That mutation requires the app’s identity before invoking its callback ([app_mutation_runner.go:64](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/hostops/app_mutation_runner.go:64)). A purged app cannot provide it. `FreeWhenNoApp` does not authorize updating the old non-empty row: the SQL gate checks both OLD and NEW ([store_gate.go:646](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/store_gate.go:646)).

   The empty-app instruction also bypasses the current journal re-read and revision check ([domainbuy.go:424](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainbuy.go:424)), allowing stale work to reach external effects before its eventual CAS fails.

   **Fix:** specify account-owned journal mutation authority independently of app admission, preserving the account and revision checks. Keep app authority around actual attachment. Test gone-app completion with the SQL gate armed and stale app-less snapshots producing no effects.

   **Fault family:** purchase-journal authority must survive app lifecycle changes without weakening stale-work rejection.

9. **P1 — Tasks 8–12: required parity and source-census updates are missing.**

   Task 9 lists `docs/parity.md` as a register, but the authoritative input is `parity/parity.tsv`. New browser routes without rows fail [parity_test.go:48](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/parity_test.go:48); editing the generated page directly fails [repo_test.go:94](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/parity/repo_test.go:94).

   Task 10 also changes root-package source, but Task 12 supplies no census proposal or approval step. The census rejects changed source envelopes ([plan14_root_reads_test.go:677](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/provision/plan14_root_reads_test.go:677)).

   **Fix:** explicitly include parity rows, command projection generation, relevant CLI documentation, and their targeted checks. Add the census card, claims, proposal and independent approval to the landing sequence.

   **Fault family:** implementation must satisfy the enforced route and source inventories.

10. **P2 — Task 10: separate domain-list access from buying readiness.**

    Line 267 imports `domainBuyAPIGate` checks while making listing available to members. That gate also requires `domainBuyReady` ([apidomainbuy.go:24](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/apidomainbuy.go:24)). Consequently, an account with domains registered elsewhere receives 404 from the new CLI overview on a deployment without buying configured.

    **Fix:** define the member/person read gate separately; apply buying readiness to purchase operations. Test listing with buying disabled.

    **Fault family:** account-domain visibility must not depend on registrar configuration.

11. **P2 — Task 5 / Review Focus 4: the expected registrable domain is wrong.**

    Line 37 requires `shop.example.co.uk` to remain its own card, while line 165 requires `EffectiveTLDPlusOne`. The pinned implementation returns one label above `co.uk`, namely `example.co.uk` ([list.go:173](/home/paulca/go/pkg/mod/golang.org/x/net@v0.62.0/publicsuffix/list.go:173)).

    **Fix:** correct the example and test expectation to `example.co.uk`, retaining `shop.example.co.uk` as its address.

    **Fault family:** grouping must follow the approved public-suffix rule.

12. **P2 — Task 10: define immediate CLI completion for unpointed purchases.**

    The current waiter remains active after `done` until `domain_state == live`, then eventually prints the background-completion message ([domains_buy_cli.go:291](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/domains_buy_cli.go:291)). A successful `--not-yet` purchase can never reach that state.

    **Fix:** make `done` with empty `App` an immediate successful terminal result with the approved unpointed message. Test both explicit “Not yet” and `app_gone`.

    **Fault family:** CLI completion must reflect the purchase’s intended terminal state.

13. **P2 — Global Constraints / Task 5: the cache does not eliminate bucket listings.**

    Line 27 promises no fresh bucket list per request. `ListWithUnread` performs `ListMod` on every call ([claimcache.go:147](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/domains/claimcache.go:147)). Calling `settingsDomains` once per app adds further claim listings and alias/warm reads ([appsettings.go:791](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/appsettings.go:791)).

    **Fix:** specify a shared snapshot if zero additional requests is required. Otherwise correct the budget and fold claims, readings and warm records once per overview request.

    **Fault family:** request-budget claims must match the actual cache contract.

14. **P2 — Tasks 4, 9 and 10: explicitly replace the remaining legacy-contact readers.**

    Task 2 promises no `domain_contacts` reads after Task 4, but Task 4 limits door edits to `startDomainPurchase` callers. `checkDomainBuy` still obtains its default country from `DomainContact` ([apidomainbuy.go:43](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/apidomainbuy.go:43)); the old browser check also reads it ([appdomainbuy.go:157](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/appdomainbuy.go:157)).

    **Fix:** name every reader’s replacement or removal, including quote-country selection and old POST compatibility. Test that editing/removing the last contact cannot leave quote selection using the obsolete row.

    **Fault family:** saved-contact selection must have one authoritative source.

**NOT READY**