# Operator See — Round 3 findings

**Branch** `operator-abuse-review-cli-2120-2121`  
**Reviewed tip** `90d11b943a4572a90ce80a6d4faef7f94fff4258`  
**Base** `650c050f9f62db87a4b7aad6dfe1e0702d4fbd69`  
**Round** 3 of 3

## Earlier findings

| Finding | Status |
|---|---|
| R2 P1.3 — Settings in activity details | **Partly resolved.** Feature and policy details are excluded. The app creation detail still includes the configured region. |
| R2 P2.1 — History-only actor spelling | **Resolved.** Exact spelling precedes canonical spelling, including when both histories exist. |
| R2 P2.6 — People total and page consistency | **Resolved.** Both statements run inside one read-only transaction. |
| R2 P2.7 — Request cancellation | **Partly resolved.** The feed and history queries carry the context. The preliminary person and account lookups still discard it. The lower ID bound remains declined. |
| R1 P2.3 — Moderator reach and expiry | **Partly resolved.** Creation and the settings table describe the role correctly. Rotation derives expiry from a best-effort lookup, and the activity entries omit expiry. |

## P1

### P1.3 — App creation details still include a setting

**Task 3 · Design §§4 and 7 · A4**  
**Fault family — Operator responses must exclude application settings.**

The allow-list resolves the feature and policy examples from round 2. One listed action still carries an application setting in its ordinary audit description.

**Evidence**

- `internal/console/appregionset.go:3–11` identifies the stored region as the app's configurable default for new instances, exposed through Settings → General.
- `internal/console/createview.go:257–262` reads that setting when app regions are enabled and includes its display value in the `create` activity detail.
- `internal/console/regioncopy.go:29–31` defines the description.
- `internal/console/regionlabels_test.go:255–270` requires that the existing account activity entry contain the selected region's display label.
- `internal/console/apioperator.go:212–218,434–440` includes `create` in `operatorDetailActions` and returns its stored detail after IP masking.

The design excludes settings at `2026-12-23-operator-review-and-suspension-design.md:77–87,170–182`. The placement of a description under `untrusted` satisfies a separate requirement.

**Failure scenario**

An owner creates an app through the browser on a deployment with app regions enabled. The ordinary creation activity includes the selected region. The operator activity response retains that setting.

`internal/console/apioperator_test.go:356–379` supplies synthetic descriptions for every listed action and derives the expected result from the production allow-list itself. It cannot establish that the actual descriptions written for those actions satisfy the exclusion rule.

**Fix**

Cut the stored `create` detail from the operator feed. Keep the event, actor, app and timestamp. The existing CLI fallback at `operator.go:514–518` already displays the action when the detail is empty.

Preserve the account's own audit history. Add a regression assertion using the existing regional creation fixture, checking that the operator result retains the event and omits the region.

This is the second consecutive round in this fault family. The stopping rule applies.

## P2

### P2.7 — Preliminary activity lookups still outlive their request

**Task 3 · Carried forward from round 2**  
**Fault family — Request-scoped database work must end when its request ends.**

**Evidence**

The feed changes are correct. `internal/console/opstore.go:633–690,696–725,749–765` passes the context through the floor query, individual feed queries and batch reads. The historical actor check also passes it at `internal/console/apioperator.go:232–239`.

Two earlier reads still lose the request context.

- `internal/console/apioperator.go:224–230` calls `operatorPersonNamed` without the context it receives.
- `internal/console/opperson.go:62–74` calls `OperatorPerson`, whose three database statements at `internal/console/opstore.go:341–355` use `QueryRow` and `Query`.
- `internal/console/apioperator.go:412–424` resolves the account through `OperatorAccountBySqid`, which uses `QueryRow` at `internal/console/opstore.go:291–294`.

The database pool has one connection (`internal/console/store.go:122–123`).

**Failure scenario**

An operator cancels a filtered activity request while it is waiting for the person or account lookup. That lookup continues waiting or executing independently of the cancelled request. The context-aware feed reader only takes effect after the preliminary lookup finishes.

`internal/console/apioperator_test.go:398–410` exercises the feed reader directly, bypassing both preliminary lookups.

**Fix**

Provide context-aware person and account lookup methods and pass the request context through the handler and actor resolver. Retain wrappers for existing callers without a context. Cover cancellation during filter resolution.

The declined lower ID bound is outside this finding.

### P2.3 — Moderator expiry reporting is incomplete

**Tasks 1 and 4 · Carried forward from round 1**  
**Fault family — Credential descriptions must accurately represent the credential that was minted or rotated.**

The normal creation response, listing and settings table now report expiry correctly. Two gaps remain.

**Evidence**

