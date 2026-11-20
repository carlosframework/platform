# Platform accounts, slice 1: the platform layer. Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An operator grants an account platform status; that account's `platform` service credential (or an owner of it) creates ownerless customer accounts linked to it, lists and changes them within the grant, mints short-lived per-customer credentials, and deploys a static site into a customer account to serving, with no person signing in.

**Architecture:** The grant is a console table read on every platform request. The link is a `platform` field (plus `platform_ref`) in the customer's bucket manifest, written in the create-only mint and mirrored in `accounts` columns (`platform`, `platform_ref`, and the mint id `platform_mint`, pre-flight C15) that `MaterializeAccounts` fills at birth only. The platform credential is a new svcrole outside Admin's union that reaches only five new `/api/cli/platform/{account}/...` doors (customer deletion is slice 2, Paul r3); per-customer credentials are a new `cli_tokens` kind that resolves to an ordinary one-account Publish or Deploy principal, but only while the link and the grant are live.

**Tech Stack:** Go; the console's SQLite store (`internal/console`); `release.Store` for the bucket; the `carlos` CLI (`clireg`, `apiSession`).

**Spec:** `docs/superpowers/specs/2026-11-19-platform-accounts-design.md` (approved by Paul 2026-11-19). Executors read both. Its file:line refs were taken at `ed6ae029`; every ref below was re-checked at `06603e71`.

## Review log

Round 1 (Astra, findings `docs/superpowers/plans/ASTRA-FINDINGS-platform-accounts-1-r1.md`, reviewed at `2871ba18`): NOT READY, four P1 and one P2. Each citation was re-read in the code before acting; all five are accepted. The plan marks every change "(Astra r1-N)".

- **r1-1 (P1), one live account per platform reference; pending creates use capacity.** Confirmed: `NextAccountID` (`mint.go:141-193`) counts a stranded manifest, so a retry after a failed row insert minted a second account, and Task 4's ref-drop on birth then kept both. Fix, one invariant in two halves: the console records a **pending mint** (its own random mint id, the ref, the name, the plan) in SQLite before the bucket write, and counts pending mints against `max_customers`; the bucket half is that `MintLinkedAccount` is **idempotent on the mint id**, which it writes into the manifest (`platform_mint`) and finds again in the scan it already does. Any later platform request finishes pending mints first, under the platform lock, so a retry, a ref-less create or a console restart all converge on the one account. Tasks 2, 4, 8.
- **r1-2 (P1), re-granting must not restore authority issued before a revoke.** Confirmed: the bearer resolves once before the handler (`authcli.go:503`), so a mint could insert after the revoke's row sweep. Fix: the grant carries a **generation** that every revoke increments. Every platform-role and per-customer credential row records the generation it was minted under; resolution accepts a row only while its generation is the grant's current active one, and the mint checks the same thing inside its insert transaction. The row sweep is dropped: the generation check is the one place this is enforced. Tasks 4, 7, 10.
- **r1-3 (P1), a platform with customers cannot be retired.** Confirmed: `deleteAccountNow` (`ownership.go:183-223`) checks, tombstones, then deletes, and a tombstoned live account is reaped at start (`materialize.go:125-138`). Fix: deletion and customer creation serialize on one lock, and customer create re-reads the platform and its grant after taking it. Pending mints count as customers in the deletion check. Round 1 used `s.lockAccount`; round 2 replaced it with the platform lifecycle lock (Astra r2-1). Tasks 8, 9.
- **r1-4 (P1), refused service requests must not write control-plane policy.** Confirmed: `writeEnableManifest` writes, audits and bumps the serial (`apiinstances.go:3841-3857`) and the service control-plane refusal comes later, in the create handler (`:1597`); the create also takes `beginCopiesMutation` itself (`:2626`). Fix: the platform-host door **writes no manifest at all**. Reconcile already serves a record whose app has no manifest (`provision/reconcile.go:1628-1636`: "the manifest only governs the API door"; absent is "no seed", "no policy"), so the door hands the create handler an in-memory default manifest through a request-context value that only `instanceManifest` reads. Every write is then the create handler's own, after its own refusals and under its own locks. Task 12.
- **r1-5 (P2), the witness must tell refusal from absence.** Confirmed: `apiAccountAppSaying` 404s a missing app (`apicli.go:95-101`), so probing `c2/site` when only `c1` has `site` proves nothing. Fix: both customers get `site`, each through its own credential, each shown working before the cross-account reads and writes are asserted. Tasks 10, 14.

Declined: none.

Round 2 (Astra, findings `docs/superpowers/plans/ASTRA-FINDINGS-platform-accounts-1-r2.md`, reviewed at `9b4c07a2`): NOT READY, one P1 and one P2, both introduced by round 1's fixes. Citations re-read; both accepted.

- **r2-1 (P1), account and billing locks have one acquisition order.** Confirmed: `startDomainPurchase` takes `planLock` (`domainbuy.go:131`), which with plans on is `lockAccount`, and then `holdBilling` (`:165`); the deletion path holds the billing hold across `deleteAccountNow` (`ownership.go:139-144`), so r1-3's account lock inside `deleteAccountNow` could deadlock with a purchase. Fix: r1-3's serialization moves off the account lock onto a **dedicated platform lifecycle lock** (`s.lockPlatformLifecycle(sqid)`), taken by customer creation (including finishing pending mints), by account deletion (platform and customer) and by nothing else. Deletion takes it in `handleDeleteAccount` before `retireForDeletion`'s billing hold, and `deleteAccountNow` takes no account lock. The global order, written into the lock comments: **platform lifecycle → account/plan → billing**. `startDomainPurchase` already takes account/plan before billing, and deletion takes lifecycle, then billing, and no account lock, so no two paths take any pair in opposite orders. The coordinator's steer gave the tail as "billing, then account/plan"; the code takes them the other way round (`domainbuy.go:131` then `:165`), so the plan records the order the code actually has. Tasks 8, 9.
- **r2-2 (P2), credential management agrees with authentication.** Confirmed: `ServicePrincipals` filters on `revoked_at = 0` only (`svcprincipal.go:456-465`), rotation matches the same rows and keeps the generation (`:486-505`), and name reservation counts live rows (`:422`, backed by `authstore.go:326`). Fix: the generation check stays the authorization rule (it is what refuses an in-flight mint), and `RevokePlatformGrant` additionally marks every platform-role and per-customer row of the platform revoked **in the same transaction** that ends the generation. Listing, rotation and name reuse then see what authentication sees. Tasks 4, 7.

Round 3 (Astra, findings `docs/superpowers/plans/ASTRA-FINDINGS-platform-accounts-1-r3.md`, reviewed at `a63af377`): NOT READY, one P1 and one P2. Round 3 is the last under the stopping rule; Paul ruled on 2026-11-19. No further plan review; the per-task reviews during the build take over.

- **r3-1 (P1), an account cannot be tombstoned while a concurrent create adds an app (Paul r3).** Confirmed: app creation takes only `planLock` (`apicli.go:555`), so r2-1's move of customer deletion onto the lifecycle lock let an app create land between the customer delete's app check and its tombstone, and a restart then reaps the account with its app rows (`materialize.go:125`, `store.go:1887`). Ruling: **customer deletion moves to slice 2.** Removed from this plan: the platform `DELETE .../customers/{customer}` door, `carlos platform customers delete`, `DeleteUnclaimedCustomer`, `ErrCustomerClaimed`, `ErrCustomerHasApps`, their copy rows and tests. Kept: a platform account cannot be deleted while it has linked customers (pending mints included), the lifecycle lock shared by customer create and account deletion, and the r2-1 deadlock fix. The slice 2 hand-off carries what customer deletion must do.
- **r3-2 (P2), the deadlock witness must reach the conflicting acquisitions (Paul r3).** Confirmed: the witness started with an app, and `deletionRefused` (`ownership.go:136`, `:167`) refused before the billing hold was taken. Fix: the witness starts from an empty account and pauses deletion after billing is held, at the first line of `deleteAccountNow` where round 1 put the account-lock acquisition. Then it creates the app and starts the domain purchase. On resume, deletion refuses without tombstoning, releases billing, and the purchase finishes. Putting the round 1 lock back at that line makes the test fail. Task 9.
- **The credential-mints-credential exception (Paul r3): accepted.** Task 10 gains a step that writes the rule and its one exception into AGENTS.md: platform role only, one customer account, at most 24 h, the minted credential can never mint, checked against the grant generation on every request. AGENTS.md does not state the rule today; it lives in code comments (`apicli.go:342`, `svcroutes_test.go:133`, `routedecls.go:762`, `:934`), which the step points at the new entry.

### Pre-flight rulings (controller)

A read-only pre-flight scan at `0f9c1e81` found 17 conflicts (`.superpowers/sdd/2026-11-19-platform-accounts-1-platform-layer/preflight.md`); the controller ruled on each and the plan marks every change "(pre-flight Cn)".

