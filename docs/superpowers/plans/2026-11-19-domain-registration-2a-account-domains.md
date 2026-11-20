# Domain registration, Plan 2a: domains at the account level Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An account gets a **Domains** page listing every domain it uses (bought here or registered elsewhere), buys a domain in three steps with or without an app, keeps saved contacts, and points a bought domain at an app later through the existing attach door.

**Architecture:** The purchase, registration and contact tables already live in console.db (`internal/console/domainstore.go`, migrated from `store.go:793`); what ties them to an app is the SQL gate classification (`store_gate.go:231`), the per-app mutation in `purchaseMutation` (`domainbuy.go:414`) and the app-scoped doors. This plan makes `app` optional on a purchase, freezes a versioned saved contact into each purchase, derives "registered elsewhere" cards from the existing claims, and moves the doors to `/a/{sqid}/domains/...` with redirects from the old app-scoped URLs. No new storage location and no data move.

**Tech Stack:** Go, modernc SQLite (console.db), `html/template` console pages built from the mockup kit, `golang.org/x/net/publicsuffix`, the existing `registrar`, `zonehost`, `billing` seams.

**Spec:** `docs/superpowers/specs/2026-11-01-domain-registration-design.md`, revision 4. §11 is this plan; read §11 whole, plus §4.1, §5.1 and §5.3. Plan 1 (`docs/superpowers/plans/2026-11-01-domain-registration-1-buy.md`) built the engine this plan changes.

**Plans in this series:** 1 buy (merged 20c867c, live). **2a account-level domains (this plan).** 2b keep it working: daily registrar reconcile, apex reconverge on edge-set change, balance alert, nameserver setup check verb, registrant email verification (§4.4), contact 429 not final, log the registry message on code 399. 3 renewals. 4 customer records, change owner, transfer out. Transfers in (R7) come after Plan 3 as a spec revision; their entry point is the "Registered elsewhere" card this plan builds. Addresses under a bought domain other than the apex and `www` (for example `docs.`) move to Plan 4 with customer records (Paul, round 2 cut).

**Switch-on:** the Domains page and nav item are visible to every account on merge (no flag): "registered elsewhere" cards need nothing configured. Buying keeps Plan 1's switch (`domainBuyReady`), already on for dev and flagship. Roll dev first, then flagship with the next release.

**Review history:** Astra round 1 on d6352683 (`docs/superpowers/reviews/CODEX-FINDINGS-domains-plan-2a.md`): NOT READY, 9 P1 and 5 P2, all accepted and folded in; each change is marked **(r1 N)**. Astra round 2 on 6108a068 (`CODEX-FINDINGS-domains-plan-2a-R2.md`): NOT READY, 4 P1 and 3 P2; three fault families repeated (proofs for extra names, pointing admission and retry, armed-gate purchases), so stopping rule 2 applied. **Paul's cut, 2026-11-19:** (a) buying is off while `CARLOS_HOST_CLAIM` is on; (b) extra addresses under a bought domain move to Plan 4; (c) pointing writes the zone's canonical records and then runs the existing app attach door's own admission and attach, with no new pointing logic. Changes from round 2 are marked **(r2 N)**. Astra round 3 on 1252e9db (`CODEX-FINDINGS-domains-plan-2a-R3.md`): NOT READY, 4 P1 (not one cause: two lifecycle cleanup gaps, one unclassified table, one name clash) and 2 P2, all accepted and fixed below as **(r3 N)**; one P3 (alias attach can race purge, an existing attach-door defect) goes on the follow-up list. The three-round budget is spent; a fourth round needs Paul's go.

## Global Constraints

