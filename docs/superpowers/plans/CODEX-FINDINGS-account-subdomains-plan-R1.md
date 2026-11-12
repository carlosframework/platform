Reviewed `a3261cd4f7e790b8468a9e5837c12e862b234cd0` against the approved spec and code. The checkout’s subsequent commit adds only the review brief. No files changed; no tests ran.

1. **P1 — Task 3: the namespace guard does not cover every serving path.**  
   Skipping a claim inside the main loop does not remove it from the `claims` slice passed separately to `deriveInstanceAliases`. That function reconstructs parent ownership from the unfiltered slice ([aliases.go:129](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/domains/aliases.go:129), [aliases.go:782](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/domains/aliases.go:782)). A foreign parent and instance catch-all under a held name can therefore still derive aliases.

   A racing first-route attach also creates an independent provision record ([domainattach.go:270](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/domainattach.go:270)); the edge serves ready routes without consulting namespace ownership ([edge.go:1044](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/edge/edge.go:1044)). Finally, `StartupNoRemoval` preserves existing foreign alias rows even after the new guard rejects their claims ([aliases.go:790](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/domains/aliases.go:790)).

   **Fix:** apply one ownership predicate across all derivations and enforce it at serving time, including direct routes, retained rows, wildcard fallback and remote routing. Add witnesses for a racing first-route attach, foreign instance catch-all and restart with an existing foreign alias. **Fault family:** held namespaces must never serve another account.

2. **P1 — Tasks 3 and 5: incomplete claim reads fail open.**  
   `ClaimCache.List` can return `nil` error while omitting claims whose bodies failed to read; it discards the unread information ([claimcache.go:80](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/domains/claimcache.go:80), [claimcache.go:173](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/domains/claimcache.go:173)). Consequently, a failed namespace GET can erase its protection, overwrite the registry table with a smaller set and allow foreign claims to derive. Checking only listing errors does not handle this.

   Task 5 also explicitly preserves sqid-shaped labels on listing failure. For an allowed name such as `marketx`, the existing `otherAccountsNamespace` lookup finds no account with that sqid and returns false ([domainpolicy.go:186](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/domainpolicy.go:186)).

   **Fix:** carry completeness through namespace reads; distinguish absence from unreadability, preserve established ownership and refuse uncertain admissions. Cover failed LIST and failed GET, including a seven-letter sqid-shaped name. **Fault family:** namespace ownership must not disappear on read failure.

3. **P1 — Task 3: customer fleet boxes cannot see foreign namespace owners.**  
   The fleet store door lists every claim key but returns a claim body only to its owning account ([storedoor.go:957](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/edge/storedoor.go:957), [storedoor.go:979](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/edge/storedoor.go:979)). On account B’s fleet, account A’s namespace therefore never enters `AccountNamespaces`. B’s claim that raced assignment remains eligible for derivation there.

   **Fix:** specify how every serving fleet learns the minimum authoritative namespace information, or conservatively refuses names beneath an opaque namespace key. Test through the actual store door with two accounts. **Fault family:** held namespaces must never serve another account.

4. **P1 — Task 2: `WithAppMutation(account, "")` cannot perform these writes with host claims enabled.**  
   `RunAppMutation` resolves an app identity and refuses an empty result ([app_mutation_runner.go:58](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/hostops/app_mutation_runner.go:58)). Independently, the mutation classifier treats every `domains/` object as app-owned and rejects an empty `App` ([mutation_classifier.go:118](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/hostops/mutation_classifier.go:118), [mutation_classifier.go:265](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/hostops/mutation_classifier.go:265)). The planned DirStore tests bypass both restrictions.

   **Fix:** design an explicit account-level namespace mutation classification and authorized write path; test set/remove through the enabled production boundary. Merely checking whether the runner branches on an empty app is insufficient. **Fault family:** mutation authority must match the record’s ownership scope.

