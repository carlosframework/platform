# Operator See (Slice 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `carlos operator people|person|account|activity` lets an operator, or an agent holding a narrow `moderator` credential, read what the operator pages show.

**Architecture:** Four GET doors under `/api/cli/operator/` read the console's SQLite through `opstore.go`. One gate admits a fleet operator or a `moderator` credential and answers 404 to everyone else. The CLI is one new command group over those doors.

**Tech Stack:** Go, SQLite, the console's `routeDecl` table, `clireg`.

**Spec:** `docs/superpowers/specs/2026-12-23-operator-review-and-suspension-design.md` (sections 4 and 7)

## Global Constraints

- Public repo: no real account, detection rule or threshold anywhere. Fixtures use `example.com` and `shop`.
- Database reads only: no bucket, registry or remote call, and no write.
- Never return IP addresses, tokens, settings, logs or app data.
- Everything a customer can choose is under a JSON key named `untrusted`; nothing outside such a key is theirs.
- `moderator`: minted only in the ops account by an owner of it, bound to no app, expires after 90 days, reaches `/api/cli/operator/` and nothing else. No other role reaches those doors, `admin` included.
- CLI text, help and docs prose go through copy review before they are written into files. No em dashes in copy.
- SQL lives in `opSQL*` constants in `opstore.go`, each with a row in `opQueryPlans`: no correlated subquery, no whole-result sort.
- Pass `ctx` down; commands return errors; no `time.Sleep` in tests.
- Commit subjects under 80 characters. Stage files by name. Push with an explicit refspec after checking `amadan ledger show`.

## Review Focus

1. A customer names an app or account with instructions or terminal escapes: it appears only under `untrusted`, and escaped on a terminal (Tasks 2 and 4).
2. A `moderator` credential whose minter has stopped being an ops owner: refused at the door (Task 1).
3. A person with no accounts, or an account with no apps: empty lists, never `null` or an error (Task 2).
4. New sign-ups arriving while an agent pages through people: a row may repeat but is never skipped (Task 3).
5. A caller who is not an operator, or an older console: the CLI says what is needed instead of printing a bare 404 (Task 4).

---

### Task 1: The `moderator` role and the doors' gate

**Files:**
- Modify: `internal/svcrole/svcrole.go`, `internal/console/svcprincipal.go`, `internal/console/apiservices.go`, `internal/console/svcpage.go`, `internal/console/authcli.go`
- Create: `internal/console/apioperator.go`
- Test: `internal/svcrole/svcrole_test.go`, `internal/console/apioperator_test.go`, `internal/console/svcroutes_test.go`

**Interfaces:**
- Produces: `svcrole.Moderator Role = "moderator"`; `ModeratorTTL = 90 * 24 * time.Hour`; `ErrModeratorOpsOnly`, `ErrAppScopedModerator`; `operatorDoorPrefix = "/api/cli/operator/"`; `func (s *Server) operatorReader(w http.ResponseWriter, r *http.Request) (Principal, bool)`

- [ ] **Step 1: Failing role tests.** `TestModeratorIsOutsideAdminsUnion`: `Allow(Moderator)` panics; `Allow(r).Permits(Moderator)` is false for every other allowed role; `Exactly(Moderator)` permits Moderator and not Admin; `All()` contains it.
- [ ] **Step 2: Failing store tests.** `TestModeratorMint`: refused outside `OpsAccountID` with `ErrModeratorOpsOnly`; refused with an app with `ErrAppScopedModerator`; the stored `expires_at` is the mint time plus `ModeratorTTL`; it resolves before that time and not one second after; rotating gives a fresh 90 days; a row altered to `expires_at = 0`, to another account, or to name an app does not resolve. Rotating any other role leaves `expires_at` at 0.
- [ ] **Step 3: Implement** the role, the mint rules in `claimRawNewServicePrincipalScoped`, the same rules read back in `CLIPrincipalContext`, and the rotate's expiry. The services API maps both errors to 400. The browser mint form does not offer the role, and refuses a hand-made POST naming it.
- [ ] **Step 4: Failing gate tests** (through the real router, on `GET /api/cli/operator/people`): no bearer 401; a person who is not an operator, and every other service role, get a body byte-identical to an unknown door's 404; an operator and a moderator get 200 with `Cache-Control: no-store`; a moderator whose minter is no longer an ops owner gets the 404. In `svcroutes_test.go`, `TestModeratorDoors`: the doors under the prefix take exactly `[moderator]`, and `moderator` reaches no other pattern.
- [ ] **Step 5: Implement** `operatorReader`, and answer 404 in `cliGateRefused` for any refused service credential whose path has `operatorDoorPrefix`.
- [ ] **Step 6: Run** `go test ./internal/svcrole ./internal/console -run 'Moderator|Operator|Doors|Role'`. Expected: PASS. **Commit.**