- Spec §11 wins over earlier sections where they disagree (spec status line).
- Storage finding, recorded in the spec by Task 2: §11.1 says Plan 1 keeps purchases "in its app's own database"; they are in console.db. §11.7's "move to the account store" therefore means: add columns and tables, backfill, keep the gate classification correct. Purchase IDs, states and URLs keep working (old URLs redirect, Task 9).
- Every money and registration rule from Plan 1 stands unchanged: no money without a registration, no registration without an authorised payment, an ambiguous answer is never a failure, registrar-side auto-renew OFF (spec §5.1, §5.5).
- **A purchase is bound to one frozen contact (R12, r1 1).** At start, the purchase copies the saved contact's `Contact`, `Version` and `Handle` into its `details`. Every later step reads only the purchase's frozen copy: the handle it registers with and the registrant snapshot both come from the purchase, never from the saved contact's current row. A saved contact's handle is never passed to `Registrar.EnsureContact` again (the Openprovider adapter updates an existing handle in place when the name matches, `internal/registrar/openprovider/client.go:136-155`). An edit bumps `Version` and clears the handle; a handle minted for a purchase is written back to the saved contact only when its `Version` still equals the purchase's frozen version and its handle is still empty.
- **Buying is off while the HostClaim gate is on (Paul's cut, r2 4).** `CARLOS_HOST_CLAIM` is shelved (2026-10-25) and off on dev and flagship. With it on, `domainBuyReady()` and `domainPurchaseReady()` return false and the console logs one line at boot saying why; purchases in flight wait, untouched, until it is off again. No purchase code path has to handle the armed gate. The gate classification stays accurate (`FreeWhenNoApp` on `domain_purchases`) for the gate's own tests.
- Permissions (§11.7, my calls marked): every account member sees the Domains page, a domain's page and the CLI list. Owners only: buy, saved contacts (list, add, edit, remove), the purchase card, and pointing a bought domain at an app (the attach door is already owner-only, `appdomains.go:42`). "Add a domain you own" is the existing attach door.
- Every new console route gets its `parity/parity.tsv` row and every new CLI word its `clireg` node and row, then `make parity-doc` regenerates `docs/parity.md` (never edited by hand); new routes also join the route registers in Task 9's Files (r1 9).
- Root-package (CLI) changes go through the census (AGENTS.md "The census: the reviewer decides"): Task 12 carries the card, claims, proposal and Astra's approval (r1 9).
- No registrar or DNS host name in any customer-facing string. Every new string lives in a `*_copy.go` file as a draft, replaced by the copy pass (Task 11). Copy house rules: no em or en dashes, curly quotes in prose, `cli.`/`door.` keys lower case with no final full stop.
- Renewals do not exist until Plan 3. Nothing in this plan says or implies a domain "renews"; the Renewal card shows the expiry date and next year's price only, and the auto-renew switch ships with Plan 3 (my call: a switch that changes nothing would mislead).
- Request budget (r1 13): no new steady-state or per-box requests. The Domains overview, on a page view only, costs one `s.claims.ListWithUnread` (one bucket `ListMod`, as every claims page does today) plus, for each app that has addresses, the reads `settingsDomains` already does for that app's Domains tab. The domain's own page costs the same for the apps holding that domain's addresses. The CLI list costs the same as the overview.
- Writing Go here (AGENTS.md): every function with a `ctx` passes it on; no `time.Sleep` in tests (pause with a seam or channel); `errors.Is`/`As`; no function over 300 lines or file over 3,000 (`make code-health` before pushing).
- Review budget (AGENTS.md stopping rules): plan review round 3 of 3 (the last) next. Astra per-task review only on Tasks 4, 6, 7 and 9 (money flow, termination, claim ownership, security gates); Fable joins Astra on Task 6 and the whole-branch review. At most three rounds each; stop at the first round with no P1.
- Local verification: only the touched packages' tests with `-run` (AGENTS.md "Targeted local tests"; no full suites on docs-t1). CI runs everything.

## Review Focus

1. **The chosen app is purged while the purchase is in flight** (spec C3). Expected (flag-off, production): payment and registration finish, the purchase reaches `done` with `App` empty, no claim is written, the zone holds no apex or `www` records, and the purchase card says the domain is ready to point at an app. Test in Task 4: `TestPurchaseAppPurgedMidwayFinishesUnpointed`.
2. **An app holding a bought domain's addresses is purged** (spec C2). Expected: the app's custom-domain claims are released before the purge gives up its trash marker and row, the card shows the domain with no addresses and "Point at an app", and pointing it at another app of the same account then succeeds. Tests in Task 6: `TestPurgeReleasesTheAppsDomainClaims` and Task 7: `TestPointAfterPurgeSucceeds`.
3. **A saved contact is edited or removed while a purchase using it is in flight.** Expected: the purchase registers with the contact and handle it froze at start, its registration's registrant is that frozen contact, and the edited contact's handle stays empty so the next purchase mints a new one. Test in Task 4: `TestContactEditDuringPurchaseKeepsFrozenContact`.
4. **One domain's addresses sit on several apps, some in Trash, plus platform names.** Expected: one card per registrable domain, one row per address naming its app, Trash shown as a state chip, the app's own `*.<apps-domain>` names absent; `shop.example.co.uk` is an address on the `example.co.uk` card (r1 11). Test in Task 5: `TestAccountDomainsGroupsByRegistrableDomain`.
5. **Pointing a bought domain whose apex or `www` is attached to another app, or half-attached after a failure.** Expected: another app's claim (this account's or another's) gets the attach door's own neutral refusal and nothing is detached; the same call retried after a partial or pending attach completes it (the attach door's idempotence for the caller's own claim). Test in Task 7: `TestPointOtherAppsClaimRefusedNothingDetached` and `TestPointRetryCompletesPartialAttach`.

---

### Task 1: UX pass in the mockup kit

The approved mockups (`docs/superpowers/mockups/domains-account/`) predate the kit and use their own CSS; AGENTS.md ("Console mockups use the kit", "Every UI change gets a UX pass") requires the screens redrawn in the kit before copy review and build.

**Files:**
- Create: `docs/superpowers/mockups/domains-account-kit/overview.html`, `buy-name.html`, `buy-app.html`, `buy-pay.html`, `domain-bought.html`, `domain-elsewhere.html`, `contacts.html`, `purchase-card.html` (each from `docs/console-mockup-kit/shell.html`, components from `docs/console-styleguide.md`)

- [ ] **Step 1:** Draw each screen in the kit, following the approved layouts (overview option A; three buy steps; domain page cards in §11.6 order; the contacts view placed on the Domains page, my call: a "Saved contacts" section below the cards, owners only). The purchase card keeps Plan 1's step list (0c2ab2e) and adds the "ready to point at an app" end state. A bought domain whose apex is attached shows "Detach" beside the address (the app's existing detach door), not a move button (r1 6). No "Add address" on a bought domain (Plan 4).
- [ ] **Step 2:** UX pass: each screen at 390 px and desktop, light and dark; lead with state (chips for "Bought here", "Registered elsewhere", attach state, "In Trash"; expiry as a date tile). Run the `impeccable` critique and distill passes; fix what reads badly.
- [ ] **Step 3:** Commit `mockups: domains at the account level, redrawn in the kit`, push, and post the mockup paths on the branch's amadan discussion for Paul to look at. Tasks 2-7 do not wait on his look; Tasks 8-9 do.

### Task 2: Store: versioned saved contacts, registrant snapshot, app-less purchases

**Files:**
- Modify: `internal/console/domainstore.go`, `internal/console/domainstore_test.go`
- Modify: `internal/console/store_gate.go:231` (and the NonApp block at `:277-278`)
- Modify: `docs/superpowers/specs/2026-11-01-domain-registration-design.md` (§11.7: add the storage implementation note from Global Constraints)

