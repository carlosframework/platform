# Billing dashboard 3: CARLOS-only platform cost Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every stored AWS bill says what it covers, and the console exposes one figure, the month's CARLOS-only platform cost. A console that cannot vouch for that figure hides it instead of showing a mixed AWS account's total.

**Architecture:** `economics.Bill` gains an additive `basis`. The hourly `billPass` stamps `account` when the console declares its AWS account CARLOS-only (Carloku), otherwise it leaves the basis unstated (no `basis` key), as every existing bill is. A hand-entered bill can also say `whole` explicitly. One method, `carlosPlatformCostUSD`, reads the stored bill and answers only for a CARLOS-only basis; Plan 2 converts it to euros. The Economics page and the manual-entry doors show and set the basis. Filtering by the `carlos:deployment` tag is deferred (see "Later").

**Tech Stack:** Go, the existing Cost Explorer seam (`internal/console/cepull.go`), `html/template`. No new dependency, no infrastructure change.

**Spec:** `docs/superpowers/specs/2026-11-09-billing-dashboard-design.md` §4.5, plus the parts of §2 (anti-goal "A total AWS cost that includes things that aren't CARLOS") and §7 ("The platform cost matches the CARLOS-only AWS figure, and the page says which basis it used") that name it. Paul, 2026-11-09: "Make sure the AWS bill stuff only takes CARLOS related resources into account and not the full AWS bill on the account. I think in the Carloku case, everything on the bill is CARLOS related, so that should be fine." Plans 1 and 2 of this spec are written beside this one; Plan 2 calls this plan's seam.

**Review history:** Astra plan round 1 (2026-11-09) found three items against this plan. #8 (record-write census) is fixed in Task 1. #9 and #10 were against the tag-mode slice, which the coordinator deferred; both are carried into "Later". The coordinator ruled to keep excluding the AWS `Tax` line. Astra plan round 2 finding 6 (an explicit whole-account bill was stored as `""` and then promoted) is fixed by storing `whole` as written; only an absent basis is promoted.

## Global Constraints

- Baseline: branch `design-billing-dashboard`, `dd344d1fa37b43a4ce5a260cd402a68bb954a5ba`. Unqualified `file:line` citations refer to it. New names below are this plan's decisions.
- Wire shapes are additive (`AGENTS.md:431`). Bills written before this plan carry no `basis` and must still parse, and a bill with an unstated basis written after it must marshal byte-identically to one written before it (`omitempty`).
- Provider-neutral core (memory `provider-neutral-core`): `internal/economics` gains a plain string, no AWS import. Cost Explorer stays behind the existing `ceCosts` seam. A deployment without AWS records bills by hand and declares their basis.
- Pages never call Cost Explorer (spec §2 anti-goal "A slow page"). Only `billPass` does.
- No new bucket object and no new poll (memory `s3-requests-cost-money`). Steady-state request budget with nothing changing: S3 unchanged (`billPass` already reads two bill objects per hourly tick), Cost Explorer unchanged except one re-pull per stored month when the basis changes. `carlosPlatformCostUSD` makes one GET per call; Plan 2 owns its caching.
- With no basis setting, a console hides CARLOS-only costs (spec §4.5). Today only Carloku sets it.
- Copy: every human-facing string is in the copy table and goes through the `copy-review` skill before it is written into a file. No em dashes in copy. Diagnostics are listed but outside copy review (memory `copy-review-scope-human-text`).
- Root-read census (`AGENTS.md:299`): `internal/economics/bill.go` (`internal/provision/testdata/census-base-scope.txt:262`, reached through `internal/hostops/storage_classifier.go`) and the root package's `economics.go` are in scope. Tasks 1 and 4 change them.
- Record-write census (`internal/provision/plan9_b8_census_test.go:360`, tip `gvisorDemosWriteCensusInventory` at `:369`): fingerprints every unit with a write site, including `internal/console/server.go:NewServer` and `internal/console/economicspass.go:Server.upsertBill` (`plan9_b8_census_test.go:726`). See Task 1 Step 6.
- Stopping rules (`AGENTS.md:34`) and gate (`AGENTS.md:245`): targeted `go test -run` while iterating, default `GOCACHE`; `make test` and `go build ./...` once before handoff; CI runs `20-cross@5`.

