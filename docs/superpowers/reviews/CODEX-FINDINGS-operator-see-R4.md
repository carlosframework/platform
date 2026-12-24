# Operator See — Round 4 findings

**Branch** `operator-abuse-review-cli-2120-2121`  
**Reviewed tip** `23a23974e7729272d74015a0466724e114f1ff97`  
**Fix commit** `4f9639c862f3276b0f1f9094e96f34d4ca0825d1`  
**Base** `6aa5db460b13b202ac107aed3dbf46ad010df14d`  
**Round** 4, approved by Paul for the round 3 fixes only

## Earlier findings

| Finding | Status |
|---|---|
| P1.3 — Settings in activity details | **Resolved.** Creation details are excluded. None of the remaining 17 actions writes an app setting into its detail. |
| P2.7 — Request cancellation | **Resolved.** Person and account lookups now carry the request context through their database queries. The lower ID bound remains declined. |
| P2.3 — Moderator expiry reporting | **Resolved.** Rotation uses the updated row directly. Moderator mint and rotation activity entries include expiry. |
| P3.1 — Concurrent insert coverage | **Resolved.** The test reports insertion errors and requires the population to grow during the read loop. |

## P1

None.

## P2

None.

## P3

### P3.2 — The expiry test assumes mint and rotation happen on the same UTC date

**Tasks 1 and 4 · Fault family — Regression tests must compare each operation with its own result.**

`internal/console/moderator_test.go:156–169,187–199` discards the mint response's expiry and uses the rotation's expiry date as the expected date for both activity entries.

The two operations calculate their deadlines independently at `internal/console/apiservices.go:348–349,428` and `internal/console/svcprincipal.go:780–783`.

**Failure scenario**

A test run crosses midnight UTC between mint and rotation. Both activity entries correctly describe their respective deadlines, but the assertion rejects the mint entry.

**Fix**

Capture the mint response's expiry and select the expected date by `e.Action`. This also lets the test verify each operation independently.

This is a test follow-up and does not warrant another review round.

## P1.3 — Activity writer verification

**Design §§4 and 7 · A4 holds for the reviewed fixes.**

`internal/console/apioperator.go:207–219,435–442` excludes `create` from `operatorDetailActions` while retaining the action, timestamp, actor, account and app.

The account's own creation description remains intact at `internal/console/createview.go:257–262`. The regression test at `internal/console/regionlabels_test.go:255–288` exercises the actual regional creation path and checks both views.

The CLI displays the action when the description is empty at `operator.go:514–518`.

### Remaining detail writers

All paths in the following tables are relative to `internal/console/`.

| Action | Writers and evidence | Can carry an app setting? |
|---|---|---|
| `promote` | `handlePromote` in `server.go:5834`, `handleAPIPromote` in `apicli.go:1317–1320`, `executePendingPromote` in `pendinghandlers.go:617–618` | No. Version, channel, proposer and confirmation count. |
| `rollback` | `handleRollback` in `server.go:6112`, `handleAPIRollback` in `apicli.go:1572–1575`, `executePendingPromote` in `pendinghandlers.go:613–614` | No. Channel, target version, proposer and confirmation count. |
| `ship` | `handleAPIShip` in `apicli.go:2787–2790`, `shipRootfsParts` in `apiship_rootfs.go:330–333` | No. Version and fixed shipment wording. |
| `first-signin` | `auditSignInRow` in `opaudit.go:39–42` | No. Fixed wording. |
| `signin` | `auditSignInRow` in `opaudit.go:44`, `handleSigninAuthorize` in `signin_flow.go:57,486–500` | No. Fixed wording or the signed-in host and sign-in identifier. |
| `invite-sent` | `auditInviteSent` in `opaudit.go:47–52` | No. Invitee address. |
| `invite-accepted` | `auditInviteAccepted` in `opaudit.go:54–59` | No. Account name. |
| `account-created` | `auditAccountCreated` in `opaudit.go:61–66` | No. Account name. |
| `account-deleted` | `auditAccountDeleted` in `opaudit.go:68–73` | No. Account name. |
| `rename` | `handleAppRename` in `appsettings.go:1108` | No. Previous and new app names. |
| `move` | `handleAppMoveAccount` in `appsettings.go:1934,1938` | No. App name and source or destination account identity. |
| `trash` | `handleAppDelete` in `appsettings.go:1565`, `handleAPITrashApp` in `apicli.go:1903` | No. App name and fixed wording. |
| `restore` | `handleRestoreApp` in `ownership.go:506`, `handleAPIRestoreApp` in `apicli.go:1990` | No. App name and fixed wording. |
| `purge` | `handlePurgeApp` in `ownership.go:809`, `purgeOne` in `expirypass.go:346` | No. App name and fixed deletion wording. |
| `expire` | `expireOne` in `expirypass.go:259` | No. App name and the fact of expiry. The configured deadline is absent. |

