# DPA acceptance (slice 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An account owner accepts the operator's standard DPA in account settings, the console records exactly what was accepted, and the operator sees the list at `/fleet/legal`.

**Architecture:** Three append-only tables in console.db (`legal_documents`, `letterhead`, `dpa_acceptances`), an operator page that publishes documents (fetching and validating the agreement fragment through the guarded alert client) and sets the letterhead, a settings pane whose accept POST binds the document id, digest and letterhead id through step-up replay, and a member-readable record page. No notices yet: `dpaInForce` treats every account as having had no notice (slice 3 adds them).

**Tech Stack:** Go, `internal/console` (net/http, html/template, SQLite), `golang.org/x/net/html` tokenizer.

**Spec:** `docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md` (rev 5), §3.1-3.7. Later slices (PDF, notices, retention, deleting, switch-on) get their own plans.

## Global Constraints

- Gate order on every write: session → CSRF → owner or `operatorOnly` (byte-identical 404) → `allowWrite` → `requireFreshAuth` LAST (AGENTS.md "Console security gates are ordered").
- Accepting is owner-only. The record page is member-readable.
- Every user-facing string comes from the approved copy deck (Task 0); `approved_dpa_copy_test.go` pins them. No em dashes in copy.
- Console UI is built from `docs/console-styleguide.md` components; no new CSS classes unless the styleguide gains them.
- Migrations are additive `CREATE TABLE IF NOT EXISTS` in a `migrateLegal()` called from `Store.migrate` (`store.go:168`).
- Tables are append-only; `dpa_acceptances.ended_at` is the only column ever updated in this slice.
- Fetch limits: HTTPS only, dial-time refusal via `refusedAddr` (`alertdial.go:134`), no redirects, 10 s overall, 2 MiB body.
- Agreement fragment allow-list: elements `section h2 h3 p ul ol li a strong em br`; attribute `href` on `a` only, value starting `/` or `https://`; text. Anything else refuses the publish; nothing is rewritten.
- Field limits: legal name 200, address 500, signer name 100, signer role 100 characters; country an ISO 3166-1 alpha-2 code from the existing country list used by billing.
- Do not log or audit the customer's address field contents beyond the acceptance row.

## Review Focus

1. **The operator publishes a new version while an owner has the form open or is in step-up.** Expect no record and the pane re-rendered with the new-version message (Task 5 test `TestDPAAcceptStaleDocument`, `TestDPAAcceptStaleAfterStepUpReplay`).
2. **A member who is not an owner POSTs the accept form, or a non-member GETs the record.** Expect the byte-identical 404 (Task 5 `TestDPAAcceptMemberGets404`, Task 6 `TestDPARecordNonMember404`).
3. **Two owners accept at the same moment.** Expect one record; the second sees "already in force", not a 500 (Task 1 `TestDPAAcceptanceOneLivePerAccount`, Task 5 `TestDPAAcceptTwiceShowsInForce`).
4. **A fragment with a `javascript:` link, a `<script>`, an `onclick`, a comment or an `<img>`.** Expect the publish refused with what was found (Task 2 `TestCanonicalAgreementRefuses`).
5. **The account is deleted.** Expect its live acceptance to get `ended_at`, and `/fleet/legal` to stop listing it (Task 1 `TestEndDPAOnAccountDelete`).

---

### Task 0: UX pass and copy deck (lead session, with Paul)

