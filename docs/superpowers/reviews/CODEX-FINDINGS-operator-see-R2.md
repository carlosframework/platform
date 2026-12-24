# Operator See — Round 2 findings

**Branch** `operator-abuse-review-cli-2120-2121`
**Reviewed tip** `d616723333cf89b2d5500184b49efadbdacbe795`
**Base** `d0fb1a829f6ffc80b0e43ac230563f061d767518`
**Round** 2 of 3

## Round 1 findings

| Finding | Status |
|---|---|
| P1.1 — People pagination | **Resolved.** The extra row determines whether another page exists. A separate count inconsistency remains at P2. |
| P1.2 — Activity pagination | **Resolved.** Each row is checked against the cutoff, and the cursor follows the last returned matching row. |
| P2.1 — Unknown `--who` | **Partly resolved.** The history-only lookup still loses mixed-case legacy addresses. |
| P2.2 — Deployment attribution after rename | **Not resolved.** Declined and tracked separately under the round 2 ruling. |
| P2.3 — Moderator wording | **Accepted.** Pending the agreed copy change before merge. Excluded from this round. |
| P2.4 — Moving time window | **Resolved.** Both continuation cursors preserve the original absolute cutoff. |
| P2.5 — Pre-epoch durations | **Resolved.** The CLI sends a minimum Unix timestamp of 1. |

## P1

### P1.3 — The activity response includes application settings

**Task 3 · Design §§4 and 7 · A4**
**Fault family — The operator response must exclude application settings.**

The activity response uses the account audit trail's existing description as its own description. Those descriptions deliberately include setting values.

**Evidence**

- `internal/console/apifeatures.go:152–156,163–180` records changed feature keys and their values in the activity detail.
- `internal/console/apifeatures_test.go:67–89` explicitly requires the corresponding audit descriptions to contain the values.
- `internal/console/apipolicy.go:1540–1584` records previous and new application policy settings. `internal/console/apipolicy_test.go:316–320` confirms that contract.
- `internal/console/opstore.go:204–206` selects the stored detail.
- `internal/console/apioperator.go:398–403,416–443` puts the detail through IP masking and returns it under `untrusted`.

**Failure scenario**

An ordinary change to an application's default size produces an activity entry containing the previous and new settings. The operator response retains those values. Marking the description as customer-chosen satisfies the labelling requirement but leaves the separate exclusion requirement unsatisfied.

The design expressly excludes settings at `docs/superpowers/specs/2026-12-23-operator-review-and-suspension-design.md:77–84,177–179`.

**Fix**

Give the operator feed its own description function. Derive descriptions from the action and explicitly permitted fields. For actions that change settings, report that the change occurred without including the values. Use a generic description for unfamiliar actions.

Keep the account's own audit history intact. Add response tests using the existing feature and policy audit fixtures, asserting that the event remains visible and the setting values are absent.

## P2

### P2.1 — History-only lookup loses the original spelling of a legacy address

**Task 3 · Carried forward from round 1**
**Fault family — An activity filter must identify the stored actor correctly.**

**Evidence**

`internal/console/opperson.go:47–75` deliberately tries an exact users-row match before falling back to the canonical spelling. `internal/console/identity.go:30–33` explains why stored principals retain their original spelling.

When neither users-row lookup succeeds, `internal/console/apioperator.go:359–374` checks activity using only the canonical spelling. The actor query at `internal/console/opstore.go:232–239` uses exact equality.

`internal/console/opperson_test.go:322–359` establishes that mixed-case historical actors are supported. The new history-only test at `internal/console/apioperator_test.go:246–278` uses an already canonical address.

**Failure scenario**

An audit record belongs to `Ann@example.com`, with no corresponding users row. An operator requests that exact address. The history check searches for `ann@example.com` and can return a person-not-found response despite the matching history.

**Fix**

When resolving a history-only actor, try the trimmed original spelling before the canonical spelling. Preserve whichever spelling matched for the feed query. Test a mixed-case history-only actor, including the case where both spellings have separate histories.

### P2.6 — The people total can contradict the returned page

**Task 3**
**Fault family — The count and contents of one response must describe the same population.**

**Evidence**

`internal/console/opstore.go:786–799` still reads the total and the page in separate statements. The extra row correctly determines `more`, independently of the count.

`internal/console/apioperator.go:246–260` returns both results together. `operator.go:348–357,378–388` uses the independently obtained count for the heading.