The `signin` action has two distinct writers. The second includes `sid`, which identifies one sign-in for audit correlation. Its definition at `internal/signin/pass.go:36,51–58` and the sign-in design at `docs/superpowers/specs/2026-12-07-signin-gate-design.md:415–417` establish that it carries no authority.

### Domain writers

| Action | Writer and evidence | Can carry an app setting? |
|---|---|---|
| `domain-attach` | `attachDomainAs` in `domainattach.go:245–248,323–326,366–369,398–401` | No. Host, route, deployment channel and claim state. |
| `domain-attach` | `attachFirstRouteLocked` in `domainattach.go:843–846,861–864,873–876` | No. Host, channel and claim or record state. |
| `domain-attach` | `handleAPIDomainAttach` in `apidomains.go:675–678` | No. Host, route, claim state and acting principal's team scope. |
| `domain-attach` | `attachInstanceCatchall` in `domaincatchall.go:160–165` | No. Catch-all hostname and derived address pattern. |
| `domain-detach` | `releaseDomainHost` in `domainattach.go:506,535` | No. Host and, where applicable, operation identifier. |
| `domain-detach` | `handleAPIDomainDetach` in `apidomains.go:1336,1372` | No. Host, operation identifier and acting principal's team scope. |
| `domain-detach` | `detachInstanceCatchall` in `domaincatchall.go:184` | No. Catch-all hostname. |

The supporting formatters also satisfy the exclusion requirement.

- `domainattach.go:965–979` supplies fixed platform and DNS-verification descriptions.
- `teamenv.go:219–225` and `teamdoors.go:140–143,303` take the team scope from the acting credential.
- `store.go:3505–3516` stores the optional activity message separately from the detail. `opstore.go:204–206` selects the detail alone.

The creation change removes the remaining setting-bearing description identified in round 3.

## P2.7 — Request cancellation

Both requested paths now preserve cancellation through their preliminary reads.

| Read | Evidence |
|---|---|
| Activity actor resolution | `internal/console/apioperator.go:225–242,402–407` passes the request context through person resolution and historical activity lookup. |
| Activity account resolution | `internal/console/apioperator.go:413–425` calls `OperatorAccountBySqidContext`, whose query uses `QueryRowContext` at `internal/console/opstore.go:297–308`. |
| Person lookup | `internal/console/apioperator.go:307–325` passes the request context to both person and app queries. |
| Original and canonical address lookups | `internal/console/opperson.go:63–75` passes the same context to either spelling. |
| Person database reads | `internal/console/opstore.go:347–376` uses context-aware queries for the person, creation count and account memberships. |
| Account apps | `internal/console/opstore.go:872–880` uses `QueryContext`. |

The cancellation test now covers the preliminary actor and account lookups at `internal/console/apioperator_test.go:398–420`.

## P2.3 — Rotation and expiry

### Rotation result

`internal/console/svcprincipal.go:775–787,814–836` returns the updated credential's kind, role, name, app and expiry from the same `UPDATE … RETURNING` statement.

The API and browser use the returned values as follows.

| Surface | Evidence |
|---|---|
| API rotation | `internal/console/apiservices.go:802–830` uses the returned app for activity filing and the returned expiry for the activity description and JSON response. |
| Browser rotation | `internal/console/svcpage.go:513–534` uses the returned role and app for the displayed scope, the app for activity filing and the expiry for the activity description. |
| Browser template | `internal/console/templates/account_settings.html:52–65` renders the known role and scope directly. `ScopeKnown` and its fallback explanation are gone. |
| Activity filing | `internal/console/apiservices.go:685–690` selects the credential's app when present and its name otherwise. |

