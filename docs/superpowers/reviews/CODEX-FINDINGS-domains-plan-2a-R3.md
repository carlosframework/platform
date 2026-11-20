- R2-1 **P1: resolved** — `ManagedFor` now receives the domain.
- R2-2 **P1: cut** — pointing inherits the existing attach door’s destination admission.
- R2-3 **P1: resolved** — the new blanket claim refusal is removed; retries reach `attachDomain`.
- R2-4 **P1: cut** — buying and purchase advancement stop while `HostClaim` is enabled.
- R2-5 **P2: resolved** — the test now expects `1 + N` claim listings.
- R2-6 **P2: cut** — extra names are deferred; the pointed set contains only apex and `www`.
- R2-7 **P2: resolved** — backfill completion is recorded atomically and tested across reopening.
- R1-5 **P1, previously partly: cut** — extra-name proofs are deferred; retained proofs have the required domain input.
- R1-6 **P1, previously partly: cut** — no automatic detaching or separate destination/retry policy remains.
- R1-8 **P1, previously partly: cut** — armed-gate recovery is removed; app-less revision checks are retained.
- R1-13 **P2, previously partly: resolved** — implementation and request-budget test agree.

Reviewed `1252e9dbc44c9ee80277cb602ff9eb80a1376faf`, round 3 of 3. Both authority commits are ancestors. No files changed, subagents spawned or tests run.

1. **P1 — Task 4: an “app gone” completion can retain a partially attached claim.**

   [Plan:149](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/docs/superpowers/plans/2026-11-19-domain-registration-2a-account-domains.md:149) clears the managed DNS set and finishes with an empty `App` when the original app is in Trash. It specifies no cleanup of attachment already completed.

   **Failure:** apex attachment succeeds, `www` attachment fails, and the purchase remains `captured`. This is an existing supported intermediate state ([domainbuy.go:584](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainbuy.go:584)). The owner then trashes the app. Trash writes the marker and updates the app row without releasing its claims ([appsettings.go:1454](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/appsettings.go:1454)). On retry, Task 4 clears DNS and declares the purchase unpointed, but the apex remains claimed by the trashed app. Pointing at another app consequently refuses.

   **Fix:** specify retryable cleanup of this purchase’s existing apex/`www` attachments, including any first-route records, before clearing `App` and declaring `done`. Preserve other holders’ claims. Test partial attach → Trash → completion, including cleanup failure and retry.

   **Fault family:** an unpointed terminal purchase must have no remaining attachment effects.

2. **P1 — Task 6: legacy purge paths bypass the new claim cleanup.**

   [Plan:203](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/docs/superpowers/plans/2026-11-19-domain-registration-2a-account-domains.md:203) puts cleanup only inside `purgeAppWithLifetimes`. However, `HostClaim` being off does not imply lifetimes are on ([lifetimes.go:155](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/lifetimes.go:155)).

   **Failure:** before lifetime cutover, the purge door calls `release.PurgeApp` directly ([ownership.go:568](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/ownership.go:568)); the trash sweep and expiry pass likewise take legacy branches ([lifetimes_purge.go:244](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/lifetimes_purge.go:244), [expirypass.go:247](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/expirypass.go:247)). They remove the marker and app row while leaving domain claims behind. C2 and “point after purge” still fail in that supported mode.

   **Fix:** cover every supported purge branch with the same claim-cleanup-before-marker ordering, or explicitly refuse affected purges before destructive work when lifetimes are off. Test both modes.

   **Fault family:** every completed purge must release its custom-domain claims before surrendering retry evidence.

3. **P1 — Task 2: `domain_meta` is missing from the SQL gate classification.**

   [Plan:93–94](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/docs/superpowers/plans/2026-11-19-domain-registration-2a-account-domains.md:93) classifies `domain_saved_contacts` and changes `domain_purchases`, then introduces another table, `domain_meta`, without classifying it.

   **Failure:** implementing those instructions makes gate arming fail: `claimSQLCensus` rejects every unclassified table ([store_gate.go:401](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/store_gate.go:401)). `TestClaimSQLTableCensus` therefore fails as well ([store_gate_test.go:687](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/store_gate_test.go:687)). Disabling purchases under `HostClaim` does not remove this schema requirement.

   **Fix:** explicitly classify `domain_meta` as NonApp migration bookkeeping and include it in the gated-store migration check.

   **Fault family:** every migrated table must have an enforced SQL-gate classification.