## Review Focus

1. **The setting changes after bills exist.** A month already pulled, or already settled after day 3, would keep its old basis forever. Expected: one re-pull under the new basis, then the ordinary once-a-day and settle rules. Task 1 `TestBillPassRepullsOnBasisChange`.
2. **A hand-entered bill marked whole-account.** An operator records a mixed-account bill as `whole`, and the account is later, or already, declared CARLOS-only. Expected: it stays excluded (`ok=false`); only an absent basis is promoted. Task 4 `TestManualWholeBillStaysExcluded`. An old CLI that sends no basis on an undeclared account is not counted either (`TestEconomicsBillBasisDoors`).
3. **AWS tax on the bill.** Revenue on the Billing pages is before tax (spec §4.3). Expected: the platform cost leaves out the `Tax` service line. Task 2 `TestCarlosPlatformCostBasis`.
4. **An unknown or hand-edited `basis` value in the bucket**, including a value a later version writes (`tagged`) read by this one. Expected: read as `whole` (fail closed), never as CARLOS-only. Task 2 `TestCarlosPlatformCostBasis`.
5. **The host-side bill classifier meets the new key.** Expected: the current binary admits bills with and without `basis`. Task 1 `TestReviewedStorageBodiesBindIdentityAndScope` rows.

---

## Decisions

