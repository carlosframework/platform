# Account Subdomains Implementation Plan (rev 3)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A platform operator gives an account a subdomain `<name>`; every
app of the account then answers at `<prefix>.<name>.<apps-domain>`, and the
platform shows that URL as the app's URL.

**Architecture:** A namespace claim (`domains/*.<name>.<apps-domain>.json`,
`AccountNamespace: true`) is the only new record. Boxes derive alias rows
from it in `ReconcileAliasesReport` and publish held names to a small
registry table (part of the registry fingerprint) that the edge reads for
wildcard parents. The console owns namespace enforcement: the label
directly under the apps domain is platform-owned, so one predicate at every
host-creating door refuses a new host unless that label is the creator's
sqid or held subdomain. An operator-only door assigns names (with a strict
walk for pre-existing hosts and a re-read after writing), and display sites
rewrite app URLs from one per-request namespace view.

**Tech Stack:** Go, SQLite registry, bucket (`release.Store`), console
templates.

**Spec:** `docs/superpowers/specs/2026-11-11-account-subdomains-design.md`
rev 3 (approved 2026-11-11; §4.2 is Paul's choice B after round 2). Section
numbers (§4.2 and so on) are the spec's.

**Review history:** round 1 (Astra, a3261cd4) NOT READY, 9 P1 / 6 P2:
`CODEX-FINDINGS-account-subdomains-plan-R1.md`. Round 2 (Astra and Fable
5.2, 29e9de4a) NOT READY: `CODEX-FINDINGS-account-subdomains-plan-R2.md`,
`FABLE-FINDINGS-account-subdomains-plan-R2.md`. Astra called stopping rule 2
on the namespace-ownership family; Paul chose option B
(`FABLE-RECOMMENDATION-account-subdomains-R2.md` has Fable's reasoning).
Round 3 (Astra and Fable, 35394c39): Astra NOT READY (2 P1), Fable READY AFTER
FIXES; Paul approved applying every round-3 fix without a fourth round
(2026-11-11). Resolutions for all rounds are at the end.

## Global Constraints

- Neutral example names only in tests, comments and copy: account `bdq`,
  name `harbour`, app `shop`, apps domain `apps.test` (console tests) or
  `oncarlos.com` (existing `attachFixture`). Never a tenant's name.
- Every user-facing string goes through copy review (Task 1) before it is
  written into a file. No em dashes in copy. Console pages get the UX pass
  (AGENTS.md) in the same review.
- Tests run locally are targeted: `go test ./<pkg> -run '<Regex>'`. No full
  suites, no `-race` sweeps locally; CI on amadan runs the rest.
- `GOCACHE` stays at its default.
- Commit subjects under 80 characters; body after a blank line.
- Identity never changes: `CARLOS_HOST`, `apexHost(sqid, app)`, probe
  targets (`watchOrigin`, `importVerifyTarget`), instance detail paths,
  logs, restart/update form actions and `mailPushURL` keep the sqid host.
  Only display sites use `canonicalHost` / `public_host`.
- Name rules (§4.2), copied exactly: label shape
  `^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`; refuse hyphens at positions 3
  and 4; refuse `domains.ValidSqid(name) && len(name) < 7`; refuse
  `domains.IsReservedSqid(name)`.
- Census digests are reviewed, never blessed: a changed digest means
  reading the source it pins.

## Review Focus

1. **Name set on an account with no routes yet.** Nothing is derived and no
   wildcard is ordered; the first app created afterwards answers under the
   name with no further step. (Task 3 test.)
2. **HA app in the account.** The name reaches the HA ingress map like an
   exact claim does. (Task 3 test.)
3. **Operator types `Harbour ` or `harbour.apps.test`.** Trim and
   lowercase; anything that is not then a bare label is refused with the
   shape reason. (Task 2 test.)
4. **Box without `PLATFORM_APPS_DOMAIN`.** The namespace pass derives
   nothing and does not fail the alias pass. (Task 3 test.)
5. **Subdomain removed.** Console pages and API answers flip back to the
   sqid host on the next read (the claim cache re-lists on every call; the
   door also resets it). (Task 6 test.)
6. **Self-hosted operator adds `blog.team.<apps>` where `team` is no
   one's subdomain.** Refused with the approved reason naming the fix
   (assign `team`); an existing `x.team.<apps>` claim keeps working and can
   still be changed. (Task 5 test.)

---

### Task 1: Copy deck and UX pass (gate)

**Files:**
- Create: `docs/superpowers/plans/2026-11-11-account-subdomains-copy.json`
  (record shape of an existing `approved_*_copy` record)

- [ ] **Step 1: Draft every string** the later tasks need, each with an ID:
  - CLI: `set` success, `set` still-issuing note, `remove` success, `show`
    with a name (name, host, foreign names under it) and without, usage
    lines for `subdomain`, `set`, `remove`, `show`.
  - Refusals (one each): bad shape; sqid-shaped and shorter than 7;
    reserved label; held by another account (names nothing about it);
    infrastructure name; something already lives there (lists hosts);
    account already has a subdomain; a claim could not be read (try
    again); set rolled back after the re-read (lists what it found);
    remove refused while hand-attached names remain (lists them); not a
    platform operator; host claims are on.
  - Create refusal for a host under a label that is not the creator's
    (domain attach, first-route attach, catch-alls, placements, instance
    create, platform door): one string, naming the fix (assign the label).
  - Inventory output (`carlos accounts subdomain inventory`): header, one
    line per label with its account and hosts, empty state.
  - Rollback failure: the name is still held, run `remove`.
  - Console: account settings row label and its two states (read-only);
    app/instance page label for the sqid URL ("permanent address" wording);
    the canary success message (`server.go` ~:6597) if its wording changes.
- [ ] **Step 2: UX pass** on the account settings row and the app/instance
  pages showing two URLs (dashboardy, state first, little reading).
- [ ] **Step 3: Run copy review** (copy-review skill), wait for Paul's
  edits, apply them verbatim to the record with `approved_by`/`approved_on`.
- [ ] **Step 4: Commit** the record. Later tasks use only approved strings
  by ID, and Task 6 adds `approved_account_subdomains_copy_test.go`
  (pattern: `approved_copy_test.go`, `checkApprovedCopy`).

### Task 2: The namespace claim in `internal/domains`

**Files:**
- Modify: `internal/domains/claims.go` (Claim field, attach/detach)
- Create: `internal/domains/namespace.go`
- Test: `internal/domains/namespace_test.go`
- Create: `internal/provision/account_subdomains_census_test.go`: a write
  census overlay appended to the CURRENT tip (today
  `linkedDeploymentsSlice1WriteCensusInventory`, consumed at
  `plan9_b8_census_test.go:369`), adding each new writer once, and the
  test rewired to the new tip
- Modify: `internal/host/group_names_test.go` (name-producer inventory:
  the `Claim` field list ~:259 and producer bodies ~:238)
- Create: `docs/superpowers/notes/census-proposal-account-subdomains.md`
  if `TestPlan14RootReadCensus` reports changed envelopes

**Interfaces:**
- Produces:
  - `Claim.AccountNamespace bool` with tag `json:"account_namespace,omitempty"`.
  - `func NamespaceHost(name, appsDomain string) string` → `"*." + name + "." + appsDomain`.
  - `func ParseNamespaceHost(host, appsDomain string) (name string, ok bool)`
    (inverse of `NamespaceHost`). Claim listings are keyed by host
    (`claimcache.go:103`, `:138`), so every caller passes hosts.
  - `func NormalizeSubdomain(raw string) (string, bool)` (trim, lowercase, shape).
  - `type SubdomainRefusal string`, constants `SubdomainShape`,
    `SubdomainSqidShaped`, `SubdomainReserved` (used here) and
    `SubdomainHeld`, `SubdomainUnreadable`, `SubdomainInfrastructure`,
    `SubdomainOccupied`, `SubdomainAccountHasOne`, `SubdomainRolledBack`
    (used by Tasks 5-6).
  - `func SubdomainRuleRefusal(name string) SubdomainRefusal` ("" when
    allowed; the rules that need no store).
  - `func AttachAccountNamespace(ctx, s release.Store, name, appsDomain, account, createdAt, createdBy string) (created bool, err error)`.
  - `func DetachAccountNamespaceAt(ctx, s release.Store, name, appsDomain, account, etag string) (bool, error)`.
  - `func AccountNamespaces(claims []Claim, appsDomain string) (byName, byAccount map[string]string)`
    from claims with `AccountNamespace` set, not pending, shape-valid.

- [ ] **Step 1: Write failing tests** in `namespace_test.go`:
  - `TestSubdomainRuleRefusal`: `harbour` "", `market` → `SubdomainSqidShaped`, `marketx` "", `dev`/`edge`/`www` → `SubdomainReserved`, `ab--x` and `xn--a` → `SubdomainShape`, `-a` → `SubdomainShape`, `shop2` "".
  - `TestNormalizeSubdomain`: `" Harbour "` → `("harbour", true)`; `"harbour.apps.test"` → `("", false)`.
  - `TestAttachAccountNamespaceIsCreateOnly`: attach `harbour` by `bdq` then by `bcd` on `release.NewDirStore(t.TempDir())`: first `created=true`, second `created=false, err=nil`, `GetClaim` still `bdq`; body `Host "*.harbour.apps.test"`, `AccountNamespace true`, empty `App` and `Route`.
  - `TestDetachAccountNamespaceNeedsEtagAndAccount`: wrong account → false; stale etag → false; right → true, claim gone.
  - `TestAccountNamespacesSkipsPendingAndOtherKinds`: an instance catch-all and a pending namespace claim are in neither map.
  - `TestParseNamespaceHost`: round-trips `NamespaceHost("harbour","apps.test")`; `*.team.bdq.apps.test` (instance catch-all two labels deep) and `shop.apps.test` → not ok.
- [ ] **Step 2: Run** `go test ./internal/domains -run 'Subdomain|AccountNamespace|ParseNamespaceHost'` — FAIL (undefined).
- [ ] **Step 3: Implement.** Attach models `claimRawAttachInstanceCatchall` (`claims.go:448`): `getClaimETag`, then `s.Put(ctx, ClaimKey(host), body, "")`. Detach models `claimRawDetachClaimAt` (`claims.go:840`) with `release.DeleteIfMatch`. **Do not wrap in `release.WithAppMutation`**: the record is account-level, the host-claim mutation boundary refuses an empty app (`hostops/app_mutation_runner.go:58`, `mutation_classifier.go:118`), and the console door refuses while host claims are on (Task 6). Say so in a comment on the exported functions.
- [ ] **Step 4: Censuses.** The guard tests are the authority on what to change; follow their failure output rather than this plan where they differ. Run `go test ./internal/provision -run 'TestPlan9B8RecordWriteCensus|TestPlan14RootReadCensus'` and `go test ./internal/host -run 'TestGroupNameClassCensus|TestGroupNameProducerCensusScope'`. Write census: the new overlay above. Name producers: update the inventory for the new `Claim` field and producer bodies. Root reads: follow the census tooling (`make census-propose` and the claims file it reads, per AGENTS.md's census section), which generates the overlay; an independent reviewer approves it (not Paul). Task 8 Step 1 re-runs all three after Tasks 3-7, since later tasks change in-scope source too.
- [ ] **Step 5: Run** Steps 2 and 4 — PASS.
- [ ] **Step 6: Commit** `domains: account namespace claim (subdomains T2)`.

### Task 3: Boxes derive the names

**Files:**
- Modify: `internal/domains/aliases.go` (`AliasReport` input, `ReconcileAliasesReport`)
- Create: `internal/domains/namespacealiases.go`
- Modify: `internal/registry/registry.go` (table `account_namespaces`, `Fingerprint` ~:3977), `internal/registry/remote.go` and `remote_dispatch.go` (remote branches, request/response fields, dispatch cases; add `ListAccountNamespaces` to the read-only worker's allow-list at `remote.go:298` if the edge reads through it)
- Modify: `internal/host/agent.go` (`aliasPassReportingComplete` ~:1480: set `AliasReport.AppsDomain` from the same source `domainsTickConfig` uses ~:3835)
- Modify: `internal/domains/reconcile.go` (`StampHealth`, rule 8)
- Test: `internal/domains/namespacealiases_test.go`, `internal/registry/registry_test.go`, `internal/edge/storedoor_test.go`, `internal/host/edgesfile_test.go`

**Interfaces:**
- Consumes: Task 2's `AccountNamespaces`, `ParseNamespaceHost`.
- Produces:
  - `AliasReport.AppsDomain string` (input).
  - registry table `account_namespaces(name TEXT PRIMARY KEY, account TEXT NOT NULL)` following `wildcard_domains` (`registry.go:837-861`); `func (r *Registry) SetAccountNamespaces(m map[string]string) error` (replace whole set), `func (r *Registry) ListAccountNamespaces() (map[string]string, error)` (name → sqid). Its contents are part of `Registry.Fingerprint`, so a change reloads the edge.
  - `func deriveNamespaceAliases(held map[string]string, appsDomain string, routes []registry.Route, byHost map[string]registry.Route, listed map[string]bool, deploymentRoutes map[string]bool, desired map[string]bool, budget *int, reg *registry.Registry, now func() time.Time, rep *AliasReport) (incomplete bool)`.

Rules (§4.4):
1. After `deriveInstanceAliases` (~:782-789), before the removal sweep (~:790). Eligible route: `(rt.Provisioned || rt.Platform) && !rt.IsSidecar() && !rt.Replica && release.RouteAccount(rt) == sqid`, host ends `"." + sqid + "." + appsDomain`, non-empty prefix. Derived name: prefix + `"." + name + "." + appsDomain`.
2. Skip a derived name that has an exact claim key in `listed` (any holder), a local route, or a deployment route.
3. HA has its own eligibility, because `HAIngressRoutesFromRecords` entries carry neither `Provisioned` nor `Platform` (`provision/haingress.go:64`): for each key under `.<sqid>.<appsDomain>` with `rt.HA && rt.Host != "" && rt.Account == sqid`, set `rep.AliasIngress[derived] = rt` unless an exact claim on the derived name is in `listed` (rule 2), it is taken (the checks in `deriveHAIngressAliases`'s `add`, `aliases.go:1045`), or it is already in `rep.AliasIngress`. A zeroed entry (evidence refuses forwarding, `haingress.go:46`) keeps the derived name present but unavailable, as `aliases.go:1038-1041` does.
4. Cap: one budget of `maxInstanceAliases` shared with `deriveInstanceAliases` (change it to take and decrement `*int`); overflow logged once.
5. Unread namespace bodies: a listed host that `ParseNamespaceHost` accepts but whose claim is not in `claims` keeps that name's existing derived rows (only rows whose `Account` matches the kept table row and whose target is the sqid twin) and its existing `account_namespaces` row, and the pass returns incomplete. **Except** a `notFound` drop: the fleet store door answers 404 only as a decision (missing, foreign or pending body, `storedoor.go:943-964`; store errors are separate), so a `notFound` namespace body always drops that name's derived rows and table row and leaves the pass complete (as `relevantDropped`, `aliases.go:341-354`, does for other claims). This also clears a name reassigned away from this box's account.
6. `SetAccountNamespaces` once per pass with `held` plus the kept unread rows. Under `StartupNoRemoval` the table does not shrink, matching the alias rows it retains.
7. Empty `appsDomain`: derive nothing, write nothing, not incomplete.
8. A derived row is written with its sqid twin's DNS status (the twin route's stamp if it carries one, otherwise `pointing`, since the apps wildcard answers both, spec §4.4), so the edges file publishes it on the first pass. `UpsertAlias` never rewrites `dns_status` after insert (`registry.go:3609-3611`) and `StampHealth` stamps an authoritative not-found as `""` (`reconcile.go:536-543`), which would unpublish derived rows while `_acme-challenge.<name>` exists (spec §4.7). So `StampHealth` skips alias rows whose label under the apps domain is in `ListAccountNamespaces`; they keep the twin's status, the same as the sqid host they mirror.

- [ ] **Step 1: Write failing tests.** Add a helper in the test file, `reconcileNS(t *testing.T, s release.Store, reg *registry.Registry, appsDomain string) *AliasReport`, that calls `ReconcileAliasesReport` with a report carrying `AppsDomain` (the existing `reconcile` helper passes no report). For read failures, wrap the store and fail the method the claim cache actually calls (`ListMod` when the store has it, then the per-key `Get`), not only `List`.
  - `TestNamespaceDerivesEveryAccountRoute`: `shop.bdq.apps.test` (Provisioned), `site.bdq.apps.test` (Platform only), `team1.bdq.apps.test` (instance) → `shop/site/team1.harbour.apps.test` aliases to their sqid hosts.
  - `TestNamespaceSkipsOtherAccountsSidecarsReplicas`.
  - `TestNamespaceExactClaimAndRoutesWin`.
  - `TestNamespaceNoRoutesThenFirstRoute` (Review Focus 1).
  - `TestNamespaceHAIngress` (Review Focus 2), built through `HAIngressRoutesFromRecords`, not a hand-set fixture; plus a zeroed entry → name present, unavailable.
  - `TestNamespaceWithoutAppsDomain` (Review Focus 4).
  - `TestNamespaceRemovedDropsRows`: rows and table row gone.
  - `TestNamespaceKeepsRowsWhenListingFails`.
  - `TestNamespaceKeepsRowsWhenClaimBodyUnread`: listing has the key, `Get` fails → rows and table row kept, report incomplete.
  - `TestForeignNamespaceOnFleetBoxIsComplete`: with a store wrapper whose `Get` answers not-found for the namespace body while the listing has it → nothing kept, pass complete; and the reassignment case (this box holds a table row for the name) → rows and table row dropped, pass complete.
  - `TestDerivedRowStatusSurvivesStamp`: the derived row starts with the twin's DNS status, and a second pass with a not-found resolver leaves it unchanged.
  - In `internal/host`: `TestEdgesFilePublishesDerivedRowAtOnce` (the edges file writer lives there).
  - `TestNamespaceSharesInstanceCap`: instance aliases plus namespace aliases never exceed `maxInstanceAliases` (set via a test hook).
  - `TestCanaryHostIsMirrored`: `c1.shop.bdq.apps.test` → `c1.shop.harbour.apps.test`.
  - registry: `TestAccountNamespacesRoundTrip`, `TestAccountNamespacesChangeFingerprint`, `TestRemoteAccountNamespacesRoundTrip` (style of `TestRemoteRegistryRoundTrip`).
  - storedoor: `TestStoreDoorReturnsOwnNamespaceClaim`: through the fleet store door, account `bdq`'s fleet reads `domains/*.harbour.<apps>.json` held by `bdq`; `bcd`'s fleet does not get its body.
- [ ] **Step 2: Run** `go test ./internal/domains -run 'Namespace|CanaryHostIsMirrored|DerivedRowStatusSurvivesStamp'`, `go test ./internal/registry -run 'AccountNamespaces'`, `go test ./internal/edge -run 'StoreDoorReturnsOwnNamespaceClaim'`, `go test ./internal/host -run 'EdgesFilePublishesDerivedRowAtOnce'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2 plus `go test ./internal/domains -run 'InstanceCatchall|Alias'` — PASS.
- [ ] **Step 5: Commit** `domains: boxes derive account subdomain aliases (T3)`.

### Task 4: Edge wildcard parents for names

**Files:**
- Modify: `internal/edge/wildcard.go` (`parentsFor` :203, `refresh` :276, the registry reader beside `ListWildcardDomains` :939)
- Test: `internal/edge/wildcard_parents_test.go`, `internal/edge/wildcard_test.go`

**Interfaces:**
- Consumes: Task 3's `Registry.ListAccountNamespaces` (name → sqid) and its fingerprint.
- Produces: `func parentsFor(staticAndDelegated []string, appsDomain string, hosts []string, names map[string]string) []string`, `names` keyed sqid → name (invert at the call site).

`hosts` comes from `deploymentHosts`, which excludes attached aliases, so derived hosts are not in it. Name parents come from sqid hosts: for each host `<app>.<sqid>.<apps>` that yields a sqid parent, also add `<name>.<apps>` when `names[sqid]` is set. Read failures keep the last good names, as the delegated reader does.

- [ ] **Step 1: Write failing tests:**
  - `TestParentsForAddsHeldName`: hosts `shop.bdq.apps.test`, names `{bdq: harbour}` → parents include `bdq.apps.test` and `harbour.apps.test`.
  - `TestParentsForNoNameNoExtraParent`.
  - `TestParentsForNameWithoutRoutes`: no `bdq` hosts → no `harbour` parent.
  - `TestRefreshKeepsLastGoodNamesOnReadError`.
  - `TestNamespaceChangeRefreshesParentsOnRemoteOnlyEdge`: an edge whose only `bdq` route is remote (home map host) gets the `harbour` parent after `SetAccountNamespaces` and reload, and drops it after removal.
- [ ] **Step 2: Run** `go test ./internal/edge -run 'ParentsFor|RefreshKeepsLastGoodNames|NamespaceChangeRefreshesParents'` — FAIL.
- [ ] **Step 3: Implement**; update every `parentsFor` caller and test call.
- [ ] **Step 4: Run** Step 2 plus `go test ./internal/edge -run 'Wildcard'` — PASS.
- [ ] **Step 5: Commit** `edge: wildcard certificate for account subdomains (T4)`.

### Task 5: Console namespace enforcement (choice B)

**Files:**
- Create: `internal/console/subdomains.go`
- Modify: `internal/console/domainpolicy.go` (`appsNamespace`, `otherAccountsNamespace`, `domainProofExempt`, `firstRouteOutsideNamespace`, `domainHostPolicy`: these take no context today and gain a `namespaceView` argument at every call site, about 11) and every door listed in Step 1
- Modify: `internal/provision/recordhost.go` (a descendant form of `RecordHostDeclared`)
- Test: `internal/console/subdomains_test.go`, `internal/console/domainproof_test.go`, `internal/provision/recordhost_test.go`

**Interfaces:**
- Consumes: Task 2's `AccountNamespaces`, `ParseNamespaceHost`, `SubdomainRuleRefusal`.
- Produces:
  - `type namespaceView struct` (name → sqid, sqid → name, unread names) and `func (s *Server) loadNamespaces(ctx context.Context) (namespaceView, error)`: one `s.claims.ListWithUnread` per request; an unread namespace host counts as held by an unknown account. At a door, a load error refuses every attach or create under the apps domain with the retryable `SubdomainUnreadable` answer. On a display site it leaves hosts unchanged.
  - `func (v namespaceView) labelOwner(label string) (owner string, known bool)`: a sqid label → itself; a held name → its account; unread → `("", false)`.
  - `type createKind int` with `createNewHost` (a new claim, record or route) and `createExpandsCoverage` (a false-to-true Catchall or Wildcard+Catchall on a claim, so new names below it would serve).
  - `func (s *Server) createRefusal(v namespaceView, host, account string, kind createKind) bool`: true unless the label directly under the apps domain is `account`'s sqid or a name `account` holds. Applies to a new host two or more labels under the apps domain, and to a one-label host `L.<apps>` whose claim gains coverage below it (`createExpandsCoverage`, or a new instance catch-all `*.L.<apps>`). Existing sqid-shaped-label rules (`firstRouteOutsideNamespace`) keep their behaviour. The door decides `kind` from the claim it already reads under its lock: re-attaching or changing a claim without new coverage is not a create and is never refused; a failed claim read refuses.
  - `type occupant struct{ Host, Account, App, Source string }` (`Source`: claim, record or pending allocation) and `func (s *Server) namespaceOccupants(ctx context.Context, name string) ([]occupant, error)`: claims at or under `<name>.<apps>` (one-label apex included, from `ListWithUnread`; any unread one under the name is an error), declared records (`RecordHostDeclaredUnder`), and pending allocations (`PendingAllocationsUnder`). Strict: any failed read is an error. Assignment, the post-write re-read, `show` and remove all use this one walk.
  - `func (s *Server) subdomainInfrastructure(name string) bool`: true when `<name>.<apps>` or anything at or below it is denied by `reservedDomains` with only the synthetic apps-domain entry removed, or by `platformDomains(false)`; or when any reserved/deny entry, console host (`consoleHosts`, exact) or demo-reserved host sits at or below `<name>.<apps>`.
  - `type provision.DeclaredHost struct{ Host, Account, App string }` and `func provision.RecordHostDeclaredUnder(ctx, s release.Store, suffix string) ([]DeclaredHost, error)`: every instance record key whose host is equal to or under `suffix`, ownership from the key (`ParseRecordKey`, `provision.go:434`), duplicates kept; strict like `RecordHostDeclared`.
  - `func (st *Store) PendingAllocationsUnder(suffix string) ([]PendingAllocation, error)` in `internal/console/lifetimes_store.go`, beside `PendingAllocations` (:196): allocations whose host is equal to or under `suffix`. Console create persists an allocation before its record (`lifetimes_create.go:197`) and recovery writes the record later without a door (`lifetimes_recovery.go:233`, `lifetimes_create.go:484`), so the walk must see allocations too.
  - `func (s *Server) subdomainRefusal(ctx context.Context, v namespaceView, account, name string) (domains.SubdomainRefusal, []occupant)`: every §4.2 rule. `SubdomainOccupied` lists the other accounts' occupants from `namespaceOccupants`; its error → `SubdomainUnreadable`. No route fold: under choice B a console-made route comes from a claim, record or allocation, which the walk sees.

- [ ] **Step 1: List the doors** and wire `createRefusal` into each: domain attach (`domainattach.go:146`), the API attach (`apidomains.go:424`), placements (`apiplacements.go:480`), catch-alls (`domaincatchall.go:60`), first-route attach (`domainattach.go:208`), instance create (`apiinstances.go:1675`, checking the host's own label, not the manifest domain), capability changes (`setDomainCapabilities`, `apidomains.go:740-776`, on a false-to-true Catchall), the platform door, and any other caller of `domainHostPolicy` that creates. Write the list into the commit body.
- [ ] **Step 2: Write failing tests** (use `attachFixture` for store-backed cases, `platformFixture` for policy):
  - `TestSubdomainRefusalRules`: one row per reason plus allowed `harbour`.
  - `TestSubdomainInfrastructure`: steering label `edge` → true; `ReservePlatformDomains: true` alone → `harbour` false; deny `harbour.oncarlos.com` → true; deny `admin.harbour.oncarlos.com` (below the name) → true; console host `console.oncarlos.com` with `ReservePlatformDomains` off → `console` true; deny naming the apps domain itself → true for every name.
  - `TestCreateUnderUnassignedLabelRefused` (Review Focus 6): `blog.team.oncarlos.com` by `bdq` → refused; after `bdq` holds `team` → allowed; an existing claim `x.team.oncarlos.com` held by `bdq` can still be re-attached and changed while `team` is unassigned.
  - `TestCreateUnderOtherAccountsNameRefused`: every door from Step 1, `x.harbour.oncarlos.com` by `bcd` while `bdq` holds `harbour` → refused, operator platform door included.
  - `TestCatchallUnderUnassignedLabelRefused`: Wildcard+Catchall on `team.oncarlos.com`, and `*.team.oncarlos.com` instance catch-all, by `bdq` without `team` → refused; and an existing `team.oncarlos.com` claim with `Wildcard=true, Catchall=false` turned to `Catchall=true` → refused, while re-attaching it unchanged passes.
  - `TestDoorRefusesWhenNamespacesUnreadable`: `loadNamespaces` fails → attach under the apps domain refused with `SubdomainUnreadable`; a one-label `harbour.oncarlos.com` attach by `bcd` while `bdq` holds `harbour` → refused.
  - `TestInstanceCreateChecksHostLabel`: an app whose manifest domain is `team.oncarlos.com` (store-mode) cannot create `a.team.oncarlos.com` unless `team` is the account's.
  - `TestUnreadNamespaceRefusesEveryone`: the namespace host is listed, its body fails → creates under `marketx` refused for `bdq` and others; assigning `marketx` → `SubdomainUnreadable`.
  - `TestSubdomainOccupiedByUnmaterializedRecord`: `bcd` holds a record at `shop.harbour.oncarlos.com` with no claim and no route → assigning `harbour` to `bdq` → `SubdomainOccupied` listing it. A record walk failure → `SubdomainUnreadable`.
  - `TestSubdomainOccupiedByPendingAllocation`: pause a create after its allocation and before its record write (the allocation is stored, no record), assign → `SubdomainOccupied`; resume recovery → the record lands and assignment stays refused.
  - `TestRemovedNameStopsProtecting`.
  - `provision`: `TestRecordHostDeclaredUnder` (descendants across accounts with their account and app; duplicates kept; strict on a failed listing).
  - `TestPendingAllocationsUnder`.
- [ ] **Step 3: Run** `go test ./internal/console -run 'SubdomainRefusalRules|SubdomainInfrastructure|CreateUnder|CatchallUnderUnassignedLabel|DoorRefusesWhenNamespacesUnreadable|InstanceCreateChecksHostLabel|UnreadNamespaceRefusesEveryone|SubdomainOccupiedBy|PendingAllocationsUnder|RemovedNameStopsProtecting|AppsDomainNamespaces|DeletedAccountsNamespace|DomainHostPolicyMatrix'` and `go test ./internal/provision -run 'RecordHostDeclared'` — new ones FAIL.
- [ ] **Step 4: Implement.**
- [ ] **Step 5: Run** Step 3 — all PASS.
- [ ] **Step 6: Commit** `console: the label under the apps domain is platform-owned (T5)`.

### Task 6: Console door and canonical URLs

**Files:**
- Create: `internal/console/apisubdomain.go`, `internal/console/canonical.go`
- Modify: `internal/console/routedecls.go` (three subdomain entries beside `POST /api/cli/accounts/{account}/plan` ~:982 plus the system inventory door, all `Kind: kindCLI, Allow: svcrole.Set{}`)
- Modify route fixtures: `internal/console/testdata/claim-routes.txt`, `claim_invariant_fixtures_test.go`, `claim_invariant_probes_{read,nonapp}_test.go`, `svcroutes_test.go`
- Modify display sites (each through `canonicalHostIn`): `server.go` ~:6860 (`appRow.URL`) and ~:6597 (canary success message), `ladder.go` :154/:252, `flow.go` :203, `instancepage.go` :293-314, `templates/app_instances.html` :85 and its handler, `view.go` :809 (`CanaryView.Hosts`, rendered at `app_releases.html:165`), `app_instance.html`, `app_overview.html`, `apilinks.go` :126 (`linkPublicationURL`, which the serving console returns to linking consoles), `demo_claim_page.go` :179, `demo_claim_auth.go` :502, `demo_claim_status_page.go` :42, `templates/account_settings.html` (read-only Identity row). Not `homelink.go:152`: it runs on the linking console with no view of the serving deployment's claims. It keeps preferring the URL the serving console returns; when that status request fails, it omits the public link and shows the existing serving-error state instead of falling back to a sqid URL (`homelink.go:467`, `:488`).
- Modify API answers: add `PublicHost string json:"public_host,omitempty"` to `instanceListRecord` (`apiinstances.go` ~:181), `instanceGetRecord`, `apiRecordView` (~:1430) and the route answer at `apiroutes.go` ~:53. Not the create request at ~:1575.
- Test: `internal/console/apisubdomain_test.go`, `internal/console/canonical_test.go`

**Interfaces:**
- Consumes: Task 2 attach/detach, Task 5 `subdomainRefusal`, `namespaceOwner`.
- Produces:
  - `GET|POST|DELETE /api/cli/accounts/{account}/subdomain`. Gate: `cliUser` (person), `platformOperator(addr)` (not `store.IsOperator`), then the account: `AccountBySqid` for POST, `AccountAnyBySqid` for GET and DELETE (tombstoned accounts). Refuse every method while `cfg.HostClaim` is on.
  - POST `{"name": "..."}`: `subdomainRefusal`, attach, then re-read with `namespaceOccupants`; if another account's occupant is now under the name, the account holds two names, or the re-read fails, detach its own claim and refuse with `SubdomainRolledBack` and the list. On success `{"name","host","foreign":[]}`.
  - GET: `{"name","host","foreign":[other accounts' occupants]}`; a walk error answers `SubdomainUnreadable` rather than an empty list.
  - DELETE: refuse with the list while the account itself has any occupant under the name (claims, records or pending allocations), or when the walk fails; else detach.
  - After every effective POST or DELETE: `s.claims.Reset()` and `s.bumpSerial(ctx)` (as `domaincatchall.go:163`). Refused and no-op requests do neither.
  - `func canonicalHostIn(v namespaceView, appsDomain, host string) string` (pure; §4.8). Each handler loads the view once (`loadNamespaces`) and rewrites every row from it; a load error leaves hosts unchanged.
  - POST when `AttachAccountNamespace` returns `created=false`: if the key holds this account's namespace claim, report it (idempotent); anything else at that key (an instance catch-all on `harbour.<apps>`) → `SubdomainOccupied`.
  - If the rollback detach itself fails: 500 with a body saying the name is still held and to run `remove` (approved copy), and `show` reports it.
  - `GET /api/cli/system/subdomain-inventory` (operator-only, same gate) listing every existing host two or more labels under the apps domain whose label is neither a sqid nor a held name, grouped by label with the holding account (claims via `ListWithUnread`, records via `RecordHostDeclaredUnder(appsDomain)`; strict).

- [ ] **Step 1: Write failing tests:**
  - `TestSubdomainDoorOperatorOnly`: owner of `bdq` who is not an operator → 404; app token → refused; ops owner → 200; `SystemOperators` address → 200.
  - `TestSubdomainDoorSetShowRemove`, including set twice → `SubdomainAccountHasOne`.
  - `TestSubdomainDoorRollsBackOnRace`: a store wrapper writes a foreign claim under the name right after the namespace `Put` → refused `SubdomainRolledBack`, namespace claim gone.
  - `TestSubdomainDoorRollsBackSecondName`: a second name for the same account appears after the write → rolled back.
  - `TestSubdomainShowListsForeign`.
  - `TestSubdomainRemoveRefusedWhileHandAttached`.
  - `TestSubdomainRemoveForDeletedAccount`: tombstone `bdq`; GET and DELETE work; POST → 404.
  - `TestSubdomainDoorRefusedWithHostClaim`.
  - `TestSubdomainWritesBumpSerial`: effective POST/DELETE bump; refused POST does not.
  - `TestCanonicalHost`: `shop.bdq.oncarlos.com` → `shop.harbour.oncarlos.com`; `c1.shop.bdq…` → `c1.shop.harbour…`; custom domain unchanged; account without a name unchanged.
  - `TestAppsPageLinksToName`, `TestInstanceListLinksToName`.
  - `TestInstanceAnswersCarryPublicHost`: list, get and record view; `host` unchanged.
  - `TestRemovedNameFlipsDisplayBack` (Review Focus 5).
  - `TestSubdomainSetIdempotent`, `TestSubdomainSetRefusedOverCatchallKey`, `TestSubdomainRollbackFailureReportsHeld`.
  - `TestSubdomainInventory`: legacy `x.team.oncarlos.com` by `bdq` listed under `team`; sqid labels and held names not listed; a failed walk → error, not an empty list.
  - `TestCanaryLinksUseName`, `TestCanonicalPageLoadsNamespacesOnce` (one listing per request).
  - `TestSubdomainShowUnreadableIsNotEmpty`, `TestSubdomainRemoveRefusedOverOwnRecordOrAllocation`.
  - `TestHomeLinkOmitsURLWhenServingStatusFails` (different home and serving apps domains).
- [ ] **Step 2: Run** `go test ./internal/console -run 'SubdomainDoor|SubdomainSet|SubdomainShow|SubdomainRemove|SubdomainRollback|SubdomainWritesBumpSerial|SubdomainInventory|CanonicalHost|CanonicalPage|LinksToName|LinksUseName|CarryPublicHost|FlipsDisplayBack|TestClaimConsoleMutationInvariant|TestEveryCLIDoorNamesItsRoles'` — FAIL.
- [ ] **Step 3: Implement**, using approved copy IDs from Task 1.
- [ ] **Step 4: Run** Step 2 — PASS.
- [ ] **Step 5: Commit** `console: subdomain door; name URL is canonical (T6)`.

### Task 7: CLI

**Files:**
- Create: `accounts_subdomain.go`, `accounts_subdomain_test.go` (repo root)
- Modify: `accounts.go` :85-88: `subdomain` as a branch node with `set`, `remove`, `show` children (not a raw leaf), operator-scoped like `plan`
- Modify: `testdata/clireg-golden.jsonl` (`go test . -run TestCLIGolden -record`); `parity/parity.tsv` (rows for each runnable path: `accounts subdomain set|remove|show|inventory`, operator scope) and `docs/site/cli.md`; then `make parity-doc` (regenerates `parity/cli.tsv` and the rendered docs; it does not add table rows)
- Create: `approved_account_subdomains_copy_test.go` at the repo root (package `main`, where `checkApprovedCopy` lives, `approved_copy_test.go:71`), covering CLI and console files; it belongs here because it reads `accounts_subdomain.go`
- Modify: `apimode.go` ~:3387 (`apiInstanceRecord.PublicHost`) and ~:4001 (`apiRouteRow.PublicHost`), `routes_cli.go` :67 (print the public host, keep `Host` for matching), and display sites that print a host: `instances_cli.go` ~:751 (table), `deploywatch.go` :584-595 (printed lines only), `canary.go` :661, `deploy.go` :647 (single-instance deploy announcement) and :1752 if it prints. `watchOrigin` (`deploy.go:1684`) and `importVerifyTarget` (`instances_import.go:460`) stay probes on `host`.

**Interfaces:**
- Consumes: Task 6 doors and `public_host`.
- Produces: `carlos accounts subdomain set --account <sqid> <name>`, `remove --account <sqid>`, `show --account <sqid>`, `inventory` (calls the system inventory door), modelled on `accounts_plan.go` (`requirePlanAPISession`, `sess.getJSON`/`postJSON`/`deleteJSON`). `set` then polls one derived host with a TLS handshake every 5 s for up to 120 s and prints the approved success or still-issuing line (exit 0 either way). Watch targets carry `display` and `probe` hosts separately.

- [ ] **Step 1: Write failing tests** with an `httptest` console: `TestAccountsSubdomainSet`, `TestAccountsSubdomainSetRefusalPrintsReason`, `TestAccountsSubdomainRemoveListsConflicts`, `TestAccountsSubdomainShowListsForeign`, `TestAccountsSubdomainInventory`, `TestInstancesTablePrintsPublicHost`, `TestDeployWatchPrintsPublicHostProbesHost`, `TestDeployAnnouncementPrintsPublicHost`, `TestRoutesPrintsPublicHost`, `TestApprovedAccountSubdomainsCopy`.
- [ ] **Step 2: Run** `go test . -run 'AccountsSubdomain|PrintsPublicHost|TestCLIGolden|TestCLIProjection|TestApprovedAccountSubdomainsCopy'` and `go test ./internal/parity -run 'TestParityCLIPaths'` — FAIL.
- [ ] **Step 3: Implement**; record the golden file; update `parity/cli.tsv`; `make parity-doc`.
- [ ] **Step 4: Run** Step 2 — PASS. Then `GOOS=darwin go vet .` and `GOOS=windows go vet .` (cross-compile gate).
- [ ] **Step 5: Commit** `cli: carlos accounts subdomain (T7)`.

### Task 8: Review, merge, dev witness

- [ ] **Step 1:** Re-run the census guards from Task 2 Step 4 against the final diff and settle any new proposals. Then the whole-branch review by Astra and Fable (namespace trust boundary, census), round budget per AGENTS.md stopping rules.
- [ ] **Step 2:** Push, CI green on amadan, squash merge with `-message` and `-expect`.
- [ ] **Step 3:** Release and dev roll only with Paul's go. After the console that serves the inventory door is rolled on a deployment, and before any name is assigned there, run `carlos accounts subdomain inventory` and post the output on the branch discussion, so operators know which labels to assign. Witness on dev (§6): set a name on a test account; load an existing app and an instance through it; create a new app and load it through the name; confirm the `*.<name>` certificate; a second account's attach of `x.<name>…` refused; console and `carlos instances` show the name URL; remove; names stop serving and pages flip back.
- [ ] **Step 4:** Record the witness on the branch discussion; update memory.

---

## Round 1 resolutions (Astra, `CODEX-FINDINGS-account-subdomains-plan-R1.md`)

| # | Sev | Resolution |
|---|-----|-----------|
| 1 | P1 | Accepted, design changed (spec rev 2 §4.2): enforcement moved to the console; boxes no longer judge ownership. Every host-minting door uses one predicate (T5 Step 1). Residual race stated and visible. |
| 2 | P1 | Accepted: unread namespace keys count as held, refusing everyone (T5); boxes keep rows and table on unread bodies (T3 rule 5). Tests inject at `ListMod`/`Get`. |
| 3 | P1 | Resolved by #1: boxes need only their own account's namespace claim, which the store door returns (T3 storedoor test). |
| 4 | P1 | Accepted: no `WithAppMutation`; the door refuses while host claims are on (T2 Step 3, T6). |
| 5 | P1 | Accepted: `account_namespaces` is in `Registry.Fingerprint` (T3); remote-only edge test (T4). |
| 6 | P1 | Accepted: `subdomainInfrastructure` checks both tiers and removes only the synthetic apps-domain entry (T5). |
| 7 | P1 | Accepted: `public_host` on the three response shapes and `apiInstanceRecord` (T6, T7). |
| 8 | P1 | Accepted: one census overlay, name-producer inventory, census proposal with reviewer ruling (T2 Step 4). |
| 9 | P1 | Accepted: branch node, `parity/cli.tsv`, `make parity-doc`, `TestCLIProjection` (T7). |
| 10 | P2 | Accepted: GET/DELETE resolve tombstones (T6). |
| 11 | P2 | Accepted: inventory completed; probes stay on identity (T6, T7, Global Constraints). |
| 12 | P2 | Accepted: exact selectors, `-record`, `reconcileNS`, failure at `ListMod`, reader at `wildcard.go:939`. |
| 13 | P2 | Accepted: re-read after write rolls back a second name (T6). |
| 14 | P2 | Cut: settings page is read-only in this slice; set/remove via CLI (spec rev 2 §4.8). |
| 15 | P2 | Accepted: `bumpSerial` on effective writes; cache has no TTL, the door resets it (T6, Review Focus 5). |

## Round 2 resolutions (Astra `CODEX-FINDINGS-…-R2.md`, Fable `FABLE-FINDINGS-…-R2.md`)

| Finding | Resolution |
|---------|-----------|
| Astra 1 (P1, namespace family, rule 2) | Paul chose B: the label under the apps domain is platform-owned (spec rev 3 §4.2, T5 `createRefusal`). The assignment walk uses strict record and claim keys (`RecordHostDeclaredUnder`), so unmaterialized records are seen. |
| Astra 2 / Fable P3-5 | `ParseNamespaceHost` takes hosts; both cache boundaries pass hosts (T2, T3, T5). |
| Astra 3 / Fable P1-3 | HA has its own eligibility and a zeroed-entry rule; witness built through `HAIngressRoutesFromRecords` (T3 rule 3). |
| Astra 4 / Fable P2-1 | `subdomainInfrastructure` covers descendants, console hosts and demo hosts (T5). |
| Astra 5 | Census overlay appends to the current tip; root reads via the census tooling and an independent reviewer; re-run at T8 (T2 Step 4). The guard tests are the authority. |
| Astra 6 | `parity/parity.tsv` rows, `docs/site/cli.md`, `TestParityCLIPaths` (T7). |
| Astra 7 / Fable P3-1 | Canary links (`view.go:809`) and `deploy.go:647` added (T6, T7). |
| Astra 8 / Fable P3-1 | `homelink.go:152` is not rewritten locally; the serving console's URL is canonical (T6). |
| Astra 9 / Fable P3-2 | Review Focus 5 corrected. |
| Fable P1-1 | Remote registry branches, dispatch, worker allow-list, remote round-trip test (T3). |
| Fable P1-2 | `notFound` drops of foreign namespace keys keep nothing and leave the pass complete (T3 rule 5). |
| Fable P2-2 | No route fold; strict record walk; `created=false` handled (T5, T6). |
| Fable P2-3 | One `namespaceView` per request; pure `canonicalHostIn`; signatures change at every call site (T5, T6). |
| Fable P2-4 | Derived rows carry the twin's DNS status and publish at once (T3 rule 8). |
| Fable P2-5 | Approved-copy test at the repo root (T6). |
| Fable P3-3, P3-4, P3-6 | Kept rows scoped; table does not shrink under `StartupNoRemoval`; rollback failure reported (T3, T6). |

## Round 3 resolutions (Astra `CODEX-FINDINGS-…-R3.md`, Fable `FABLE-FINDINGS-…-R3.md`)

Paul approved applying these without a fourth plan round (2026-11-11). The
build's per-task reviews of Tasks 2, 5 and 6 and the whole-branch review
check them in code.

| Finding | Resolution |
|---------|-----------|
| Astra P1-1 / Fable P2-3 (pending allocations) | `PendingAllocationsUnder` joins the one strict walk, `namespaceOccupants`, used by assignment, re-read, `show` and remove (T5, T6). |
| Astra P1-2 / Fable P3-1 (catch-all expansion) | `createRefusal` takes a `createKind`; false-to-true Catchall in `setDomainCapabilities` is a create (T5). |
| Astra P2-3 (routes CLI) | `apiRouteRow.PublicHost`, `routes_cli.go` (T7). |
| Astra P2-4 (homelink fallback) | Omit the link and show the serving-error state when status fails (T6). |
| Astra P2-5 / Fable P2-4 (ownership) | `DeclaredHost{Host, Account, App}` (T5). |
| Astra P2-6 (inventory before release) | Run after the console rolls, before any assignment (T8). |
| Fable P2-1 (stamp unpublishes) | `StampHealth` skips derived rows; second-pass test; edges-file test in `internal/host` (T3). |
| Fable P2-2 (reassignment sticks) | `notFound` always drops rows and table row (T3 rule 5). |
| Fable P2-4 (door read errors) | Load error at a door refuses, retryable; door passes `createKind` from its claim read; failed read refuses (T5). |
| Fable P2-5 (copy test order) | Copy test moves to Task 7. |
| Fable P3-3 (HA vs exact claim) | HA rule applies rule 2's `listed` check (T3). |
| Fable P3-4 (test placement) | Store wrapper in `internal/domains` (T3). |

**Follow-up list (P3, no round):**
- Placements under a held name: `regionalOverlapRefusal` refuses the holder too, because the namespace claim sits at `domains/*.P.json`. Exempt `AccountNamespace` claims or document it (Fable R3 P3-2).
- Past `maxInstanceAliases` the console still shows a name URL with no alias row; log per account or have `show` report it (Fable R3 P3-5).
- `loadNamespaces` adds one bucket LIST per display request, deploy-watch polls included; cache if it shows up (Fable R3 P3-6).
- `wildcardManager.refresh` is at `wildcard.go:244` (Fable R3 P3-7).