**Failure scenario**

The count returns zero. The first matching person joins before the page query. The response contains one person and a total of zero. The CLI prints “No one matches” immediately above that person's row.

At a full page boundary, the heading can similarly report the complete population while offering a further page.

**Fix**

Read the count and page within one read-only transaction, following `internal/console/opdirectory.go:148–157`. Retain the extra-row continuation decision.

Add a deterministic test covering an insertion between the reads. `internal/console/apioperator_test.go:383–396` currently checks only stable populations.

### P2.7 — Activity reads do not carry request cancellation through to SQLite

**Task 3**
**Fault family — Request-scoped database work must end when its request ends.**

**Evidence**

`internal/console/opstore.go:691–707` passes `ctx` to the floor query and checks it between batches. Both the unfiltered-time path and the batch reads call `ActivityFeed`, which ultimately uses `s.db.Query` at lines 747–752.

The history check at `internal/console/apioperator.go:368` uses that same context-free method.

The console limits its database pool to one connection at `internal/console/store.go:122–123`. The project requires functions receiving a context to pass it down at `AGENTS.md:404–407`.

**Failure scenario**

An operator cancels an activity request while SQLite is processing a selective filter. The running query continues independently of the cancelled request, occupying the console's database connection until it finishes. The cancellation check between batches cannot interrupt that query.

The new floor calculation also reads every time-index entry in the selected window on every page. The response size is bounded, but the amount of database work per page is not bounded by the page size.

**Fix**

Introduce a context-aware activity reader and pass the request context through every query, including the history check. Preserve the existing wrapper for callers without a request context.

Apply the calculated lower ID bound within the feed queries so selective filters can stop at the end of the relevant range. Retain the per-row timestamp check and the matching-row lookahead. Add a cancellation test and a sparse-filter query-plan test.

## P3

None.

## Part A

The following assessments cover source-level implementation conformance and the existing test contracts. They do not constitute an independent vulnerability-discovery assessment.

### A1 — HOLDS for the four declared GET handlers

`internal/console/routedecls.go:1383–1386` declares the four routes with `Exactly(Moderator)`.

`internal/console/authcli.go:503–552` performs credential resolution, the common 401 response and the service-role refusal. `internal/console/apioperator.go:51–74` checks the fleet-operator bit or the moderator minter's current ops ownership.

All four handlers invoke that check before reading their requested records at `apioperator.go:235–238,264–267,304–307,344–347`.

`internal/console/apioperator_test.go:93–129` covers the four handlers, including the response comparison and the ownership change.

### A2 — HOLDS for the declared role sets and named resolution paths

`internal/svcrole/svcrole.go:157–209,219–235,245–259` defines explicit role sets and excludes moderator from the administrator union.

The ordinary, journalled and scoped routes register those sets through `internal/console/authcli.go:453–491` and `internal/console/teamdoors.go:76–99`. The broadly available application reads at `internal/console/routedecls.go:561,818` enumerate their permitted roles.

The additional resolution paths have distinct principal requirements.

| Path | Evidence |
|---|---|
| Linked deployments | `internal/console/apilinks.go:53–88`, `internal/console/links_store.go:546–559` require link identity. |
| Application source | `internal/console/app_source.go:174–187,203–215` excludes service principals and requires a person. |
| Interactive approvals | `internal/console/apiinteractiveapproval.go:518–532,664–680` requires the requesting person and rechecks the credential inside the transaction. |
| CLI identity routes | `internal/console/authcli.go:1594–1598,1614–1617,1634–1638` and `internal/console/authstore.go:857–875` require a user credential. |

`internal/console/apioperator_test.go:27–48` checks the registered moderator role set against the four expected patterns.

### A3 — HOLDS for the mint, stored account/app/expiry checks and rotation

The API requires ownership at `internal/console/apiservices.go:119–136,251–254`. The store rechecks ownership inside the insertion transaction at `internal/console/svcprincipal.go:478–490,610–621`.

The ops-account and app restrictions are at `svcprincipal.go:564–569`. The 90-day calculation and insertion are at lines 309–328 and 653–658. The browser excludes the role at `internal/console/svcpage.go:191–195,307–310`.

Resolution checks revocation, expiry and the moderator-specific stored fields at `svcprincipal.go:120–140,161–174,251–258`. Current minter ownership is checked separately by `operatorReader` at `internal/console/apioperator.go:58–63`.