- **C1.** Test seams and the platform lock live in one `platformSeams` struct in the new `internal/console/platform_seams.go`, embedded in `Server` with one line in `server.go` (listed in Task 8). The package-global `lifetimeLockHook` used for lock events is the accepted exception to the Server-field seam rule.
- **C2.** Task 8's Files and commit now name `platform_store.go`, `applocks.go`, `platform_seams.go` and `server.go`.
- **C3.** Task 8 gains a step that restores the GET assertion in `TestRevokedPlatformCredentialIsGoneFromManagement` and runs it.
- **C4.** The ended-generation tests (Tasks 7 and 10) un-revoke the swept row with raw SQL after the re-grant and still expect 401; Task 10's false "no cli_tokens row was touched" comment is corrected.
- **C5.** The credential mint reply carries the customer's `name`; Task 11's fake and JSON test include it.
- **C6.** Task 13 lists and commits `plancaps_copy.go`, `domainbuy_copy.go` and `accounts_plan_copy.go` (home of `cliPlanCopySourcePlatform`), with a root test for the platform source line.
- **C7.** Each task adds its own copy rows: Task 7 lists and commits `platform_copy.go`; Tasks 9 and 10 list every file they commit.
- **C8.** Task 15's root test run is anchored so it runs no e2e test.
- **C9.** `auditActor` renders `platform:<sqid>/<name>` for kind `platform` (per-customer) credentials only; the platform-role credential stays `service:<sqid>/<name>` (Task 4's fixture stands).
- **C10.** Each write door answers its own failure row; `allowWrite` is 429 `door.rate`, `ErrPlatformCredentialRole` is 400 `cred.role`, store errors are the door's `*.failed` row.
- **C11.** Global Constraints gain the db-no-context ratchet: new queries use the `*Context` forms, including in `Store.DeleteAccount` and `claimRawNewServicePrincipalScoped`.
- **C12.** The grant reply carries `generation`, and its time fields are `*time.Time`.
- **C13.** `RevokePlatformGrant` revokes every live row but returns only unexpired ones, so "credentials stopped working" counts what did.
- **C14.** Task 6 raises the closed-door pin in `TestEveryClosedDoorRefusesAServiceCredential` from 103 to 106 and names the three grant doors in its message.
- **C15.** Materialization records the manifest's `platform_mint` on the account row; `LinkedCustomerCount` skips pending mints already materialized. New tests: a store-level count test (Task 4) and a restart list test (Task 8).
- **C16.** The credential door's comment states its bounds instead of claiming it is narrower than its minter in every dimension.
- **C17.** New copy rows for a create on a console with no plan catalog (`CreatedNoPlan`) and a grant with no plans (`audit.grant_no_plans`); those outputs omit the plan lines, and Task 1 mocks them for the UX pass.

## Global Constraints

House rules (from the brief, verbatim where they are rules):

- Every new user-facing string (CLI human output, errors shown to people, emails) goes in one copy table in the plan, marked "pending copy review"; implementers use the table's text and the strings are reviewed before merge. No em dashes; no real tenant names in examples (use neutral ones like shop, example.com); curly quotes in copy. The table is the "Copy table" section at the end. A string not in the table is not shipped: add a row and flag it in the task report.
- CLI human-readable output gets a UX pass before the copy review (AGENTS.md "Every UI change gets a UX pass"). Task 1 is that pass.
- Provider-neutral core: no AWS SDK in console logic; use existing store abstractions (`release.Store`, the console `Store`). No new per-box polling.
- Acceptance witness goes through production wiring (real constructors, real stores, no fabricated records). Task 14 is the one end-to-end console test: an operator grants, a platform credential creates a customer, mints a per-customer credential, deploys a static site to serving, and that credential is refused on a second customer account and after revoke.
- Local verification is targeted only: `go test ./internal/<pkg>/ -run '<TestNames>'`; never full suites, -race or e2e locally (CI runs them). If socket tests fail with path-length errors, run with `TMPDIR=/tmp/g` (`mkdir -p /tmp/g` first).
- Go: leave `GOCACHE` at its default. If the sandbox makes the cache read-only, run the go command with the sandbox off (AGENTS.md "Build & test").
- Max three cross-model review rounds on this plan (AGENTS.md "Stopping rules").
- Commit subjects under 80 chars; body after a blank line; end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

From the spec and AGENTS.md:

- Names: **platform account** and **customer account**. Never "managed" (taken by managed fleets).
- Wire shapes are additive: a manifest written before this change parses unchanged, and an unlinked manifest marshals byte-identical to today (`platform`, `platform_ref` are `omitempty`).
- The platform role is never combined with other roles, never app-bound, and reachable only through `svcrole.Exactly(svcrole.Platform)`. Admin service credentials do NOT reach platform doors (spec §12 suggestion, adopted).
- Per-customer credentials: kind `platform`; role Publish (account-wide, no app) or Deploy (one app, rungs required); expiry default 1 h, at most 24 h, at least 1 minute; checked on every request against a live link and an active grant.
- Revoking a grant refuses the platform credential and every per-customer credential from the next request, read doors included. Links stay; sites keep serving. A credential is valid only under the grant generation it was minted in, and re-granting starts a new generation (Astra r1-2).
- The ops account (`OpsAccountID`, `domains.ReservedAccountID`) and any linked account can never hold a grant.
- A platform account is never deleted while it has a live linked customer or a pending mint; deletion and customer creation take the same platform lifecycle lock (Astra r1-3, r2-1).
- Lock order (Astra r2-1): platform lifecycle → account/plan (`lockAccount`, `planLock`) → billing hold. Nothing takes a lock earlier in this list while holding a later one.
- One live account per (platform, ref), and a pending mint uses capacity until it is finished (Astra r1-1).
- A refused request writes nothing: no manifest, no audit row, no serial bump (Astra r1-4).
- Test seams are unexported func fields, nil in production, the `lapseBeforeConverge` precedent (`plangracepass.go:177`). This plan's seams (and the platform lifecycle lock) are fields of one `platformSeams` struct in `internal/console/platform_seams.go`, embedded in `Server` (pre-flight C1). The one exception is the existing package-global `lifetimeLockHook` (`lifetimes.go:171-179`), which Task 9's lock events reuse.
- The code-health ratchet's db-no-context rule (`.amadan/code-health.tsv`) counts non-context database calls per function. Every new query uses the `*Context` form (`QueryRowContext`, `ExecContext`, `QueryContext`, `BeginTx`); in a function with no ctx parameter (`Store.DeleteAccount`) pass `context.Background()` with a one-line comment (pre-flight C11).
- Linked accounts never get a Stripe customer: `holdBilling` refuses them, domain purchase refuses them, and they do not count towards anyone's free-account cap.
- Ordinary security gate order holds (AGENTS.md): session, CSRF, owner (byte-identical 404), `requireFreshAuth` last. A caller who cannot see an account gets the stdlib `404 page not found`.
- Files: no Go file past 3,000 code lines and no function past 300 grows (`make code-health`). Do not add code to `internal/console/server.go` (except the one `platformSeams` embedding line in `Server`, pre-flight C1), `apimode.go`, or the bodies of `(*Store).migrate`, `runDeploy` or `handleAPIInstanceCreate`. New code goes in the new files named in each task.
- Every new `carlos` command gets a `docs/site/cli.md` heading and a `parity/parity.tsv` row in this branch; run `make parity-doc` after editing either.
- The root binary's sources change (`internal/domains`, `internal/svcrole`, the root package), so Task 15 runs the census card flow (AGENTS.md "The census").

## Review Focus

1. **Retried creates.** A platform's server retries `customers create` with the same `ref` after a timeout, sometimes concurrently. Expect exactly one account and the same sqid in every answer (Task 8, `TestCustomerCreateConcurrentSameRefMakesOneAccount`).
2. **A mint that lands in the bucket and not in the console.** The manifest write succeeds and the row insert fails. Expect a retry, or the next console start, to converge on that one account with its ref, counted against `max_customers` throughout (Task 8, `TestCustomerCreateSurvivesAFailedFinish`; Task 5, `TestMaterializeAdoptsAStrandedLinkedMint`) (Astra r1-1).
3. **The expiry boundary.** A per-customer credential at exactly `expires_at` works; one second later it is refused like an unknown token (Task 10, `TestCustomerCredentialExpiryBoundary`).
4. **A grant that shrinks.** The operator lowers `max_customers` below the current count or drops a plan customers are on. Expect existing customers untouched, new creates refused with the cap sentence, and a PATCH onto a dropped plan refused (Task 8 `TestCustomerCreateStopsAtMaxCustomers`, Task 9 `TestCustomerPlanChangeStaysInsideTheGrant`).
5. **The platform credential at an ordinary door.** A platform credential sent to `apps list`, `deploy` or `services` on its own platform account gets the role refusal, never a widening (Task 8, `TestPlatformCredentialRefusedAtOrdinaryDoors`).

---

## File structure

Create:

- `internal/console/platform_store.go`: grant table, link columns, linked-customer queries, linked account create/ensure/rename, `migratePlatformAccounts`.
- `internal/console/platform_credentials.go`: per-customer credential mint, the live-link check, kind constants.
- `internal/console/apiplatformgrant.go`: the operator grant doors.
- `internal/console/apiplatformcustomers.go`: the platform gate and the customer doors (create, list, show, update). Customer deletion is slice 2 (Paul r3).
- `internal/console/apiplatformcredentials.go`: the per-customer credential door.
- `internal/console/apiplatformhost.go`: the Publish-reachable first static host door (§6.3).
- `internal/console/platformlinked.go`: linked-account policy used by billing, domain purchase, the free cap, deletion and notices.
- `internal/console/platform_copy.go`: console copy, from the copy table.
- `internal/console/platform_seams.go`: the `platformSeams` struct (the platform lifecycle lock and this plan's test seams), embedded in `Server` (pre-flight C1).
- Tests beside each: `platform_store_test.go`, `platform_credentials_test.go`, `apiplatformgrant_test.go`, `apiplatformcustomers_test.go`, `apiplatformhost_test.go`, `platformlinked_test.go`.
- Root: `accounts_platform.go`, `platform_cli.go`, `deploy_platformhost.go`, `platform_copy.go`, with `accounts_platform_test.go`, `platform_cli_test.go`, `platform_e2e_test.go`, and in Task 15 `approved_platform_accounts_copy_test.go`.

Modify (refs checked at `06603e71`):

- `internal/domains/mint.go` (manifest `:26-70`, `MintAccount :219`, `TombstoneAccount :268`).
- `internal/svcrole/svcrole.go` (`catalogue :83`, `Allow :125`, `Exactly :169`), its tests.
- `internal/console/store.go` (`migrate :167`; the feature-migration calls `:721-793`).
- `internal/console/server.go` (`type Server struct :1025`): one line embedding `platformSeams` (pre-flight C1).
- `internal/console/authstore.go` (kinds `:390-395`, `CLITokensContext :861`).
- `internal/console/svcprincipal.go` (`Principal :58`, `CLIPrincipalContext :112`, mint rules `:355`).
- `internal/console/apicli.go` (`auditActor :118`).
- `internal/console/apiservices.go` (mint refusal mapping `:256-299`), `internal/console/svcpage.go` (`servicePane :175`).
- `internal/console/materialize.go` (birth `:156-199`).
- `internal/console/ownership.go` (`deletionRefused :161`, `DeleteAccount :790`).
- `internal/console/accountplans.go` (sources `:18-23`).
- `internal/console/plancaps.go` (`checkNewFreeAccount :175`), `billinghold.go` (`holdBilling :81`, `billingOwner :94`), `planexempt.go` (`errBillingExempt :41`), `billingpage_copy.go`, `domainbuy.go` (`admitDomainBuy :39`), `plangracepass.go` (`notifyPlanOwners :222`, `planNoticeEmail :275`).
- `internal/console/routedecls.go` (instances list `:613`; new declarations), `svcroutes_test.go` (`closedDoors :103`).
- Root: `deploy.go` (`mintPlatformHost :1086`), `accounts.go` (`accountsUsage :33`, `accountsCommand :85`), `accounts_plan.go` (source lines `:189-196`), `commands.go` (`:149-155`), `parity/parity.tsv`, `parity/cli.tsv` and `docs/parity.md` (generated), `docs/site/cli.md`.

---

### Task 1: UX pass on the CLI output

No code. The output mocks below are AGENTS.md's UX pass done on the plan's first mocks, before anything is built or copy-reviewed. They are what Tasks 6 and 11 build ("the Task 1 mocks"); the "UX pass" note under Step 2 lists what changed.

**Files:**
- Modify: this plan (the mocks and the copy table)

- [x] **Step 1: Render each mock below at 80 columns in a terminal (scratch file under `$TMPDIR`) and check it against AGENTS.md "Every UI change gets a UX pass": state first, label/value pairs and tables, about a dozen words to understand it, problems visible as a state.**

```
$ carlos accounts platform --account bcd
bcd is a platform account
  status          on
  customers       3 of 50
  customer plans  free, personal
  default plan    free
  granted by      ops@example.com on 19 November 2026
  reason          agreed by email

$ carlos accounts platform --account bcd --revoke --reason "contract ended"
turned off platform access for bcd. credentials that stopped working: 2

$ carlos accounts platform --account bcd
bcd is a platform account
  status          off
  customers       3 of 50
  customer plans  free, personal
  default plan    free
  turned off by   ops@example.com on 20 November 2026
  reason          contract ended

$ carlos platform customers list --platform bcd
3 of 50 customer accounts, 1 over a limit, 1 near a limit
ACCOUNT  NAME     REF   PLAN      CLAIMED  USAGE
bdf      shop     4812  free      no       ok
bdg      bakery   4813  personal  no       near: object storage
bdh      florist  -     free      no       over: apps and instances

$ carlos platform customers show --platform bcd --customer bdg
bakery (bdg) is near a limit
  plan     personal
  ref      4813
  claimed  no
  created  19 November 2026
usage
  object storage      8.2 GB of 10 GB  near the limit
  apps and instances  2 of 10

$ carlos platform customers show --platform bcd --customer bdh
florist (bdh) is over a limit
  plan     free
  claimed  no
  created  19 November 2026
usage
  apps and instances  3 of 2          over, grace until 30 September 2026
  object storage      120 MB of 1 GB

$ carlos platform customers show --platform bcd --customer bdf
shop (bdf) is within its limits
  plan     free
  ref      4812
  claimed  no
  created  19 November 2026
usage
  apps and instances  1 of 2
  object storage      40 MB of 1 GB

$ carlos platform customers create --platform bcd --name shop --ref 4812
created shop (bdf) on the free plan

$ carlos platform credentials mint --platform bcd --customer bdf
minted a publish credential for shop (bdf)
  valid until  19 November 2026 15:04 UTC
  token        <the secret>
use it as CARLOS_SERVICE_TOKEN with --account bdf

$ carlos platform credentials mint --platform bcd --customer bdf --role deploy --app site --rungs edge
minted a deploy credential for app site in shop (bdf)
  valid until  19 November 2026 15:04 UTC
  token        <the secret>
use it as CARLOS_SERVICE_TOKEN with --account bdf
```

Rules the mocks carry: in each block or table, every column but the last is padded to its longest value plus two spaces (a `tabwriter` with padding 2), so a usage section aligns on its own. The status block shows "granted by" and its reason while the grant is on, and "turned off by" and the revoke's reason (not the grant's) once it is off. A customer with no ref has no `ref` line in `show` and `-` in the list. The list heading appends `ListOver` then `ListNear`, each only when its count is non-zero. `show`'s heading is `ShowOver` if any usage row is over, else `ShowNear` if any is near, else `ShowOK`; a customer with no plan gets the bare `ShowHeading`. The list's USAGE word uses the same worst-cap rule.

On a console with no plan catalog (decision D8; pre-flight C17), a grant has no plans and a customer gets no plan row, so these outputs omit the plan lines: no `customer plans` or `default plan` line; no PLAN or USAGE column in the list (none of its customers has a plan); no `plan` line, no usage section and the bare `ShowHeading` in `show`; no plan words in create:

```
$ carlos accounts platform --account bcd
bcd is a platform account
  status          on
  customers       3 of 50
  granted by      ops@example.com on 19 November 2026
  reason          agreed by email

$ carlos platform customers create --platform bcd --name shop --ref 4812
created shop (bdf)

$ carlos platform customers list --platform bcd
3 of 50 customer accounts
ACCOUNT  NAME     REF   CLAIMED
bdf      shop     4812  no
bdg      bakery   4813  no
bdh      florist  -     no

$ carlos platform customers show --platform bcd --customer bdf
shop (bdf)
  ref      4812
  claimed  no
  created  19 November 2026
```

- [x] **Step 2: Fix what reads badly in the mocks and the copy table rows they use; record each change in a short "UX pass" note under this task.** Expected: every mock leads with its state line; no line needs a second read.

**UX pass (2026-11-19).** Rendered at 80 columns from a scratch file; the longest output line in the mocks is 73 columns, and 76 in the worst case (`awake hours a month`, `10.4 GB of 10 GB`, a grace end in September). Long account names and reasons can still wrap; they are the person's own text. Every existing id is kept; each new id is named where it is added.

1. Mint: the first line was 82 columns and wrapped. The expiry moves to its own `valid until` row (`Minted` loses `, valid until %s`; new `LabelValidUntil`), and `token` joins the same label block.
2. Grant: `ValueByOn` packed who, when and why into one value (77 columns before any long reason). The reason gets its own row (`ValueByOn` is now `%s on %s`; new `LabelReason`), so a long reason wraps alone.
3. Grant: `plans` could read as the platform's own plan; it is now `customer plans`. `new accounts start on` is now `default plan`, the word the operator typed in `--default-plan`. The label column shrinks from 23 to 16.
4. Grant: the turned-off state had no mock. It is mocked now (status `off`, who and why), with the revoke reply. `Revoked` read "1 credentials" for one; it now ends `credentials that stopped working: %d`.
5. List: the heading said the count and the cap as two facts (`3 customer accounts, 50 allowed`); it is now `3 of 50`, as in the grant block, and states problems first: new `ListOver`, `ListNear` append "1 over a limit, 1 near a limit", so a list of hundreds shows its problems in the first line.
6. List: `near object storage` read as a place. `UsageNear` and `UsageOver` are now `near: %s` and `over: %s`, state word first.
7. List and show: `owned no` read as "nobody is responsible". The spec's word is "claimed", and slice 2 adds claim links, so `ColOwned` and `LabelOwned` now say `CLAIMED` and `claimed` (ids kept).
8. Show: the heading was only the name. It now leads with the state: new `ShowOK`, `ShowNear`, `ShowOver` ("bakery (bdg) is near a limit"); `ShowHeading` stays for a customer with no plan. `plan` moves above `ref`, as usage depends on it.
9. Show: `over the limit, grace until 30 September 2026` made the row 87 columns. `UsageOverLimit` is now `over, grace until %s` ("grace" is the approved word, `banner.warn`).
10. No catalog: `CreatedNoPlan` and `audit.grant_no_plans` carried planning notes inside their text; the notes move out of the copy. The list and show without a catalog are mocked too, with no plan or usage lines.

- [x] **Step 3: Commit**

```bash
git add docs/superpowers/plans/2026-11-19-platform-accounts-1-platform-layer.md
git commit -m "plan: platform accounts slice 1, CLI UX pass"
```

---

### Task 2: The link in the bucket manifest

**Files:**
- Modify: `internal/domains/mint.go`
- Test: `internal/domains/mint_test.go`

**Interfaces:**
- Produces:
  - `AccountManifest.Platform string \`json:"platform,omitempty"\`` (the platform account's sqid), `AccountManifest.PlatformRef string \`json:"platform_ref,omitempty"\`` and `AccountManifest.PlatformMint string \`json:"platform_mint,omitempty"\`` (the console's pending-mint id, 32 hex; Astra r1-1).
  - `func MintLinkedAccount(ctx context.Context, s release.Store, name, platformSqid, ref, mintID string, created time.Time) (id int64, sqid string, existing bool, err error)`: `MintAccount`'s loop with no owner and the three link fields in the same create-only write. **Idempotent on `mintID` (Astra r1-1):** before allocating, the scan that already reads every manifest body looks for a live manifest with `Platform == platformSqid && PlatformMint == mintID`; if there is one it is returned with `existing == true` and nothing is written. So a retry after a failed or ambiguous Put, or after a failure further on, finds the account its first attempt made instead of minting another.
  - `func RenameAccountManifest(ctx context.Context, s release.Store, sqid, name string) error`: CAS read-modify-write with one retry (`TombstoneAccount`'s shape), every other field kept.
  - `var ErrBadPlatformLink = errors.New(...)`.

- [ ] **Step 1: Write the failing tests**

```go
func TestMintLinkedAccountWritesTheLinkInTheCreateOnlyWrite(t *testing.T) {
	// DirStore with ops (id 1) and bcd's manifest present.
	id, sqid, existing, err := MintLinkedAccount(ctx, s, "shop", "bcd", "4812", mintA, now)
	// err == nil, existing == false; manifest at AccountManifestKey(sqid) decodes to
	// Platform "bcd", PlatformRef "4812", PlatformMint mintA, Owner "", ID id, Name "shop".
}
func TestMintLinkedAccountIsIdempotentOnItsMintID(t *testing.T) { // (Astra r1-1)
	// second call with mintA (any name): same id and sqid, existing == true, s.List unchanged;
	// a different mint id mints the next id; a tombstoned manifest carrying mintA is not a match.
}
func TestMintLinkedAccountRetryAfterAFailedPut(t *testing.T) { // (Astra r1-1)
	// store wrapper whose first Put lands the object and then returns an error (the ambiguous case):
	// first call errors; the retry with the same mint id returns that object (existing == true);
	// exactly one manifest carries mintA.
}
func TestMintLinkedAccountRefusesABadLink(t *testing.T) {
	// platformSqid "" , "not a sqid!", Sqid(ReservedAccountID), or mintID not 32 hex:
	// errors.Is(err, ErrBadPlatformLink) and s.List(ctx, "accounts/") is unchanged (nothing written).
}
func TestUnlinkedManifestIsByteIdentical(t *testing.T) {
	// json.Marshal(AccountManifest{ID:2,Sqid:"bab",Name:"a",CreatedAt:t0}) has none of the three keys;
	// a manifest body without the keys unmarshals with all three "".
}
func TestRenameAccountManifestKeepsEveryField(t *testing.T) {
	// linked manifest renamed "shop" -> "shop-2": Name changed; ID, Sqid, CreatedAt, Owner,
	// Platform, PlatformRef, PlatformMint unchanged. A missing manifest is an error wrapping os.ErrNotExist.
}
func TestTombstoneKeepsThePlatformLink(t *testing.T) {
	// TombstoneAccount on a linked manifest: Deleted() true, Owner "", Platform still "bcd".
}
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/domains/ -run 'TestMintLinkedAccount|TestUnlinkedManifestIsByteIdentical|TestRenameAccountManifest|TestTombstoneKeepsThePlatformLink' -count=1`
Expected: FAIL (undefined: MintLinkedAccount).

- [ ] **Step 3: Implement.** Split `NextAccountID`'s body into an unexported `scanManifests(ctx, s) ([]AccountManifest, error)` (same concurrency, same "unreadable is not free" rule; an unparseable body still claims nothing) and keep `NextAccountID` as max-plus-one over it. Refactor `MintAccount`'s loop into an unexported `mint(ctx, s, template AccountManifest, created, match func(AccountManifest) bool)` that both call: each attempt scans once, returns a `match` hit with `existing == true`, otherwise writes create-only at max+1 (with `skipReservedIDs`). `MintAccount` passes a nil `match`. `MintLinkedAccount` validates before the first listing: `ValidSqid(platformSqid)`, `platformSqid != Sqid(ReservedAccountID)` and a 32-hex `mintID`, else `ErrBadPlatformLink`. The ref is validated by the console (Task 8), not here. `TombstoneAccount` needs no change: it round-trips the struct, so it keeps the new fields; the test pins that.

- [ ] **Step 4: Run the tests to verify they pass** (same command). Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/domains/mint.go internal/domains/mint_test.go
git commit -m "domains: platform link fields in the account manifest"
```

---

### Task 3: The `platform` service role

**Files:**
- Modify: `internal/svcrole/svcrole.go`
- Test: `internal/svcrole/svcrole_test.go`

**Interfaces:**
- Produces: `const Platform Role = "platform"`, inserted in `catalogue` just before `Admin`, so `All()` keeps Admin last. `Allow(Platform)` panics with a message naming `Exactly(Platform)`. `Exactly(Platform)` admits only Platform. Admin's comment becomes "every role except Run, Team and Platform".

- [ ] **Step 1: Write the failing tests**

```go
func TestPlatformIsInTheCatalogueAndOutsideAdminsUnion(t *testing.T) {
	// Parse("platform") == (Platform, true); slices.Contains(All(), Platform);
	// Exactly(Platform).Permits(Admin) == false; Allow(Publish).Permits(Platform) == false.
}
func TestAllowRefusesPlatform(t *testing.T) { /* defer recover: Allow(Platform) panics, message contains "Exactly(Platform)" */ }
func TestExactlyPlatformAdmitsOnlyPlatform(t *testing.T) {
	// for every r in All(): Exactly(Platform).Permits(r) == (r == Platform)
}
```

- [ ] **Step 2: Run** `go test ./internal/svcrole/ -run 'TestPlatform|TestAllowRefusesPlatform|TestExactlyPlatform' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** in `svcrole.go`, following Run's pattern exactly. Update any existing svcrole test that enumerates `All()` and asserts Admin reaches every role (`TestAdminPermitsEveryNonEmptySet` and friends) so Platform joins Run and Team as the exceptions.
- [ ] **Step 4: Run** `go test ./internal/svcrole/ -run 'TestPlatform|TestAllow|TestExactly|TestAdmin|TestParse|TestRun|TestTeam' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/svcrole
git commit -m "svcrole: platform role, outside Admin, reachable only through Exactly"
```

---

### Task 4: Console store for grants and links

**Files:**
- Create: `internal/console/platform_store.go`, `internal/console/platform_store_test.go`
- Modify: `internal/console/store.go` (`migrate`), `internal/console/ownership.go` (`DeleteAccount :790`), `internal/console/accountplans.go`

**Interfaces:**
- Consumes: nothing from earlier tasks (the manifest work is bucket-side).
- Produces (all in `platform_store.go` unless named):

```go
const PlanSourcePlatform = "platform" // accountplans.go, beside the others
const (PlatformGrantActive = "active"; PlatformGrantRevoked = "revoked")
type PlatformGrant struct {
	AccountID    int64
	State        string
	Generation   int64 // starts at 1; every revoke adds 1 (Astra r1-2)
	MaxCustomers int
	Plans        []string // sorted, deduped; nil with no catalog
	DefaultPlan  string   // "" with no catalog
	Reason, GrantedBy string
	GrantedAt    time.Time
	RevokedBy, RevokeReason string
	RevokedAt    time.Time
}
type LinkedCustomer struct {
	ID int64; Sqid, Name, Ref string; CreatedAt time.Time
	Owners int // owner memberships; > 0 means claimed
}
var (
	ErrNotPlatform          = errors.New("console: this account is not a platform account") // no grant row, or not active
	ErrPlatformHasCustomers = errors.New("console: this platform account still has customer accounts")
)
func (s *Store) migratePlatformAccounts() error
func (s *Store) PlatformGrant(ctx context.Context, accountID int64) (*PlatformGrant, error) // nil, nil: none
func (s *Store) PutPlatformGrant(ctx context.Context, g PlatformGrant, now time.Time) error // upsert, state active, revoke fields cleared
func (s *Store) RevokePlatformGrant(ctx context.Context, accountID int64, by, reason string, now time.Time) (credentials int, err error) // credentials: unexpired rows it marked revoked (pre-flight C13)
func (s *Store) AccountPlatform(ctx context.Context, accountID int64) (platformSqid, ref string, err error) // "" when unlinked or unknown
func (s *Store) LinkedCustomers(ctx context.Context, platformSqid string) ([]LinkedCustomer, error) // live only, by id
func (s *Store) LinkedCustomer(ctx context.Context, platformSqid, customerSqid string) (*LinkedCustomer, error) // nil when not this platform's
func (s *Store) LinkedCustomerByRef(ctx context.Context, platformSqid, ref string) (*LinkedCustomer, error)
func (s *Store) LinkedCustomerCount(ctx context.Context, platformSqid string) (int, error) // live customers PLUS pending mints not yet materialized (Astra r1-1, pre-flight C15)
// PendingMint is a customer create the console has promised and not finished (Astra r1-1).
type PendingMint struct {
	MintID, Platform, Ref, Name, Plan, PlanReason, By string // MintID: 32 hex, crypto/rand
	CreatedAt time.Time
}
func (s *Store) ReservePlatformMint(ctx context.Context, m PendingMint) error // ErrPlatformRefTaken when ref is held by a live customer or another pending mint
func (s *Store) PendingPlatformMints(ctx context.Context, platformSqid string) ([]PendingMint, error) // oldest first
var ErrPlatformRefTaken = errors.New("console: that reference already names a customer account")
type NewLinkedAccount struct {
	ID int64; Sqid, Name, Platform, Ref, MintID string
	Plan, PlanReason, By string // Plan "" writes no plan row
}
// CreateLinkedAccount FINISHES a pending mint: one transaction that inserts the row and plan row
// (or, when materialization already made the row for this sqid and platform, sets a platform plan
// row in place of a default one) and deletes the pending mint. Finishing twice is a no-op.
func (s *Store) CreateLinkedAccount(ctx context.Context, a NewLinkedAccount, now time.Time) error
func (s *Store) PlatformGenerationLive(ctx context.Context, q dbQuerier, platformAccountID, generation int64) (platformSqid string, ok bool) // the one check (Astra r1-2)
func (s *Store) EnsureLinkedAccount(id int64, sqid, name, platformSqid, ref, mintID string, created time.Time) (added bool, err error) // mintID: the manifest's platform_mint, kept on the row (pre-flight C15)
func (s *Store) RenameAccount(ctx context.Context, accountID int64, name string) error
```

Schema (in `migratePlatformAccounts`, idempotent, "duplicate column" forgiven like the ALTER lists):

```sql
CREATE TABLE IF NOT EXISTS platform_grants (
  account_id INTEGER PRIMARY KEY, state TEXT NOT NULL, max_customers INTEGER NOT NULL,
  plans TEXT NOT NULL DEFAULT '[]', default_plan TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL, granted_by TEXT NOT NULL, granted_at INTEGER NOT NULL,
  revoked_by TEXT NOT NULL DEFAULT '', revoked_at INTEGER NOT NULL DEFAULT 0,
  revoke_reason TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL,
  generation INTEGER NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS platform_pending_mints (
  mint_id TEXT PRIMARY KEY, platform TEXT NOT NULL, ref TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL, plan TEXT NOT NULL DEFAULT '', plan_reason TEXT NOT NULL DEFAULT '',
  by TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS platform_pending_mints_ref ON platform_pending_mints (platform, ref) WHERE ref != '';
ALTER TABLE accounts ADD COLUMN platform TEXT NOT NULL DEFAULT '';      -- platform account sqid
ALTER TABLE accounts ADD COLUMN platform_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN platform_mint TEXT NOT NULL DEFAULT '';  -- the manifest's platform_mint (pre-flight C15)
ALTER TABLE cli_tokens ADD COLUMN platform_account_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cli_tokens ADD COLUMN platform_generation INTEGER NOT NULL DEFAULT 0;   -- Astra r1-2
CREATE INDEX IF NOT EXISTS accounts_platform ON accounts (platform) WHERE platform != '';
CREATE UNIQUE INDEX IF NOT EXISTS accounts_platform_ref ON accounts (platform, platform_ref)
  WHERE platform_ref != '' AND deleted_at = 0;
CREATE INDEX IF NOT EXISTS cli_tokens_platform ON cli_tokens (platform_account_id) WHERE platform_account_id != 0;
```

The link column holds the platform's sqid, not its id, so materialization (Task 5) never depends on the order accounts are listed in.

- [ ] **Step 1: Write the failing tests** (`platform_store_test.go`, using `Open` on `t.TempDir()` like `store_test.go`)

```go
func TestPlatformGrantRoundTrip(t *testing.T)            // Put, read back every field; second Put re-grants (state active, revoke fields "", generation unchanged)
func TestRevokePlatformGrantEndsItsGeneration(t *testing.T) { // (Astra r1-2, r2-2)
	// grant gen 1; rows: kind 'platform' platform_account_id=P (2), kind 'service' role 'platform' account_id=P (1),
	// kind 'service' role 'publish' account_id=P (1), kind 'platform' platform_account_id=Q (1),
	// kind 'platform' platform_account_id=P already expired (1; pre-flight C13).
	// RevokePlatformGrant(P) returns 3, generation 2, state "revoked"; those three rows and the expired one
	// have revoked_at != 0 (the expired row is revoked but not counted); the publish and Q rows are untouched.
	// PlatformGenerationLive(P, 1) false; PutPlatformGrant again: (P, 2) true, (P, 1) still false.
}
func TestPendingMintsCountAndHoldTheirRef(t *testing.T) { // (Astra r1-1)
	// ReservePlatformMint(ref 4812): LinkedCustomerCount 1 with no account row; a second reservation or a
	// live customer with ref 4812 -> ErrPlatformRefTaken; CreateLinkedAccount(MintID) -> count still 1,
	// PendingPlatformMints empty; CreateLinkedAccount again with the same MintID -> nil, nothing changes.
}
func TestCreateLinkedAccountFinishesOverAMaterializedRow(t *testing.T) { // (Astra r1-1)
	// EnsureLinkedAccount made the row (default plan row from EnsureDefaultPlans); CreateLinkedAccount with the
	// same sqid and platform: plan row now source platform, pending mint gone, still one account.
}
func TestLinkedCustomerCountSkipsAMaterializedPendingMint(t *testing.T) { // (pre-flight C15)
	// ReservePlatformMint(mintA, ref 4812) -> count 1; EnsureLinkedAccount(..., mintA, ...) (the restart birth)
	// -> count still 1, not 2; CreateLinkedAccount(mintA) -> count 1, pending mints empty.
	// A ref-less pending mint (ref "") materialized the same way also counts once.
}
func TestCreateLinkedAccountHasNoMembersAndAPlatformPlan(t *testing.T) {
	// Members(id) empty; AccountPlatform == ("bcd", "4812"); AccountPlan(id).Source == PlanSourcePlatform,
	// Plan == "personal", UpdatedBy == "service:bcd/cms"; no launch sponsorship row even with a rule recorded.
}
func TestLinkedCustomerRefIsUniquePerPlatform(t *testing.T) // same ref on bcd twice: second CreateLinkedAccount errors; same ref on bcf is fine; after Store.DeleteAccount on the customer the ref is free again
func TestLinkedCustomersListsOnlyThisPlatformsLiveAccounts(t *testing.T)
func TestEnsureLinkedAccountDropsAConflictingRef(t *testing.T) // a second birth with a taken ref is added with Ref ""
func TestDeleteAccountRefusesAPlatformWithCustomers(t *testing.T) // errors.Is(err, ErrPlatformHasCustomers) for a live customer and for a pending mint alone (Astra r1-3); after both are gone it succeeds
func TestMigrateIsIdempotentWithPlatformTables(t *testing.T) // Open, Close, Open the same file: no error
```

- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestPlatformGrantRoundTrip|TestRevokePlatformGrant|TestPendingMints|TestCreateLinkedAccount|TestLinkedCustomer|TestEnsureLinkedAccount|TestDeleteAccountRefusesAPlatform|TestMigrateIsIdempotentWithPlatform' -count=1`. Expected: FAIL.

- [ ] **Step 3: Make room in `migrate` first.** `(*Store).migrate` is 389 code lines, held by the ratchet. Replace the run of feature calls from `migrateCLIAuth` to `migrateDomains` (`store.go:721-793`) with one `migrateFeatures()` method that iterates an ordered `[]func() error{s.migrateCLIAuth, s.migrateLinks, ...}` in the same order, carrying each call's comment onto its element, and append `s.migratePlatformAccounts` last. No reordering, nothing else changed. `migrate` shrinks; nothing grows.

- [ ] **Step 4: Implement the store.** Points the signatures leave open:
  - Every query in this file and every query added to an existing function uses the `*Context` forms (Global Constraints, pre-flight C11).
  - `LinkedCustomerCount` (pre-flight C15): live accounts with `platform = ?` plus pending mints of that platform whose `mint_id` is not the `platform_mint` of a live account, so a mint materialized after a restart and not yet finished counts once.
  - `CreateLinkedAccount` (Astra r1-1): one transaction. If a live row with this id, sqid and platform exists (materialized first), keep it and only replace a `default`-source plan row; otherwise insert the `accounts` row with `platform`, `platform_ref`, `platform_mint`. When `Plan != ""`, the plan row through `accountPlanUpsertSQL`/`accountPlanUpsertArgs` with `PlanSourcePlatform`. Then `DELETE FROM platform_pending_mints WHERE mint_id = ?`. No membership. No `sponsorOnInsertTx`: a linked account's plan is its platform's (decision D9).
  - `ReservePlatformMint`: one transaction: a non-empty ref held by a live linked account of that platform or by another pending mint is `ErrPlatformRefTaken`; otherwise insert. The partial unique index backs it.
  - `PlatformGenerationLive` (Astra r1-2): `SELECT p.sqid FROM platform_grants g JOIN accounts p ON p.id = g.account_id WHERE g.account_id = ? AND g.state = 'active' AND g.generation = ? AND p.deleted_at = 0`. `dbQuerier` is the `QueryRowContext` interface both `*sql.DB` and `*sql.Tx` satisfy, so the resolver and the mint transactions ask the identical question.
  - `EnsureLinkedAccount`: `EnsureAccount`'s body (share an unexported helper) plus the three columns (`platform`, `platform_ref`, `platform_mint`); inside its transaction, a ref already held by a live account of the same platform is dropped to `""` before the insert, so the unique index can never turn a birth into an ignored insert. No sponsorship either.
  - `DeleteAccount` (`ownership.go:790`): inside its transaction, before the deletes, count live accounts whose `platform` is this account's sqid plus its pending mints; non-zero is `ErrPlatformHasCustomers` (Astra r1-3). The function takes no ctx, so the new queries are `tx.QueryRowContext(context.Background(), ...)` with a one-line comment; the existing non-context calls stay as they are, so the ratchet's counts for it do not grow (pre-flight C11).
  - `RevokePlatformGrant` (Astra r1-2, r2-2): one transaction: set state revoked and `generation = generation + 1`, and `UPDATE cli_tokens SET revoked_at = ? WHERE revoked_at = 0 AND ((kind = 'platform' AND platform_account_id = ?) OR (kind = 'service' AND role = 'platform' AND account_id = ?))`. It returns only the rows that were still working: count, in the same transaction and before the update, those rows with `expires_at = 0 OR expires_at > now` (pre-flight C13). Expired rows are revoked too but not counted, because "credentials stopped working" must count what did. Two rules, two jobs: the generation check is **authorization** (every resolution and every mint asks `PlatformGenerationLive`, so a mint in flight across the revoke is refused even though its row did not exist when the sweep ran); the sweep is **bookkeeping**, so listing, rotation and name reservation, which read `revoked_at`, agree with authentication. A missing grant is `ErrNotPlatform`. `PutPlatformGrant` never changes the generation, so a re-grant after a revoke runs under the new one.

- [ ] **Step 5: Run** the Step 2 command, then the existing migration and deletion tests: `go test ./internal/console/ -run 'TestOpen|TestMigrate|TestDeleteAccount|TestEnsureAccount' -count=1`. Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/console/platform_store.go internal/console/platform_store_test.go internal/console/store.go internal/console/ownership.go internal/console/accountplans.go
git commit -m "console: platform grants, pending mints and customer links"
```

---

### Task 5: Materialization carries the link, at birth only

**Files:**
- Modify: `internal/console/materialize.go` (birth branch `:156-199`)
- Test: `internal/console/materialize_test.go` (append)

**Interfaces:**
- Consumes: `domains.AccountManifest.Platform/PlatformRef/PlatformMint` (Task 2), `Store.EnsureLinkedAccount` (Task 4).
- Produces: nothing new; behaviour only.

- [ ] **Step 1: Write the failing tests**

```go
func TestMaterializeCarriesThePlatformLinkAtBirth(t *testing.T)
	// manifest bdf {platform:"bcd", platform_ref:"4812"}, no owner -> AccountPlatform(bdf) == ("bcd","4812"), Members empty
func TestMaterializeNeverLinksAnAccountAfterBirth(t *testing.T)
	// materialize bdf unlinked; rewrite its manifest with platform "bcd"; materialize again -> AccountPlatform(bdf) == ("", "")
func TestMaterializeRefusesASelfOrOpsLink(t *testing.T)
	// platform == own sqid, == Sqid(1), or not ValidSqid -> materialized unlinked (row exists, AccountPlatform "")
func TestMaterializeAdoptsAStrandedLinkedMint(t *testing.T)
	// domains.MintLinkedAccount with no console row, then MaterializeAccounts -> LinkedCustomers("bcd") contains it,
	// and its row's platform_mint is the manifest's (pre-flight C15)
func TestLinkedOwnerlessAccountReachesNobody(t *testing.T)
	// after birth: AccountsFor(any address) never returns it; GET /a/<sqid>/ as a signed-in person is the stdlib 404
```

- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestMaterializeCarries|TestMaterializeNeverLinks|TestMaterializeRefusesASelf|TestMaterializeAdoptsAStranded|TestLinkedOwnerlessAccountReachesNobody' -count=1`. Expected: FAIL on the first four.
- [ ] **Step 3: Implement.** In the birth branch only: when `m.Platform != ""` and it passes the same checks as `MintLinkedAccount` plus `m.Platform != m.Sqid`, call `EnsureLinkedAccount` with `m.PlatformMint` (pre-flight C15); when it fails them, log one line naming the manifest and call `EnsureAccount` (unlinked and ownerless: unreachable, which is the safe side). The `a != nil` branch stays "settled": no link is ever adopted after birth, for the same reason `materializeOwner` runs once (its comment `:204-249` is the argument; add one sentence there saying the link follows the same rule).
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestMaterialize'`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/console/materialize.go internal/console/materialize_test.go
git commit -m "console: materialize the platform link at an account's birth only"
```

---

### Task 6: The operator grant door and `carlos accounts platform`

**Files:**
- Create: `internal/console/apiplatformgrant.go`, `internal/console/apiplatformgrant_test.go`, `internal/console/platform_copy.go`, `accounts_platform.go`, `accounts_platform_test.go`, `platform_copy.go`
- Modify: `internal/console/routedecls.go`, `internal/console/svcroutes_test.go` (`closedDoors`), `accounts.go`, `parity/parity.tsv`, `docs/site/cli.md`

**Interfaces:**
- Consumes: Task 4 store.
- Produces:
  - Doors, all `Kind: kindCLI, Allow: svcrole.Set{}` (person only; added to `closedDoors`):
    `GET /api/cli/accounts/{account}/platform` → `handleAPIPlatformGrantGet`;
    `PUT /api/cli/accounts/{account}/platform` → `handleAPIPlatformGrantPut`;
    `POST /api/cli/accounts/{account}/platform/revoke` → `handleAPIPlatformGrantRevoke`.
  - Wire: `type platformGrantReply struct { Account string; Platform bool; State string; Generation int64; MaxCustomers, Customers int; Plans []string; DefaultPlan, Reason, GrantedBy string; GrantedAt *time.Time; RevokedBy, RevokeReason string; RevokedAt *time.Time }` (JSON snake_case; `generation` is the grant's current generation; the time fields are pointers with `omitempty`, pre-flight C12); `type putPlatformGrantRequest struct { MaxCustomers int; Plans []string; DefaultPlan, Reason string }`; revoke body `{ "reason": string }`, reply `platformGrantReply` plus `"credentials_ended": int` (unexpired credentials of the generation the revoke ended; Astra r1-2, pre-flight C13).
  - `func (s *Server) platformGrantDoor(w http.ResponseWriter, r *http.Request) (addr string, acct *Account, ok bool)`: `accountPlanDoor`'s gate (`apiaccountplan.go:45`) without the catalog requirement: `cliUser`, `IsOperator` else stdlib 404, `AccountBySqid` else 404.
  - CLI: `func runAccountsPlatformWithSession(ctx context.Context, sess *apiSession, args []string, out io.Writer) error`; `raw("platform", op, runAccountsPlatform)` in `accountsCommand`; session methods `platformGrant`, `putPlatformGrant`, `revokePlatformGrant` in `accounts_platform.go`.

Rules the handler enforces, in order, on PUT: write budget (`allowWrite`) → reason non-empty (`grant.reason`) → `acct.ID == OpsAccountID` is 409 `grant.ops` → linked account (`AccountPlatform != ""`) is 409 `grant.linked` → `1 <= max_customers <= 10000` else 400 `grant.max` → with a catalog: `plans` non-empty, each in `cat.Plans`, `default_plan` among them, else 400 `grant.plans`; without one: `plans` and `default_plan` empty, else 400 `grant.no_catalog` → `PutPlatformGrant`, audit on the platform account (`platform-grant`, copy `audit.grant`, or `audit.grant_no_plans` for a grant with no plans, pre-flight C17). Revoke: reason required, no grant is 409 `grant.not_platform`, else `RevokePlatformGrant` and audit (`audit.revoke`). A store error on PUT or revoke is 500 `grant.failed` (pre-flight C10). GET on an account with no grant answers 200 `{"platform": false}`.

- [ ] **Step 1: Write the failing console tests** (`newConsoleFixture`, `planOperatorToken`, `examplePlanCatalog` from the existing tests)

```go
func TestPlatformGrantDoorIsOperatorOnly(t *testing.T)            // owner token: GET/PUT/revoke all "404 page not found\n"; nothing written
func TestPlatformGrantDoorRefusesOpsAndCustomerAccounts(t *testing.T) // 409 with platformCopy["grant.ops"], ["grant.linked"]
func TestPlatformGrantValidatesPlansAgainstTheCatalog(t *testing.T) // unknown plan, default not in plans, max 0 and 10001 -> 400s
func TestPlatformGrantWithoutACatalog(t *testing.T)               // max only -> 200; plans set -> 400 grant.no_catalog
func TestPlatformRevokeAndRegrant(t *testing.T)                   // revoke -> state revoked, credentials_ended counted, reply generation +1; PUT again -> active, reply generation unchanged from the revoke's
func TestPlatformGrantDoorsAreClosedToEveryRole(t *testing.T)    // serviceToken(Admin) at each door -> the closed-door 403
```

- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestPlatformGrant|TestPlatformRevokeAndRegrant|TestEveryCLIDoorNamesItsRoles|TestEveryClosedDoorRefusesAServiceCredential' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement the doors** in `apiplatformgrant.go`; add the three declarations beside the plan doors (`routedecls.go:996-997`) and the three patterns to `closedDoors` with a comment: "Granting platform status is an operator's act; no credential reaches it." In `TestEveryClosedDoorRefusesAServiceCredential` (`svcroutes_test.go:1761`) raise the pinned count from 103 to 106 and add "three platform grant doors" to its message (pre-flight C14).
- [ ] **Step 4: Write the failing CLI tests** (`accounts_platform_test.go`, the `accounts_plan_test.go` pattern: an `httptest` console fake and `runAccountsPlatformWithSession`)

```go
func TestAccountsPlatformShowPrintsTheGrant(t *testing.T)   // output lines equal the Task 1 mock with the copy constants
func TestAccountsPlatformShowWithoutPlans(t *testing.T)    // reply with no plans: the Task 1 no-catalog mock, no "customer plans" or "default plan" line (pre-flight C17)
func TestAccountsPlatformShowNotAPlatform(t *testing.T)     // cliPlatformCopyNotPlatform
func TestAccountsPlatformGrantSendsTheGrant(t *testing.T)   // PUT body {max_customers:50, plans:["free","personal"], default_plan:"free", reason:"r"}
func TestAccountsPlatformFlagRefusals(t *testing.T)          // --grant with --revoke; --plans without --grant; --grant without --reason -> errors, nothing sent
```

- [ ] **Step 5: Implement the CLI.** Flags: `--account` (required, `explicitStoreAccount`), `--grant`, `--revoke` (bools), `--max-customers`, `--plans` (comma list), `--default-plan`, `--reason`, `--console`. No `--grant`/`--revoke` shows. Session via `requirePlanAPISession`'s pattern with its own "needs a console" sentence (`cliPlatformCopyNeedsConsole`). Add the `plan` line's sibling to `accountsUsage`; add parity row `op-accounts-platform	operator	operator	accounts platform				The operator account pages show grants in slice 3.`; add `### carlos accounts platform` to `docs/site/cli.md` (copy table, docs rows). Run `make parity-doc`.
- [ ] **Step 6: Run** `go test . -run 'TestAccountsPlatform|TestCLIProjection|TestParity' -count=1` and `go test ./internal/parity/ ./internal/docsite/ -count=1`. Expected: PASS.
- [ ] **Step 7: Commit**

```bash
git add internal/console/apiplatformgrant*.go internal/console/platform_copy.go internal/console/routedecls.go internal/console/svcroutes_test.go accounts.go accounts_platform*.go platform_copy.go parity docs/parity.md docs/site/cli.md
git commit -m "accounts platform: operator grants and revokes platform status"
```

---

### Task 7: The platform credential through the services door

**Files:**
- Modify: `internal/console/svcprincipal.go`, `internal/console/apiservices.go`, `internal/console/svcpage.go`, `internal/console/platform_copy.go` (the `svc.*` rows; pre-flight C7)
- Test: `internal/console/platform_credentials_test.go` (create)

**Interfaces:**
- Consumes: `svcrole.Platform` (Task 3), `Store.PlatformGrant`, `Store.PlatformGenerationLive` (Task 4).
- Produces:
  - `var ErrAppScopedPlatform = errors.New("console: a platform credential is never bound to an app")`; mint returns it, and `ErrNotPlatform` when the account has no active grant (checked inside the mint transaction).
  - A platform-role row stores `platform_account_id` = its own account and `platform_generation` = the grant's generation read **inside the mint transaction** (Astra r1-2).
  - `Principal` gains `PlatformAccountID int64`, `Platform string` (platform sqid) and `PlatformGeneration int64`; zero for every other credential.
  - `CLIPrincipalContext` resolves a platform-role row only when its app is empty and `PlatformGenerationLive(row.platform_account_id, row.platform_generation)` holds (Astra r1-2), and refuses any non-platform row whose `platform_account_id` or `platform_generation` is not 0 (Task 10 adds the `platform` kind).

- [ ] **Step 1: Write the failing tests**

```go
func TestServicesDoorMintsAPlatformCredentialOnlyOnAGrantedAccount(t *testing.T)
	// owner POST /api/cli/services/<acct> {name:"cms", role:"platform"}: no grant -> 409 platformCopy["svc.not_platform"];
	// grant -> 201 with role "platform" and app "". (Task 8 adds the assertion that its doors are the platform patterns.)
func TestPlatformCredentialTakesNoApp(t *testing.T)            // {role:"platform", app:"site"} -> 400 platformCopy["svc.platform_app"]
func TestPlatformRoleRowWithAnAppDoesNotResolve(t *testing.T)  // raw row kind service role platform app "x" -> CLIPrincipal ok == false
func TestRowWithAPlatformAccountIDOnlyResolvesAsPlatformKind(t *testing.T) // kind service role publish + platform_account_id 5 -> refused
func TestPlatformCredentialFromAnEndedGenerationIsRefused(t *testing.T) { // (Astra r1-2)
	// mint P under gen 1; RevokePlatformGrant; PutPlatformGrant (gen 2, active): P -> 401 at a platform door.
	// Then un-revoke P's row with raw SQL (UPDATE cli_tokens SET revoked_at = 0 WHERE credential_id = ?), so only
	// the generation check can refuse it: P -> still 401 (pre-flight C4). A fresh mint now resolves with PlatformGeneration 2.
}
func TestRevokedPlatformCredentialIsGoneFromManagement(t *testing.T) { // (Astra r2-2)
	// owner mints "cms" (role platform); RevokePlatformGrant; PutPlatformGrant. Then, in order:
	// GET /api/cli/services/<p> does not list "cms"; POST .../services/<p>/cms/rotate -> 404 (ErrNoServicePrincipal),
	// no token issued; POST /api/cli/services/<p> {name:"cms", role:"platform"} -> 201; the new token resolves with
	// PlatformGeneration 2 and reaches GET /api/cli/platform/<p>/customers -> 200; the old token still -> 401.
}
func TestBrowserMintFormDoesNotOfferPlatform(t *testing.T)     // servicePane's ServiceRoles has no "platform"
```

- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestServicesDoorMintsAPlatform|TestPlatformCredentialTakesNoApp|TestPlatformRoleRowWithAnApp|TestRowWithAPlatformAccountID|TestPlatformCredentialFromAnEndedGeneration|TestRevokedPlatformCredentialIsGoneFromManagement|TestBrowserMintFormDoesNotOfferPlatform' -count=1`. Expected: FAIL. (The management test needs Task 8's customer list door; until Task 8 lands, assert the new token's resolution instead of the GET; Task 8's Step 5 puts the GET back and runs it, pre-flight C3.)
- [ ] **Step 3: Implement.** In `claimRawNewServicePrincipalScoped` (`svcprincipal.go:355`), beside the Service rule: Platform with an app is `ErrAppScopedPlatform`; inside the existing transaction, read the grant with `tx.QueryRowContext` (the function is on the db-no-context ratchet, pre-flight C11): missing or not active is `ErrNotPlatform`; otherwise insert with that generation (Astra r1-2). The services door is person-only, so a mint paused across a revoke and re-grant takes the generation current at its insert, which is the authority its owner holds then. Map both in `handleAPIServiceCreate` (`apiservices.go:256-299`) to 400 and 409 with the copy rows. Add `platform_account_id` and `platform_generation` to the `CLIPrincipalContext` SELECT and the checks above. `servicePane` skips `svcrole.Platform` when building `ServiceRoles`.
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestServiceCreate|TestCLIPrincipal'`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/console/svcprincipal.go internal/console/apiservices.go internal/console/svcpage.go internal/console/platform_copy.go internal/console/platform_credentials_test.go
git commit -m "console: mint platform credentials on granted accounts only"
```

---

### Task 8: The platform gate, customer create, list and show

**Files:**
- Create: `internal/console/apiplatformcustomers.go`, `internal/console/apiplatformcustomers_test.go`, `internal/console/platform_seams.go`
- Modify: `internal/console/routedecls.go`, `internal/console/platform_copy.go`, `internal/console/platform_store.go` (`LinkedCustomerPlans`), `internal/console/applocks.go` (`lockPlatformLifecycle`), `internal/console/server.go` (one line embedding `platformSeams` in `Server`; pre-flight C1, C2), `internal/console/platform_credentials_test.go` (Step 5, pre-flight C3)

**Interfaces:**
- Consumes: Tasks 2, 4, 7.
- Produces:
  - Declarations, all `Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Platform)`. The path segment is `{account}` (not the spec's `{platform}`) so `apiPrincipalAccount` binds it unchanged (decision D1):
    `POST /api/cli/platform/{account}/customers` → `handlePlatformCustomerCreate`;
    `GET /api/cli/platform/{account}/customers` → `handlePlatformCustomerList` (optional `?ref=`);
    `GET /api/cli/platform/{account}/customers/{customer}` → `handlePlatformCustomerShow`;
    `PATCH` on the same path → Task 9; `POST .../customers/{customer}/credentials` → Task 10. No `DELETE` in slice 1 (Paul r3).
  - ```go
    type platformCaller struct {
    	P        Principal
    	Platform *Account
    	Grant    *PlatformGrant
    	Actor    string // auditActor(P, Platform)
    }
    func (s *Server) platformGate(w http.ResponseWriter, r *http.Request) (platformCaller, bool)
    func (s *Server) platformCustomer(w http.ResponseWriter, r *http.Request, c platformCaller) (*LinkedCustomer, *Account, bool)
    type platformCustomerView struct {
    	Account    string              `json:"account"`
    	Name       string              `json:"name"`
    	Ref        string              `json:"ref,omitempty"`
    	Plan       string              `json:"plan,omitempty"`
    	PlanSource string              `json:"plan_source,omitempty"`
    	Claimed    bool                `json:"claimed"`
    	CreatedAt  time.Time           `json:"created_at"`
    	Usage      []platformUsageView `json:"usage"`
    }
    type platformUsageView struct {
    	Cap       string     `json:"cap"`
    	Used      int64      `json:"used"`
    	Limit     int64      `json:"limit"`
    	Level     string     `json:"level"`
    	GraceEnds *time.Time `json:"grace_ends,omitempty"`
    }
    func validPlatformRef(ref string) bool // 1-64 of [A-Za-z0-9._:-]
    // finishPendingMints finishes every pending mint of the platform, oldest first: MintLinkedAccount
    // with the mint's id (idempotent, Task 2), startNewAccountAnalytics, CreateLinkedAccount. The caller
    // holds s.lockPlatformLifecycle(platform.Sqid). It stops at the first failure and returns it (Astra r1-1).
    // platform_seams.go (pre-flight C1): one struct, embedded in Server with a single line in server.go.
    // Tasks 9 and 10 add their seams to it; nothing else of this plan becomes a Server field.
    type platformSeams struct {
    	platformLocks keyedLocks // the platform lifecycle lock's table
    	// Test seam, nil in production: called with "lock" just before create takes the platform lock,
    	// "mint" before MintLinkedAccount and "finish" before CreateLinkedAccount; a non-nil error is
    	// treated as that step failing. A test may block in it to interleave.
    	platformMintStep func(step string) error
    }
    // lockPlatformLifecycle is the platform lifecycle lock (Astra r2-1), in applocks.go over
    // platformSeams.platformLocks, emitting lockEvent("platform", sqid, ...) like lockHostname does. Its comment
    // states the order: platform lifecycle -> account/plan -> billing hold. Taken by customer creation, pending-mint
    // finishing and account deletion (handleDeleteAccount), and nothing else.
    func (s *Server) lockPlatformLifecycle(sqid string) func()
    func (s *Server) finishPendingMints(ctx context.Context, platform *Account) error
    ```
  - List reply `{"platform": sqid, "max_customers": n, "count": n, "customers": [...]}`; create reply 201 `{"created": true, "customer": view}` or 200 `{"created": false, "customer": view}` on a ref hit.

`platformGate` order: `apiPrincipalAccount` (service binding or membership; the family's 404) → a person who is not an owner gets 403 `door.not_owner` → `PlatformGrant` missing is 403 `door.not_platform`, revoked is 403 `door.revoked` (a service principal of an ended generation never gets here: resolution refused it, Task 7) → when the platform has pending mints, take `s.lockPlatformLifecycle(platform.Sqid)`, run `finishPendingMints`, and release the lock before the handler runs (the lock is not re-entrant; create takes it again in its step 2); on a read door a failure is logged and the request goes on, on a write door it is 502 with that door's own failure row: `create.failed` for create, `update.failed` for update (Task 9), `cred.failed` for the credential mint (Task 10) (Astra r1-1, pre-flight C10). The gate takes the row from its caller. One indexed query when there are none. `platformCustomer`: `LinkedCustomer(platform.Sqid, PathValue("customer"))` nil is the stdlib 404, whatever the reason.

Create, in order. The invariant (Astra r1-1): **one live account per (platform, ref), and a promised account uses capacity from the moment it is promised until it exists.** It holds because the promise (`ReservePlatformMint`) is written before the bucket is touched, the bucket write is idempotent on the promise's id, and every path finishes promises before it reads capacity or refs.

1. Decode `{name, ref, plan}` → `ValidAccountName` (`create.name`) → `ref == "" || validPlatformRef` (`create.ref`) → plan: empty means `Grant.DefaultPlan`; non-empty must be in `Grant.Plans` (`create.plan`); with no catalog a named plan is `create.no_catalog_plan`.
2. Take `s.lockPlatformLifecycle(platform.Sqid)`, the lock platform deletion also takes (Astra r1-3, r2-1). Hold no account/plan lock or billing hold while taking it. Under it, re-read: `AccountByIDContext(platform.ID)` nil is the stdlib 404, and the grant must still be active with the generation the gate saw, else 403 `door.revoked`. Nothing below runs for a platform being deleted or revoked.
3. `finishPendingMints` (502 `create.failed` on error). This is what makes a retry after a failed finish, or the first request after a restart, land on the account the first attempt minted.
4. A ref held by a live customer: answer 200 with it, spending nothing.
5. `allowCreate(P)` (`create.rate`, 429) → `LinkedCustomerCount >= MaxCustomers` (pending mints included) is 409 `create.cap`.
6. `ReservePlatformMint` with a fresh mint id (`newCredentialID()`'s 128 random bits, hex).
7. `domains.MintLinkedAccount(..., mintID, now)` → `startNewAccountAnalytics` → `CreateLinkedAccount` (`MintID`; plan reason `fmt.Sprintf("platform %s", platform.Sqid)`, by `Actor`) → audit on the platform account (`audit.customer_create`) and on the customer (`audit.customer_created_by`) → 201.

A failure in step 7 leaves the pending mint in place, logs the mint id (and the sqid once known) like `mintAccount` does (`server.go:3155-3190`), and answers 502 `create.failed`. The pending mint keeps counting against the cap and keeps its ref, and the next platform request finishes it. A console restart in between converges too: `MaterializeAccounts` births the stranded manifest as a linked account with its ref (Task 5), and the next `finishPendingMints` finds that manifest by mint id and finishes over the existing row (`CreateLinkedAccount`'s materialized case). No path deletes a pending mint except finishing it.

Usage: the customer's `plan_cap_state` rows whose `Period == capPeriod(Cap, now)`, in `capOrder`. The list must not run two queries per customer (up to 10000 of them on a one-connection database), so it reads both in two queries through a new store method in `platform_store.go`:

```go
// LinkedCustomerPlans returns every live customer's plan row and cap rows, keyed by account id,
// with one query each: WHERE account_id IN (SELECT id FROM accounts WHERE platform = ? AND deleted_at = 0).
func (s *Store) LinkedCustomerPlans(ctx context.Context, platformSqid string) (map[int64]AccountPlanRow, map[int64][]capState, error)
```

Show uses `AccountPlanContext` and `CapStatesContext` for its one customer.

- [ ] **Step 1: Write the failing tests** (fixture helpers: a `grantPlatform(t, fx, sqid, max, plans...)` and `platformToken(t, fx, platformID, "cms")` built on `serviceToken`; put them in the test file)

```go
func TestPlatformDoorsTakeOnlyThePlatformRole(t *testing.T)   // every pattern under /api/cli/platform/ has Exactly(Platform); no other pattern permits Platform; a services-door mint of role platform answers doors == exactly those patterns
func TestAdminCredentialIsRefusedAtPlatformDoors(t *testing.T) // serviceToken(Admin) on the platform account -> 403 role refusal
func TestPlatformDoorRefusesANonPlatformAndARevokedGrant(t *testing.T)
func TestPlatformDoorAdmitsAnOwnerNotAMember(t *testing.T)    // owner person token 200; member token 403 door.not_owner; stranger 404
func TestCustomerCreateMintsALinkedOwnerlessAccount(t *testing.T)
	// 201; manifest Platform == platform sqid, Owner ""; Members empty; plan row source platform, plan == grant default
