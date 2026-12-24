# Operator See — Round 1 findings

**Branch** `operator-abuse-review-cli-2120-2121`
**Reviewed tip** `a67e2e940bb3c6b5343dbbb4060b32c827e01b94`
**Base** `ff157bb61fb1f983cca00fedac39b6d1933fc08a`
**Round** 1 of 3

Two P1s and five P2s. Both P1s concern incomplete results during pagination.

## P1

### P1.1 — A new sign-up can make an existing person disappear from the results

**Task 3 · Fault family — completeness of people pagination**

**Evidence.** `internal/console/opstore.go:733–750` reads the total and the page in separate database statements without a shared transaction. `internal/console/apioperator.go:242–244` uses that total to decide whether another page exists.

**Failure scenario.** Exactly 100 people match. The count returns 100. Another person joins before the page query runs. The page returns the newest 100 people, including the newcomer, and the handler returns an empty `next`. The oldest original person is never returned.

I reproduced this with the branch's SQL in SQLite. The count was 100, the page contained 100 rows, and the oldest original row was missing.

`internal/console/apioperator_test.go:225–242` inserts the newcomer between completed requests. It cannot catch an insertion between the two statements.

**Fix.** Read the count and page within one read-only transaction, following `internal/console/opdirectory.go:148–153`. Add a deterministic test covering an insertion between the count and page reads at an exact page boundary.

### P1.2 — Activity pagination can silently discard matching events

**Task 3 · Fault family — completeness of time-filtered activity**

**Evidence.** `internal/console/apioperator.go:366–383` assumes audit ID order is timestamp order. It drops the continuation cursor whenever the last retained row predates `since`. The underlying queries order by ID (`internal/console/opstore.go:208–235`).

The database does not guarantee that relationship. `internal/console/store.go:3512–3516` stores a caller-supplied timestamp. For example, `internal/console/runsweep.go:53,89–108` captures the time before the sweep, and `internal/console/sessionapprovals.go:701–729` subsequently uses that same time for multiple audit inserts.

**Failure scenario.** A delayed audit write places an older event at position 100, with an in-window event at position 101. The handler discards the older event, returns 99 entries and reports no next page. The matching event at position 101 becomes unreachable.

I reproduced this ordering with the branch's feed SQL in SQLite. The handler's cursor condition evaluates false despite another matching row.

**Fix.** Apply `created_at >= since` in the feed queries before their limits, retaining ID-based continuation. Determine `next` from the extra matching row. Cover out-of-order timestamps and the exact boundary where only the lookahead row is too old.

## P2

### P2.1 — An unknown `--who` succeeds

**Task 3 · Fault family — filter correctness**

**Evidence.** The brief fixes the behaviour at `CODEX-REVIEW-BRIEF-operator-see-R1.md:19–22`. `internal/console/apioperator.go:343–352` falls back to the canonical input when `operatorPersonNamed` returns nil. The unknown-account branch at lines 360–363 correctly returns a JSON 404.

**Failure scenario.** An operator mistypes an address and receives a successful empty activity list. That is indistinguishable from a known person with no matching activity.

The test at `internal/console/apioperator_test.go:246–275` seeds audit entries without creating the corresponding person, so it actually depends on the fallback.

**Fix.** Return the existing person-not-found JSON 404 for an unknown person. Seed the known person in the activity test and add an explicit unknown-address assertion.

### P2.2 — A renamed app can inherit a previous app's deployment

**Task 2 · Fault family — deployment attribution to the current app**

**Evidence.** `internal/console/opstore.go:165–176` identifies deployments by account, current app name and original creation timestamp. `internal/console/store.go:2453–2456,2478–2487` frees a purged name. A rename retains the incoming app's creation time (`internal/console/store.go:2975–2977,3025–3031`).

**Failure scenario.** Create an undeployed app named `draft`. Later create, deploy and purge `shop`. Rename `draft` to `shop`. The old deployment is newer than `draft`'s creation, so the query attributes it to the renamed app.

I reproduced this with `opSQLAppsOf` in SQLite. The renamed app returned the previous app's deployment time, actor and release. `internal/console/opapps.go:125–133` can consequently give it a platform address before its first deployment.

**Fix.** Associate deployments with the current app lifetime, or establish a reliable lower bound for the latest acquisition of the current name. Leave deployment fields empty where attribution cannot be established. Test a rename onto a purged name and a same-second replacement.