The API's existing rotation response contains the name, account, token and expiry. The browser additionally displays role and scope. Neither rotation handler performs the former best-effort lookup after the write.

### Expiry reporting

`internal/console/svcprincipal.go:309–328,653–664` establishes the moderator's 90-day lifetime and zero expiry for other service roles.

The mint handler uses the same timestamp and expiry calculation as the store at `internal/console/apiservices.go:348–349,428–446`. Browser minting of moderator credentials remains refused at `internal/console/svcpage.go:297–300`.

`internal/console/svcpage.go:642–655` renders a UTC expiry date only for a nonzero deadline. Both rotation activity writers use that formatter.

The tests at `internal/console/moderator_test.go:151–221,223–244` cover the ordinary moderator and publish cases and the API rotation response when the credential listing cannot be read. P3.2 concerns the date assertion alone.

## Credential retirement

**Holds for all three callers.**

| Requirement | Evidence |
|---|---|
| Rotation returns its own updated values | `internal/console/svcprincipal.go:780–787` |
| Named revocation propagates the transaction result | `internal/console/svcprincipal.go:800–805` |
| Account-token revocation preserves its account and credential-kind restrictions | `internal/console/svcprincipal.go:880–889` |
| No matching row returns `ErrNoServicePrincipal` | `internal/console/svcprincipal.go:823–826` |
| Platform-issued customer credentials end in the same transaction | `internal/console/svcprincipal.go:830–836,849–854` |
| A failed commit reaches every caller | `internal/console/svcprincipal.go:784–787,801–804,836,886–889` |

All three statements return the same five columns in the same order. The shared helper checks the returned kind, role and name before ending platform mints. A rotation whose transaction fails returns an empty secret, an empty row and the error.

## P3.1 — Concurrent insert coverage

`internal/console/apioperator_test.go:424–458` now reports every insertion failure, waits for the writer to finish and requires the last observed population to exceed the first.

The test can no longer pass by repeatedly reading an unchanged population. The underlying count and page queries remain in one read-only transaction at `internal/console/opstore.go:786–812`.

## Root-read census

Both envelope fingerprints independently recompute to the values recorded in `internal/provision/testdata/plan14-root-reads-operator-see.tsv:3–4`.

The calculation follows `internal/provision/plan14_root_reads_test.go:251–262` and `internal/provision/census_scope_test.go:136–155,182–190,220–235`.

| Envelope | Verdict | Evidence |
|---|---|---|
| `.` | **APPROVE** | `commands.go:193–199`, `main.go:222–227`, `operator.go:79–109,195–308,310–534`, `services.go:176–262,311–332,381–495,527–541`, `apimode.go:138–208,5547–5659`, `apimode_limit.go:24–27,48–77`. The CLI changes use the existing console session and bounded response reader. No additional root-side file, process or registry read is introduced. |
| `internal/svcrole` | **APPROVE** | `internal/svcrole/svcrole.go:97–134,157–209,219–259`. The role catalogue and set operations remain in memory. `Allow` explicitly refuses `Moderator`, and `Exactly` retains its existing semantics. |

The fix commit changes neither envelope. The merge incorporates main's image-rate census update and preserves its seal at `internal/provision/testdata/plan14-root-reads-chain.tsv:449–450`. No unit disposition changes.

These approvals cover tip `23a23974e7729272d74015a0466724e114f1ff97`.

## Verification and limits

- Read `AGENTS.md`, the round 4 brief, earlier findings and the applicable design sections.
- Reviewed the specified fix commit and checked its resulting source at the reviewed tip.
- Confirmed that `4662ac1492362cc6691719875a37fc7181e7d354` adds only the round 4 brief.
- Independently recomputed both census fingerprints.
- Source reading only. No test execution, live requests, file edits or delegated reviews.

All four carried findings are resolved. The remaining P3 belongs on the branch's follow-up list. The stopping rule closes this review.

## Verdict

**READY**