The rotation statement at `svcprincipal.go:777–780` preserves every other role's existing expiry through `ELSE expires_at`.

The corresponding tests are at `internal/console/moderator_test.go:16–143`.

### A4 — DOES NOT HOLD

P1.3 establishes that application settings are present in the ordinary activity response.

The response structures at `internal/console/apioperator.go:89–183` place the declared customer text fields under `untrusted`. The marker test at `internal/console/apioperator_test.go:424–468` checks that placement.

The masking implementation at `apioperator.go:407–443` recognises whole address words, prefixes, ports and colon-labelled addresses. The fixtures at `apioperator_test.go:470–489` cover those forms. That transformation does not establish the broader data-exclusion guarantee.

### A5 — HOLDS for customer text returned by the four response shapes

The human-readable renderers use `customerText` at `operator.go:311–321,383–395,424–441,458–484,511–518`.

JSON uses `incidentsJSON` at `operator.go:246–249` and `system_incidents.go:99–117`. Console refusal messages pass through `system_incidents.go:89–97,186` and `region_labels.go:23–33`.

The continuation command at `operator.go:260–270` applies `customerText` and shell quoting to the returned cursor. The other arguments are the operator's locally supplied flags, quoted by `store_versioning.go:427–442`.

The relevant output tests are at `operator_test.go:91–151,179–204`.

## Round 1 fix verification

### People pagination

`internal/console/opstore.go:789–799` reads one extra row and removes it before returning the page. `internal/console/apioperator.go:257–259` derives continuation from that result.

This fixes the original missing-person scenario independently of the count discrepancy in P2.6.

### Activity pagination

For the positive page limit used by the handler, `ActivityFeedSince` terminates. Each full batch advances to a strictly smaller exclusive ID. A short batch or the lowest potentially matching ID ends the walk.

`internal/console/opstore.go:208–239,628–685,691–723` establishes the ordering, filtering, merge and stopping conditions. The audit ID is an autoincrementing primary key at `internal/console/store.go:218–225`.

The handler requests 101 matches and continues from the hundredth matching ID at `internal/console/apioperator.go:388–397`. Out-of-order timestamps no longer discard matching events. `internal/console/apioperator_test.go:316–349` covers that case.

The remaining database-work and cancellation concerns are P2.7.

### Time window and pre-epoch durations

`internal/console/apioperator.go:192–232` encodes and decodes the original absolute cutoff. Both list handlers use it. `internal/console/apioperator_test.go:351–381` checks both lists with an advancing cutoff.

`operator.go:273–305` accepts the supported duration grammar and clamps the transmitted timestamp to at least 1. `operator_test.go:78–82` covers `99999d`.

## Root-read census

Both re-pinned envelope fingerprints independently recompute to the values in `internal/provision/testdata/plan14-root-reads-operator-see.tsv:3–4`, using the calculation at `internal/provision/census_scope_test.go:182–190,220–235`.

| Envelope | Verdict | Evidence |
|---|---|---|
| `.` | **APPROVE** | `commands.go:193–199`, `main.go:222–227`, `operator.go:77–108,193–305,308–532`, `apimode.go:138–208,5579–5614`, `apimode_limit.go:24–27,48–77`, `services.go:182–275,311–324`. The sole production change since round 1 is the timestamp clamp in `operator.go:302–303`. It adds no root-side read or external operation. |
| `internal/svcrole` | **APPROVE** | `internal/svcrole/svcrole.go:97–134,157–209,219–259`. The catalogue and role-set changes operate in memory. The package's production source is unchanged since round 1. |

The overlay changes no unit disposition. The chain retains its previous seal at `internal/provision/testdata/plan14-root-reads-chain.tsv:445–446`.

## Verification and limits

- Read `AGENTS.md`, both review briefs, the round 1 findings, the design, the implementation plan and the census proposal.
- Confirmed that `ec9ecb0be8f14d081a7e53d1772cb7e5894fab83` adds only the round 2 brief to the reviewed tip.
- Independently recomputed both census envelope fingerprints.
- `gofmt -l` reported no changed Go files requiring formatting.
- `git diff --check` reported three Markdown hard-break lines in the round 1 findings document.
- Source reading only. No live requests, exploit testing, Go test runs, file edits or delegated reviews.

## Verdict

**NOT READY**