- **Setting** (my call; spec §6 leaves the name to the builder). `CONSOLE_COST_ACCOUNT_CARLOS_ONLY=true` declares the whole AWS account CARLOS-only. A non-boolean value stops the console at boot (the `domainProof` shape, `cmd/console/main.go:1489`). Unset: bills are still pulled whole-account for the Economics page, and the CARLOS-only figure is hidden. No tag setting in this plan.
- **Stored basis values** (`internal/economics`): absent (`""`, `BasisUnstated`) means nobody said: every existing bill, and every pull on a console without the setting. `"account"` (`BasisAccount`) means the whole account, declared CARLOS-only. `"whole"` (`BasisWhole`) means the whole account, stated to hold more than CARLOS; only manual entry writes it.
- **Reading a bill** (`effectiveBillBasis`): a stored `account` stands, whatever the setting is now, because it was true when written. A stored `whole` stands too, and the setting never promotes it. Only an absent basis reads as `account` while the setting is on, since an unstated whole-account figure from a CARLOS-only account is CARLOS-only. That is how Carloku's settled October bill counts without a re-pull. Any other value (`tagged` from a later version, a hand edit) reads as `whole`, fail closed.
- **Tax.** `carlosPlatformCostUSD` subtracts the `Tax` service line (Cost Explorer's `SERVICE` value for tax). Ruled: keep.
- **Per-service "Counts as CARLOS" checkboxes** (`Scenario.BillServices`, `templates/economics.html:209-221`) stay a modelling knob on the Economics page and do not feed `carlosPlatformCostUSD`. A service-level pick cannot separate CARLOS from other EC2 in the same account.
- **Manual entry.** The form, the API and the CLI take an optional basis, `account` or `whole`, stored as written. When it is absent the console stores `account` if the account is declared CARLOS-only, otherwise leaves it unstated.

## Copy table (through `copy-review` before Task 2; ids C1-C7 are final, Plan 2 refers to them)

| # | Where | Draft |
|---|---|---|
| C1 | basis label, account | `AWS, whole account: CARLOS only` |
| C2 | basis label, unstated or whole | `AWS, whole account: not only CARLOS` |
| C3 | hint, unstated | `This bill covers the whole AWS account, which may hold more than CARLOS. If the account runs only CARLOS, set CONSOLE_COST_ACCOUNT_CARLOS_ONLY=true on the console.` |
| C4 | hint, no bill | `No AWS bill on file for %s yet.` |
| C5 | manual form | label `What this bill covers`; options `The whole account, which runs only CARLOS` / `The whole account, CARLOS and other things` |
| C6 | CLI `--basis` help | `what the total covers: account (the whole account, which runs only CARLOS) or whole (the whole account, CARLOS and other things)`; output line `basis: %s` |
| C7 | hint, explicit whole | `This bill was entered as covering the whole AWS account, CARLOS and other things, so it does not count as CARLOS cost.` |
| x | not reviewed (diagnostics) | boot: `console: CONSOLE_COST_ACCOUNT_CARLOS_ONLY %q is not a boolean (use true or false)`; API 400: `basis must be account or whole` |

---

### Task 1: Basis on the bill, the CARLOS-only account setting, and the pull

**Risk/review:** production storage wire shape (bill objects in the deployment bucket) and both censuses. Independent task review required (`AGENTS.md:65` rule 3), plus the census reviewer.

**Files:**
- Modify: `internal/economics/bill.go:5-24` (consts, one field, and a type comment that no longer says attribution is only a dashboard knob), `internal/economics/bill_test.go`
- Create: `internal/console/costscope.go`, `cmd/console/costscope.go`, `cmd/console/costscope_test.go`
- Modify: `internal/console/server.go:761` (Config field only, no `NewServer` change), `:1336` (seam type); `cmd/console/main.go:507` (wire the setting); `internal/console/cepull.go:42,53` (seam takes `ceQuery`); `internal/console/economicspass.go:1072-1127` (`pullBillMonth`, `shouldSkipCEPull`); `internal/console/economicsbill_test.go` and `claim_invariant_probes_worker_test.go:157` (mechanical: closures take `ceQuery`); `internal/hostops/storage_classifier_test.go:36` (table rows only, no `hostops` source change)

**Interfaces:**
- Produces, `internal/economics`: `const BasisUnstated = ""`, `const BasisAccount = "account"`, `const BasisWhole = "whole"`, and `Bill.Basis string` with JSON tag `basis,omitempty`. `Schema` stays 1.
- Produces, `internal/console`: `type CostScope struct { AccountCarlosOnly bool }`; `Config.CostScope CostScope`; `type ceQuery struct { Start, End time.Time }`; seam `ceCosts func(ctx context.Context, q ceQuery) (map[string]float64, error)`; `func (s *Server) resolveCECosts(ctx context.Context, q ceQuery) (map[string]float64, error)`; `func (s *Server) realCECosts(ctx context.Context, q ceQuery) (map[string]float64, error)`; `func (s *Server) billBasisFor(start, end time.Time) (q ceQuery, basis string)`; `func shouldSkipCEPull(existing *economics.Bill, closedMonth bool, now time.Time, basis string) bool`.
- Produces, `cmd/console`: `func costScopeFromEnv(getenv func(string) string) (console.CostScope, error)`; `main` calls it and `log.Fatal`s on error.

- [ ] **Step 1: Write the failing tests**
  - `TestBillBasisWireShape` (`internal/economics`): `{"schema":1,"month":"2026-10","total_usd":5,"services":{},"source":"costexplorer"}` unmarshals with `Basis == ""`. Marshalling a bill with `Basis: BasisUnstated` produces no `"basis"` key. `account` and `whole` bills round-trip.
  - `TestCostScopeFromEnv` (`cmd/console`): unset gives the zero scope, `"true"` gives `AccountCarlosOnly`, and `"maybe"` errors with the variable's name in the message.
  - `TestBillPassStampsBasis` (`internal/console`, fixture `newConsoleFixture`, `now := 2026-08-11T03:00Z`): with `fx.srv.cfg.CostScope = CostScope{AccountCarlosOnly: true}`, both the `2026-08` and `2026-07` bills have `Basis == "account"`. With the zero scope both have `Basis == ""` and their raw JSON contains no `"basis"`.
  - `TestBillPassRepullsOnBasisChange`: a zero-scope `billPass` makes 2 `ceCosts` calls. Set the account scope and run again the same UTC day: 2 more calls, and both bills are now `account`. A third run makes 0 more calls. Separately, a `2026-07` bill stored with `PulledAt 2026-08-05` (settled) and `Basis ""` is re-pulled exactly once after the switch.
  - In `TestReviewedStorageBodiesBindIdentityAndScope`, add the row `{"economics/bills/2026-10.json", "{\"schema\":1,\"month\":\"2026-10\",\"source\":\"costexplorer\",\"basis\":\"account\"}", true}` and the same body without `basis`, also `true`.
- [ ] **Step 2: Run to verify they fail**
  Run: `go test ./internal/economics ./cmd/console ./internal/console ./internal/hostops -run 'TestBillBasisWireShape|TestCostScopeFromEnv|TestBillPass(StampsBasis|RepullsOnBasisChange)|TestReviewedStorageBodiesBindIdentityAndScope' -count=1`
  Expected: FAIL on undefined `Basis`, `CostScope` and `costScopeFromEnv`. The `basis` hostops row fails on an unknown field until `bill.go` changes.
- [ ] **Step 3: Implement**
  `billBasisFor` returns `(ceQuery{start, end}, BasisAccount)` when `AccountCarlosOnly`, otherwise `(ceQuery{start, end}, BasisUnstated)`. `pullBillMonth` computes the basis before the skip check and stamps it on the bill it writes. `shouldSkipCEPull` returns false when `existing.Basis != basis`, ahead of its settle and same-day rules. Manual-wins in `upsertBill` is unchanged, and `upsertBill` itself is not edited. `costScopeFromEnv` reads `CONSOLE_COST_ACCOUNT_CARLOS_ONLY` with `strconv.ParseBool` after `TrimSpace`. `NewServer` is not edited: `s.cfg` already carries the whole `Config`, and a single bool has nothing to validate.
- [ ] **Step 4: Run to verify they pass**, plus the existing bill tests: `go test ./internal/console -run 'TestBillPass|TestEconomics' -count=1`; expect PASS.
- [ ] **Step 5: Root-read census.** Run `make census-card`. CLAIMS line: `internal/economics/bill.go:Bill<TAB>one additive string field and two consts; no read added`. Then run `make census-propose NAME=<branch> CLAIMS=<file>`. If Plans 1-2 share this branch, add the line to that branch's single CLAIMS file instead.
- [ ] **Step 6: Record-write census (Astra #8).** Run `go test ./internal/provision -run TestPlan9B8RecordWriteCensus -count=1`. This plan is designed to leave every fingerprinted unit unchanged, so expect PASS. If it reports a `changed site`, for example because the implementation did touch `NewServer` or `Server.upsertBill`, or because Plans 1-2 on this branch did, update the inventory the way the existing overlays do (pattern: `internal/provision/analytics_live_census_test.go`):
  1. Create `internal/provision/billing_dashboard_3_census_test.go` with `billingDashboard3WriteCensusInventory() []censusEntry`. Layer it on the newest tip: `gvisorDemosWriteCensusInventory` at this baseline, or a branch-mate's overlay if Plans 1-2 added one. Re-pin each reported unit with its class and kinds unchanged and its new sha256 digest, which is the hash `censusParse` takes over the declaration (`plan9_b8_census_test.go:189`).
  2. Write a header comment that names each unit and says whether a record write was added, moved or reclassified.
  3. Point `plan9_b8_census_test.go:369` at the new function.
  4. Have the same independent reviewer as Step 5 approve it, and record the verdict on #280.
  If Plans 1-2 add the branch's overlay, re-pin inside theirs rather than chaining a second one.
- [ ] **Step 7: Commit** `economics: record what each AWS bill covers`

### Task 2: The platform-cost seam Plan 2 calls

**Risk/review:** billing figures. Independent task review.

**Files:**
- Create: `internal/console/platformcost.go`, `internal/console/platformcost_test.go`

**Interfaces:**
- Consumes: Task 1's `economics.Basis*` and `Config.CostScope`; the existing `func (s *Server) getBill(ctx context.Context, month string) (*economics.Bill, error)` (`economicspass.go:1129`).
- Produces (Plan 2 calls these; the names are final):
  - `func (s *Server) carlosPlatformCostUSD(ctx context.Context, month string) (usd float64, basis string, ok bool)`. `month` is `"2006-01"`. `ok` is true only when the effective basis is `economics.BasisAccount`, and then `usd` is `TotalUSD - Services["Tax"]`. When `!ok`, `basis` is the effective basis, `economics.BasisUnstated` or `economics.BasisWhole`, or `costBasisMissing` when there is no readable bill (a read error is logged). Plan 2 owns caching and conversion: `platformCostEUR(month)` multiplies `usd` by its daily USD→EUR rate, passes `basis` through, and hides the figure when `!ok`.
  - `const costBasisMissing = "missing"` (never stored).
  - `func effectiveBillBasis(b economics.Bill, scope CostScope) string`.
  - `func costBasisLabel(basis, deployment string) string` returns C1 for `account` and C2 otherwise. `deployment` is ignored here; it is kept because Plan 2 already calls this signature, and the tag follow-up will use it.
  - `func costBasisHint(scope CostScope, basis, month string) string` (the signature Plan 2 calls) returns C3 for `BasisUnstated`, C7 for `BasisWhole`, C4 for `costBasisMissing`, and `""` for `account`. The Billing pages render it in place of hidden costs (spec §4.5, "hidden behind a one-line explanation").
  - `const billTaxService = "Tax"`.

- [ ] **Step 0 (once, before this task): copy review.** Run the `copy-review` skill over rows C1-C7 and wait for Paul's edits. Apply them verbatim. Tasks 2-4 use the approved strings.
- [ ] **Step 1: Write the failing tests.** `TestCarlosPlatformCostBasis` is a table of stored bill × scope → `(usd, basis, ok)`:
  - no object → `(0, "missing", false)`; an unparseable object → `(0, "missing", false)`
  - `""` bill, zero scope → `(0, "", false)`
  - `"whole"` bill, account scope → `(0, "whole", false)` (an explicit whole-account bill is never promoted)
  - `""` bill, account scope, `Total 100`, `Services {"AmazonEC2":90,"Tax":10}` → `(90, "account", true)`
  - `"account"` bill, zero scope → `ok` true, basis `account` (the stored basis stands)
  - `"tagged"` bill and `"bogus"` bill, account scope → `(0, "whole", false)` (an unknown value reads as `whole`, which the setting does not promote)
  - manual `""` bill, account scope → `ok` true, basis `account`

  `TestCostBasisLabelAndHint` asserts C1 to C4 and C7 exactly as approved.
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestCarlosPlatformCostBasis|TestCostBasisLabelAndHint' -count=1`; expect FAIL (undefined).
- [ ] **Step 3: Implement** the Interfaces above. In `effectiveBillBasis`, only `""` is promoted to `account` by the setting; `account` and `whole` pass through; any other value returns `whole`.
- [ ] **Step 4: Run Step 2 again**; expect PASS.
- [ ] **Step 5: Commit** `console: one CARLOS-only platform cost figure for Billing`

### Task 3: The Economics page shows the basis

**Risk/review:** UI only; covered by the whole-branch review.

**Files:**
- Modify: `internal/console/economicsview.go:45-100` (two fields), `:654` and `:677` (fill them), `internal/console/templates/economics.html:185-243`, `internal/console/economicspage_test.go`

**Interfaces:**
- Consumes: Task 2's `effectiveBillBasis`, `costBasisLabel` and `costBasisHint`.
- Produces: `EconomicsView.BillBasisLabels map[string]string` (month → label) and `EconomicsView.BillBasisHints map[string]string` (month → hint, absent when there is none). Both are shared and read-only, like `Bills` (see `copyEconomicsView`, `:352`).

- [ ] **Step 1: Write the failing test** `TestEconomicsPageShowsBillBasis`: seed a `2026-08` bill. With the account scope, `/fleet/economics?period=mtd` (an operator session, as in `economicspage_test.go:111`) contains C1 next to the bill table heading. With the zero scope it contains C2 and C3.
- [ ] **Step 2: Run** `go test ./internal/console -run TestEconomicsPageShowsBillBasis -count=1`; expect FAIL.
- [ ] **Step 3: Implement.** Fill both maps where `Bills` is assigned. In the template, add the label to the bill table's heading row (`:213`, after the source) and the hint as a `co-note` paragraph under the table. No new CSS classes (`docs/console-styleguide.md`).
- [ ] **Step 4: Run Step 2 again and** `go test ./internal/console -run 'TestEconomics|TestConsoleStyleguideClassesExist' -count=1`; expect PASS.
- [ ] **Step 5: Commit** `economics page: say what the AWS bill covers`

### Task 4: Manual bills carry a basis (form, API, CLI)

**Risk/review:** billing input doors and the root-read census (root package). The census reviewer covers `economics.go`; otherwise the whole-branch review.

**Files:**
- Modify: `internal/console/economicspass.go:1394` (`handleEconomicsBillSave`), `:1548` (`handleAPIEconomicsBill`), `templates/economics.html:227-242` (C5 select); `economics.go:31` (usage), `:232` (`economicsBillResult.Basis`), `:250` (`economicsBill` gains `basis string`), `:275` (`--basis` flag and the output line); `economics_test.go:80`; `docs/site/cli.md:2689-2701`
- Test: `internal/console/economicsbill_test.go`

**Interfaces:**
- Consumes: Task 1's basis consts and `Config.CostScope`.
- Produces: `func (s *Server) manualBillBasis(raw string) (string, error)` in `economicspass.go`. `""` gives the default (`account` if declared, else `BasisUnstated`), `account` gives `BasisAccount`, `whole` gives `BasisWhole`, and anything else is an error. The API request gains `Basis string` with JSON tag `basis,omitempty`. CLI: `func validBillBasis(s string) error` accepts `""`, `account` and `whole`; `func (s *apiSession) economicsBill(ctx context.Context, month string, total float64, services map[string]float64, basis string) (economicsBillResult, error)`.

- [ ] **Step 1: Write the failing tests.**
  - `TestEconomicsBillBasisDoors` (form and API, table): basis `account` stores `account`. No basis with the account scope stores `account`. No basis with the zero scope stores no `basis` key. `whole` with the account scope stores `whole`. `tagged` and `bogus` give the form a 400 and the API a 400 `basis must be account or whole`, and nothing is written.
  - Extend `TestAPISessionEconomicsBillWireShape`: with basis `"account"` the body carries `"basis":"account"`; with `""` the key is absent, so an older console sees the same body as before.
  - `TestManualWholeBillStaysExcluded` (Astra round 2 #6): with the account scope, POST `/api/economics/bill` for `2026-10` with basis `whole`, then `carlosPlatformCostUSD(ctx, "2026-10")` returns `ok=false` and basis `whole`. The same through the form door.
  - `TestValidBillBasis`.
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestEconomicsBillBasisDoors|TestManualWholeBillStaysExcluded' -count=1` and `go test . -run 'TestAPISessionEconomicsBill|TestValidBillBasis' -count=1`; expect FAIL.
- [ ] **Step 3: Implement.** The form's select defaults to the option that matches the scope (C5). The CLI prints `basis: <label>` using the stored basis (C6). Add `--basis` to the `cli.md` example paragraph. `internal/docsite` checks headings only, and none change.
- [ ] **Step 4: Run Step 2 again**, plus `go test ./internal/docsite ./internal/provision -run 'TestDocsite|TestPlan9B8RecordWriteCensus' -count=1`; expect PASS. The handlers call `upsertBill` and hold no write site of their own; if the record-write census reports one, follow Task 1 Step 6.
- [ ] **Step 5: Root-read census.** Add CLAIMS lines `economics.go:economicsBill<TAB>request gains optional basis; no read added`, and the same for `runEconomicsBill` and `economicsBillResult`. Rerun `make census-propose` with the same NAME.
- [ ] **Step 6: Commit** `economics bill: say what a hand-entered bill covers`

### Before landing (`AGENTS.md:245`)

- [ ] Run `go build ./...` and `make test` (it includes `gofmt -l .`) over the whole tree once; expect both clean. Then the whole-branch review and both census verdicts on #280.

---

## Census and cross-compile

- Root-read scope: `internal/economics/bill.go` (Task 1) and root `economics.go` (Task 4). Neither adds a root read. The host-side bill classifier (`internal/hostops/storage_classifier.go:145`) decodes strictly into `economics.Bill`, so the new binary admits the new key with no `hostops` source change. A box running an older binary would refuse a bill carrying `basis`. That matters only where console writes pass through that classifier (claim mode, shelved). Roll boxes before the console, as usual (memory `roll-order-dev-first`). Brief a reviewer from the other family (Astra for a Claude author) with the card and record the verdict on #280.
- Record-write census: no fingerprinted unit changes by design (Task 1 Step 6 checks, and says what to do if one does).
- Cross-compile: no OS-specific code. `20-cross@5` covers darwin, windows and linux-arm64.

## Switch-on

- **Carloku (Paul named it, 2026-11-09).** After a release containing this plan rolls (dev first), set `CONSOLE_COST_ACCOUNT_CARLOS_ONLY=true` in the flagship console's environment, where `CONSOLE_DOMAIN_PROOF` lives, and restart the console. This is a production configuration change, so ask Paul for the go at the roll. To check: `/fleet/economics` shows C1 for October and November, and October's figure equals the AWS Billing console's October total less tax (read-only; name a profile, per memory `aws-from-the-sandbox`). This is spec §7's "matches the CARLOS-only AWS figure".
- **Every other console** (dev, Tito, self-hosters): no setting, so CARLOS-only costs stay hidden with hint C3.

## Later: tag-basis costs for mixed accounts (deferred by the coordinator, 2026-11-09)

The spec's default (§4.5) is a Cost Explorer pull filtered to `carlos:deployment=<value>`, for an AWS account that also holds non-CARLOS resources. It is deferred: no live console needs it today. The follow-up plan should start from these points:

- **Tagging today (survey, 2026-11-09).** Only region HA group boxes carry `carlos:deployment` (`infra/modules/region-host/group.tf:19-23`). Managed-fleet boxes and buckets will once 2b-2 wires `internal/awsmanaged` in (`compute.go:197`, `storage.go:182`). Single hosts, their volumes and EIPs, scanner and PDF hosts, deployment and data buckets, alarms, SNS, SQS and the NLB carry `Name` at most. Tenant object-store buckets (`internal/objstore/aws.go:294`) and steering health checks are created untagged. Neither private infrastructure root sets `default_tags`. A tag-filtered bill today would count almost nothing.
- **Tag activation does not prove coverage (Astra #10).** An active cost allocation tag only says Cost Explorer can filter on it, not that every CARLOS resource carries it. Before tagged costs are shown as the platform cost, the follow-up must establish verified coverage. For example, it could require the untagged list below to be empty of CARLOS resources, or tag everything the console creates at creation time and check the inventory, and it must state what happens to a month without that proof. Keep the month-level rule as well: a month counts only if the tag was `Active` (`ListCostAllocationTags`, `LastUpdatedDate`) from its first day. Activation happens in the paying (management) account, applies from activation onward, and needs `ce:ListCostAllocationTags` on the console's role (`infra/modules/region-host/main.tf:410`, which puts `infra/` into the root-read census).
- **Inventory vocabulary (Astra #9).** `infraview.Resource.Kind` values are `machine`, `disk`, `ip`, `bucket`, `dns_zone`, `alarm`, `other` and so on (`internal/infraview/infraview.go`). The AWS strings `ec2:instance`, `ec2:volume` and `ec2:eip` are `NativeType`. Select by `Kind`, and test against real inventory shapes produced by `internal/awsinv`. Note that the inventory reads tags for EC2 resources and the tagging catch-all, but not for buckets, hosted zones or alarms (`internal/awsinv/rest.go`, `ec2.go`).
- **Tagging what the console creates** (tenant buckets, steering health checks) needs `s3:TagResource` and `route53:ChangeTagsForResource` on the console role and census review. The 2b-1 managed-fleet storage already creates buckets with tags (`CreateBucketConfiguration.Tags`).
- **Shape that fits this plan.** The new stored basis value `tagged` (plus the tag value) is additive. This plan already reads unknown values as `whole`, so an older console never shows tagged figures as CARLOS-only. The setting should be added only when it is honoured end to end, and could default from `CARLOS_MANAGED_FLEET_DEPLOYMENT` once 2b-2 merges.
- AWS credits sit inside `UnblendedCost` and lower the figure. If Paul wants gross cost, filter `RECORD_TYPE`.