### Task 2: One person, one account

**Files:**
- Modify: `internal/console/opstore.go`, `internal/console/opstore_test.go`, `internal/console/apioperator.go`, `internal/console/routedecls.go`
- Test: `internal/console/apioperator_test.go`

**Interfaces:**
- Consumes: `operatorReader`, `operatorPersonNamed`, `OperatorAccountBySqid`, `opAppAddress`, `opReleaseText`
- Produces: `func (s *Store) OperatorAppsOf(ctx context.Context, accountIDs []int64) ([]OperatorAppRow, error)`; `func (s *Store) OperatorMembers(ctx context.Context, accountID int64) ([]OperatorMember, error)` with `OperatorMember{Address, Role string; Added, LastSeen time.Time}`; doors `GET /api/cli/operator/people/{address}` and `GET /api/cli/operator/accounts/{account}`, each `Allow: svcrole.Exactly(svcrole.Moderator)`

Wire shapes. Times are RFC 3339, omitted when unset. Lists are `[]`, never `null`.

```
person:  {joined, last_seen, apps_created, accounts:[{account, role, plan, added, apps:[app], untrusted:{name}}], untrusted:{address}}
account: {account, created, deleted, plan, members:[{role, added, last_seen, untrusted:{address}}], apps:[app], untrusted:{name}}
app:     {created, expires, demo, linked, last_deploy, untrusted:{app, address, last_deploy_by, last_release}}
```

- [ ] **Step 1: Failing store tests.** `OperatorAppsOf` returns live apps of the accounts named and no others, with the newest promote or rollback, and ignores a deploy older than the app (an earlier app of the same name). Add rows to `opQueryPlans` with `notWant: SCAN apps, SCAN audit, SCAN memberships`.
- [ ] **Step 2: Failing door tests.** Both shapes for a seeded person and account; a deleted account answers with `deleted: true`; an unknown address or sqid is a 404 with a JSON `error`, so the CLI can tell it from the gate's bare one; a person with no accounts gets `"accounts":[]`.
- [ ] **Step 3: Failing `TestOperatorDoorsMarkUntrusted`.** Seed an address, account name, app name, credential name and activity detail that each contain `zz-marker`, call every operator door, walk the JSON, and fail on any string or key containing the marker outside an `untrusted` object. Seed a CLI token with `remote_addr` `203.0.113.7` and fail if any answer contains it.
- [ ] **Step 4: Implement**, then run the tests. **Commit.**

### Task 3: The people list and the activity feed

**Files:** as Task 2, plus `internal/console/claim_invariant_fixtures_test.go`, `internal/console/claim_invariant_probes_read_test.go`, `internal/console/testdata/claim-routes.txt`

**Interfaces:**
- Produces: `type OperatorPeopleFilter struct{ Search, Domain string; Since time.Time }`; `func (s *Store) OperatorPeople(ctx context.Context, f OperatorPeopleFilter, offset, limit int) ([]PersonRow, int, error)`; `func maskIPs(s string) string`; doors `GET /api/cli/operator/people` and `GET /api/cli/operator/activity`