### P2.3 — The displayed scope and expiry of a moderator credential are wrong

**Tasks 1 and 4 · Fault family — accurate credential descriptions**

**Evidence.**

- `services.go:380–393` calls an unbound moderator credential `account-wide`.
- `internal/console/apiservices.go:415–437` records its mint as covering the whole account.
- `internal/console/templates/account_settings.html:42–44,110–112` says every service credential never expires and labels this one account-wide.
- `internal/console/svcpage.go:548–550,661–665` repeats the account scope after browser rotation.

The implemented expiry is 90 days from mint or rotation (`internal/console/svcprincipal.go:309–311,323–328,777–780`). The role reads across the deployment.

**Failure scenario.** An ops owner inspecting or rotating the credential receives incorrect information about both its reach and its lifetime.

**Fix.** Give the moderator role an explicit deployment-wide read description across creation, audit, listing and rotation. Correct the blanket expiry statement and show the applicable expiry. Add assertions for the rendered moderator scope and expiry.

### P2.4 — The next-page command changes the time window

**Task 4 · Fault family — stable pagination filters**

**Evidence.** `operator.go:260–270` copies the original relative `--since` value into the suggested command. `operator.go:297–303` calculates a fresh cutoff against `time.Now()` every time the command runs.

**Failure scenario.** An operator requests the last 24 hours, spends ten minutes reviewing the first page, then runs the printed command. The cutoff moves forward ten minutes. Events in that interval that belonged to the original result can disappear before the operator reaches them.

`operator_test.go:86–103` checks the printed relative duration and misses the change in its meaning.

**Fix.** Preserve the initial absolute cutoff in the continuation cursor or another supported continuation parameter. Test two pages with a controlled clock advancing between requests.

### P2.5 — Accepted durations can produce a timestamp the console refuses

**Task 4 · Fault family — agreement between CLI and API input bounds**

**Evidence.** `operator.go:273–286` accepts up to five digits of days. `operator.go:297–303` sends the resulting Unix timestamp. `internal/console/apioperator.go:194–209` accepts only positive timestamps.

**Failure scenario.** `--since 99999d` passes local validation and produces a pre-epoch timestamp. The console rejects the request with the duration-format error even though the supplied value matched the CLI's accepted format.

**Fix.** Check the calculated timestamp before making the request. Either reject out-of-range durations locally or define an agreed earliest supported cutoff. Test both sides of that boundary with a fixed clock.

## P3

None.

## Root-read census

The proposal records two re-pinned envelopes and no changed unit dispositions. The chain retains its previous seal.

| Envelope | Verdict | Evidence |
|---|---|---|
| `.` | **APPROVE** | `commands.go:193–199`, `main.go:222–227`, `operator.go:77–108,193–305,307–531`, `apimode.go:138–208,5579–5614`, `apimode_limit.go:24–27,48–77`, `services.go:182–275,311–324`. The changes add CLI dispatch, console requests, presentation and expiry decoding. They introduce no additional root-side file, process or registry read. |
| `internal/svcrole` | **APPROVE** | `internal/svcrole/svcrole.go:97–134,157–209,219–235`. The changes extend the in-memory role catalogue and set construction. They add no root input or external operation. |

These approvals cover the root-read census only, at the reviewed tip.

## Record-write census

**APPROVE.** The overlay's claim is correct for the record-write census.

`internal/provision/operator_see_census_test.go:11–24` replaces only the digest for `var routeDecls`. The four declarations at `internal/console/routedecls.go:1383–1386` are GET handlers. Their implementations at `internal/console/apioperator.go:220–245,249–284,289–322,328–390` read console database records and construct responses. None adds an instance or sidecar record write.

The credential expiry changes affect the existing console database mint and rotation paths.

## Verification and limits

- Read the pinned brief, design, plan, census proposal and reviewed diff.
- Confirmed the review-brief commit adds only the brief to the reviewed tip.
- Reproduced P1.1, P1.2 and P2.2 using the branch's SQL and synthetic in-memory SQLite data.
- `git diff --check` and `gofmt -l` over changed Go files were clean.
- The focused Go tests could not run. The read-only sandbox prevented Go from creating its build directory, and the escalation request failed. No full suites ran.
- The authorization-bypass, credential-abuse and data-disclosure vulnerability probes in checks 1–4 remain unassessed. The census approvals do not establish those properties.
- No repository files were edited.

## Verdict

**NOT READY**