**Files:**
- Create: `docs/superpowers/plans/2026-11-25-dpa-acceptance-mockups/` (mockup-kit pages)
- Create: `docs/superpowers/plans/2026-11-25-dpa-acceptance-copy.md` (the deck, in the burst deck's shape)
- Create: `internal/console/approved_dpa_copy_test.go`

- [ ] **Step 1:** Build mockups from `docs/console-mockup-kit/shell.html` (README there) for: the settings pane with no DPA (agreement text, form), the pane in force, in force with a newer version pending, the "new version published while you were reading" state; the record page; `/fleet/legal` with documents, publish form, letterhead form and the accepted list; the confirmation email (plain text).
- [ ] **Step 2:** Screenshot each at 390 px and 1280 px, light and dark; fix layout until each reads as console UI.
- [ ] **Step 3:** Extract every string into a copy-review deck and run the copy-review skill; apply Paul's approved text verbatim into the deck file.
- [ ] **Step 4:** Write `approved_dpa_copy_test.go` in the shape of `approved_burst_copy_test.go`, with an empty `dpaCopyBuilt` map; each later task adds its ids.
- [ ] **Step 5:** Commit: `dpa: mockups and approved copy for acceptance`.

### Task 1: Store

**Files:**
- Create: `internal/console/legal_store.go`
- Create: `internal/console/legal_store_test.go`
- Modify: `internal/console/store.go` (call `migrateLegal` from `migrate`)
- Modify: `internal/console/ownership.go` (account delete ends the live acceptance)

**Interfaces:**
- Produces:
  - `type LegalDocument struct { ID int64; Kind, Version, URL, BodyURL, Body, SHA256, Summary, PublishedBy string; PublishedAt time.Time; EffectiveAt *time.Time; NeedsNotice bool }`
  - `type Letterhead struct { ID int64; Logo []byte; LogoType, Entity, RegisteredOffice, CompanyNumber, VATNumber, Signatory, PrivacyAddress, Footer, CreatedBy string; CreatedAt time.Time }`
  - `type DPAAcceptance struct { ID, AccountID, DocumentID, LetterheadID int64; LegalName, Address, Country, SignerName, SignerRole, AcceptedBy, AcceptedIP string; AcceptedAt time.Time; EndedAt *time.Time }`
  - `func (s *Store) PublishLegalDocument(d LegalDocument) (int64, error)` (refuses a duplicate kind+version with `ErrLegalVersionExists`)
  - `func (s *Store) LegalDocuments(kind string) ([]LegalDocument, error)` (newest first)
  - `func (s *Store) NewestLegalDocument(kind string) (*LegalDocument, error)` (nil, nil when none)
  - `func (s *Store) LegalDocument(id int64) (*LegalDocument, error)`
  - `func (s *Store) SetLetterhead(l Letterhead) (int64, error)`, `func (s *Store) CurrentLetterhead() (*Letterhead, error)`, `func (s *Store) LetterheadByID(id int64) (*Letterhead, error)`
  - `func (s *Store) AcceptDPA(a DPAAcceptance) (int64, error)` (returns `ErrDPAAlreadyInForce` on the partial unique index)
  - `func (s *Store) LiveDPA(accountID int64) (*DPAAcceptance, error)`
  - `func (s *Store) LiveDPAs() ([]DPAAcceptanceRow, error)` where `DPAAcceptanceRow` embeds `DPAAcceptance` plus `AccountSqid, AccountName string`
  - `func (s *Store) EndDPA(accountID int64, at time.Time) error`

- [ ] **Step 1: Write the failing tests** in `legal_store_test.go`:
  - `TestLegalDocumentsAppendOnly`: publish v1 and v2 of `dpa`; `NewestLegalDocument("dpa").Version == "2"`; publishing `dpa` v1 again returns `ErrLegalVersionExists`.
  - `TestDPAAcceptanceOneLivePerAccount`: two `AcceptDPA` for the same account; the second returns `ErrDPAAlreadyInForce`; after `EndDPA`, a third succeeds.
  - `TestEndDPAOnAccountDelete`: create an account, accept, delete the account through the same store call the account-delete door uses; `LiveDPA` returns nil and the row has `EndedAt` set.
  - `TestLetterheadNewestIsCurrent`: two `SetLetterhead`; `CurrentLetterhead().ID` is the second; `LetterheadByID(first)` still returns the first.
- [ ] **Step 2:** Run `go test ./internal/console -run 'TestLegal|TestDPAAcceptanceOne|TestEndDPA|TestLetterhead' -count=1`; expect compile failure.
- [ ] **Step 3:** Implement `migrateLegal()` with the three tables from spec §3.1, §3.3, §3.6 (columns exactly as there; timestamps as unix ints like `plangrace_store.go`), the partial unique index `CREATE UNIQUE INDEX IF NOT EXISTS dpa_live ON dpa_acceptances(account_id) WHERE ended_at IS NULL`, and the methods above. In the account-delete path in `ownership.go`, call `EndDPA` in the same transaction as the account row's removal.
- [ ] **Step 4:** Run the tests; expect PASS. Run `go test ./internal/console -run TestStore -count=1` to check migration on an existing DB shape.
- [ ] **Step 5:** Commit: `console: legal documents, letterhead and DPA acceptance tables`.

### Task 2: Guarded fetch and canonical agreement

**Files:**
- Create: `internal/console/legalfetch.go`, `internal/console/legalfetch_test.go`
- Modify: `internal/console/alertdial.go` (extract the client builder)

**Interfaces:**
- Produces:
  - `func newGuardedHTTPClient(refused func(netip.Addr) bool, timeout time.Duration) *http.Client`; `newAlertHTTPClient(refused)` becomes `newGuardedHTTPClient(refused, alertSendTimeout)` with identical behaviour.
  - `func fetchLegalText(ctx context.Context, c *http.Client, rawURL string) ([]byte, error)`: refuses non-`https` URLs before dialling, non-200, bodies over 2 MiB (`legalFetchMax = 2 << 20`); errors are short and safe to show the operator ("not https", "refused address", "status 404", "too large", "timeout").
  - `func canonicalAgreement(b []byte) error`: tokenizes with `golang.org/x/net/html` and returns an error naming the first disallowed token (`"element <script>"`, `"attribute onclick on <p>"`, `"link javascript:…"`, `"comment"`); nil means every token is allowed, so the stored bytes are the fetched bytes.

- [ ] **Step 1: Write the failing tests:**
  - `TestFetchLegalTextRefusesHTTP` (`http://` → "not https", no dial).
  - `TestFetchLegalTextRefusesPrivate`: an `httptest.NewTLSServer` on 127.0.0.1 with the production `refusedAddr` → "refused address".
  - `TestFetchLegalTextNoRedirect`: a TLS test server (refused func allowing loopback) answering 302 → "status 302".
  - `TestFetchLegalTextTooLarge`: a 2 MiB + 1 body → "too large".
  - `TestCanonicalAgreementAccepts`: the carloku fragment shape (`<section><h2>…</h2><p>… <a href="/terms/">terms</a></p><ul><li>…</li></ul></section>`) → nil.
  - `TestCanonicalAgreementRefuses`: table of `<script>x</script>`, `<p onclick="x">`, `<a href="javascript:x">`, `<!-- c -->`, `<img src="x">`, `<a href="http://x">` → each non-nil, and the message names the token.
  - `TestAlertClientUnchanged`: existing alert dial tests still pass (run them).
- [ ] **Step 2:** Run `go test ./internal/console -run 'TestFetchLegal|TestCanonicalAgreement|TestAlert' -count=1`; expect failures.
- [ ] **Step 3:** Implement as above; the legal client uses `newGuardedHTTPClient(refusedAddr, 10*time.Second)`.
- [ ] **Step 4:** Run the tests; expect PASS.
- [ ] **Step 5:** Commit: `console: guarded fetch and canonical check for legal documents`.

### Task 3: `/fleet/legal`

**Files:**
- Create: `internal/console/oplegal.go`, `internal/console/oplegal_test.go`, `internal/console/templates/ops_legal.html`
- Modify: `internal/console/opshell.go` (rail entry `{Key: "legal", Href: "/fleet/legal", Label: <deck id OPL-rail>}` after "backups"), `internal/console/routedecls.go`

**Interfaces:**
- Consumes: Task 1 store methods; Task 2 `fetchLegalText`, `canonicalAgreement`.
- Produces: routes `GET /fleet/legal`, `POST /fleet/legal/publish`, `POST /fleet/legal/letterhead`; `func (s *Server) legalClient() *http.Client` (a field set in `NewServer`, overridable in tests).

- [ ] **Step 1: Write the failing tests** (consoleFixture, `signInOperator`):
  - `TestOpLegalNonOperator404`: a signed-in non-operator gets the operator 404 on all three routes.
  - `TestOpLegalPublishDPA`: test TLS server serving a canonical fragment at `/dpa/1/agreement.html`; POST kind `dpa`, version `1`, url, body_url, summary → row stored with `Body` equal to the served bytes and `SHA256` its hex digest; first `dpa` row has `NeedsNotice == false` and `EffectiveAt == PublishedAt`.
  - `TestOpLegalPublishRefusesNonCanonical`: fragment with `<script>` → 400 page naming "element <script>", no row.
  - `TestOpLegalFirstPrivacyIsBaseline`: with no `privacy` row the form offers only "record the version in force" and requires an entered effective date; the stored row has `NeedsNotice == false` and that date.
  - `TestOpLegalLetterhead`: POST with entity, office, number, VAT, signatory, privacy address, footer and no logo → stored; with an SVG containing `<script>` → refused; with a 200 KB + 1 PNG → refused.
  - `TestOpLegalRequiresFreshAuth`: publish and letterhead POSTs without a fresh step-up are parked (status as the step-up tests assert), not applied.
  - `TestOpLegalListsAcceptances`: one live acceptance shows account, legal name, country, version, accepted by.
- [ ] **Step 2:** Run `go test ./internal/console -run TestOpLegal -count=1`; expect failures.
- [ ] **Step 3:** Implement the handlers with gates session → CSRF (`csrfFormOK`) → `operatorOnly` → `allowWrite` → `requireFreshAuth`; audit each publish and letterhead change with `auditSystem` (`apisystemupdate.go`). SVG logos pass the same allow-list idea: refuse `script`, `foreignObject`, any `on*` attribute, and any `href`/`xlink:href` not starting with `#`. Until a letterhead exists, the page says why no pane renders (deck copy). In slice 1, later `dpa` versions are accepted with `needs_notice` and an `effective_at` at least 35 days after publish (spec §3.1); notices themselves arrive in slice 3.
- [ ] **Step 4:** Run the tests; expect PASS. Add the deck ids used to `dpaCopyBuilt`; run `go test ./internal/console -run 'TestApprovedDPA|TestConsoleStyleguide' -count=1`.
- [ ] **Step 5:** Commit: `console: /fleet/legal publishes documents and sets the letterhead`.

### Task 4: Which version applies

**Files:**
- Create: `internal/console/dpainforce.go`, `internal/console/dpainforce_test.go`

**Interfaces:**
- Consumes: Task 1 types.
- Produces:
  - `type noticeLookup func(documentID, accountID int64) (deliveredAt *time.Time)` (slice 1 passes one that always returns nil)
  - `func dpaInForce(accepted DPAAcceptance, docs []LegalDocument, notified noticeLookup, now time.Time) LegalDocument`: the newest `dpa` document at or after the accepted one that is the accepted one, or has `EffectiveAt <= now` and (`!NeedsNotice` or delivered at least 30 days ago), per spec §3.5.
  - `func dpaPending(accepted DPAAcceptance, docs []LegalDocument, notified noticeLookup, now time.Time) *LegalDocument`: the newest later version not yet in force, for the pane's "applies from" line (nil when none).

- [ ] **Step 1: Write the failing table test** `TestDPAInForce` with cases: accepted is newest; later version with no notice needed and effective passed → later; later version needing notice, none delivered → accepted; delivered 29 days ago → accepted; delivered 30 days ago and effective passed → later; delivered 30 days ago but effective in future → accepted; three versions where only v2 qualifies → v2; account accepted v2 during v2's notice period → v2.
- [ ] **Step 2:** Run `go test ./internal/console -run TestDPAInForce -count=1`; expect failure.
- [ ] **Step 3:** Implement both functions as pure code over the slice (no store access).
- [ ] **Step 4:** Run; expect PASS.
- [ ] **Step 5:** Commit: `console: dpaInForce decides each account's DPA version`.

### Task 5: The settings pane and accepting

**Files:**
- Create: `internal/console/dpapane.go`, `internal/console/dpapane_test.go`
- Modify: `internal/console/server.go` (`page` gains `DPA *dpaPane`; `handleAccountSettings` calls `s.dpaPaneFor(&p, acct, role)`), `internal/console/templates/account_settings.html`, `internal/console/routedecls.go`

**Interfaces:**
- Consumes: Tasks 1, 4; `s.deliver` (`delivery.go:45`); `s.auditActivity` (`server.go:5220`); `s.clientIP` (`authcli.go:566`).
- Produces: `type dpaPane struct { State string /* "none" | "form" | "inforce" | "changed" */; Doc *LegalDocument; Letterhead *Letterhead; Live *DPAAcceptance; InForce *LegalDocument; Pending *LegalDocument; IsOwner bool; Errors map[string]string; Form dpaForm }`; route `POST /a/{sqid}/dpa/accept`.

- [ ] **Step 1: Write the failing tests** (consoleFixture with a published `dpa` and a letterhead):
  - `TestDPAPaneHiddenWithoutLetterhead`: no letterhead → no pane markup in `/a/{sqid}/settings`.
  - `TestDPAPaneShowsAgreement`: owner sees the stored body rendered (a sentence from the fragment appears) and hidden inputs `document_id`, `sha256`, `letterhead_id`.
  - `TestDPAAccept`: owner POST with valid fields and a fresh step-up → one row with the posted ids, `AcceptedBy` the owner, `AcceptedIP` from `clientIP`; redirect to settings; pane now "inforce"; one audit row `dpa.accept` with empty app; one delivery to the owner whose body contains the version, URL and digest.
  - `TestDPAAcceptMemberGets404`: a member POST → byte-identical 404 to a non-member's.
  - `TestDPAAcceptValidation`: empty legal name, a 201-character name, country `ZZ` → 400, form re-rendered with per-field errors, no row.
  - `TestDPAAcceptStaleDocument`: publish v2 between GET and POST → no row; pane shows the "changed" state with v2's text.
  - `TestDPAAcceptStaleLetterhead`: change the letterhead between GET and POST → same.
  - `TestDPAAcceptStaleAfterStepUpReplay`: POST without fresh auth (parked), publish v2, complete step-up so the parked form replays → no row, "changed" state.
  - `TestDPAAcceptTwiceShowsInForce`: a second owner's valid POST after the first → no second row; redirect to the in-force pane.
- [ ] **Step 2:** Run `go test ./internal/console -run 'TestDPAPane|TestDPAAccept' -count=1`; expect failures.
- [ ] **Step 3:** Implement `dpaPaneFor` (member sees "inforce" or "none" without the form; owner sees the form) and `handleDPAAccept` with gates session → CSRF → `owner` → `allowWrite` → `requireFreshAuth`, then: re-read newest `dpa` and current letterhead; refuse unless `document_id`, `sha256` and `letterhead_id` all match; validate fields per Global Constraints; `AcceptDPA`; audit; `deliver` the deck's confirmation email (link to the record page; the PDF link arrives in slice 2). Render the agreement body with `template.HTML` only after `canonicalAgreement(body) == nil` again at render time (defence in depth).
- [ ] **Step 4:** Run the tests; expect PASS. Add deck ids to `dpaCopyBuilt`.
- [ ] **Step 5:** Commit: `console: accept the DPA in account settings`.

### Task 6: The record page

**Files:**
- Create: `internal/console/dparecord.go`, `internal/console/dparecord_test.go`, `internal/console/templates/dpa_record.html`
- Modify: `internal/console/routedecls.go`, the console stylesheet only if the styleguide's print rules need a `@media print` block for this page (add it to the styleguide too)

**Interfaces:**
- Consumes: Tasks 1, 4.
- Produces: route `GET /a/{sqid}/settings/dpa`.

- [ ] **Step 1: Write the failing tests:** `TestDPARecordMemberSees` (a member sees legal name, version, URL, digest, accepted by and date, the letterhead entity, office and company number); `TestDPARecordNonMember404`; `TestDPARecordNoneYet` (no live acceptance → 404 for members, link back to settings for owners per deck copy).
- [ ] **Step 2:** Run `go test ./internal/console -run TestDPARecord -count=1`; expect failures.
- [ ] **Step 3:** Implement with `s.account` (member gate); the page uses the acceptance's own `LetterheadID` and `DocumentID`, never the current ones, and shows `dpaInForce`'s version beside the accepted one when they differ.
- [ ] **Step 4:** Run; expect PASS. Add deck ids.
- [ ] **Step 5:** Commit: `console: the DPA record page`.

### Task 7: Docs, gate and dev witness

**Files:**
- Modify: `docs/site/` console guide page that covers account settings (add a "Data processing agreement" section; copy from the deck)

- [ ] **Step 1:** Add the section; run `go test ./internal/docsite -count=1`; expect PASS.
- [ ] **Step 2:** Full gate for touched packages: `go build ./... && go vet ./internal/console/... && go test ./internal/console/... ./internal/docsite -count=1 && gofmt -l internal/console`; expect clean.
- [ ] **Step 3:** Commit: `docs: the DPA section of the console guide`; push; read `amadan ci status carlos/platform -branch dpa-and-retention` until green.
- [ ] **Step 4:** Whole-branch Astra review (brief from the template; this slice touches a security gate, so the review is required), apply findings within the round budget.
- [ ] **Step 5:** After merge and the next dev roll: on the dev console, set a letterhead, publish a test DPA from a dev-hosted fragment, accept it from a test account, see it on `/fleet/legal`, open the record page. Record the witness on #1396.

## Later plans (one each, after this merges)

2. The PDF on headed paper (spec §3.8).
3. Notices (spec §4), including `dpaInForce`'s real `noticeLookup`.
4. Retention (spec §5), with its census card.
5. Deleting: people, auto-purge, the backup inventory and operator action, the measurements (spec §6).
6. Flagship switch-on (Paul's go).