**Interfaces:**
- Produces:
  ```go
  type SavedContact struct {
      ID        string // "dc_" + 12 random hex
      AccountID int64
      Contact   registrar.Contact
      Version   int64  // 1 on add, +1 on every edit
      Handle    string // registrar handle for this Version; "" until a purchase mints one
      LastUsed, CreatedAt time.Time
  }
  func (s *Store) SavedContacts(accountID int64) ([]SavedContact, error)          // LastUsed desc, then CreatedAt desc
  func (s *Store) SavedContact(accountID int64, id string) (*SavedContact, error) // nil, nil when missing or another account's
  func (s *Store) AddSavedContact(accountID int64, c registrar.Contact, now time.Time) (SavedContact, error) // c.Validate() first
  func (s *Store) EditSavedContact(accountID int64, id string, c registrar.Contact) error // replaces Contact, Version+1, Handle ""
  func (s *Store) RemoveSavedContact(accountID int64, id string) error            // list only; purchases and registrations keep their frozen copy
  func (s *Store) SetSavedContactHandle(accountID int64, id string, version int64, handle string) (bool, error)
  // UPDATE ... SET handle=? WHERE account_id=? AND id=? AND version=? AND handle='' ; false when nothing matched
  func (s *Store) TouchSavedContact(accountID int64, id string, now time.Time) error // LastUsed only
  func (s *Store) DomainRegistrations(accountID int64) ([]DomainRegistration, error) // by domain
  func (s *Store) DomainRegistrationFor(accountID int64, domain string) (*DomainRegistration, error) // nil, nil when not this account's
  func (s *Store) AccountDomainPurchases(accountID int64) ([]DomainPurchase, error) // non-terminal, newest first
  func (s *Store) DomainObligations(accountID int64) ([]string, error) // domains with a registration or a non-terminal purchase, sorted
  // DomainRegistration gains:
  Registrant registrar.Contact // the purchase's frozen contact; never changed by a contact edit
  // purchaseDetails gains:
  ContactID      string // "" on purchases made before this plan
  ContactVersion int64
  ```
  **Build ruling (Task 2):** every Store method above takes `ctx context.Context` first and uses the `*Context` database calls; the field is `RegistrarHandle`, not `Handle` (`TestClaimConsoleMuxHasOneRegistrar` refuses a non-test selector named `Handle`). Later tasks use these forms.
  Schema: `domain_saved_contacts(id TEXT PRIMARY KEY, account_id INTEGER NOT NULL, contact TEXT NOT NULL, version INTEGER NOT NULL DEFAULT 1, handle TEXT NOT NULL DEFAULT '', last_used INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL)` with an index on `account_id`; `ALTER TABLE domain_registrations ADD COLUMN registrant TEXT NOT NULL DEFAULT '{}'` (the existing duplicate-column tolerant loop). Gate: `domain_purchases` gains `FreeWhenNoApp: true` (it keeps its `app` column, so it cannot be NonApp: `store_gate_test.go:719`); `domain_saved_contacts` is NonApp ("saved registrant contacts and handles, keyed by account; names no app"), and so is `domain_meta` ("domain migration bookkeeping, keyed by name; names no account or app") (r3 3).
  One-time backfills inside `migrateDomains`: each `domain_contacts` row becomes a saved contact (same handle, version 1, `last_used = updated_at`), in one transaction that also inserts the row `('saved_contacts_backfilled', '1')` into a new `domain_meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)` table; the backfill runs only when that row is absent, so an edited or removed contact never comes back on restart (r2 7). Every registration with `registrant = '{}'` takes the `Contact` from the `details` of the newest purchase for the same account and domain whose details carry a contact, in any state (r1 2). Existing purchases are not rewritten: an empty `ContactID` marks a legacy purchase, which keeps using its own frozen `Contact` and `OwnerHandle` (Task 4). `domain_contacts` stays in place, no longer read or written after Task 4.