```
people:   ?q= &domain= &since=<unix> &after=<cursor>
          {total, next, people:[{joined, last_seen, accounts, apps_created, untrusted:{address, first_account}}]}
activity: ?who= &account= &kind= &since=<unix> &after=<cursor>
          {next, entries:[{id, at, account, action, untrusted:{who, account_name, app, detail}}]}
```

- [ ] **Step 1: Failing people tests.** `domain=example.com` matches `a@example.com` in any case, but not `a@notexample.com`, `a@sub.example.com` or `example.com@other.test`; `%` and `_` match literally; the filters combine; `total` counts the matches; 100 to a page; `next` is `""` on the last page. A person who joins between two pages makes a row repeat, and no row is missed.
- [ ] **Step 2: Failing activity tests.** Each filter; `since` stops at the first older row and gives no `next`; an unknown `kind` is a 400 naming the kinds; an unknown account is a 404 with a JSON `error`; a bad `since` or `after` is a 400. `maskIPs` turns `203.0.113.7`, `203.0.113.0/24` and `2001:db8::1` into `[ip address]`, and leaves `v1.2.3`, `12:30:05` and `a::b` text alone.
- [ ] **Step 3: Implement.** People use one statement cut by `users_by_created`, plus its count. Activity uses `ActivityFeed` as it is, reading one row past the page. Add the claim fixtures and probes for the four routes.
- [ ] **Step 4: Run** `go test ./internal/console -run 'Operator|Claim|Route|Parity|MaskIPs'`. Expected: PASS except parity, which Task 4 closes. **Commit.**

### Task 4: `carlos operator`

**Files:**
- Create: `operator.go`, `operator_test.go`
- Modify: `commands.go`, `services.go`, `parity/parity.tsv` (then `make parity-doc`), `docs/site/cli.md`, `AGENTS.md`

**Interfaces:**
- Consumes: the four doors' JSON; `resolveMode`, `getJSONLimit`, `incidentsJSON`, `cleanConsoleText`, `newTable`, `printUsing`, `consoleOption`
- Produces: `operatorCommand() *clireg.Node`; `func parseSince(raw string, now time.Time) (time.Time, error)`

- [ ] **Step 1: Copy review with Paul.** The deck holds every help line, column heading, empty state, error, the docs section and the `services create` line for `moderator`. Nothing below is written with unreviewed words.
- [ ] **Step 2: Failing tests.** `parseSince` takes `7d`, `24h` and `90m`, and refuses `0d`, `-1h`, `7` and `soon`. Each command calls its door with exactly the parameters typed. A list with more pages prints the command for the next one, with the same filters, shell-quoted. `--json` prints the console's answer escaped, and it still parses to the same value. A customer name holding `\x1b[2J` and U+202E reaches the terminal as neither. The bare 404 says what is needed; a JSON 404 prints the console's words.
- [ ] **Step 3: Implement** the four leaves with `rawErr`, audience operator.
- [ ] **Step 4: Parity, docs and rules.** Move people, person and activity out of `op-pages` into rows with their CLI reads; note the account read on `op-accounts`; `make parity-doc`. Add the reviewed docs. AGENTS.md gets the `moderator` limits from spec section 7, marking the acting ones as slice 2.
- [ ] **Step 5: Run** the root package's targeted tests, `make code-health`, `gofmt -l`, `go vet`, darwin and windows builds, and `make census-card`. **Commit.**

### Task 5: Review and hand off

- [ ] Astra review of the whole branch from `REVIEW-BRIEF-TEMPLATE.md`; fix; stop at the first round with no P1.
- [ ] CI green on amadan, then `amadan branch merge -squash -expect <tip>`.
- [ ] Dev check: mint a `moderator` on dev, run all four commands with it, confirm `carlos status --instances` and `carlos services ls` refuse it, then revoke it.
- [ ] Ask Paul before any flagship release. Then the first triage.