**Rotation.** `internal/console/apiservices.go:802–833` successfully rotates the credential, then performs a separate `findServiceCredential` lookup and calculates the response's expiry from the returned role.

That helper explicitly treats a database error as a missing row at `internal/console/apiservices.go:733–758`. The rotation handler discards the `found` result. An empty role consequently produces an empty expiry through `internal/console/svcprincipal.go:323–328`.

The rotation statement itself already returns the role at `internal/console/svcprincipal.go:777–780`. The transaction helper reads it at lines 817–830.

**Activity.** The mint description at `internal/console/apiservices.go:418–442` now names the moderator's deployment-wide reach. It does not include expiry. The rotation descriptions at `internal/console/apiservices.go:825–833` and `internal/console/svcpage.go:541–550` include neither the renewed expiry nor the moderator's reach.

`internal/console/moderator_test.go:148–150` says the activity entry names the credential's end, but lines 187–193 assert only the mint's scope.

**Failure scenario**

A moderator rotation succeeds and renews the stored expiry for 90 days. The subsequent listing read fails. The API returns an empty `expires` field, and the CLI omits the expiry from both its human-readable and JSON answers. An owner consulting the activity history cannot establish the renewed deadline there either.

**Fix**

Return the credential's actual role and expiry from the rotation transaction alongside the fresh secret. Use those results for the API response and rotation activity entry. Include the applicable expiry in the mint activity entry too.

Keep the empty expiry convention for credentials that never expire. Extend the tests to assert the activity deadline and the rotation response independently of the best-effort listing read.

## P3

### P3.1 — The people consistency test can pass without a successful concurrent insert

**Task 3 · Fault family — Regression tests must exercise the condition they claim to cover.**

`internal/console/apioperator_test.go:414–436` starts a writer and performs 300 consistency checks. The writer ignores every insertion error, and the test never establishes that an insert succeeded during the read loop.

**Failure scenario**

A fixture change causes all inserts to fail. The test repeatedly compares an unchanged population and passes, losing its concurrency coverage.

**Fix**

Report insertion errors to the test goroutine and require successful writer progress. Prefer a deterministic synchronization point around the count and page reads.

## A4 — DOES NOT HOLD

P1.3 establishes that a setting remains in an ordinary activity description.

The other reviewed parts of the response contract are implemented as follows.

| Property | Evidence |
|---|---|
| Customer text is grouped under `untrusted` in the declared response structures | `internal/console/apioperator.go:94–188` |
| App names, platform addresses, deployment actors and release descriptions use that grouping | `internal/console/apioperator.go:190–194` |
| People, account and membership responses populate the corresponding fields | `internal/console/apioperator.go:293–302,328–340,369–378` |
| Activity actors, account names, app names and descriptions use that grouping | `internal/console/apioperator.go:434–443` |
| Unlisted actions omit their descriptions | `internal/console/apioperator.go:207–218,438–440` |
| The feed selects audit detail separately from the optional activity message | `internal/console/opstore.go:204–206`, `internal/console/store.go:3512–3516` |
| IP masking covers the specified whole-word forms | `internal/console/apioperator.go:446–482`, `internal/console/apioperator_test.go:558–577` |
| The marker fixture checks the four response shapes and omission of the stored client IP | `internal/console/apioperator_test.go:515–556` |

The schema and existing fixture checks support the customer-text grouping requirement. The exclusion of settings remains unsatisfied.

This assessment covers source-level conformance and existing test contracts. It does not establish an independent vulnerability-discovery assessment.

## Moderator reach and expiry

The following parts of P2.3 are resolved.

| Surface | Assessment |
|---|---|
| `services create` | `services.go:245–262,381–396` describes the moderator's deployment-wide read access and prints the returned expiry. |
| `services ls` | `services.go:447–494` identifies the moderator role and prints the expiry column. An absent expiry renders as `-`. |
| `services rotate` | `services.go:527–541` prints the expiry when supplied and includes it in JSON. The remaining reporting issue originates in the API. |
| Services API | `internal/console/apiservices.go:442–454,568–603` returns the calculated mint expiry and stored listing expiry. Zero and Unix epoch both render as empty. |
| Settings page | `internal/console/templates/account_settings.html:42,104–116` describes the exception to permanent credentials, gives the moderator its correct scope and conditionally renders expiry. |
| Browser rotation | `internal/console/svcpage.go:541–550,659–667` uses the moderator-specific scope description. |
| Older console | `apimode.go:5553–5557,5595–5614,5651–5658` decodes `expires` as an optional string. A missing field leaves its zero value. |
| Non-expiring credentials | `internal/console/authstore.go:186–192`, `internal/console/apiservices.go:598–603`, `services.go:321–332` and `operator.go:526–534` collectively suppress an expiry date. |