- [ ] **Step 1: Write failing tests:** `TestSavedContactsOrderAndAccountScope` (two accounts; `SavedContact` with another account's ID returns nil; order by LastUsed then CreatedAt), `TestEditSavedContactBumpsVersionClearsHandle`, `TestSetSavedContactHandleIsConditional` (stale version → false and unchanged; existing handle → false; matching version and empty handle → true), `TestMigrateDomainsBackfillsContactsAndRegistrant` (seed a `domain_contacts` row; a registration with `'{}'` whose only purchase is in `registered`, and one in `done`; migrate twice; one saved contact with the old handle; both registrants equal their purchase's contact), `TestMigratedContactRemovalSurvivesReopen` (migrate, remove the saved contact, close and reopen the store: still gone), `TestDomainObligations`, `TestAppLessPurchaseRowAllowedByGate` (the gate's classification harness that covers `cli_tokens`' `FreeWhenNoApp`, found with `git grep -n FreeWhenNoApp -- '*_test.go'`, accepts an `app=''` purchase row).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'SavedContact|MigrateDomains|DomainObligations|AppLessPurchase'`; expect FAIL.
- [ ] **Step 3: Implement**, and the spec note.
- [ ] **Step 4: Run**; expect PASS. Also `go test ./internal/console/ -run 'StoreGate|ClaimSQL'` (the gate's own classification tests, including `TestClaimSQLTableCensus`, which fails on any unclassified table).
- [ ] **Step 5: Commit** `console: versioned saved domain contacts, registrant snapshot, app-less purchases`.

### Task 3: Zone host: unpointed zones and one canonical pointed set

**Files:**
- Modify: `internal/zonehost/zonehost.go`, `internal/zonehost/zonehost_test.go`, `internal/zonehost/zonehosttest/fake.go`
- Modify: `internal/zonehost/route53zones/route53_test.go` (and `route53.go` only if the empty set needs it)

**Interfaces:**
- Produces: `Validate()` accepts an empty `ManagedSet` (no apex, `WWW` false, no TXT): an unpointed zone; `WWW` or TXT without apex targets is refused. `SetManaged` with the empty set deletes the apex A sets, the `www` alias and the apex/`www` challenge TXT (the records it manages today), nothing else.
  ```go
  func ManagedFor(domain string, apex []ApexTarget, proof func(host string) TXT) ManagedSet
  // The one canonical set for a pointed zone (r2 1): apex targets, WWW: true, and, when proof is non-nil,
  // proof(domain) and proof("www."+domain). Plan 1's authorised step, Task 4 and Task 7 all use it, so every
  // write of a pointed zone is the same set and rewriting it is a no-op.
  ```
  No extra names (Paul's cut, r2): addresses under a bought domain other than apex and `www` are Plan 4.

- [ ] **Step 1: Write failing tests:** `TestManagedSetValidateEmpty` (empty valid; `WWW` without apex refused; TXT without apex refused), `TestManagedForProofsWithoutExtraNames` (proof on: TXT for `shop.example` and `www.shop.example`; proof nil: no TXT), `TestFakeSetManagedEmptyClearsApex`, `TestSetManagedEmptyDeletesApexWWWAndProofs` (Route 53 fake: the managed records go, an unrelated MX stays).
- [ ] **Step 2: Run** `go test ./internal/zonehost/... -run 'ManagedSet|ManagedFor|SetManaged'`; expect FAIL.
- [ ] **Step 3: Implement**; switch Plan 1's `authorised` step to `ManagedFor` in Task 4.
- [ ] **Step 4: Run**; expect PASS.
- [ ] **Step 5: Commit** `zonehost: unpointed zones and one canonical pointed set`.

### Task 4: Purchase engine: optional app, frozen contacts, app gone, deletion exclusion (risky: per-task review)

**Files:**
- Modify: `internal/console/domainbuy.go`, `internal/console/domainbuy_test.go`, `internal/console/apidomainbuy.go`, `internal/console/appdomainbuy.go` (callers of `startDomainPurchase` and readers of `DomainContact`; their doors move in Tasks 9 and 10)

**Interfaces:**
- Consumes: Task 2 store methods; Task 3 `ManagedSet`, `ManagedFor`.
- Produces:
  ```go
  type purchaseContactSelection struct {
      ID  string             // a saved contact of the account
      New *registrar.Contact // or a new one, saved by the purchase
  } // exactly one set; not `purchaseContact`, already a test helper (`domainbuy_test.go:61`, r3 4)
  func (s *Server) startDomainPurchase(ctx context.Context, acct *Account, app, name string, contact purchaseContactSelection, principal string, confirmed domainreg.Quote) (*DomainPurchase, string, *domainreg.Quote, *doorRefusal)
  // app "" is "Not yet" (§11.4). A non-empty app must be one of AppsIn(acct.ID), as today.
  func (s *Server) purchaseManagedSet(ctx context.Context, p *DomainPurchase) (zonehost.ManagedSet, error)
  // App "": the empty set. Otherwise ManagedFor(p.Domain, apex, proof when DomainProof).
  func (s *Server) defaultQuoteCountry(acct *Account) string
  // the most recently used saved contact's Country, else ""; replaces both DomainContact reads (r1 14)
  ```
  Behaviour changes, each its own CAS transition as in Plan 1:
  - **Start (r1 1, r1 4):** `contact.New` → `AddSavedContact`. `contact.ID` not the account's → 422 `code:"contact"`. The purchase's `details` take `ContactID`, `ContactVersion`, `Contact` and, when the saved contact has one, `OwnerHandle` = its `RegistrarHandle`. The paid-plan rule and daily cap apply whether or not an app is chosen (§11.4). `CreateDomainPurchase` moves inside the billing hold (before `release()` at `domainbuy.go:207`), preceded under that hold by a re-read of the account that refuses (`domainBuyUnavailable`) when it is gone or retiring. Account deletion already holds the same hold from `retireForDeletion` through `DeleteAccount` (`ownership.go:139`), so a purchase row either exists before deletion's check (Task 6) or is never written.
  - **Checkout step** (`purchaseCheckoutStep`, replacing the `DomainContact`/`SetDomainContact` read and write): `OwnerHandle` already set → no registrar call. Empty → `EnsureContact(ctx, "", details.Contact)`, store the handle in the purchase, then `SetSavedContactHandle(accountID, ContactID, ContactVersion, handle)` (a false result is fine: the contact was edited meanwhile). Legacy purchases (empty `ContactID`) keep Plan 1's behaviour on their own frozen `Contact`, without writing `domain_contacts`. `TouchSavedContact` on success.
  - **`authorised` step:** `SetManaged(zone, purchaseManagedSet(p))`.
  - **`registered`:** `registeredPurchase` stores `Registrant = details.Contact` (the frozen copy). When the registration row already exists (the insert-before-state-update crash window, `domainbuy.go:738`) and its registrant is `'{}'`, it updates it (r1 2).
  - **`captured` step:** `App == ""` → `done`, no attach. App not in `AppsIn(acct.ID)` (purged or in Trash, my call: attaching to a trashed app would serve nothing): first release anything an earlier attempt attached (r3 1): for the apex and `www.` + domain, `s.detachDomainClaim(ctx, host, acct.Sqid, p.App)` (owner-checked, so another holder's claim is never touched; idempotent), and `provision` first-route records for those hosts under the old app if `attachDomainAs` wrote any (`domainattach.go:1-50`; the builder finds the matching removal the detach door uses). Any failure leaves the purchase `captured` for the next pass. Then `SetManaged(zone, ManagedSet{})`, then `done` with `App = ""` and `Reason = "app_gone"`. Buying is off while the HostClaim gate is on (Global Constraints), so this never runs against an armed gate (r2 4).
  - **Switch (r2 4):** `domainBuyReady()` and `domainPurchaseReady()` return false when `s.cfg.HostClaim`; `cmd/console` logs one line at boot naming `CARLOS_HOST_CLAIM` as the reason.
  - **`purchaseMutation` (r1 8):** `App == ""` runs the same closure (re-read the purchase, refuse with `ErrPurchaseStateMoved` unless `State` and `Revision` match, then `call`) without `claimAppMutation`. With an app, unchanged.
  - **Legacy contact readers (r1 14):** `checkDomainBuy` (`apidomainbuy.go:43`) and the browser check (`appdomainbuy.go:157`) take their default country from `defaultQuoteCountry`; nothing reads `DomainContact` after this task (`git grep -n 'DomainContact(' -- '*.go'` lists only the store and its test).

- [ ] **Step 1: Write failing tests** on `newPurchaseFixture`: `TestPurchaseWithoutAppRegistersAndAttachesNothing` (reaches `done`; registration row with registrant; no claim for apex or `www`; zone's managed set empty), `TestPurchaseAppPurgedMidwayFinishesUnpointed` (remove the app after `registered`; reaches `done`, `App` empty, `Reason` `app_gone`, managed set empty, payment captured once), `TestPurchasePartialAttachThenTrashReleasesClaim` (apex attach succeeds, `www` fails, the app goes to Trash; the next pass detaches the apex claim, a first detach failure keeps `captured` and the pass after finishes; a foreign `www` claim is untouched), `TestBuyingOffWhileHostClaimOn` (doors absent, the pass advances nothing, a live purchase is unchanged), `TestPurchaseSavedContactWithHandleSkipsRegistrar`, `TestContactEditDuringPurchaseKeepsFrozenContact` (pause the fake registrar inside `EnsureContact` on a channel; edit the contact; release; the purchase registers with the frozen contact's new handle, the registration's registrant is the frozen contact, and the saved contact's handle is still empty), `TestContactRemovedDuringPurchaseStillFinishes`, `TestLegacyPurchaseFinishesFromItsOwnContact` (a purchase row with no `ContactID` in `awaiting_payment` and one in `registering` both reach `done`), `TestRegisteredRetryBackfillsRegistrant`, `TestPurchaseOtherAccountsContactRefused`, `TestStartWithoutAppStillNeedsPaidPlanAndCap`, `TestStartRefusedOnceAccountRetiring` (retire the account while the start is paused just before the insert; no row is written), `TestStaleAppLessSnapshotHasNoEffects` (advance an app-less purchase with a stale revision; the fakes record no calls). Existing Plan 1 engine tests keep passing with `purchaseContactSelection{New: &c}` in place of the old contact argument.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestPurchase|TestStart|TestContact|TestLegacyPurchase|TestRegisteredRetry|TestStale|TestBuyingOff'`; expect the new tests to FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same, plus `-run 'DomainBuy|APIDomain'`; expect PASS.
- [ ] **Step 5: Commit** `console: purchases with no app, frozen contacts, unpointed finish`.
- [ ] **Step 6: Astra task review** (money flow and termination). Brief from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, naming R12, the frozen-contact rule and the Plan 1 money rules.