5. **P1 — Tasks 3–4: changing the namespace table does not trigger wildcard refresh.**  
   The plan adds storage methods but no fingerprint contribution. Existing wildcard tables explicitly participate in `Registry.Fingerprint` because refresh depends on reload ([registry.go:3977](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/registry/registry.go:3977)). On an edge with no local routes for the account, assigning its name changes only `account_namespaces`. Remote alias publication does not provide the missing wake: the home-map callback compares the platform-name set ([homemap.go:670](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/edge/homemap.go:670)).

   **Failure:** a quiet remote edge—or the elected issuer—keeps its old parent set and fails to order or select the new wildcard until another event refreshes it.

   **Fix:** fingerprint namespace contents and test assignment/removal on an edge whose only relevant route is remote. The existing certificate wrapper already selects by the original SNI ([wildcard.go:984](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/edge/wildcard.go:984)). **Fault family:** certificate configuration must reach every serving edge.

6. **P1 — Task 5: the infrastructure refusal recipe contradicts the policy implementation.**  
   `DenyDomains` entries belong to `platformDomains`, so they produce `hostPlatform`, not the `hostReserved` result the plan checks ([apidomains.go:144](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apidomains.go:144), [domainpolicy.go:98](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/domainpolicy.go:98)). The proposed test expecting `harbour.oncarlos.com` in `DenyDomains` to yield `SubdomainInfrastructure` fails under that recipe. Also, `denyEntries(..., true)` removes *every* covering apps-domain/ancestor entry, not just the synthetic blanket reservation ([apidomains.go:176](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apidomains.go:176)).

   **Fix:** explicitly preserve and check operator deny entries while excluding only the intended blanket reservation. **Fault family:** namespace assignment must preserve infrastructure reservations.

7. **P1 — Tasks 6–7: `public_host` is added to the wrong instance shape and has no CLI decoder.**  
   `apiinstances.go:1575` is the create **request**, not an answer. Responses use `instanceListRecord`, `instanceGetRecord` and `apiRecordView` ([apiinstances.go:181](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apiinstances.go:181), [apiinstances.go:1430](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apiinstances.go:1430)). The CLI independently decodes these into `apiInstanceRecord`, which has no `PublicHost` field ([apimode.go:3387](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/apimode.go:3387)).

   **Failure:** following the named edit leaves instance answers unchanged; the planned response test fails, and deploy output cannot consume the new value.

   **Fix:** enumerate and populate the response annotations, update the CLI wire structs and carry the display host through watch targets while retaining identity hosts for operations. **Fault family:** canonical URL propagation across API boundaries.

8. **P1 — Tasks 2–3 and 8: the census instructions cannot produce a green branch.**  
   Adding writers to both the base inventory and the regional overlay duplicates entries; that overlay explicitly panics when an addition already exists ([regional_domains_447_census_test.go:108](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/provision/regional_domains_447_census_test.go:108)). No task prepares the required root-read proposal, although changed source envelopes fail the census ([plan14_root_reads_test.go:677](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/provision/plan14_root_reads_test.go:677)). The host name-producer inventory also pins both producer bodies and the complete `Claim` field list ([group_names_test.go:238](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/host/group_names_test.go:238), [group_names_test.go:259](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/host/group_names_test.go:259)).

   **Fix:** add each writer once through the inventory chain, update the name-producer inventory, and schedule census proposal and independent approval before the corresponding pass/merge assertions. **Fault family:** reviewed source and name-production coverage.

9. **P1 — Task 7: the CLI projection is left stale.**  
   Adding a runnable command changes the projection, but the task never updates `parity/cli.tsv`. `TestCLIProjection` compares it directly with the command tree and fails ([cli_projection_test.go:42](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/cli_projection_test.go:42)).

   **Fix:** register `subdomain` as a branch with `set`, `remove` and `show` children, add their parity coverage and documentation, then run `make parity-doc` and the relevant checks. The proposed raw leaf would also hide those dispatch words from the registry. **Fault family:** CLI command-tree and published-interface consistency.