func TestCustomerCreateIsIdempotentOnRef(t *testing.T)         // second create, same ref, other name -> 200 created:false, same sqid
func TestCustomerCreateConcurrentSameRefMakesOneAccount(t *testing.T) // 8 goroutines, same ref -> one sqid, LinkedCustomerCount == 1
func TestCustomerCreateSurvivesAFailedFinish(t *testing.T) { // (Astra r1-1): failure injection, retry, restart
	// max_customers 1. platformMintStep fails "finish" once: create ref 4812 -> 502; one manifest with Platform == p,
	// no account row, one pending mint; LinkedCustomerCount == 1.
	// create ref 4813 -> 409 create.cap (the pending mint holds the only slot), and no new manifest.
	// retry ref 4812 -> 200 created:false (finished by step 3, then the ref hit); same sqid as the stranded manifest;
	// accounts/ holds exactly one manifest for p; pending mints empty.
}
func TestCustomerCreateSurvivesAFailedMintPut(t *testing.T) { // (Astra r1-1)
	// releases wrapper whose first Put on accounts/ lands the object and then errors: create -> 502;
	// retry -> 200 or 201 with the sqid of the object that landed; one manifest for p.
}
func TestCustomerCreateConvergesAcrossARestart(t *testing.T) { // (Astra r1-1)
	// platformMintStep fails "finish": 502. Close the Server; NewServer over the SAME console.db and DirStore
	// (startup runs MaterializeAccounts, Task 5). GET .../customers -> exactly one customer, ref "4812",
	// plan_source "platform" (the gate finished the mint over the materialized row); pending mints empty.
}
func TestCustomerListCountsAMaterializedMintOnceAfterARestart(t *testing.T) { // (pre-flight C15)
	// platformMintStep fails "finish": 502. Restart as above, with platformMintStep still failing "finish", so the
	// gate's finish fails and the read door goes on: GET .../customers -> count 1 (not 2), one customer, ref "4812";
	// the pending mint is still there. Clear the seam: a create with ref 4813 under max_customers 2 -> 201 (the
	// materialized mint used one slot, not two).
}
func TestCustomerCreateRechecksThePlatformUnderTheLock(t *testing.T) { // (Astra r1-3)
	// the test holds s.lockPlatformLifecycle(p), starts a create and waits for platformMintStep("lock"), deletes the
	// platform with Store.DeleteAccount (it has no customers yet), and releases: the create answers the stdlib 404
	// and writes no manifest and no pending mint. Same with a revoke in place of the delete: 403 door.revoked.
}
func TestCustomerCreateRefusesAPlanOutsideTheGrant(t *testing.T)
func TestCustomerCreateStopsAtMaxCustomers(t *testing.T)       // max 2: third 409 create.cap; lower the grant to 1: existing two still listed
func TestCustomerCreateRefusesBadNamesAndRefs(t *testing.T)    // "Shop!", ref "a b", ref of 65 chars, ref "é" -> 400
func TestCustomerListAndShowCarryUsage(t *testing.T)           // PutCapState a storage row at warn -> show's usage has it; an old-period row is absent
func TestCustomerDoorsHideOtherPlatformsCustomers(t *testing.T) // platform A's credential on B's customer sqid -> stdlib 404, byte-identical to an unknown sqid
func TestPlatformCredentialRefusedAtOrdinaryDoors(t *testing.T) // GET /api/cli/apps/<platform>, POST /api/cli/services/<platform> -> role refusal, not 200
```

- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestPlatformDoor|TestAdminCredentialIsRefusedAtPlatformDoors|TestCustomerCreate|TestCustomerListAndShow|TestCustomerListCountsAMaterializedMint|TestCustomerDoorsHide|TestPlatformCredentialRefusedAtOrdinaryDoors' -count=1`. Expected: FAIL. (The restart test opens a second `Server`; it needs no sockets, but if any fixture does, use `TMPDIR=/tmp/g`.)
- [ ] **Step 3: Implement** `platform_seams.go` (the `platformSeams` struct) and its one embedding line in `Server` (`server.go:1025`), `lockPlatformLifecycle` in `applocks.go`, `LinkedCustomerPlans` in `platform_store.go`, then `apiplatformcustomers.go` and the three declarations (a block after the services family, `routedecls.go:943-946`, with a comment naming spec §6.1 and that Admin is out on purpose).
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestEveryCLIDoorNamesItsRoles|TestNoRoleReachesAMintFleetOrPolicyDoor|TestRouteDeclsMatchRegistrations'`. Expected: PASS.
- [ ] **Step 5: Finish Task 7's management test (pre-flight C3).** In `TestRevokedPlatformCredentialIsGoneFromManagement` (`platform_credentials_test.go`), replace the interim resolution assertion with the GET `/api/cli/platform/<p>/customers` assertions the test specifies (new token 200, old token 401). Run `go test ./internal/console/ -run 'TestRevokedPlatformCredentialIsGoneFromManagement' -count=1`. Expected: PASS.
- [ ] **Step 6: Commit**