4. **P1 — Task 4: the proposed `purchaseContact` type conflicts with an existing test helper.**

   The exact type introduced at [plan:133](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/docs/superpowers/plans/2026-11-19-domain-registration-2a-account-domains.md:133) already exists as a function name in the same package: [domainbuy_test.go:61](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainbuy_test.go:61).

   **Failure:** adding the prescribed type makes the console test package fail to compile with a redeclaration. Wrapping existing contact arguments in the new type does not remove the conflicting helper declaration.

   **Fix:** name the new type `purchaseContactSelection`, or explicitly rename the existing helper and all its callers.

   **Fault family:** planned interfaces must compile alongside the existing package and tests.

5. **P2 — Tasks 7 and 10: the pointing API has contradictory permission instructions.**

   [Plan:233](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/docs/superpowers/plans/2026-11-19-domain-registration-2a-account-domains.md:233) says to copy the attach API gate. Global Constraints require owner-only pointing, and Task 10 says its APIs are person-only.

   The existing attach API deliberately accepts service credentials: its route permits `Publish` and `Instance` roles ([routedecls.go:830](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/routedecls.go:830)); `domainsGate` establishes app access and rate limits without requiring an owner/person ([apidomains.go:267](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/apidomains.go:267)).

   **Failure:** copying that gate admits callers the plan elsewhere excludes. Implementing owner/person-only access instead contradicts the literal “same gate” instruction.

   **Fix:** distinguish destination admission from caller permissions. Explicitly require `apiPerson`, account owner, app membership and `domainBuyReady` for pointing, with a service-closed route registration and API-specific permission tests.

   **Fault family:** browser and API permissions for managing a bought zone must agree.

6. **P2 — Tasks 4 and 9: explicitly migrate Checkout’s app-bound return URL.**

   Task 9 specifies new pages and old-route redirects ([plan:275](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/docs/superpowers/plans/2026-11-19-domain-registration-2a-account-domains.md:275)), but does not identify the URL producer embedded in prepared payment requests.

   Checkout still builds both return URLs through `domainPurchaseURL` ([domainbuy.go:384](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/domainbuy.go:384)), whose path requires an app ([appdomainbuy.go:83](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/appdomainbuy.go:83)).

   **Failure:** retaining that producer for `--not-yet` generates `/apps//domains/purchases/...`, which cannot match the promised old app-route redirect. Previously prepared Checkouts also retain their old app paths after the app disappears.

   **Fix:** explicitly change new Checkout return URLs to the account purchase path. Require old purchase redirects to authenticate the account/purchase without requiring the original app to remain live. Test both app-less Checkout URLs and a legacy Checkout return after purge.

   **Fault family:** purchase navigation must survive absence or deletion of the chosen app.

7. **P3 — Follow-up only: the existing alias attach path can race purge.**

   Alias attachment writes through `attachDomainClaim` without the app lifecycle lock ([claim_alias.go:42](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/claim_alias.go:42)); purge holds that lock ([ownership.go:426](/home/paulca/.cache/tmp/claude-1001/domains-plan-2/internal/console/ownership.go:426)).

   **Failure:** purge can pass its cleanup while a previously admitted alias attach subsequently writes a claim.

   **Fix:** track shared lifecycle exclusion and revalidation for the existing attach door separately. This does not block this plan under Paul’s cut.

   **Fault family:** attachment authority must remain valid through the claim write.

The P1s do **not** share one cause. Findings 1–2 concern incomplete lifecycle cleanup; findings 3–4 are independent schema and compilation failures. Refusing legacy-mode purges would remove finding 2’s case. Cutting purchase-time attachment and completing every purchase unpointed would remove finding 1’s case. Neither cut fixes the schema or naming defects.

Round 3 is exhausted; a fourth review requires Paul’s go.

**NOT READY**