### Task 5: The account's domains, assembled

**Files:**
- Create: `internal/console/accountdomains.go`, `internal/console/accountdomains_test.go`

**Interfaces:**
- Consumes: Task 2 (`DomainRegistrations`, `AccountDomainPurchases`); `s.claims.ListWithUnread`; `s.store.AppsIncludingTrashIn` and `AppsIn` (`store.go:2053-2078`); `s.customDomain(host, sqid)` (`plancaps.go:253`); the attach state the app's Settings → Domains tab shows (`settingsDomains`, `appsettings.go:782`).
- Produces:
  ```go
  type domainAddress struct {
      Host, App  string
      AppInTrash bool
      State      string // the attach state (live, pending-dns, ...), as the app's Domains tab shows it
  }
  type domainCard struct {
      Domain       string              // registrable domain (publicsuffix.EffectiveTLDPlusOne), A-label
      Registration *DomainRegistration // nil: registered elsewhere
      Purchase     *DomainPurchase     // a non-terminal purchase for this domain, if any
      Addresses    []domainAddress     // sorted: apex, www, then by host
  }
  func (s *Server) accountDomains(ctx context.Context, acct *Account) ([]domainCard, error) // sorted by Domain
  func (s *Server) accountDomain(ctx context.Context, acct *Account, domain string) (*domainCard, error) // nil, nil when the account has no such card
  ```
  Rules: addresses come from one `ListWithUnread` snapshot, claims with `Account == acct.Sqid`, an app in `AppsIncludingTrashIn`, and `customDomain(strings.TrimPrefix(host, "*."), sqid)` true; the card key is `EffectiveTLDPlusOne` of the host without `*.`. Registrations and live purchases add cards with no addresses when nothing is attached. Unread claims (the snapshot's `unread` set) make the call return an error rather than a short list. State comes from one `settingsDomains` call per app that has addresses, never per address; `accountDomain` makes those calls only for the apps holding that domain's addresses.

- [ ] **Step 1: Write failing tests:** `TestAccountDomainsGroupsByRegistrableDomain` (Review Focus 4: claims for `shop.example`, `www.shop.example` on app `a`, `docs.shop.example` on app `b` in Trash, `kass.<apps-domain>` platform name, `shop.example.co.uk` on app `a`, another account's `other.example`; exactly two cards, `shop.example` and `example.co.uk`, rows and chips as stated), `TestAccountDomainsBoughtWithoutAddresses`, `TestAccountDomainsShowsLivePurchase`, `TestAccountDomainsUnreadClaimsIsError`, `TestAccountDomainOtherAccountIsNil`, `TestAccountDomainsClaimsListBudget` (a counting claims source sees `1 + N` lists for `N` apps with addresses: one snapshot plus one per `settingsDomains` call, r2 5).
- [ ] **Step 2: Run** `go test ./internal/console/ -run AccountDomain`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS.
- [ ] **Step 5: Commit** `console: an account's domains, bought and registered elsewhere`.

### Task 6: Purge releases domain claims; accounts holding domains cannot be deleted (risky: per-task review)

Today the claims-off purge (`purgeAppWithLifetimes`, `lifetimes_purge.go:40`) leaves the app's custom-domain claims in the bucket, so the hosts stay held by an app that no longer exists and no other app of the account can attach them. Spec C2 needs them released at purge.

**Files:**
- Modify: `internal/console/lifetimes_purge.go`, its test file (`git grep -ln purgeAppWithLifetimes -- '*_test.go'`)
- Modify: `internal/console/ownership.go` (`deleteAccountNow` before `tombstoneAccount` at `:202`; `Store.DeleteAccount` at `:790`), any other account-deletion door (`git grep -n 'DeleteAccount(' -- '*.go'`), and `internal/console/ownership_test.go`

**Interfaces:**
- Consumes: `s.detachDomainClaim(ctx, host, account, app)` (`claim_alias.go:201`), `DomainObligations` (Task 2), the billing hold Task 4 now takes around purchase creation.
- Produces:
  - **Purge order (r1 3):** in `purgeAppWithLifetimes`, after the per-host loop (`lifetimes_purge.go:86-93`) and **before** `release.PurgeAppExcept` (which removes the trash marker), detach every claim whose `Account` and `App` match the purged app and whose host is a custom domain (`customDomain` true; platform names, aliases and catch-alls of other apps are never touched; this app's catch-all claims are custom-domain claims and go too). A detach error returns from `purgeAppWithLifetimes` with the marker and the app row (`ownership.go:605`, deleted last by the caller) still in place, so the next purge retries from the same admission evidence. The release is one helper, `func (s *Server) releaseAppDomainClaims(ctx context.Context, sqid, app string) error`, called in every purge branch before the call that removes the trash marker (r3 2): inside `purgeAppWithLifetimes` before `release.PurgeAppExcept`; and on the lifetimes-off branches, before `release.PurgeApp` in the purge door (`ownership.go:568`), before `release.PurgeAppIfTrashedAt` in the trash sweep (`lifetimes_purge.go:244`) and in the expiry pass (`expirypass.go:247`). On error each branch stops before purging and reports as its existing purge errors do, so the next attempt retries with the marker and row intact.
  - **Deletion (r1 4):** `deleteAccountNow` checks `DomainObligations` first, while holding the billing hold `retireForDeletion` took and before `tombstoneAccount`; non-empty → refuse, flash naming the domains (copy draft in `domainbuy_copy.go`), `endRetirement` as today. `Store.DeleteAccount` re-checks inside its transaction and returns an error naming the count. `deletionRefused` also shows the refusal early (before sign-in), as it does for apps.

- [ ] **Step 1: Write failing tests:** `TestPurgeReleasesTheAppsDomainClaims` (claims for `shop.example` and `www.shop.example` on the purged app, `blog.example` on a live app of the same account, a platform name of the purged app: the first two gone, the others untouched), `TestPurgeDomainDetachFailureKeepsMarkerAndRetries` (the fake bucket fails the second detach; marker and row remain; a second purge finishes and removes both), `TestLegacyPurgeBranchesReleaseClaims` (lifetimes off: the purge door, the trash sweep and the expiry pass each release the claims before the marker goes), `TestAccountDeletionRefusedWhileHoldingRegistrations` (flash names the domain; no tombstone written; account row present), `TestAccountDeletionRefusedWithLivePurchase`, `TestStoreDeleteAccountRechecksObligations`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'PurgeReleases|PurgeDomainDetach|LegacyPurgeBranches|AccountDeletionRefused|StoreDeleteAccount'`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS. Also `-run 'Purge|Trash|DeleteAccount'` for the existing purge and deletion tests.
- [ ] **Step 5: Commit** `console: purge releases domain claims; accounts holding domains cannot be deleted`.
- [ ] **Step 6: Astra and Fable task review** (termination: purge and account deletion).

### Task 7: Point a bought domain at an app, through the attach door (risky: per-task review)

Paul's cut (r2): pointing adds no admission or retry logic of its own. It is an app-scoped door beside the existing attach door, gated exactly as that door is, that writes the bought zone's canonical records and then attaches the apex and `www` with the same `attachDomain` call the attach door makes. Destination admission (membership, the app exists in this account, linked apps refused: `accountApp`, `server.go:4279`; owner and CSRF: `appdomains.go:31-44`; temporary and linked destinations inside `attachDomainAs`, `domainattach.go:134`), refusals of claims held by another app or account, pending proofs and retries are all the attach door's, unchanged. Moving a domain between apps is "Detach" on its current app followed by "Point" (r1 6).

**Files:**
- Create: `internal/console/domainpoint.go`, `internal/console/domainpoint_test.go`
- Modify: `internal/console/routedecls.go` (beside `:332`), `parity/parity.tsv` (then `make parity-doc`), and the route registers listed in Task 9

**Interfaces:**
- Consumes: Task 3 (`ManagedFor`), Task 2 (`DomainRegistrationFor`, `AccountDomainPurchases`), `attachDomain` (`domainattach.go:112`), `s.cfg.DomainApex` / static fallback as Plan 1's `authorised` step uses, `domainChallenge`.
- Produces:
  ```go
  // POST /a/{sqid}/apps/{app}/domains/point, form field "domain". Gate: accountApp, CSRF, owner, domainBuyReady.
  func (s *Server) handleAppDomainPoint(w http.ResponseWriter, r *http.Request)
  func (s *Server) pointBoughtDomain(ctx context.Context, acct *Account, app, domain, principal string) *doorRefusal
  ```
  `pointBoughtDomain`, in order:
  1. `domain` must be one of the account's registrations (`DomainRegistrationFor`), else the neutral not-found refusal; and no non-terminal purchase for it (else refused "still being bought"). Terminal purchase states never become live again and a registered domain cannot be bought twice, so this check needs no lock shared with the purchase pass (r1 7).
  2. `SetManaged(zone, ManagedFor(domain, apex, proof when DomainProof))`. The canonical pointed set, so a repeat is a no-op. If a later step refuses, the zone answers with the edge addresses for a name no app claims, which serves nothing (the same as any unclaimed host).
  3. `attachDomain(ctx, acct, app, domain, "", "", principal)`, then the same for `www.` + domain, exactly as the purchase engine's `captured` step does. The first refusal is returned as the attach door returns it. A retry of the same call completes a partial or pending attach (r2 3).
  - CLI API twin (r3 5): `POST /api/cli/apps/{account}/{app}/domains/point` `{"domain"}`. Caller permissions are NOT the attach API's (that route admits service roles, `routedecls.go:830`): the route is registered service-closed (`svcrole.Set{}`), and the handler requires `apiPerson`, the account owner role, the app in this account (the same membership check `domainsGate` makes, `apidomains.go:267`) and `domainBuyReady`, then calls `pointBoughtDomain`, which reaches the same `attachDomain` destination admission as the browser door.

- [ ] **Step 1: Write failing tests:** `TestPointUnpointedDomainWritesApexAndAttaches`, `TestPointOtherAppsClaimRefusedNothingDetached` (an own-account claim on app `b` for the apex, a foreign claim for `www`: the attach door's neutral refusal, both claims unchanged), `TestPointRetryCompletesPartialAttach` (the first call's `www` attach fails; the second call attaches `www`, the apex claim unchanged, one canonical `SetManaged` each time), `TestPointGateMatchesAttachDoor` (member 404, service token refused, missing app 404, linked app refused, no CSRF 403: the same answers as `POST .../domains/attach`), `TestPointRefusedWhilePurchaseLive` (purchase paused in `registered`), `TestPointAfterPurgeSucceeds` (with Task 6's purge), `TestPointNotOwnedDomainIsNeutralNotFound`, `TestPointAPIPersonOwnerOnly` (publish and instance tokens refused, member refused, owner allowed).
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestPoint'`; expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run**; expect PASS. Also `-run 'DomainAttach'`.
- [ ] **Step 5: Commit** `console: point a bought domain at an app through the attach door`.
- [ ] **Step 6: Astra task review** (claim ownership; the door's gate equals the attach door's).

### Task 8: Domains nav item, overview page and a domain's page

Waits on Paul's look at Task 1 (or his "go on" on the discussion).

**Files:**
- Create: `internal/console/accountdomainspage.go`, `internal/console/accountdomainspage_test.go`, `internal/console/templates/account_domains.html`, `internal/console/templates/account_domain.html`, `internal/console/accountdomains_copy.go`
- Modify: `internal/console/mobilenav.go:37-54` (insert `{Key: "domains", Label: "Domains", Href: "/a/<sqid>/domains"}` between Apps and Fleet), `internal/console/templates/navindex.html` (`index_icon` branch for `domains`), `internal/console/routedecls.go`, `parity/parity.tsv` (two rows), then `make parity-doc`
- Modify: `internal/console/templates/app_settings.html:80-120` (link "All domains" to the account page; "Buy a domain" to `/a/{sqid}/domains/buy?app=<app>`)

**Interfaces:**
- Consumes: Task 5; `domainGuidance(host, s.dnsTargets(ctx))` (`view.go:182`) for registered-elsewhere records; the catalog's renew price for the account's currency (`DomainCatalog.TLDs[tld].Renew[currency]`).
- Produces routes (members; `p.ActiveNav = "domains"`; no `domainBuyReady` requirement):
  - `GET /a/{sqid}/domains` → overview: one card per `domainCard`; header chip "Bought here" or "Registered elsewhere", an in-flight purchase links to its card; bought cards show the expiry date and next year's price; page actions "Buy a domain" (owners, when `domainBuyReady`) and "Add a domain you own" (asks for the app and host, posts to the existing app attach door). Owners also see the Saved contacts section (Task 9 builds its forms; this task renders the list).
  - `GET /a/{sqid}/domains/{domain}` → the domain's page in §11.6 order: Addresses (each with app, state, and a "Detach" form posting to that app's existing detach door, shown to whoever that door allows); for bought domains, owners see "Point at an app" (an app picker posting to that app's `.../domains/point`, Task 7); for bought domains Renewal (expiry, price, the card on file and "Change card" to the billing page, no switch) and Registered to (the registrant snapshot, no Change owner); DNS records shows the managed-records line only (customer records are Plan 4); no Transfer out card yet. Registered elsewhere: Addresses plus the records to set at the other registrar. An unknown or other account's domain → 404.
  - Accounts whose list is empty show an empty state with the two actions.

- [ ] **Step 1: Write failing tests:** `TestDomainsNavBetweenAppsAndFleet`, `TestDomainsOverviewCards` (one bought card with expiry and price, one elsewhere card with two app rows and a Trash chip), `TestDomainsOverviewWithoutBuyConfigured` (page renders, no Buy action), `TestDomainsOverviewMemberSeesNoBuyOrContacts`, `TestDomainPageBoughtCardsInOrder`, `TestDomainPageElsewhereShowsRecordsToSet`, `TestDomainPageOtherAccount404`, `TestAppSettingsLinksToAccountDomains`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'DomainsNav|DomainsOverview|DomainPage|AppSettingsLinks'`; expect FAIL.
- [ ] **Step 3: Implement** against the Task 1 kit mockups; strings from `accountdomains_copy.go` (drafts).
- [ ] **Step 4: Run**; expect PASS. Also `go test ./internal/console/ -run 'Styleguide|Nav|Parity'` and `go test ./internal/parity/`.
- [ ] **Step 5: Commit** `console: Domains page and a domain's own page`.

### Task 9: Three-step buy and saved contacts in the browser (risky: per-task review)

**Files:**
- Create: `internal/console/accountdomainbuy.go`, `internal/console/accountdomainbuy_test.go`, `internal/console/templates/account_domain_buy.html`
- Modify: `internal/console/appdomainbuy.go` (old app-scoped routes redirect), `internal/console/routedecls.go`, `internal/console/accountdomains_copy.go`
- Modify the route registers: `parity/parity.tsv` (then `make parity-doc`), `internal/console/linkedpolicy.go:73-80`, `claim_invariant_fixtures_test.go:2522-2528`, `claim_invariant_probes_read_test.go:256-258`, `svcroutes_test.go:238`, `apilinks_test.go:489`

**Interfaces:**
- Consumes: Tasks 2, 4; `domainBuyBrowserGate`'s checks (owner, CSRF on POST, `domainBuyReady`, `allowDomains`), generalised to the account (no app in the path).
- Produces routes (owners, CSRF on every POST):
  - `GET /a/{sqid}/domains/buy?step=name|app|pay&name=&app=&notyet=` and `POST /a/{sqid}/domains/buy/check` (step 1 → quote → step 2), `POST /a/{sqid}/domains/buy` (step 3 → `startDomainPurchase` → Checkout). Step state travels in the query and hidden fields; the quote is re-checked at pay (Plan 1's `price_changed` path). `app=` preselects (from app Settings) and stays changeable; "Not yet" is `notyet=1` with `app` empty, so an empty value is never a silent default.
  - `GET /a/{sqid}/domains/purchases/{id}` and `.../status` (the Plan 1 card and JSON, account-scoped; another account's ID → 404 identical to unknown).
  - Old app-scoped routes: `GET .../apps/{app}/domains/buy` → 303 to `/a/{sqid}/domains/buy?app=<app>`; `GET .../apps/{app}/domains/purchases/{id}[/status]` → 303 to the account paths (`fetch` follows a 303 for an open page). These redirect routes check only account membership and the purchase's account, never that `{app}` still exists, so a Checkout return after the app was purged still lands (r3 6); the old `POST .../domains/check` and `POST .../domains/buy` (stale forms only) → 303 to the new buy page with `app` preselected, starting nothing (r1 14).
  - **Checkout return URLs (r3 6):** `domainPurchaseURL` (`appdomainbuy.go:83`) becomes `domainPurchaseURL(account, id string)` returning `/a/{sqid}/domains/purchases/{id}`; every caller (Checkout's success and cancel URLs at `domainbuy.go:384`, the card links) switches. Checkouts prepared before this ship keep their old app path, which the redirects above handle without needing the app.
  - `POST /a/{sqid}/domains/contacts` (add), `POST /a/{sqid}/domains/contacts/{id}` (edit), `POST /a/{sqid}/domains/contacts/{id}/remove`.
  - Step 3's "Registered to" is a searchable list of saved contacts with the most recently used preselected, ending with "Add a new contact" (fields in place, saved by the purchase).

- [ ] **Step 1: Write failing tests:** `TestAccountBuyThreeStepsToCheckout` (name → app → pay; Checkout created with the chosen app), `TestAccountBuyNotYetNeedsExplicitChoice` (empty `app` without `notyet=1` re-shows step 2), `TestAccountBuyMemberAndServiceTokenRefused`, `TestAccountBuyCSRFRequired`, `TestOldPurchaseURLsRedirect` (including after the app is purged), `TestNotYetCheckoutReturnsToAccountPath`, `TestOldBuyPostsRedirectAndStartNothing`, `TestPurchaseCardOtherAccount404`, `TestContactsEditRemoveOwnerOnly`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'AccountBuy|OldPurchaseURLs|OldBuyPosts|PurchaseCard|ContactsEdit'`; expect FAIL.
- [ ] **Step 3: Implement**; strings in `accountdomains_copy.go` (drafts).
- [ ] **Step 4: Run**; expect PASS. Also the registers: `go test ./internal/console/ -run 'SvcRoutes|APILinks|ClaimInvariant|LinkedPolicy|Parity'` and `go test ./internal/parity/`.
- [ ] **Step 5: Commit** `console: three-step buy and saved contacts at the account`.
- [ ] **Step 6: Astra task review** (security gates: owner checks, CSRF, neutral 404s, redirects).

### Task 10: CLI and its API doors

**Files:**
- Modify: `internal/console/apidomainbuy.go`, `internal/console/apidomainbuy_test.go`, `internal/console/routedecls.go` (+ the registers from Task 9)
- Modify: `domains_cli.go` (usage, `list` without `--app`), `domains_buy_cli.go`, `domains_buy_cli_test.go`, `domains_buy_copy.go`, `apimode.go` (beside `postDomainPurchase` at `:5011`)
- Create: `domains_account_cli.go`, `domains_account_cli_test.go`
- Modify: `parity/parity.tsv` rows and the `clireg` nodes for `domains point` and `domains contacts` (the registry projection `parity/cli.tsv` regenerates from them; `parity/README.md` says how), then `make parity-doc`; the CLI reference page for `carlos domains` (find it with `git grep -ln 'carlos domains buy' -- docs/site`)

**Interfaces:**
- Consumes: Tasks 2, 4, 5, 7.
- Produces API (persons only):
  - **Read gate (r1 10):** `GET /api/cli/accounts/{account}/domains` uses a new `domainListAPIGate` (`apiPerson`, any member role, the domains rate limit), with no `domainBuyReady` requirement → `{"domains":[{"domain","bought":bool,"expires"?,"purchase"?:{"id","state"},"addresses":[{"host","app","in_trash","state"}]}]}`.
  - Everything below keeps `domainBuyAPIGate` (owners, `domainBuyReady`): `POST .../domains/purchases` body gains `"contact_id"`; `"app"` may be `""` only with `"not_yet": true`, else 422 `code:"app"`. `GET|POST .../domains/contacts`, `PUT|DELETE .../contacts/{id}`. The purchase status answer gains `"pointed": bool` (false when `App` is empty).
- Produces CLI:
  - `carlos domains buy <name> (--app <a> | --not-yet) [--contact <id> | --contact-file f]`: neither `--app` nor `--not-yet` is a usage error (my call: an unpointed domain is never a silent default). With neither contact flag, the most recently used saved contact is used and named in the confirm line; none saved falls back to Plan 1's prompt.
  - **Waiting (r1 12):** `waitDomainPurchase` (`domains_buy_cli.go:271`) treats `done` with `pointed: false` as an immediate successful end: it prints the unpointed message (for `--not-yet`, and for `app_gone` naming that the app went away) and exits 0, without waiting for `domain_state`.
  - `carlos domains list` without `--app`: the account overview, one block per domain, its addresses indented. With `--app`: unchanged.
  - `carlos domains point <domain> --app <a>`: calls Task 7's per-app API door and prints the attach state, as `carlos domains attach` does.
  - `carlos domains contacts [list | add --file f | edit <id> --file f | remove <id>]`.

- [ ] **Step 1: Write failing tests:** API: `TestAPIDomainsListGroups`, `TestAPIDomainsListWithoutBuyConfigured` (members get the list when `domainBuyReady` is false), `TestAPIPurchaseNotYetExplicit`, `TestAPIContactsOwnerOnly`. CLI (httptest + `newTestSession`): `TestDomainsBuyNeedsAppOrNotYet`, `TestDomainsBuyUsesLastContactAndNamesIt`, `TestDomainsBuyNotYetEndsAtDone`, `TestDomainsBuyAppGoneEndsAtDoneAndSaysSo`, `TestDomainsListAccountOverview`, `TestDomainsPointPrintsState`, `TestDomainsContactsRoundTrip`.
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestAPIDomains|TestAPIPurchase|TestAPIContacts'` and `go test . -run 'TestDomainsBuy|TestDomainsList|TestDomainsPoint|TestDomainsContacts'`; expect FAIL.
- [ ] **Step 3: Implement**; strings in `domains_buy_copy.go` (drafts).
- [ ] **Step 4: Run**; expect PASS. Also `go test ./internal/parity/ . -run 'Parity|CLIReg'`, `GOOS=darwin go build ./...` and `GOOS=windows go build ./...` (the CI cross-compile gate).
- [ ] **Step 5: Commit** `cli: account-wide domains list, buy without an app, point, contacts`.

### Task 11: Copy pass

**Files:**
- Create: `docs/superpowers/specs/LUNA-COPY-BRIEF-DOMAINS-2A.md`, then `LUNA-COPY-RESULT-DOMAINS-2A.md`
- Modify: `internal/console/accountdomains_copy.go`, `internal/console/domainbuy_copy.go`, `domains_buy_copy.go`, `approved_domains_buy_copy_test.go`

- [ ] **Step 1:** Write the brief: every new or changed key with where it appears (screen and kit mockup path), and the facts that must stay true: the customer is the registrant; editing a contact changes future purchases only; nothing renews yet (no "renews" wording); "Not yet" means paid and registered but not serving; moving a domain means detaching it first; addresses other than the domain and `www` are not offered yet; no registrar or DNS host names.
- [ ] **Step 2:** Run the Luna pass (delegated copy review, as Plan 1's Task 11); apply the result table verbatim.
- [ ] **Step 3:** Pin approved strings; run `go test . ./internal/console/ -run Approved`; expect PASS.
- [ ] **Step 4: Commit** `domains: approved copy (Luna pass DOMAINS-2A)`.

### Task 12: Census, merge, roll and witness

- [ ] **Step 1: Census (r1 9):** `make census-card`; write the CLAIMS file for every changed root-package unit (the CLI files of Task 10; no new reads of tenant-writable paths); `make census-propose NAME=plan-domains-2a CLAIMS=<file>`; Astra reviews the card per AGENTS.md "Getting a change approved"; record the verdict on #280 with the tip.
- [ ] **Step 2:** Whole-branch review: Astra and Fable on one brief (REVIEW-BRIEF-TEMPLATE, round history carried); `make code-health`; CI green on amadan.
- [ ] **Step 3:** Merge (squash, subject under 80 characters), release and roll dev first per the release recipe; flagship with the next release, after its GO.
- [ ] **Step 4: Witness on dev**, recorded on the discussion with timestamps: the Domains page for an account with a registered-elsewhere domain on two apps; a "Not yet" purchase (Stripe test card) reaching `done` with an empty zone and the CLI exiting at `done`; `carlos domains point` to `wakecheck` and the apex reaching `live`; a saved-contact edit followed by a second purchase showing a new handle and the first registrant unchanged.
- [ ] **Step 5: Witness on flagship** after its roll: the Domains page for Paul's account and one existing bought domain's page (registrant shown, expiry and price, no switch).