```bash
git add internal/console/apiplatformcustomers*.go internal/console/routedecls.go internal/console/platform_copy.go internal/console/platform_store.go internal/console/applocks.go internal/console/platform_seams.go internal/console/server.go internal/console/platform_credentials_test.go
git commit -m "console: platform doors to create, list and show customer accounts"
```

---

### Task 9: Customer update; platform accounts keep their customers

**Files:**
- Modify: `internal/console/apiplatformcustomers.go`, `internal/console/routedecls.go`, `internal/console/ownership.go`, `internal/console/applocks.go`, `internal/console/billinghold.go` (lock events only), `internal/console/platformlinked.go` (create), `internal/console/platform_seams.go` (the two deletion seams), `internal/console/platform_copy.go` (the `update.*` and `delete.*` rows; pre-flight C7)
- Test: `internal/console/apiplatformcustomers_test.go`, `internal/console/platformlinked_test.go` (create)

**Interfaces:**
- Consumes: Tasks 2, 4, 8.
- Produces:
  - `PATCH /api/cli/platform/{account}/customers/{customer}` → `handlePlatformCustomerUpdate`, body `{name?, plan?, reason?}`, reply the view.
  - `var errPlanSetByOperator = errors.New("console: an operator set this account's plan")` in `apiplatformcustomers.go`.
  - `func (s *Server) applyPlatformPlan(ctx context.Context, cust *Account, plan, reason, by string, now time.Time) error`: `transitionAccountPlan` (`planlapse.go:131`) with a write closure that refuses an old row whose source is operator or sponsored (`errPlanSetByOperator`) and otherwise does what `applyAccountPlan`'s closure does with `PlanSourcePlatform`, so lapse and grace work as for an owner's change.
  - `platformlinked.go`: `func (s *Server) linkedPlatform(ctx context.Context, acct *Account) (*Account, error)` (nil when unlinked).