The tests at `internal/console/moderator_test.go:98–117,151–185,195–213` and `services_cli_test.go:480–537` cover the normal expiry and non-expiry cases.

## Round 2 fix verification

### P2.1 — History-only spelling

`internal/console/apioperator.go:224–241` first resolves an existing person. When neither users-row spelling exists, it tries the trimmed original spelling before the canonical form and returns the spelling that matched.

`internal/console/opstore.go:232–239` uses exact actor equality. `internal/console/apioperator_test.go:381–396` covers separate mixed-case and lowercase histories, together with canonical fallback.

### P2.6 — People consistency

`internal/console/opstore.go:780–806` begins one read-only transaction and uses it for the count and the page. Both queries share the same filter arguments. The extra row independently determines whether another page exists.

`internal/console/apioperator.go:288–302` uses that result for the response total and continuation cursor.

The original inconsistency is resolved. P3.1 concerns only the regression test.

## Integration with main's person lookup

**HOLDS for the declared routes and their principal requirements.**

The two commands retain separate paths.

| Command | Route and admission |
|---|---|
| `carlos accounts find` | `accounts_find.go:63` calls `/api/cli/ops/people/{address}`. Its declaration at `internal/console/routedecls.go:1253` has an empty service-role set. |
| `carlos operator person` | `operator.go:410–420` calls the operator people route. Its declaration at `internal/console/routedecls.go:1387` admits exactly `Moderator` among service roles. |

`internal/console/authcli.go:509–552` applies the registered service-role set before invoking either handler. The main lookup additionally requires `cliUser` and the operator bit at `internal/console/apiperson.go:30–43`. Its identity reader requires a user credential at `internal/console/authstore.go:857–875`.

The four branch routes remain registered with `Exactly(Moderator)` at `internal/console/routedecls.go:1386–1389`. Their common reader at `internal/console/apioperator.go:56–78` requires either a fleet operator or a moderator whose minter currently owns the ops account.

`internal/console/apioperator_test.go:28–49` checks the complete registered moderator route set. Main's person lookup remains outside it.

## Root-read census

Both envelope fingerprints independently recompute to the values recorded in `internal/provision/testdata/plan14-root-reads-operator-see.tsv:3–4`, using the file selection and digest calculation at `internal/provision/plan14_root_reads_test.go:252` and `internal/provision/census_scope_test.go:182–190,220–235`.

| Envelope | Verdict | Evidence |
|---|---|---|
| `.` | **APPROVE** | `commands.go:193–199`, `main.go:222–227`, `operator.go:74–109,195–308,310–534`, `services.go:182–262,311–332,381–423,447–495,527–565`, `apimode.go:138–208,5547–5659`, `apimode_limit.go:24–27,48–77`. The changes since round 2 add presentation, expiry decoding and serialization. They introduce no additional root-side file, process or registry read. |
| `internal/svcrole` | **APPROVE** | `internal/svcrole/svcrole.go:97–134,157–209,219–259`. The catalogue and role-set changes operate in memory. The production source is unchanged since round 2. |

The overlay changes no unit disposition. The chain retains its previous seal at `internal/provision/testdata/plan14-root-reads-chain.tsv:448–449`.

These approvals cover the reviewed tip.

## Round budget and recommended cut

The outstanding P1 has the same cause as round 2's P1.3. The operator response inherits account activity descriptions whose contents depend on the originating writer.

Round 1's two pagination P1s are resolved. Rounds 2 and 3 have now found the same settings-exclusion invariant unsatisfied.

Under `AGENTS.md:73–94`, stop the current fix cycle. A fourth round requires Paul's approval.

The three choices are:

1. **Refuse the case up front.** Suppress descriptions whose permitted contents cannot be established.
2. **Cut the feature.** Omit stored creation descriptions from the operator feed. This removes the demonstrated P1 while retaining the event and the existing CLI fallback.
3. **Enforce the invariant in one place.** Construct operator descriptions from explicitly permitted fields and guard them with tests using the real activity writers.

I recommend the second option for this slice. It removes the demonstrated failure with the smallest change. A fourth round would establish whether the chosen resolution satisfies A4 and verify the resulting census changes where applicable.

## Verification and limits

- Read `AGENTS.md`, all three briefs, both earlier findings documents, the design, implementation plan and census proposal.
- Reviewed the specified diff against `650c050f9f62db87a4b7aad6dfe1e0702d4fbd69`.
- Confirmed that `ca06f915544a4a5229f629c1a8898aefbef08a7b` adds only the round 3 brief to the reviewed tip.
- Independently recomputed both census envelope fingerprints.
- `git diff --check` was clean.
- Source reading only. No live requests, Go test runs, file edits or delegated reviews.

## Verdict

**NOT READY**