10. **P2 — Task 6: a deleted account’s namespace cannot be removed.**  
    The shared door uses `AccountBySqid`, which filters tombstones ([store.go:1341](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/store.go:1341)). After account deletion, DELETE therefore returns 404, contrary to spec §4.3’s operator cleanup path.

    **Fix:** after operator authorization, permit show/remove to resolve tombstoned accounts through `AccountAnyBySqid`; keep assignment restricted appropriately. Add a deletion/removal test. **Fault family:** namespace lifecycle and release.

11. **P2 — Tasks 6–7: the display inventory is incomplete and includes probe functions.**  
    Missing surfaces include the instance-list external link ([app_instances.html:85](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/templates/app_instances.html:85)), console canary success message ([server.go:6597](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/server.go:6597)) and `carlos instances` table ([instances_cli.go:751](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/instances_cli.go:751)). These continue displaying sqid hosts.

    Conversely, the listed `watchOrigin` and `importVerifyTarget` construct actual probe destinations ([deploy.go:1684](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/deploy.go:1684), [instances_import.go:460](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/instances_import.go:460)).

    **Fix:** complete the inventory and introduce separate display fields. Preserve identity in probes, instance detail paths, logs and restart/update form actions. **Fault family:** canonical presentation without changing operational identity.

12. **P2 — Tasks 3, 6 and 7: several test instructions do not exercise their intended targets.**  
    `CliregGolden` does not match `TestCLIGolden`, whose recording flag is `-record` ([clireg_golden_test.go:30](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/clireg_golden_test.go:30)). `SvcRoutes` does not select the role-declaration test ([svcroutes_test.go:431](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/svcroutes_test.go:431)). The suggested `reconcile` helper passes no report and therefore cannot supply the new `AppsDomain` input ([instancecatchall_test.go:53](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/domains/instancecatchall_test.go:53)). The suggested `listFailStore` overrides `List`, while its embedded DirStore still supplies `ListMod`, which a non-nil claim cache prefers.

    **Fix:** give exact test selectors, add a namespace-aware reconcile helper and inject failure into the method actually called. Also correct Task 4’s reader location: it is [wildcard.go:939](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/edge/wildcard.go:939), not `edge.go`. **Fault family:** verification must exercise the intended behavior.

13. **P2 — Tasks 2 and 6: one name per account has no concurrency mechanism.**  
    Two operator requests assigning different names can both observe an empty account mapping and successfully create different namespace keys. Create-only storage protects each name, not the account-wide constraint; the existing CAS operates on the supplied claim key ([claims.go:491](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/domains/claims.go:491)).

    **Fix:** specify serialization covering the account-level check and write, including the supported multi-console scope, and test simultaneous assignments. **Fault family:** one canonical namespace per account.

14. **P2 — Task 6: account settings has no planned operator set/remove flow.**  
    Spec §4.8 requires member read-only display and operator controls. The plan supplies a display row and CLI API routes, but no browser handlers, form flow or corresponding copy. Existing settings mutations use browser forms with CSRF fields ([account_settings.html:25](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/templates/account_settings.html:25)).

    **Fix:** include the operator controls, browser authorization/CSRF handling and layout review in Tasks 1 and 6. **Fault family:** approved console workflow coverage.

15. **P2 — Task 6: namespace writes do not announce a convergence change.**  
    `s.claims.Reset()` only clears the console’s cache. Existing claim mutations call `s.bumpSerial(ctx)` so boxes reconcile promptly ([domaincatchall.go:163](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/domaincatchall.go:163)); alias reconciliation explicitly relies on serial bumps for its fast path ([aliases.go:265](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/domains/aliases.go:265)).

    **Fix:** bump the serial after effective set/remove writes and test that no-op/refused writes do not bump it. Replace the plan’s “cache interval” assumption: `ClaimCache` has no TTL ([claimcache.go:32](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/domains/claimcache.go:32)). **Fault family:** successful writes must reach serving state promptly.

**NOT READY**