Update: write budget (`allowWrite`, else 429 `door.rate`); nothing to change is 400 `update.empty`; a store or bucket error is 502 `update.failed` (pre-flight C10); a name runs `ValidAccountName`, then `domains.RenameAccountManifest` (bucket first), then `RenameAccount`, audit `audit.customer_rename`; a plan must be in `Grant.Plans` (`create.plan`), then `applyPlatformPlan` (`update.operator_plan` on refusal), audit `audit.customer_plan`. Empty reason becomes `fmt.Sprintf("platform %s", platform.Sqid)`.

Platform account deletion: `deletionRefused` (`ownership.go:161`) adds, before the app count, a refusal when `LinkedCustomerCount(acct.Sqid) > 0` (live customers and pending mints; flash `delete.platform_has_customers`), and a refusal for a linked account deleted by a person in the browser (flash `delete.linked`): until slice 2's leave, a linked account's end is its platform's door (decision D11).

Serializing deletion with creation (Astra r1-3, r2-1). The invariant: **no customer, pending or live, can appear between the deletion's last check and its tombstone.** `handleDeleteAccount` (`ownership.go:101`) takes `s.lockPlatformLifecycle(acct.Sqid)` right after the typed-name check (`:123-127`) and holds it to the end of the request, so on both paths (billing on: `deletionRefused`, `retireForDeletion`, `deleteAccountNow`, `ownership.go:136-147`; billing off: `requireFreshAuth`, `deleteAccountNow`) the re-run of `deletionRefused`, the tombstone and `DeleteAccount` all happen while customer create (same lock, Task 8 step 2) cannot run; a create that was waiting re-reads the platform afterwards and finds it gone. It is taken for every account, platform or not: the key is the account being deleted, so unrelated deletions never contend.

Lock order (Astra r2-1), stated in `lockPlatformLifecycle`'s comment and beside the billing branch of `handleDeleteAccount`: **platform lifecycle → account/plan → billing hold.** Deletion takes lifecycle, then billing (`retireForDeletion`, `billingretire.go:228`), and no account/plan lock: `deleteAccountNow` and its callees take none. `startDomainPurchase` takes account/plan (`domainbuy.go:131`), then billing (`:165`), and never lifecycle. Customer creation takes lifecycle only. So no two paths take a pair of these locks in opposite orders. Two test seams, nil in production, fields of `platformSeams` (pre-flight C1): `deleteNowEnter func()` is the **first statement of `deleteAccountNow`**, before its re-run of `deletionRefused` (the second app check), which is exactly where round 1 put `s.lockAccount` (Astra r3-2); `deleteBeforeTombstone func()` is called after that re-check, before `tombstoneAccount`. Both run while the lifecycle lock and (billing on) the billing hold are held.

To let the test observe the interleaving without sleeps, `holdBilling` (`billinghold.go:81`) and `lockAccount` (`applocks.go`) emit `lockEvent("billing"|"account", sqid, lockWaiting|lockHeld|lockReleased)` around their acquisition, the existing `lifetimeLockHook` seam (`lifetimes.go:171-179`); with no hook installed this is one atomic load. That package global is the accepted exception to the Server-field seam rule (Global Constraints, pre-flight C1).

- [ ] **Step 1: Write the failing tests**

```go
func TestCustomerRenameRewritesTheManifest(t *testing.T)         // row and manifest Name both "shop-2"; Platform kept
func TestCustomerPlanChangeGoesThroughTheTransition(t *testing.T) // personal -> free with a lapse cap over: MarkLapse set, plan row source platform
func TestCustomerPlanChangeStaysInsideTheGrant(t *testing.T)     // plan dropped from the grant -> 400 create.plan
func TestCustomerPlanChangeRefusesOperatorRows(t *testing.T)     // operator SetAccountPlan source operator -> 409 update.operator_plan, row unchanged
func TestPlatformAccountDeletionRefusedWithCustomers(t *testing.T) // browser POST delete on the platform account -> flash delete.platform_has_customers, manifest not tombstoned
func TestLinkedAccountBrowserDeletionRefused(t *testing.T)       // console member owner of a customer -> flash delete.linked
func TestPlatformDeletionWaitsForAnInFlightCreate(t *testing.T) { // (Astra r1-3): creation first
	// platformMintStep blocks at "mint" (the create holds the platform lock and its pending mint exists);
	// the owner's browser delete of the platform starts and waits; release the create -> 201;
	// the delete then refuses with delete.platform_has_customers; the platform's manifest is not tombstoned
	// and a fresh MaterializeAccounts reaps nothing.
}
func TestCreateWaitsForAnInFlightPlatformDeletion(t *testing.T) { // (Astra r1-3): deletion first
	// deleteBeforeTombstone blocks (the delete holds the lock, its checks passed); a customer create starts and
	// waits; release the delete -> platform deleted; the create answers the stdlib 404; no customer manifest and
	// no pending mint exist.
}
func TestDeletionAndDomainPurchaseDoNotDeadlock(t *testing.T) { // (Astra r2-1, r3-2), the reviewer's interleaving
	// Fixture with billing on (the domain-buy test fake billing and registrar) and plans on (so planLock is
	// lockAccount). The account starts EMPTY, so deletion passes its first deletionRefused and takes the billing hold.
	// lifetimeLockHook records events onto a channel.
	// 1. Browser delete of the account runs in a goroutine; deleteNowEnter blocks it. It now holds the lifecycle
	//    lock and the billing hold, and has not reached deleteAccountNow's second app check.
	// 2. Create an app in the account through the CLI create door (apicli.go:555 takes planLock, which the deletion
	//    does not hold): it completes. The account now holds an app.
	// 3. startDomainPurchase for that app runs in a goroutine. Wait for ("account", sqid, held) and then
	//    ("billing", sqid, waiting) from it: it holds the account lock and waits on billing.
	// 4. Release deleteNowEnter. The deletion's done channel closes: its re-run of deletionRefused sees the app and
	//    refuses; the manifest is NOT tombstoned (domains manifest has no DeletedAt); the account row is live; it
	//    never emitted ("account", sqid, waiting); its deferred release frees the billing hold.
	// 5. The purchase's done channel closes: it took the billing hold and finished (an answer from the fake billing,
	//    not a lock timeout).
	// Every wait is a select on an event or done channel against one 10 s guard timer, so a deadlock fails the test
	// instead of hanging it; there is no sleep. Run the sequence 20 times inside the test.
	// Mutation check, recorded in the task report: put `defer s.lockAccount(acct.Sqid)()` back as the line after
	// deleteNowEnter in deleteAccountNow; the test must fail at step 4's guard. Then remove it again.
}
func TestLockOrderLifecycleAccountBilling(t *testing.T) { // (Astra r2-1)
	// Drive one request at a time (sequentially, so every event on a sqid belongs to that request): a customer
	// create, a platform delete with billing on and with billing off, a domain purchase, an app create on a
	// plan-capped account. lifetimeLockHook tracks which of platform, account, billing are held for the sqid and
	// fails on any "waiting" for a lock earlier in the order while a later one is held.
}
```

- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestCustomerRename|TestCustomerPlanChange|TestPlatformAccountDeletionRefused|TestLinkedAccountBrowserDeletionRefused|TestPlatformDeletionWaitsForAnInFlightCreate|TestCreateWaitsForAnInFlightPlatformDeletion|TestDeletionAndDomainPurchaseDoNotDeadlock|TestLockOrderLifecycleAccountBilling' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestDeleteAccount|TestHandleDeleteAccount|TestAccountPlan|TestDomainBuy|TestBillingRetire|TestBillingHold'`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/console/apiplatformcustomers*.go internal/console/routedecls.go internal/console/ownership.go internal/console/applocks.go internal/console/billinghold.go internal/console/platformlinked*.go internal/console/platform_seams.go internal/console/platform_copy.go
git commit -m "console: platforms rename and re-plan customers; guard platform deletion"
```

---

### Task 10: Per-customer credentials

**Files:**
- Create: `internal/console/platform_credentials.go`, `internal/console/apiplatformcredentials.go`
- Modify: `internal/console/authstore.go`, `internal/console/svcprincipal.go`, `internal/console/apicli.go`, `internal/console/routedecls.go`, `internal/console/platform_seams.go` (the mint seam), `internal/console/platform_copy.go` (the `cred.*` and `audit.credential` rows), `internal/console/svcroutes_test.go` (the `mintDoors` comment), `AGENTS.md` (Step 5) (pre-flight C7)
- Test: `internal/console/platform_credentials_test.go`

**Interfaces:**
- Consumes: Tasks 4, 7, 8.
- Produces:
  - `const cliKindPlatform = "platform"` in the `authstore.go:390` block, with a comment: bound to one customer account, minted only by the platform door, expiring, live only while its link and its grant generation are.
  - Fills `Principal.PlatformAccountID`, `Platform` and `PlatformGeneration` (added in Task 7).
  - ```go
    const (
    	PlatformCredentialDefaultTTL = time.Hour
    	PlatformCredentialMaxTTL     = 24 * time.Hour
    	PlatformCredentialMinTTL     = time.Minute
    )
    var (
    	ErrPlatformCredentialRole = errors.New("console: a customer credential is publish, or deploy on one app")
    	ErrPlatformCredentialTTL  = errors.New("console: a customer credential lives 1 minute to 24 hours")
    )
    type PlatformCredentialRequest struct {
    	CustomerID, PlatformAccountID int64
    	Generation int64 // the grant generation the platform gate admitted the caller under (Astra r1-2)
    	Minter     Principal // re-checked inside the insert transaction
    	Name     string // the minter's handle: the platform credential's name, or the person's address
    	MintedBy string // auditActor of the minter
    	Role     svcrole.Role
    	App      string
    	Rungs    []string
    	TTL      time.Duration // 0 means PlatformCredentialDefaultTTL
    }
    func (s *Store) NewPlatformCustomerCredential(ctx context.Context, req PlatformCredentialRequest, now time.Time) (raw string, expiresAt time.Time, err error)
    func (s *Store) platformLinkLive(ctx context.Context, q dbQuerier, customerID, platformAccountID, generation int64) (platformSqid string, ok bool)
    var ErrPlatformAuthorityEnded = errors.New("console: the platform's grant or the minter's authority ended during the request")
    // Test seam, nil in production: called after the door's checks, before the insert transaction begins.
    platformCredentialBeforeInsert func() // field of platformSeams (pre-flight C1)
    ```
  - Door: `POST /api/cli/platform/{account}/customers/{customer}/credentials`, `Exactly(Platform)`, handler `handlePlatformCredentialMint`, body `{role, app, rungs, ttl_seconds}`, reply 201 `{"token", "account", "name", "role", "app", "rungs", "expires_at"}` (`name` is the customer account's name, for the CLI's `Minted` line; pre-flight C5).

Rules. The invariant (Astra r1-2): **a per-customer credential is valid only under the grant generation it was minted in, and it is only ever written while that generation is current and its minter still holds authority under it.** Both halves ask `PlatformGenerationLive` (Task 4), so resolution and minting cannot disagree.
- Mint, shape: role Publish needs app "" and no rungs; role Deploy needs an app the customer holds (`HasAppIn`, else stdlib 404) and rungs through `canonicalRungs` (stable refused as today); anything else is `ErrPlatformCredentialRole`. TTL outside [1 min, 24 h] is `ErrPlatformCredentialTTL`. The door maps `ErrPlatformCredentialRole` to 400 `cred.role`, `ErrPlatformCredentialTTL` to 400 `cred.ttl`, an `allowWrite` refusal to 429 `door.rate`, and any other store error to 500 `cred.failed` (pre-flight C10).
- Mint, authority, **inside the insert transaction** (Astra r1-2): `platformLinkLive(tx, CustomerID, PlatformAccountID, Generation)` must hold; a service minter's own row (by `Minter.CredentialID`) must still be unrevoked, role platform, with `platform_generation == Generation`; a person minter must still hold `owner` on the platform account. Any failure is `ErrPlatformAuthorityEnded` and nothing is written. Row: `kind 'platform'`, `account_id` customer, `platform_account_id`, `platform_generation = Generation`, `address = MintedBy`, `name = Name`, `role`, `app`, `rungs`, fresh `credential_id`, `expires_at = now + TTL`. The door maps `ErrPlatformAuthorityEnded` to 403 `door.revoked`.
- Resolve (`CLIPrincipalContext`, new `case cliKindPlatform`): `expires != 0 && now <= expires` (0 is refused, never "never"); role Publish with app "" and rungs "", or Deploy with app and readable rungs; commands and scope empty; `platformLinkLive(db, account_id, platform_account_id, platform_generation)` true. `platformLinkLive` is `PlatformGenerationLive` plus the customer row live with `platform` equal to the returned platform sqid: one query. Anything else is `Principal{}, false`, the unknown-token 401.
- `auditActor` (`apicli.go:118`): a principal resolved from a kind `platform` (per-customer) row renders `"platform:" + p.Platform + "/" + p.Name`; test it as `p.Platform != "" && p.Role != svcrole.Platform`. The platform-role credential also carries `p.Platform` (Task 7) but keeps rendering `"service:" + acct.Sqid + "/" + p.Name`, so customer creation's `Actor` and the plan row's `UpdatedBy` stay `service:bcd/cms` (Task 4's fixture) (pre-flight C9).
- `principalKey` is unchanged: `service:<customer id>/<name>`, so each customer has its own budgets.
- Door: platform gate, `platformCustomer`, write budget, `platformCredentialBeforeInsert`, then the mint with `Generation: caller.Grant.Generation` and `Minter: caller.P`, then audit on the customer (`audit.credential`).
- `CLITokensContext` (`authstore.go:861`) excludes kind platform as it excludes link: these are the customer account's credentials, not the minter's terminals. `ServicePrincipals` stays `kind IN (service, app)`; `RevokeAccountToken` already reaches them by id (decision D10).
- The door is a credential mint reached by a credential. It is the one deliberate exception to "a credential may never mint a credential" (`svcroutes_test.go:35-91`). What it mints is bounded, not narrower in every dimension (it can create apps and deploy, which the platform role cannot): one customer account linked to that platform, Publish at most, at most 24 hours, refused when the link or the grant generation ends, and kind platform reaches no mint door. Say exactly that in the declaration's comment (pre-flight C16).

- [ ] **Step 1: Write the failing tests**

```go
func TestCustomerCredentialResolvesToTheCustomerOnly(t *testing.T)
	// CLIPrincipal: Kind PrincipalService, AccountID customer, Role Publish, Platform "bcd", PlatformAccountID P
func TestCustomerCredentialRefusedOnASecondCustomer(t *testing.T) { // (Astra r1-5)
	// app "site" created in c1 with T1 and in c2 with T2 (each 200 through its own credential, and each
	// T reads its own .../site/channels -> 200), THEN: T1 GET /api/cli/apps/<c2>/site/channels -> stdlib 404,
	// T1 POST /api/cli/apps/<c2>/site/promote -> stdlib 404, T2 at <c1>/site -> stdlib 404.
}
func TestCustomerCredentialExpiryBoundary(t *testing.T)            // default TTL 1h; at expires_at ok; +1s refused; ttl 25h -> 400 cred.ttl; 30s -> 400
func TestCustomerCredentialRefusedAfterRevokeAndLinkGone(t *testing.T)
	// RevokePlatformGrant -> 401 (the revoke also swept its row, Task 4); re-grant -> still 401. Then un-revoke its
	// row with raw SQL (UPDATE cli_tokens SET revoked_at = 0 WHERE credential_id = ?), so only the generation check
	// can refuse it: still 401 (pre-flight C4). A fresh credential (new generation) works, then Store.DeleteAccount
	// on the customer -> 401 (the link check)
func TestCustomerCredentialMintPausedAcrossRevokeAndRegrant(t *testing.T) { // (Astra r1-2)
	// platformCredentialBeforeInsert blocks; while the mint (by platform credential P, gen 1) waits: RevokePlatformGrant,
	// PutPlatformGrant (gen 2, active). Release: 403 door.revoked; no kind 'platform' row exists for the customer.
	// Repeat with a person owner as minter: also 403 (the generation changed under it), no row.
	// Repeat with only a revoke of P's own row (RevokeServicePrincipal) during the pause: 403, no row.
}
func TestCustomerCredentialAuditNamesThePlatform(t *testing.T)     // create an app with it: audit actor "platform:bcd/cms"
func TestCustomerCredentialNeverReachesPersonOrMintDoors(t *testing.T)
	// POST services/<customer>, instance-token, accounts/<customer>/plan, domains/purchases, platform/<customer>/customers -> refused
func TestCustomerCredentialDeployNarrowedToOneApp(t *testing.T)    // deploy on "site" rungs edge: promote other app -> 404
func TestUnknownTokenKindStillRefused(t *testing.T)                // a row of kind "platform2" -> ok false
func TestPersonalTokenListOmitsCustomerCredentials(t *testing.T)
```

- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestCustomerCredential|TestUnknownTokenKindStillRefused|TestPersonalTokenListOmitsCustomerCredentials' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestCLIPrincipal|TestServicePrincipal|TestPlatformDoorsTakeOnlyThePlatformRole|TestNoRoleReachesAMintFleetOrPolicyDoor'`. Expected: PASS.
- [ ] **Step 5: Write the rule and its one exception into AGENTS.md (Paul r3).** AGENTS.md does not state the rule today; it lives in code comments. Add a bullet to "Rules this repo has paid for":

  > **A credential never mints a credential, with one exception.** The services, instance-token, door-key and email-credential doors are closed to every role (`closedDoors`, `mintDoors` in `internal/console/svcroutes_test.go`), so no credential can mint, rotate or revoke one. The one exception is the platform door `POST /api/cli/platform/{account}/customers/{customer}/credentials` (platform accounts spec §6.2, accepted by Paul 2026-11-19). Its limits: only the `platform` role reaches it; what it mints is bound to one customer account linked to that platform; it lives at most 24 hours; the minted credential (role Publish or Deploy, kind `platform`) can never reach any mint door; and it is checked against the platform's grant generation on every request, so revoking the grant ends it. Widening any of these needs Paul.

  Point the four code comments that state the rule (`apicli.go:342`, `svcroutes_test.go:133`, `routedecls.go:762`, `routedecls.go:934`) at that AGENTS.md entry with one line each, and add `TestCustomerCredentialNeverReachesPersonOrMintDoors` to the comment beside `mintDoors` as the exception's pin. Expected: `go test ./internal/console/ -run 'TestNoRoleReachesAMintFleetOrPolicyDoor|TestCustomerCredentialNeverReachesPersonOrMintDoors' -count=1` PASS.
- [ ] **Step 6: Commit**

```bash
git add AGENTS.md internal/console/platform_credentials*.go internal/console/apiplatformcredentials.go internal/console/authstore.go internal/console/svcprincipal.go internal/console/apicli.go internal/console/routedecls.go internal/console/svcroutes_test.go internal/console/platform_seams.go internal/console/platform_copy.go
git commit -m "console: short-lived per-customer credentials minted by a platform"
```

---

### Task 11: `carlos platform customers` and `carlos platform credentials mint`

**Files:**
- Create: `platform_cli.go`, `platform_cli_test.go`
- Modify: `commands.go`, `platform_copy.go`, `parity/parity.tsv`, `docs/site/cli.md`

**Interfaces:**
- Consumes: the wire shapes of Tasks 8-10 (mirror them as root-package types, as `accounts_plan.go` mirrors the plan door).
- Produces: `func platformCommand() *clireg.Node` (Audience `clireg.Customer`) with children `customers` → `create`, `list`, `show`, `update` (no `delete` in slice 1, Paul r3), and `credentials` → `mint`; each leaf `raw(name, cust, runPlatformX)` calling `runPlatformXWithSession(ctx, sess *apiSession, args []string, out io.Writer) error`. Session methods on `*apiSession` in `platform_cli.go`: `platformCustomers(ctx, platform, ref string)`, `platformCustomer`, `createPlatformCustomer`, `updatePlatformCustomer`, `mintPlatformCredential`.

Flags: every verb takes `--platform <sqid>` (required) and `--console`; `show`, `update` and `credentials mint` take `--customer <sqid>` or `--ref <ref>` (exactly one; `--ref` resolves through `GET ...customers?ref=`); `create` takes `--name` (required), `--ref`, `--plan`; `update` takes `--name`, `--plan`, `--reason`; `mint` takes `--role` (publish|deploy, default publish), `--app`, `--rungs`, `--ttl` (Go duration, default 1h); `list`, `show`, `create`, `mint` take `--json` (prints the door's JSON reply, indented). Sessions come from `resolveMode`, so `CARLOS_SERVICE_TOKEN` with `CARLOS_CONSOLE` works with no login. Human output is the Task 1 mocks, built from the copy constants. The mint's `Minted` line takes the customer name from the reply's `name` (pre-flight C5); a create whose view has no plan prints `CreatedNoPlan` (pre-flight C17).

- [ ] **Step 1: Write the failing tests** (an `httptest` console fake recording requests)

```go
func TestPlatformCustomersCreateSendsAndPrints(t *testing.T)   // POST body {name:"shop", ref:"4812"}; prints cliPlatformCopyCreated
func TestPlatformCustomersCreateWithoutAPlan(t *testing.T)     // reply view with plan "": prints cliPlatformCopyCreatedNoPlan, no plan words (pre-flight C17)
func TestPlatformCustomersCreateRefHitPrintsExisting(t *testing.T)
func TestPlatformCustomersListTable(t *testing.T)              // columns and the usage summary word per worst cap
func TestPlatformCustomersListEmpty(t *testing.T)
func TestPlatformCustomersRefLookup(t *testing.T)              // show --ref 4812 -> GET ?ref=4812 then GET .../customers/bdf; unknown ref -> cliPlatformCopyNoRef
func TestPlatformCustomerFlagsNeedExactlyOneHandle(t *testing.T)
func TestPlatformCredentialsMintJSON(t *testing.T)             // --json output parses; token and name fields equal the fake's (pre-flight C5)
func TestPlatformCredentialsMintPrints(t *testing.T)           // human output: cliPlatformCopyMintedPublish (MintedDeploy for a deploy credential) with the reply's name and account, as the Task 1 mocks
func TestPlatformCredentialsMintSendsTTL(t *testing.T)         // --ttl 2h -> ttl_seconds 7200
func TestPlatformCommandsNeedAConsole(t *testing.T)            // CARLOS_DEPLOYMENT_DIR set -> cliPlatformCopyNeedsConsole
```

- [ ] **Step 2: Run** `go test . -run 'TestPlatformCustomers|TestPlatformCustomerFlags|TestPlatformCredentialsMint|TestPlatformCommandsNeedAConsole' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**; register `platformCommand()` after `servicesCommand()` in `commands.go:155`. Parity rows: `platform-customers-list	platform	gap	platform customers list ; platform customers show		wp-platform-customers	` plus a `packages.tsv` row `wp-platform-customers	The platform account's Customers section (platform accounts slice 3)	`; `platform-customers-manage	platform	cli-only	platform customers create ; platform customers update ; platform credentials mint				A platform's own servers act through the API and CLI; v1 has no pages that act in a customer account.` Adjust to `internal/parity`'s rules if it refuses a column. Docs: `### carlos platform customers` and `### carlos platform credentials`. Run `make parity-doc`.
- [ ] **Step 4: Run** `go test . -run 'TestPlatform|TestCLIProjection|TestCLIGolden' -count=1` and `go test ./internal/parity/ ./internal/docsite/ -count=1`. Expected: PASS. If `TestCLIGolden` asks for a record, follow its header (`clireg_golden_test.go:30`).
- [ ] **Step 5: Commit**

```bash
git add platform_cli*.go platform_copy.go commands.go parity docs/parity.md docs/site/cli.md
git commit -m "carlos platform: customers and per-customer credentials"
```

---

### Task 12: A static site's first host from a service credential (§6.3)

**Decision (D3), the smaller fix and why.** The spec offers two fixes. The `domains kind:"static"` route cannot do it: on a console with `CONSOLE_RESERVE_PLATFORM_DOMAINS=true` (the flagship and Tito) every host under the apps domain, including the app's own `<app>.<sqid>.<apps-domain>`, is reserved (`domainHostPolicy`, `domainpolicy.go:73`; `reservedDomainsWith`, `apidomains.go:163`). And `carlos deploy` with a Publish credential stops earlier than the spec says: `GET .../instances` admits Instance and Deploy only (`routedecls.go:613`), so `deploy.go:397` exits on the 403 before the first-host step. Opening `PUT instances-manifest` to Publish is the other spec option, but `policyDoors` (`svcroutes_test.go:89`) pins it shut to every role on purpose. The smaller fix that keeps that pin: add Publish to the instance list, and add one narrow Publish door that creates the app's static record at `<app>.<sqid>.<apps-domain>`, with no caller-chosen field but channel and message. **It writes no manifest (Astra r1-4).** Reconcile serves a record whose app has no instances manifest: an absent manifest reads as "no seed" and "no policy", and "a record already written is truth regardless; the manifest only governs the API door" (`provision/reconcile.go:1628-1660`), which is also how the domains door's static first route has always served. So the only thing the create handler needs the manifest for is its own admission (the host suffix, the default channel), and the door supplies that in memory. Any CI Publish credential benefits, not only platforms.

**Files:**
- Create: `internal/console/apiplatformhost.go`, `internal/console/apiplatformhost_test.go`, `deploy_platformhost.go`
- Modify: `internal/console/routedecls.go`, `internal/console/apiinstances.go` (`instanceManifest :161`, one branch), `deploy.go` (`mintPlatformHost :1086`), `deploy_test.go`

**Interfaces:**
- Produces:
  - `GET /api/cli/apps/{account}/{app}/instances` Allow becomes `svcrole.Allow(svcrole.Instance, svcrole.Deploy, svcrole.Publish)`.
  - `POST /api/cli/apps/{account}/{app}/platform-host`, `Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish)`, handler `handleAPIPlatformHost`, body `{channel, message}`, reply exactly the instance-create door's reply.
  - CLI: `func (s *apiSession) platformHost(ctx context.Context, a apiAcct, app, channel, message string) (apiInstanceRecord, error)` in `deploy_platformhost.go`.
  - `type defaultManifestKey struct{}` and `func withDefaultManifest(ctx context.Context, m *provision.Manifest) context.Context` in `apiplatformhost.go`; `handleAPIPlatformHost` is their only caller.

The invariant (Astra r1-4): **the platform-host door performs no write of its own; every write is the instance-create handler's, after that handler's refusals and under its locks.** So a refused request leaves the manifest, the audit trail and the serial exactly as they were, and the copies lock contract is the create handler's unchanged (it takes `beginCopiesMutation` itself, `apiinstances.go:2626`; this door takes no lock).

Handler: `apiAccountApp` → body `{channel, message}` (channel required: `release.ValidChannel`, else 400 with the enable door's existing "invalid channel name") → `instancesDomain(acct)` (`apiinstances.go:3783`) → `readEnableManifest` (`:3814`; read-only: on an absent manifest it returns the default, with a born-HA app's pool and regions bound in memory by `haManifestBinding`) → delegate to `s.handleAPIInstanceCreate(w, r2)`, where `r2 := r.Clone(ctx)` with `ctx = withDefaultManifest(r.Context(), m)` only when the manifest was absent, and the body replaced by `{"host": app + "." + m.Domain, "kind": "static", "channel": channel, "message": message}`. `instanceManifest` (`apiinstances.go:161`) gains one branch: on `os.ErrNotExist`, a manifest carried by `defaultManifestKey` is returned instead of the 409. Nothing else reads the key. Delegating keeps every create rule (the service control-plane refusal at `:1597`, lifetimes, the host suffix check, the caps, `staticHeadRefusal`) in one place.

`audit.platform_host_enable` is dropped from the copy table: the door writes no audit row of its own; the create handler's record audit stands.

CLI: in `mintPlatformHost` (`deploy.go:1086`), when `instancesEnable` fails with `*enableError` status 403, call `sess.platformHost` instead and print the same `minted` line. A 404 from `platform-host` (an older console) returns the original 403 error unchanged.

- [ ] **Step 1: Write the failing tests**

```go
// internal/console
func TestPublishCredentialListsInstances(t *testing.T)          // serviceToken(Publish) GET instances -> 200
func TestPlatformHostDoorMintsTheAppsStaticHost(t *testing.T)    // fresh app: record Kind static at app.<sqid>.<apps-domain>, Channel as sent; NO instances manifest exists afterwards (Astra r1-4)
func TestPlatformHostRecordServesWithoutAManifest(t *testing.T) // provision reconcile over the store mints the static route for that record (the reconcile.go:1628 contract, pinned here)
func TestPlatformHostDoorLeavesAnExistingManifestAlone(t *testing.T) // pre-written manifest with a Channel: bytes and etag unchanged after the call
func TestPlatformHostDoorRoles(t *testing.T)                    // Publish and Admin pass; Deploy, Instance, Operate -> role refusal
func TestPlatformHostDoorRefusalsWriteNothing(t *testing.T) { // (Astra r1-4)
	// For each refusal: a control-plane app (service credential), a bad channel, a channel whose head is not static,
	// an app at its running-things cap: snapshot the app's instances.json (absent), its audit rows and control/serial;
	// call the door; assert the refusal status, and that the manifest is still absent, the audit rows are the same,
	// and control/serial is unchanged.
}
func TestDefaultManifestKeyIsReadOnlyByInstanceManifest(t *testing.T) // source scan: defaultManifestKey appears only in apiplatformhost.go and instanceManifest
// root
func TestMintPlatformHostFallsBackForAServiceCredential(t *testing.T) // fake: PUT instances-manifest 403, POST platform-host 200 -> record returned, "minted" line printed
func TestMintPlatformHostOnAnOlderConsole(t *testing.T)         // platform-host 404 -> the 403 error is returned
```

- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestPublishCredentialListsInstances|TestPlatformHost|TestDefaultManifestKey' -count=1` and `go test . -run 'TestMintPlatformHost' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Update any role pin the instance-list change trips (search `svcroutes_test.go` and `deploydoors_test.go` for the list pattern) with a comment: Publish reads the records of an app it already deploys and manages hostnames for.
- [ ] **Step 4: Run** the Step 2 commands plus `go test ./internal/console/ -run 'TestEveryCLIDoorNamesItsRoles|TestInstanceRoleMatchesTodaysAppTokenReach|TestDeployReachesExactlyItsDoors|TestNoRoleReachesAMintFleetOrPolicyDoor' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/console/apiplatformhost*.go internal/console/apiinstances.go internal/console/routedecls.go internal/console/*_test.go deploy.go deploy_platformhost.go deploy_test.go
git commit -m "deploy: a Publish credential can give a static app its first host"
```

---

### Task 13: Linked accounts in plans, billing and notices (§8)

**Files:**
- Modify: `internal/console/platformlinked.go`, `internal/console/plancaps.go`, `internal/console/billinghold.go`, `internal/console/planexempt.go`, `internal/console/billingpage_copy.go`, `internal/console/domainbuy.go`, `internal/console/domainbuy_copy.go`, `internal/console/plangracepass.go`, `internal/console/platform_copy.go`, `internal/console/plancaps_copy.go`, `accounts_plan.go`, `accounts_plan_copy.go` (`cliPlanCopySourcePlatform`, beside the other `cliPlanCopy*` constants) (pre-flight C6)
- Test: `internal/console/platformlinked_test.go`, `accounts_plan_test.go`

**Interfaces:**
- Consumes: `Store.AccountPlatform`, `Server.linkedPlatform` (Tasks 4, 9).
- Produces:
  - `var errBillingPlatform = billingRefusal{Key: "notice.platform_generic"}` beside `errBillingExempt`.
  - `func (s *Server) planNoticeRecipients(ctx context.Context, acct *Account) (owners []string, platform *Account, err error)`.
  - `func (s *Server) platformPlanNoticeEmail(cust, platform *Account, due []capState, stage func(capState) string) (subject, body string)`.

Changes:
- Free cap (`plancaps.go:175`): skip owned accounts whose `AccountPlatform` is non-empty. The function has no context; pass `context.Background()` with a one-line comment saying so.
- `holdBilling` (`billinghold.go:81`): after the exempt check, a linked account returns `errBillingPlatform` with no lock. One choke point, as for the exempt account: no door, pass, webhook or seat charge can create a Stripe customer for it. `billingOwner` (`:94`) answers linked accounts with the flash `fmt.Sprintf(billingCopy["notice.platform"], platform.Name)` and the redirect the exempt case uses.
- `admitDomainBuy` (`domainbuy.go:39`): first, a linked account is 409 with `domainBuyCopy["platform"]` formatted with the platform's name. That covers the CLI and browser purchase doors and the availability check.
- `notifyPlanOwners` (`plangracepass.go:222`): recipients from `planNoticeRecipients`: a linked account's notices go to the platform account's owners only (claimed or not); body from `platformPlanNoticeEmail`, which reuses `planNoticeText(n, "email")` lines and the new `email.platform.*` rows (no settings or keep link: platform staff cannot open the customer account). Marks and `RecordCapNotice` are unchanged, so a delivered notice to the platform's owners counts for `afterGraceDue` (`plangrace.go:139`).
- `printAccountPlan` (`accounts_plan.go:189-196`): source `platform` prints `cliPlanCopySourcePlatform` with the reason.

- [ ] **Step 1: Write the failing tests**

```go
func TestLinkedAccountsDoNotCountTowardsTheFreeCap(t *testing.T) // person owns one free account and is a console-member owner of a linked free one: create allowed
func TestBillingHoldRefusesLinkedAccounts(t *testing.T)          // errors.Is(err, errBillingPlatform); no billing row written
func TestBillingDoorsShowThePlatformNotice(t *testing.T)         // owner POST /a/<cust>/billing/checkout -> redirect with flash "Your plan is managed by studio."
func TestDomainBuyRefusedOnLinkedAccounts(t *testing.T)          // admitDomainBuy -> 409 with the copy; no Stripe customer (fake billing records none)
func TestPlanNoticesForLinkedAccountsGoToPlatformOwners(t *testing.T)
	// fake mail: customer storage over; deliveries only to the platform's owners; subject from email.platform.subject
func TestPlatformOwnerNoticeCountsForAfterGraceDue(t *testing.T)
	// after delivery NoticeAt set; at GraceEnds + 72h afterGraceDue true; with no platform owners NoticeAt stays zero
// root (pre-flight C6)
func TestAccountsPlanPrintsThePlatformSource(t *testing.T)
	// fake plan door reply with source "platform", reason "platform bcd": the source line is cliPlanCopySourcePlatform
	// formatted with the reason
```

- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TestLinkedAccountsDoNotCount|TestBillingHoldRefusesLinked|TestBillingDoorsShowThePlatformNotice|TestDomainBuyRefusedOnLinked|TestPlanNoticesForLinked|TestPlatformOwnerNoticeCounts' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the Step 2 command plus `-run 'TestCheckNewFreeAccount|TestBillingHold|TestPlanGrace|TestNotifyPlanOwners|TestDomainBuy|TestPlanExempt'` and `go test . -run 'TestAccountsPlan' -count=1` (includes `TestAccountsPlanPrintsThePlatformSource`). Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add internal/console/platformlinked*.go internal/console/plancaps.go internal/console/plancaps_copy.go internal/console/billinghold.go internal/console/planexempt.go internal/console/billingpage_copy.go internal/console/domainbuy.go internal/console/domainbuy_copy.go internal/console/plangracepass.go internal/console/platform_copy.go accounts_plan.go accounts_plan_copy.go accounts_plan_test.go
git commit -m "console: linked accounts skip billing and send notices to the platform"
```

---

### Task 14: The acceptance witness

**Files:**
- Create: `platform_e2e_test.go`

**Interfaces:**
- Consumes: everything above, through the CLI verbs and the real console.

Production wiring: `console.Open` on a temp file, `console.NewServer` with a `release.NewDirStore`, signing keys from `release.GenerateKey`, `AppsDomain: "oncarlos.test"` and a plan catalog loaded from `internal/plans/testdata/example-catalog.json`; a real `edge.Edge` with `EnableStatic`. Built from `TestE2EStaticDeployMintsPlatformHost` (`deploy_e2e_test.go:471`): same helpers (`useTempCredentials`, `clearDeploymentEnv`, `e2eDeviceLogin`, `captureStdout`, `assertServes`, `watchOrigin`), and the same edge registry row standing in for the box's reconcile pass. Every console record the test reads is one the console wrote; the record is asserted with `provision.GetRecord` before serving is checked.

- [ ] **Step 1: Write the test**

```go
func TestE2EPlatformCustomerStaticSite(t *testing.T) {
	// 1. ops@example.com is an operator (cst.SetOperator) and logs in (e2eDeviceLogin).
	// 2. owner@example.com owns account "platform" (minted through the console's CLI create door).
	// 3. runAccountsPlatformWithSession(--account <p> --grant --max-customers 5 --plans free,personal
	//    --default-plan free --reason "witness") as the operator.
	// 4. As the owner: carlos services create --account <p> --name cms --role platform -> token P.
	// 5. t.Setenv CARLOS_SERVICE_TOKEN=P, CARLOS_CONSOLE=ts.URL:
	//    carlos platform customers create --platform <p> --name shop --ref 4812 --json -> customer c1;
	//    again with --name bakery --ref 4813 -> c2.
	// 6. carlos platform credentials mint --platform <p> --customer c1 --json -> token T1 (expires_at within 1h);
	//    the same for c2 -> T2.
	// 7. CARLOS_SERVICE_TOKEN=T1: runDeploy(-app site -account c1 -kind static -version sha0001 -channel <entry> site/)
	//    -> stdout has "minted site.<c1>.oncarlos.test" and "live https://site.<c1>.oncarlos.test";
	//    provision.GetRecord(c1, site, host).Kind == "static"; assertServes(edge, "hello", "sha0001").
	// 8. (Astra r1-5) CARLOS_SERVICE_TOKEN=T2: carlos apps create --account c2 --app site succeeds, and with T2
	//    GET /api/cli/apps/<c2>/site/channels -> 200. With T1 GET /api/cli/apps/<c1>/site/channels -> 200.
	//    So "site" exists in both accounts and each credential works in its own.
	// 9. Only now the cross-account assertions, reads and writes: T1 GET /api/cli/apps/<c2>/site/channels -> 404;
	//    T1 POST /api/cli/apps/<c2>/site/releases (a ship) -> 404, and c2's release list (read with T2) is unchanged;
	//    T2 GET /api/cli/apps/<c1>/site/channels -> 404.
	// 10. As the operator: --revoke --reason "witness". With T1: GET .../<c1>/site/channels -> 401.
	//    With P: GET /api/cli/platform/<p>/customers -> 401.
	// 11. The site still serves (assertServes again): revoking stops credentials, not sites.
}
```

- [ ] **Step 2: Compile only (no e2e locally):** `go vet . && go test -count=1 -run '^$' .` Expected: no output from vet, `ok` from test. CI runs the test itself.
- [ ] **Step 3: Commit**

```bash
git add platform_e2e_test.go
git commit -m "witness: a platform deploys a customer's static site end to end"
```

---

### Task 15: Copy review, census, ratchet, parity; ready for branch review

**Files:**
- Modify: `internal/console/platform_copy.go`, `platform_copy.go`, `accounts_plan_copy.go`, `internal/console/billingpage_copy.go`, `internal/console/plancaps_copy.go`, `internal/console/domainbuy_copy.go`, `docs/site/cli.md`
- Create: `approved_platform_accounts_copy_test.go`, the census overlay and card `make census-propose` writes

- [x] **Step 1: Copy review.** (Done as a delegated Luna pass + Paul 2026-11-19, not the skill; see the copy table.) Run the `copy-review` skill over the copy table below, rendered in the layouts it ships in (the Task 1 mocks, the email body, the browser flashes). Apply the edits verbatim to the copy files and to this table. Expected: every row approved; no string in the diff that is not in the table (`git diff main -- '*.go' | grep '^+.*"' ` read by hand against the table).
- [x] **Step 2: Pin the approved copy.** `approved_platform_accounts_copy_test.go` in the shape of `approved_domains_buy_copy_test.go`: one row per table id, its file, and the approved text. Run `go test . -run TestApprovedPlatformAccountsCopy -count=1`. Expected: PASS.
- [x] **Step 3: Census.** (Run under NAME=design-platform-accounts with empty CLAIMS, as the CI fix first did: no unit changed, three envelopes re-pinned.) `make census-card`, write CLAIMS for each changed unit in scope (`internal/domains/mint.go`, `internal/svcrole/svcrole.go`, root package files: new commands, the deploy fallback; no unit gains a root read), then `make census-propose NAME=platform-accounts-1 CLAIMS=<file>`. Expected: the proposal writes its overlay and card and reports the census clean. The reviewer's verdict is part of branch review.
- [x] **Step 4: Ratchet and generated files.** `make code-health` (expect PASS; then `make code-health-record` to lower the record for `(*Store).migrate`), `make parity-doc` (expect no diff after), `gofmt -l .` (expect empty).
- [x] **Step 5: Targeted run over everything this branch touched:** `go test ./internal/domains/ ./internal/svcrole/ -count=1`; `go test ./internal/console/ -run 'Platform|Customer|Linked|Materialize|ClosedDoor|EveryCLIDoor|NoRoleReaches|ServiceCreate|CLIPrincipal|DeleteAccount|BillingHold|PlanNotice|DomainBuy|FreeAccount|PublishCredential' -count=1`; `go test . -run '^Test(Platform|AccountsPlatform|AccountsPlan|MintPlatformHost|ApprovedPlatform|CLIProjection)' -count=1` (anchored, so no `TestE2E...` test runs locally; pre-flight C8); `go test ./internal/parity/ ./internal/docsite/ -count=1`. Expected: PASS.
- [ ] **Step 6: Commit**

```bash
git add internal/console/*copy*.go platform_copy.go accounts_plan_copy.go approved_platform_accounts_copy_test.go docs/site/cli.md .amadan/code-health.tsv
git add <the overlay, chain line and card paths make census-propose printed>
git commit -m "platform accounts: approved copy, census overlay, ratchet record"
```

---

### Task 16: Dev witness (after merge, when dev rolls)

Not part of the branch. Dev first, per the roll recipe; nothing on the flagship without Paul's go.

- [ ] **Step 1:** As an operator on the dev console: `carlos accounts platform --account <a dev test account> --grant --max-customers 3 --plans free --default-plan free --reason "slice 1 witness"`.
- [ ] **Step 2:** As its owner: `carlos services create --account <it> --name witness --role platform`. With that token only (`CARLOS_SERVICE_TOKEN`, `CARLOS_CONSOLE`): `carlos platform customers create --platform <it> --name shop --ref w1`, `carlos platform credentials mint ... --json`, then with the minted token `carlos deploy --account <shop> --app site --kind static <dir>`. Expected: `live https://site.<shop>.<dev apps domain>`.
- [ ] **Step 3:** The minted token against a second customer's app: 404. `--revoke`: the token answers 401 and the site still serves. Record the commands and answers on the branch's discussion.

---

## Copy table (approved: Luna pass + Paul 2026-11-19)

Every row is approved: Luna pass + Paul 2026-11-19 (Task 15; the pass is `docs/superpowers/plans/LUNA-COPY-RESULT-PLATFORM-ACCOUNTS-1.md`, approved as written except for the four rows Paul changed, named below). `approved_platform_accounts_copy_test.go` pins every row. `%s`/`%d` are filled as named. CLI errors are lowercase with no closing full stop, as the existing `cli.*` copy is; browser and email copy is sentence case. Apostrophes are curly. Examples use neutral names only.

**Console, JSON errors the CLI prints** (`internal/console/platform_copy.go`, map `platformCopy`)

| id | text | status |
|---|---|---|
| grant.ops | the ops account can’t be a platform account | approved |
| grant.linked | a customer account can’t be a platform account | approved |
| grant.reason | --reason is required | approved |
| grant.max | --max-customers must be a whole number from 1 to 10000 | approved |
| grant.plans | --plans must name plans in this console’s catalog, and --default-plan must be one of them | approved |
| grant.no_catalog | this console has no plan catalog, so a grant can’t name plans | approved |
| grant.not_platform | this account isn’t a platform account | approved |
| grant.failed | could not save the grant. try again | approved |
| door.not_platform | this account isn’t a platform account. an operator can make it one with carlos accounts platform | approved |
| door.revoked | this account’s platform access is turned off. ask the operator who granted it | approved |
| door.not_owner | only an owner of this account can manage its customer accounts | approved |
| door.rate | too many requests. wait a minute and try again | approved |
| list.failed | Couldn’t read the customer accounts. Try again in a moment. | approved |
| show.failed | Couldn’t read that customer account. Try again in a moment. | approved |
| create.name | an account name appears in URLs and --account: 1-63 characters of a-z, 0-9 and hyphen, no leading or trailing hyphen | approved |
| create.ref | a customer reference is 1 to 64 letters, digits, dots, colons, hyphens or underscores | approved |
| create.plan | this platform can put customer accounts on these plans: %s | approved |
| create.no_catalog_plan | this console has no plan catalog, so leave out the plan | approved |
| create.cap | this platform has %d customer accounts, the most its grant allows. ask the operator for more | approved |
| create.rate | too many customer accounts were created today. try again tomorrow, or ask the operator | approved |
| create.failed | could not create the customer account. try again | approved |
| update.empty | nothing to change. pass a new name, a new plan, or both | approved |
| update.operator_plan | an operator set this account’s plan. ask them to change it | approved |
| update.failed | could not change the customer account. try again | approved |
| cred.role | a customer credential is publish for the whole account, or deploy for one app with its rungs | approved |
| cred.ttl | a customer credential lasts from 1 minute to 24 hours | approved |
| cred.failed | could not mint the credential. try again | approved |
| host.not_static | channel %s serves %s, which isn’t a static site, so it can’t be given a static host | approved |
| svc.platform_app | a platform credential works for the whole platform account, so it takes no --app | approved |
| svc.not_platform | only a platform account can hold a platform credential. an operator grants that with carlos accounts platform | approved |

**Console, browser and shared** (file named per row)

| id | file | text | status |
|---|---|---|---|
| billing notice.platform | billingpage_copy.go | Your plan is managed by %s. | approved |
| billing notice.platform_generic | billingpage_copy.go | This account’s plan is managed by the platform account that runs it. | approved |
| domainbuy platform | domainbuy_copy.go | buying a domain isn’t available on an account run by %s. attach a domain registered elsewhere instead | approved |
| delete.platform_has_customers | platform_copy.go | This account still has customer accounts linked to it, so it can’t be deleted. | approved |
| delete.linked | platform_copy.go | This account is run by %s. Ask them to delete it. | approved |

**Email to a platform's owners** (`plancaps_copy.go`, `planNoticeCopy`; the per-cap lines reuse the approved `email.warn`, `email.over`, `email.lapse_grace`, `email.lapse_off`)

| id | text | status |
|---|---|---|
| email.platform.subject | [carlos] Customer account %s (%s): plan usage | approved |
| email.platform.intro | Customer account %s (%s), run by %s, is near or over its plan limits: | approved |
| email.platform.lapse_grace | - %s. On %s, anything not covered is turned off. Apps, instances and workers go newest first. Custom domains are all turned off when the plan does not include them. Settings and data are kept. | approved |
| email.platform.lapse_off_list | Turned off: %s. | approved |
| email.platform.ways_out | To stay within the plan, move the account to a bigger plan or clean it up.\n\nSee its usage:\n  carlos platform customers show --platform %s --customer %s\n\nChange its plan:\n  carlos platform customers update --platform %s --customer %s --plan <plan> | approved |

**Audit details** (shown in account history; `platform_copy.go`)

| id | text | status |
|---|---|---|
| audit.grant | made this a platform account: up to %d customer accounts, plans %s, new ones on %s. reason: %s | approved |
| audit.grant_no_plans | made this a platform account: up to %d customer accounts. reason: %s | approved |
| audit.revoke | turned off platform access. Credentials stopped: %d. Reason: %s | approved |
| audit.customer_create | created customer account %s (%s) | approved |
| audit.customer_created_by | created by platform account %s | approved |
| audit.customer_rename | renamed customer account %s to %s | approved |
| audit.customer_plan | moved customer account %s to the %s plan | approved |
| audit.credential_publish | minted a publish credential for %s (%s), valid until %s | approved |
| audit.credential_deploy | minted a deploy credential for app %s in %s (%s), valid until %s | approved |

`audit.grant_no_plans` is the grant's audit line on a console with no plan catalog, where a grant has no plans (pre-flight C17).

**CLI** (`platform_copy.go`, constants `cliPlatformCopy*`)

| id | text | status |
|---|---|---|
| NeedsConsole | carlos %s works through a console, and this shell is in direct bucket mode\n(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set).\nunset the store env, then run carlos auth login --console <url> or set CARLOS_SERVICE_TOKEN | approved |
| FlagAccount | platform account sqid to show or change | approved |
| FlagGrant | make the account a platform account, or change its grant | approved |
| FlagRevoke | turn the account’s platform access off | approved |
| FlagMaxCustomers | how many customer accounts it may have | approved |
| FlagPlans | plans its customer accounts may be on, comma-separated | approved |
| FlagDefaultPlan | the plan new customer accounts start on | approved |
| FlagReason | why. it is kept with the change | approved |
| FlagPlatform | your platform account’s sqid | approved |
| FlagCustomer | the customer account’s sqid | approved |
| FlagRef | your own id for the customer, instead of --customer | approved |
| FlagName | the customer account’s name | approved |
| FlagPlan | plan to put the account on | approved |
| FlagRole | publish (the whole account) or deploy (one app) | approved |
| FlagApp | the app a deploy credential is for | approved |
| FlagRungs | the rungs a deploy credential may move, comma-separated | approved |
| FlagTTL | how long the credential works, 1m to 24h | approved |
| FlagJSON | print JSON for scripts | approved |
| GrantAndRevoke | --grant and --revoke can’t be used together | approved |
| GrantFlagsAlone | --max-customers, --plans and --default-plan go with --grant | approved |
| ReasonRequired | --reason is required | approved |
| ReasonAlone | --reason goes with --grant or --revoke | approved |
| Usage | show or change an account’s platform grant (deployment operators) | approved |
| OneHandle | pass --customer or --ref, not both | approved |
| NoHandle | pass --customer or --ref | approved |
| NoRef | no customer account has the reference %s | approved |
| IsPlatform | %s is a platform account | approved |
| NotPlatform | %s isn’t a platform account | approved |
| LabelStatus | status | approved |
| ValueOn | on | approved |
| ValueOff | off | approved |
| LabelCustomers | customers | approved |
| ValueCustomers | %d of %d | approved |
| LabelPlans | customer plans | approved |
| LabelDefault | default plan | approved |
| LabelGrantedBy | granted by | approved |
| LabelTurnedOffBy | turned off by | approved |
| ValueByOn | %s on %s | approved |
| LabelReason | reason | approved |
| Granted | %s is now a platform account | approved |
| Revoked | turned off platform access for %s. credentials that stopped working: %d | approved |
| ListHeading | %d of %d customer accounts | approved |
| ListOver | , %d over a limit | approved |
| ListNear | , %d near a limit | approved |
| ListEmpty | no customer accounts yet. create one with carlos platform customers create | approved |
| ColAccount / ColName / ColRef / ColPlan / ColOwned / ColUsage | ACCOUNT / NAME / REF / PLAN / CLAIMED / USAGE | approved |
| Yes / No | yes / no | approved |
| UsageOK | ok | approved |
| UsageNear | near: %s | approved |
| UsageOver | over: %s | approved |
| ShowHeading | %s (%s) | approved |
| ShowOK | %s (%s) is within its limits | approved |
| ShowNear | %s (%s) is near a limit | approved |
| ShowOver | %s (%s) is over a limit | approved |
| LabelRef / LabelPlan / LabelOwned / LabelCreated | ref / plan / claimed / created | approved |
| UsageHeading | usage | approved |
| UsageRow | %s of %s | approved |
| UsageNearLimit | near the limit | approved |
| UsageOverLimit | over, grace until %s | approved |
| CapPDF | PDFs a month | approved |
| Created | created %s (%s) on the %s plan | approved |
| CreatedNoPlan | created %s (%s) | approved |
| Exists | %s (%s) already exists for reference %s | approved |
| Renamed | %s (%s) is now called %s | approved |
| Replanned | %s (%s) is now on the %s plan | approved |
| MintedPublish | minted a publish credential for %s (%s) | approved |
| MintedDeploy | minted a deploy credential for app %s in %s (%s) | approved |
| LabelValidUntil | valid until | approved |
| MintedToken | token | approved |
| MintedUse | use it as CARLOS_SERVICE_TOKEN with --account %s | approved |
| FlagCreateRef | your own id for the customer. pass it so a retried create returns the same account | approved |
| CreateRetry | a create retried without --ref can make a second account.\npass --ref so a retried create returns the same account | approved |
| SqidRequired | %s requires an account sqid | approved |
| SqidInvalid | %s %q is not an account sqid | approved |
| HelpLine | customer accounts a platform runs: customers \| credentials | approved |
| PlatformHostUnreadable | platform host: unreadable response: %w | approved |
| accounts plan: cliPlanCopySourcePlatform | set by its platform account: %s (lives in `accounts_plan_copy.go` with the other `cliPlanCopy*` constants; pre-flight C6) | approved |

A grant with no plans (no plan catalog) prints no `LabelPlans` or `LabelDefault` line in `carlos accounts platform`; a customer with no plan gets `CreatedNoPlan`, no PLAN or USAGE column, and the bare `ShowHeading` with no `plan` line or usage section. See the Task 1 no-catalog mocks (pre-flight C17).

Task 1's UX pass (2026-11-19) changed the text of `ValueByOn`, `LabelPlans`, `LabelDefault`, `Revoked`, `ListHeading`, `ColOwned`, `LabelOwned`, `UsageNear`, `UsageOver`, `UsageOverLimit`, `Minted`, `CreatedNoPlan` and `audit.grant_no_plans`, and added these rows: `LabelReason`, `ListOver`, `ListNear`, `ShowOK`, `ShowNear`, `ShowOver`, `LabelValidUntil`. The ids `ColOwned` and `LabelOwned` are kept although the words are now “claimed”. `ShowHeading` is used only for a customer with no plan. `ListOver` and `ListNear` are appended to `ListHeading` in that order, each only when its count is non-zero.

Task 11 added: `FlagCreateRef` (`--ref` on `customers create`, where it is also what makes a retry safe: create is idempotent only on the ref, Task 8), `CreateRetry` (the last lines of `carlos platform`'s usage, which is otherwise command syntax), `HelpLine` (`platform`'s line in `carlos help`, under "Your deployment" after `services`; Task 11 follow-up), and `SqidRequired`/`SqidInvalid` (the CLI's refusal of a missing or malformed `--platform` or `--customer` before anything is sent, `%s` the flag; worded as the existing `--account` refusals in `store.go`).

Task 12 also added `PlatformHostUnreadable` (fix round 1, Astra minor): the deploy's error when the platform-host door's answer cannot be decoded. Task 12 added `host.not_static`: the platform-host door's 422 for a channel whose head is a release that is not a static site, filled with the channel and that release's version. The brief listed this refusal among the door's witnesses, but the create handler has no such check for a static record (`staticHeadRefusal` refuses only an instance on a static head), so the door makes it, read-only, before delegating.

Task 6 added `ReasonRequired` (the CLI's refusal of `--grant` or `--revoke` without `--reason`, before anything is sent; the text of the console's `grant.reason`), `ReasonAlone` (its refusal of `--reason` with neither; Task 6 fix round 1) and `Usage` (the `platform` line in `carlos accounts`' usage).

Cap names in usage reuse the approved `cliPlanCopyLimit*` labels (apps and instances, object storage, emails a day, bandwidth a month, awake hours a month); `CapPDF` is the one new label.

**Docs** (`docs/site/cli.md`)

| id | text | status |
|---|---|---|
| docs.accounts_platform | `### carlos accounts platform`, then: Shows an account’s platform grant, or changes it. A platform account can create customer accounts and deploy into them for its own customers. It is a deployment-operator command. Then the three examples: show, `--grant --max-customers 50 --plans free,personal --default-plan free --reason "agreed by email"`, `--revoke --reason "..."`. Then: "Turning platform access off stops the platform’s credentials at once. Its customers’ sites keep serving." | approved |
| docs.platform_customers | `### carlos platform customers`, then: Creates and manages the customer accounts a platform account runs. Each customer account is a full account of its own, with nobody signed in to it. Examples with `--platform bcd`: create `--name shop --ref 4812`, list, show `--ref 4812`, update `--customer bdf --plan personal`. Then: "`--ref` is your own id for the customer. Creating again with the same ref returns the same account." | approved |
| docs.platform_credentials | `### carlos platform credentials`, then: Mints a short-lived credential for one customer account, for deploying into it. Example: `carlos platform credentials mint --platform bcd --customer bdf --json`. Then: "It lasts an hour unless you pass `--ttl`, up to 24 hours. It works only in that one account. It stops working when the platform’s access is turned off, or when the platform credential that minted it is revoked or rotated. Use it as `CARLOS_SERVICE_TOKEN`." (final fix wave: revoke and rotate of the minting credential added) | approved (Luna pass 2026-11-19) |
| docs.platform | `### carlos platform` (required by `internal/docsite`'s one-heading-per-top-level-command gate; Task 11 added it and moved the customers and credentials headings under it to `####`), then: "Runs customer accounts from a platform account: `customers` creates and manages them, and `credentials` mints a credential for deploying into one." | approved |
| docs.platform_customers_retry | Appended to docs.platform_customers by Task 11: "Without `--ref`, a create retried after a timeout can make a second account, so pass `--ref` when your server retries." | approved |
| docs.held_promise.heading | `#### A customer create that stays pending`, under `### carlos accounts platform` (final fix wave, held-promise runbook) | approved (Luna pass 2026-11-19) |
| docs.held_promise | When a platform creates a customer account, the console first records a promise for the account. The promise holds the customer’s ref and a place in `--max-customers`. The console then writes the account to the deployment bucket and records it in the database. If the bucket and database disagree, the console stops the create and keeps the promise. Nothing else is written until an operator repairs the mismatch. | approved (Luna pass 2026-11-19) |
| docs.held_promise.log_intro | While a promise is held, the console logs this line at most once every 5 minutes, when the platform makes a request: | approved (Luna pass 2026-11-20; platform-accounts-followups, held-promise backoff #1295; was "While a promise is held, the console logs this line for every request from the platform:") |
| docs.held_promise.scope | Only that platform’s create requests are affected. It can still list customers, update them and use its credentials. A create for the held ref fails. If the reason is `is in this console with no manifest in the bucket`, every create on that platform fails because the bucket gives each new create the same id. The promise counts towards `--max-customers` until it is repaired. | approved (Luna pass 2026-11-19) |
| docs.held_promise.read | Read the promise and account from the console’s database first: | approved (Luna pass 2026-11-19) |
| docs.held_promise.manifest_key | The account’s manifest is `accounts/<sqid>/account.json` in the deployment bucket. | approved (Luna pass 2026-11-19) |
| docs.held_promise.no_manifest | **The account has no manifest, or the create’s manifest is at its id.** The reason is `is in this console with no manifest in the bucket` or `is another account in this console`. Check that the manifest is missing, or that its `platform_mint` is the mint id and the account row’s `platform_mint` is not the mint id. Then restore the account’s manifest. Write `accounts/<sqid>/account.json` from the row: `id`, `sqid`, `name` and `created_at` as an RFC 3339 UTC time. Add `platform`, `platform_ref` and `platform_mint` when the row has them. Add `deleted_at` as an RFC 3339 UTC time when the row’s value is not 0. | approved (Luna pass 2026-11-19) |
| docs.held_promise.owner | If the row has no `platform`, also add `owner`, using the account’s first owner from the console’s memberships table. Find it with this query: | approved (Luna pass 2026-11-19 (owner step)) |
| docs.held_promise.owner_stop | If the query returns no address, stop and escalate. Do not write the manifest. A rebuilt console would give the account no owner. For an account with a `platform`, leave `owner` out. It has no owner until someone claims it. | approved (Luna pass 2026-11-19 (owner step)) |
| docs.held_promise.no_manifest_end | This replaces the create’s manifest if one is present. After the repair, the console retries the create when the platform next requests it, with a delay of up to 5 minutes, and creates the customer with a new id. | approved (Luna pass 2026-11-20; platform-accounts-followups, held-promise backoff #1295) |
| docs.held_promise.ref | **Another live customer holds the ref.** The reason starts with `holds ref` or `would take ref`. Check which account holds it: | approved (Luna pass 2026-11-19) |
| docs.held_promise.ref_repair | If it is the customer the platform intended, the promise is stale. Search the bucket’s account manifests for `"platform_mint":"<mint id>"`. If one has that value, add `deleted_at` with the current UTC time. Do not delete the manifest: an account id is never given out twice. Then remove the promise: | approved (Luna pass 2026-11-19) |
| docs.held_promise.done | After the repair, the console retries the create on a platform request, with a delay of up to 5 minutes; once it succeeds, the log line stops and `carlos platform customers list --platform <platform>` shows the expected count. | approved (Luna pass 2026-11-20; platform-accounts-followups, held-promise backoff #1295) |
| log.held_promise | Operator log line, `internal/console/apiplatformcustomers.go` (`held`), quoted by the runbook: `console: platform %s: pending customer create %s held for account %d: %s; repair the bucket or console` | approved (Luna pass 2026-11-19) |

**Task 15 (copy review, Luna pass + Paul 2026-11-19).** Paul approved Luna's rows as written except four, which carry his text: `delete.platform_has_customers` (no count), `audit.revoke`, `Minted` (split into `MintedPublish` and `MintedDeploy`, with `audit.credential` split the same way into `audit.credential_publish` and `audit.credential_deploy`: publish names the customer, deploy names the app in the customer), and `email.lapse_grace` for a platform's owners (new `email.platform.lapse_grace`: the approved `email.lapse_grace` without "unless you choose what stays", which only the customer's own owners can act on; the ordinary owner email keeps `email.lapse_grace`). Task 15 also added `list.failed` and `show.failed`, the read doors' own failure rows for a store error (500), in Paul's wording.

(The docs rows describe the prose; the heading lines are fixed by `internal/docsite`. Write the paragraphs from these sentences without adding claims, and put them through the same copy review.)

---

## Decisions this plan makes that the spec does not pin

- D1. Platform doors use `/api/cli/platform/{account}/...`, not `{platform}`, so `apiPrincipalAccount`'s binding and membership resolution apply unchanged.
- D2. The grant lives in its own `platform_grants` table; the link is `accounts.platform` (the platform's sqid) and `accounts.platform_ref`, with `accounts.platform_mint` recording the pending-mint id the account was born from (pre-flight C15); per-customer rows carry `cli_tokens.platform_account_id`.
- D3. §6.3: Publish on the instance list plus one narrow `platform-host` door that writes no manifest (Astra r1-4), not the domains route (blocked on reserve consoles) and not opening `instances-manifest` (pinned by `policyDoors`).
- D4. The manifest also carries `platform_ref`, so ref idempotency survives a console rebuild.
- D5. Ref grammar: 1-64 of `A-Z a-z 0-9 . _ : -`, case-sensitive, unique per platform among live accounts.
- D6. Revoking a grant ends its generation; every platform-role and per-customer credential is bound to the generation it was minted in, so a re-grant restores no old credential (Astra r1-2). The same transaction marks those rows revoked so credential management agrees (Astra r2-2).
- D14. Customer creation records a pending mint before touching the bucket; pending mints count against `max_customers` and hold their ref until finished (Astra r1-1).
- D15. Platform deletion and customer creation serialize on a dedicated platform lifecycle lock; the order is lifecycle → account/plan → billing (Astra r1-3, r2-1).
- D7. Budgets: customer create spends `allowCreate` (service 100 a day, person 10) except a ref hit, which spends nothing; update and credential mint spend `allowWrite`.
- D8. TTL bounds 1 minute to 24 hours; `max_customers` 1 to 10000. Without a plan catalog a grant has no plans and customers get no plan row.
- D9. Linked accounts never take the launch sponsorship.
- D10. Per-customer credentials are not listed in the customer's services list or the minter's tokens page in slice 1; an owner can still revoke one by id.
- D11. A person cannot delete a linked account in the browser in slice 1; a platform cannot change a plan an operator set.
- D12. Plan notices for a linked account are email to the platform's owners; reading usage through `customers show` records no notice.
- D13. The `platform` role is not offered on the browser mint form.

## Spec gaps and contradictions found

- §6.1 lists `DELETE .../customers/{customer}` and §11 puts it in slice 1. Paul moved it to slice 2 on 2026-11-19 (Astra r3-1); see the hand-offs.

- §3 and §6.3: `carlos deploy` with a Publish credential fails before the first-host step (`GET instances` excludes Publish), and the `domains kind:"static"` route cannot mint an app's platform host where `CONSOLE_RESERVE_PLATFORM_DOMAINS=true`. See D3.
- §5.1/§5.2: the link survives a console rebuild, but the grant (and every account's plan row) is console-only, so a rebuilt console keeps links with no grant: the platform is refused until the operator grants again. Accepted for v1; noted for the operator runbook. Without D4, idempotent create would break on rebuild too.
- §6.1/AGENTS.md: the per-customer credential door is a credential mint reached by a credential, against the standing "a credential may never mint a credential" cut. The spec's A2 intends it; the plan names it as the one exception and pins it narrower than its minter.
- §5.1 is silent on whether re-granting restores the old credentials. D6 says it does not.
- §5.2 says only that the manifest carries `platform`. The plan adds `platform_ref` (D4) and `platform_mint` (the pending-mint id, Astra r1-1); all three are additive and `omitempty`.

## Slice 2/3 hand-offs

Slice 2 (claim and leave) needs from slice 1:
- `AccountPlatform`, `LinkedCustomer.Owners` (claimed = owners > 0), `PendingPlatformMints`, and `lockPlatformLifecycle` with its order: **platform lifecycle → account/plan → billing hold** (Astra r2-1).
- **Customer deletion moved here from slice 1 (Paul r3, because of Astra r3-1).** Slice 1 has no door that deletes a customer account; `handleDeleteAccount` refuses a linked account (D11) and refuses a platform account with customers. The platform `DELETE .../customers/{customer}` door, `carlos platform customers delete` and the store's delete-unclaimed method are slice 2's to build, and the design must close r3-1: an account must never be tombstoned while a concurrent create adds an app to it. So:
  - retirement and app creation share **one exclusion**. Today app creation takes only `planLock` (`apicli.go:555`), which is the account lock only when plans are on, so the design must hold with and without a plan catalog;
  - app creation **re-checks that the account is live** after taking that exclusion and before it writes;
  - the order stays **lifecycle → account → billing**. Taking the account lock while holding billing is the r2-1 deadlock (`domainbuy.go:131` then `:165`);
  - the delete refuses an account with any owner membership (claimed) or any app row, re-checked inside the transaction that marks it deleted, and tombstones the bucket manifest only after the checks pass under the exclusion;
  - accepting a claim takes the same exclusion as the delete door, or a claim can land between the owner check and the tombstone;
  - witnesses: both interleavings (app create during the delete's checks, and the delete during an app create), with and without a plan catalog, plus the claim interleaving.
- Leave/release: clear `accounts.platform`, `platform_ref` and `platform_mint`, rewrite the manifest without `platform`/`platform_ref`/`platform_mint` keeping `owner` (a `domains` CAS helper beside `RenameAccountManifest`), revoke kind-platform rows for the account, set the plan row to the catalog default, and lift D11's browser deletion refusal and Task 13's billing refusal for the account (both read `AccountPlatform`, so clearing the column is enough).
- Claim must write `owner` into the manifest and teach materialization to adopt a late owner for linked accounts only (spec §7.4); `materializeOwner`'s birth-only rule is untouched by slice 1.
- How per-customer credentials appear to a claimed customer (D10): `ServicePrincipals` would add `cliKindPlatform`.
- The platform doors gain `POST .../customers/{customer}/claim-links` through `platformGate` and `platformCustomer`.

Slice 3 (visibility) needs: `LinkedCustomers`, the usage view (`platformUsageView` built from current-period cap rows), `PlatformGrant` for the operator view, and the `wp-platform-customers` parity package to close.
