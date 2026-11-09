# Billing dashboard 2: the pages Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A **Billing** section in the operator pages of a billing-on
console: a rail item under Dashboard, an overview at `/fleet/billing`, the
full account list at `/fleet/billing/accounts`, the full payment list at
`/fleet/billing/payments`, and a Paying accounts tile on the Dashboard,
all in euros, and none of it on a console without billing.

**Architecture:** Read-only pages over Plan 1's records
(`billingRevenueNow`, `BillingFacts`, `Payments`, `LatestEURRates`,
`ARRSnapshots`), Economics' modelled per-account cost (`LoadEconomics(ctx,
"last")`) and the platform cost through one function, `platformCostEUR`,
over Plan 3's `carlosPlatformCostUSD`. Pure builders turn those inputs into view models;
thin handlers behind `operatorOnly` gather the inputs and render
`opshell.html` pages built from the operator parts (`rst-*`, `co-*`).
Nothing calls Stripe, Cost Explorer or the ECB while rendering.

**Tech Stack:** Go, `html/template`, `static/ops.css`, console SQLite, the
deployment bucket (Economics bills).

**Spec:** `docs/superpowers/specs/2026-11-09-billing-dashboard-design.md`
(approved 2026-11-09): §4.1, §4.5 (display side), §4.6, §5. Final mockup:
the brainstorm's `billing-v4` (banner removed; whole rows clickable).
**Depends on** Plan 1 (`2026-11-09-billing-dashboard-1-data.md`) and Plan 3
slice A (`2026-11-09-billing-dashboard-3-carlos-only-cost.md`: the
account-only setting, the basis on bills and the `carlosPlatformCostUSD`
seam) merged (AGENTS.md stopping rule 4). Nothing here uses Plan 3's slice
B (tag mode, the untagged inventory, copy C5), which is deferred.

## Global Constraints

- **Invisible with billing off** (spec §2 goal 7): no rail item, no tile,
  and every billing route answers exactly what an unknown route answers
  (`http.NotFound`), to operators too. The routes are registered without a
  method prefix (as `/fleet/architecture` is), so a POST cannot draw a 405
  that shows the route exists; each handler checks `r.Method == GET`
  itself. They are registered on every console, so the claim census sees
  them; the 404 comes from the handler.
- **Operators only** (`operatorOnly`), checked before the billing check.
- **Euros everywhere**, converted with Plan 1's `eurRates.eurCents`; the
  native-currency breakdown stays beside every converted total; every
  converted figure carries the rate date.
- **Estimates are labelled** wherever they appear: per-account costs
  (Economics' model) and anything built from them.
- **Platform cost is shown only when `platformCostEUR` says `OK`** (spec
  §4.5), always with its `Label`. Otherwise every figure that needs it
  shows the approved "not available yet" text with Plan 3's `Hint` as the
  reason.
- **Revenue is before tax** everywhere, in both directions: every row
  counts `Settled − SettledTax`, refunds and reversals included, so a fully
  refunded charge nets 0 before fees. Tax collected (net of refunded tax)
  is its own column of the money table and never counted as revenue or
  profit.
- **One money gate, per-figure inputs, refused up front.** Every money
  figure on every page (tiles, ARR chart points, the money table, both
  profit views, recent payments' amounts, per-account earns, costs and
  margins, the reasons table, the payments list, the Dashboard tile) is
  built through `opMoney` (Task 3), declaring exactly the inputs it uses
  (Plan 1's `moneyInput`s); `moneyReady` refuses it iff a declared input is
  incomplete, and it then reads "not available yet" with the reason,
  never a partial number. Every builder takes the gate inputs
  (`moneyInputs`) as an explicit argument. Historical figures (ARR
  points, past-month earnings) use the stored day's completeness, not
  today's gate; a missing or incomplete day is unknown. `eurText` and
  `minorText` are called only inside `opMoney`'s format functions
  (`TestMoneyFormattersOnlyInsideOpMoney`). One table-driven invariant
  test per page (Plan 1's `checkGateInvariant`) proves the declarations.
- **Lists show at most 5 rows** with a link to the full list; **every row is
  clickable across its whole width** (`co-rowlink`, Task 4). Account rows
  open `/fleet/activity?account=<sqid>` (the operator pages' account view,
  as People and accounts links it); payment rows open the paying account;
  month rows open the payments list for that month; reason rows open the
  Accounts tab.
- **Test mode** (`!s.billing.cfg.LiveMode`): every billing page and the
  Dashboard tile say plainly that the figures are Stripe test-mode figures.
- **Copy:** every user-facing string comes from the Task 1 record, applied
  verbatim through `opbilling_copy.go`; no string is typed into a template
  or Go file before it is approved. No em dashes; brand via `.Brand`.
- **Design rules:** existing operator parts only (`op_page_header`,
  `rst-stats`, `rst-card`, `rst-lrow`, `rst-box-head`, `co-bars`,
  `op_seg_tabs`, `op_empty`); new CSS only in `static/ops.css`; no coloured
  left-border accents; no Bricolage Grotesque; check 390 px wide.
- **Record-write census:** Task 2 changes `NewServer`. Re-pin it (and any
  other unit `TestPlan9B8RecordWriteCensus` names) in
  `internal/provision/billing_dashboard_2_census_test.go`, function
  `billingDashboard2WriteCensusInventory()`, layered on the inventory the
  test calls at the time (Plan 1's `billingDashboard1WriteCensusInventory`
  once that merges), and point the test at it. The root-read census (#280)
  does not apply: everything here is console-only.
- **Tests:** while iterating, `go test ./internal/console -run '<Name>'
  -count=1`. Before landing, once (Task 7's last step): `go build ./...`
  and `make test`, as AGENTS.md requires. Go commands may need the Bash sandbox disabled; leave
  `GOCACHE` at its default.
- **Commits:** subject under 80 characters, prefixed (`console:`, `docs:`),
  body after a blank line.
- **Neutral examples:** `shop`, `you@example.com`, `shop.example.com`.

## Interfaces from Plan 1 (consumed as named)

`billingRevenueNow(now) (billingRevenue, []billingFact, error)`;
`billingRevenue{arrTotals; Groups; Accounts; MonthStart; TestMode;
Inputs}`; `arrTotals{ByCurrency; EUR; RateDay; Paying; Attention;
Unknown}`; the gate: `moneyInput` (`inFacts`, `inPayments`, `inRates`,
`inAmounts`, `inEconomics`, `inPlatform`), `moneyUse{Inputs; Currencies;
Month}`, `moneyInputs{Now; Rates; StaleFacts; Unknown; Reconciled;
EconomicsComplete; PlatformOK}`, `moneyReady(in, u) (ok bool, why
string)`, `ratesUse(currencies...)`, the `moneyWhy*` reasons,
`moneyFigure{Name; Use; Shown; Why}` and the test helper
`checkGateInvariant`; `arrSnapshot{Day; ARR; EUR; RateDay; Paying;
Complete; Why}`; `accountDay{Day; AccountID; Annual; Currency; AnnualEUR;
Paying; InARR}`; `Store.ARRSnapshots`, `Store.AccountDays`,
`Store.FirstSnapshotDay`; `billingFact` (fields as Plan 1 Task 7);
`payingNow`, `billingGroupOf`, `inARR`, `billingGroup` and
`billingGroupOrder`; `Store.Payments(paymentFilter)` with `Kind ""` (the
lists: no fee rows) and `Kind "all"` (the money sums: fee rows included),
and `paymentRow` (key `Movement`); `billing.Payment`, its kinds and
reasons; `Store.LatestEURRates()`, `eurRates.eurCents`;
`s.store.planExemptID`.

## The platform cost: one function over Plan 3's seam

Plan 3 (`2026-11-09-billing-dashboard-3-carlos-only-cost.md` at
93114fcf, Task 2, slice A only) provides `func (s *Server)
carlosPlatformCostUSD(ctx context.Context, month string) (usd float64,
basis string, ok bool)`: `ok` only for `economics.BasisAccount`; when not
`ok`, `basis` is `economics.BasisUnstated` (`""`), `economics.BasisWhole`
(`"whole"`, a manual bill entered as whole, never counted even with the
setting on) or `costBasisMissing` (no bill). `costBasisLabel(basis,
deployment string) string` returns C1 for `account`, C2 otherwise.
`costBasisHint(scope CostScope, basis, month string) string` returns C3
for unstated, C7 for whole, C4 for missing, `""` for `account`. Plan 2
reads platform cost through one function of its own, in Task 3:

```go
// platformCost is one month's platform cost as the Billing pages may show it.
type platformCost struct {
	Cents int64  // euro cents; meaningful only when OK
	Basis string // as carlosPlatformCostUSD returns it
	Label string // costBasisLabel(Basis, ""): shown beside a figure
	Hint  string // costBasisHint(s.cfg.CostScope, Basis, month), or the
	//              approved rates reason when the dollars would not convert
	OK bool // a CARLOS-only figure exists and its dollars converted
}

// platformCostEUR is the month's ("2006-01") platform cost: Plan 3's
// carlosPlatformCostUSD, converted with r (eurCents of round(usd × 100),
// "usd"). Every page reads platform cost through this function only.
func (s *Server) platformCostEUR(ctx context.Context, month string, r eurRates) platformCost
```

Plan 2 is built after Plan 3's slice A merges, as well as Plan 1. With no
basis set (no `CONSOLE_COST_ACCOUNT_CARLOS_ONLY`), `ok` is false and every
figure needing platform cost is refused with the hint. Nothing here uses
Plan 3's deferred tag basis. The basis lines and hints are Plan 3's
approved copy (C1-C4, C7); Plan 2's record does not repeat them.

## Review Focus

1. **Billing off.** An operator's GET and POST to all three routes answer
   the body and status of an unknown route; no rail item; no tile (Task 2
   `TestBillingRoutesHiddenWhenOff`, Task 7 `TestDashboardTileOnlyWithBilling`).
2. **Any one money input incomplete** (stale subscription reads, stale
   reconcile, stale or missing rates (usd for costs), an unknown yearly
   amount, a failed Economics read, no CARLOS-only platform cost): every
   figure that declares it, and only those, shows "not available yet"
   with the reason (Tasks 4-7 `Test*GateInvariant`).
3. **A reconcile failure across midnight, then recovery.** The failed day
   stays unknown (no chart point; its month's earnings unknown); today's
   figures come back once the reconcile succeeds (Task 4
   `TestOverviewAfterMidnightFailure`).
4. **Nothing yet.** No payments and no paying accounts, every input good:
   the page renders its empty states, percentages do not divide by zero,
   and the six month rows show €0.00 (Task 4 `TestOverviewEmpty`).
5. **Earnings for a month before the history.** October, when the first
   snapshot is 9 November, shows per-account earnings and margins as not
   available, never as today's MRR (Task 3 `TestAccountEarningsNotCovered`).
6. **Payments of a deleted or unknown account.** An unmatched row shows the
   approved Unmatched label and is not a link; a deleted account's row
   shows the approved deleted label and is not a link (Task 6
   `TestPaymentsUnmatchedAndDeleted`).

---

### Task 1: The copy record, reviewed before any string is written

**Files:**
- Create: `docs/superpowers/plans/2026-11-09-billing-dashboard-2-copy.md`
  (rows `BDP-1..n`; id | file | text | status; the format of
  `2026-10-25-operator-pages-copy.md`, files relative to `internal/console/`)

**Slots to draft** (from the mockup where it has words; the wording is the
reviewer's):
- Rail label `Billing`; the three pages' subheads; the Accounts and
  Payments page titles.
- Test-mode line; rate note (`at ECB rates of %s`); estimate label; the
  "not available yet" text and one reason per `moneyWhy*` code except
  platform (facts, payments, rates, amounts, economics; platform's reason
  is Plan 3's hint); the history reason (`no complete daily record for %s`)
  for earnings of a month that is not covered; the line that says
  past-month margins start once a whole month is recorded (Known
  limitations). The basis lines and the
  hidden-cost hints are Plan 3's C1-C4 and C7, not rows here.
- Overview tiles: ARR (with `+%s this month` and the per-currency note),
  MRR (`ARR ÷ 12`), Received this month (net, its note), Paying accounts
  (`%s of %s (%s)` and its change), Needs attention (its note).
- ARR over time: heading, axis words (first day, today), the
  screen-reader caption and column heads, the note counting days with no
  complete record, the empty line.
- Paying accounts list: heading, link, column heads, statuses (Paid,
  Cancels at renewal, Payment failing), the footnote, "paying since %s".
- Earned panel: heading per month (`%s so far, earned`), lines (Recurring
  (MRR), Once-off, Refunds, AWS bill (month to date), Profit), the note.
- Funnel: heading and its four steps.
- Money by month: heading, column heads (with Tax), "%s so far", the
  footnote.
- Recent payments: heading, link, column heads, the What words per reason
  (first year, renewal, plan change, domain, other, refund, reversed), the
  status words (Paid, Refund, Unmatched), the deleted-account label.
- Weekly bars: heading, axis words, the screen-reader caption.
- Not paying by reason: heading, link, column heads (`Cost to run, %s`),
  one label per group, `Shared and idle`.
- Free accounts closest to limits: heading, link, column heads, `%s of %s`,
  the note.
- Accounts page: tab labels, column heads, sort labels, pager text, empty
  state per tab.
- Payments page: filter labels (month, kind words), column heads, pager,
  empty state.
- Dashboard tile: label `Paying accounts`, note `%s a year`, the link word.

- [ ] **Step 1: Draft the record,** every row `pending`, no em dashes.
- [ ] **Step 2: Run the `copy-review` skill;** apply Paul's edits
  verbatim, mark rows `approved`, note the review id in the header.
- [ ] **Step 3: Commit** `docs: billing pages copy record, approved`.

Every later task takes its strings from this record through
`opbilling_copy.go` and adds the ids it writes to
`billingPagesCopyBuilt` (Task 2 creates both).

### Task 2: The rail item, the routes and the page shells

**Files:**
- Modify: `internal/console/opshell.go` (`opShell.Billing`,
  `opRailItem.BillingOnly`, `opRail`, `opRailFor`, `opPage`)
- Create: `internal/console/opbilling.go`, `internal/console/opbilling_copy.go`
- Create: `internal/console/templates/ops_billing.html`,
  `ops_billing_accounts.html`, `ops_billing_payments.html` (header and the
  test-mode line only)
- Modify: `internal/console/server.go` (`page` fields; three
  `registerRoute` calls beside `/fleet/economics` ~1978)
- Modify: `internal/console/claim_invariant_fixtures_test.go`,
  `internal/console/claim_invariant_probes_read_test.go`
- Modify: `approved_billing_dashboard_copy_test.go` (repo root, Plan 1):
  the second record's inventory `BDP-1..n` and built list
  `billingPagesCopyBuilt`, with its two tests
- Create: `internal/provision/billing_dashboard_2_census_test.go`; modify
  `internal/provision/plan9_b8_census_test.go`
- Modify: `internal/console/perfwalk_test.go` (`perfTargets` ~485: the
  three routes expect `http.StatusNotFound` on its billing-off fixture),
  `internal/console/opshell_test.go` (`assertOpShell` ~126 builds `want`
  from `opRailFor` with the page's shell flags instead of the raw
  `opRail`; `TestEveryOperatorPageRendersInTheShell` expects 404 for the
  three billing routes, which billing-off consoles do not have)
- Test: `internal/console/opbilling_test.go`, `internal/console/opshell_test.go`

**Interfaces:**
- Produces:
  - `opRailItem.BillingOnly bool`; `opShell.Billing bool`, set by `opPage`
    to `s.billing != nil`; `opRailFor` drops `BillingOnly` items when
    `!op.Billing`. `opRail` gains `{Key: "billing", Href: "/fleet/billing",
    Label: <BDP rail label>, BillingOnly: true}` directly after Dashboard.
  - `func (s *Server) billingPageGate(w http.ResponseWriter, r *http.Request) (addr, raw string, ok bool)`
    — `operatorOnly`; then a method other than GET, or `s.billing == nil`,
    is `http.NotFound`.
  - Handlers `handleOpBilling`, `handleOpBillingAccounts`,
    `handleOpBillingPayments`, registered as `"/fleet/billing"`,
    `"/fleet/billing/accounts"`, `"/fleet/billing/payments"`; templates
    `ops_billing`, `ops_billing_accounts`, `ops_billing_payments`.
  - `page` fields `OpBilling *opBillingView`, `OpBillingAccounts
    *opBillingAccountsView`, `OpBillingPayments *opBillingPaymentsView`;
    each view carries `TestMode bool`.
  - `opbilling_copy.go`: one `const` or `var` per approved row, named
    `billCopy<Thing>`, each with its `BDP-n` id in a comment.
  - Claim fixtures `"route /fleet/billing"`, `"route
    /fleet/billing/accounts"`, `"route /fleet/billing/payments"` as
    `claimRead("operator billing view; reads billing records; names no
    app")`, probes `claimPageRead` on `claimBillingWorld` wanting the
    page's `<h1>`.

- [ ] **Step 1: Write the failing tests**
  - `TestBillingRoutesHiddenWhenOff`: an operator, billing off: GET and
    POST on each route → status and body equal to GET `/fleet/no-such`.
  - `TestBillingRoutesOperatorOnly`: billing on, a member → the same 404;
    no session → the same 404.
  - `TestBillingRoutesRender`: billing on, operator → 200, the page `<h1>`;
    test mode shows the test-mode line, live mode does not.
  - `TestOpRailBillingGate` (in `opshell_test.go`): rail with `Billing` has
    the item second; without it, absent; `/fleet/index` likewise.
  - `TestEveryBillingPageRendersInTheShell` (in `opshell_test.go`): with
    `enableBilling` on the fixture, each billing route is 200 and passes
    `assertOpShell` with the Billing item in the rail and current.
  - The existing walks with billing off: `TestEveryOperatorPageRendersInTheShell`
    and the `perfwalk` screen walk pass with the 404 expectations.
  - `TestApprovedBillingPagesCopy` (inventory and built rows).
- [ ] **Step 2: Run** `go test ./internal/console . -run 'TestBillingRoutes|TestOpRail|TestEvery.*InTheShell|Perf.*Walk|TestApprovedBillingPagesCopy|TestClaimConsoleMutationInvariant' -count=1` → FAIL.
- [ ] **Step 3: Implement**, then the census:
  `go test ./internal/provision -run TestPlan9B8RecordWriteCensus -count=1`,
  re-pin what it names (expect `NewServer`), rerun.
- [ ] **Step 4: Run** the Step 2 command and the census → PASS.
- [ ] **Step 5: Commit** `console: Billing in the operator rail, behind billing`.

### Task 3: Money for the pages, and complete Economics reads

**Files:**
- Create: `internal/console/opbilling_money.go`
- Modify: `internal/console/economicspass.go` (`usageSweep` ~322,
  `sweepUsage` ~377: count read failures), `internal/console/economicsview.go`
  (`EconomicsView.ReadFailures`, set in `buildEconomicsView` from the sweep)
- Test: `internal/console/opbilling_money_test.go`,
  `internal/console/economicspass_test.go`

**Interfaces:**
- Consumes: Plan 1 `paymentRow`, `billingFact`, `eurRates`, `payingNow`,
  `billingGroupOf`, `arrTotals`, `arrSnapshot`, `accountDay`, the gate;
  Plan 3 `carlosPlatformCostUSD`, `costBasisLabel`, `costBasisHint`,
  `s.cfg.CostScope`; `EconomicsView`.
- Produces:
  - `usageSweep.ReadFailures int`: in `sweepUsage`, a metrics or edge day
    `Get` that fails with anything but `os.ErrNotExist`, and a day object
    that does not parse, each add 1 (today a failed metrics read is
    skipped as if absent, so a day with a good edge object still counts
    as covered). `EconomicsView.ReadFailures` carries it. Absent objects
    stay absent, as now.
  - `func econComplete(v *EconomicsView, err error) bool` — `err == nil`,
    `v != nil`, `v.Warning == ""`, `v.ScenarioWarning == ""`,
    `v.ReadFailures == 0` and `v.CoveredDays == v.PeriodDays`. Its result
    is `moneyInputs.EconomicsComplete`.
  - `platformCost` and `platformCostEUR` exactly as above. Plan 3's `ok`
    → `OK` and `Label`, `Cents` converted when a usd rate exists (0
    otherwise: the figure declares `inRates` for usd and the gate refuses
    it); not `ok` → not `OK`, `Hint` from `costBasisHint`.
    `moneyInputs.PlatformOK[month] = platformCostEUR(...).OK`.
  - **The figure helper**, the only way a page shows money:
    ```go
    // opMoneyFigure is one money figure as a page shows it.
    type opMoneyFigure struct {
    	moneyFigure        // Name, Use, Shown, Why (the code)
    	Text   string      // the formatted figure, or the not-available text
    	Reason string      // the reason's text when !Shown
    }
    // opMoney asks moneyReady(in, u) and calls format only when ready.
    // A refused figure's Reason is the approved text for its Why, or
    // platform[u.Month].Hint for moneyWhyPlatform. Every call is appended
    // to *figs.
    func opMoney(figs *[]opMoneyFigure, name string, in moneyInputs, u moneyUse, platform map[string]platformCost, format func() string) opMoneyFigure
    ```
  - `func eurText(cents int64) string` — `€24.00`, `−€188.00` (U+2212, as
    `dashDelta`), thousands with commas; `func minorText(minor int64,
    currency string) string` — `$28.00`, `£22.00`, `€24.00`, any other
    currency as `28.00 XYZ`. Neither is a template func.
  - `type moneyMonth struct { Month string /* "2006-01" */; Subscriptions,
    OnceOff, Refunds, Tax, Fees, Net int64 /* euro cents */; Currencies
    []string /* settled currencies seen */; Platform platformCost }`.
  - `func moneyByMonth(rows []paymentRow, months []string, r eurRates, platform map[string]platformCost) []moneyMonth`
    — sums only; whether a sum may be shown is the gate's. Per row, in
    euros from `Settled`/`SettledTax`/`Fee` and `SettledCurrency`:
    subscription and once-off rows add `Settled − SettledTax` to their
    column; refunds and reversals add `Settled − SettledTax` to `Refunds`
    (signed, so tax never leaks into revenue); `SettledTax` of every row to
    `Tax` (refund tax negative); `Fee` of every row plus `−Settled` of fee
    rows to `Fees`; `Net = Subscriptions + OnceOff + Refunds − Fees`.
  - `type earnedView struct { Month string; MRR, OnceOff, Refunds int64;
    Platform platformCost }` and `func earnedSoFar(arr arrTotals, m
    moneyMonth, now time.Time) earnedView` — `MRR = round(arr.EUR / 12 ×
    day-of-month / days-in-month)`; profit is `MRR + OnceOff + Refunds −
    Platform.Cents`.
  - `func accountEarnings(month string, days []accountDay, snaps []arrSnapshot) (by map[int64]int64, covered bool)`
    — pure; MRR = ARR ÷ 12 with calendar-month proration. `covered` is
    true only when every day of the month has a stored snapshot with
    `Complete`. No carry-forward: a missing day, or an incomplete one,
    makes the whole month not covered (`by` nil). When covered, each day
    an account's row is `InARR` adds `AnnualEUR / 12 / daysInMonth`
    (summed exactly, rounded once); a cancelling account (not `InARR`)
    adds nothing.
  - `type accountMoney struct { Fact billingFact; Group billingGroup;
    Recurring int64; OnceOff int64 /* that month's once-off less refunds,
    Settled − SettledTax */; OnceOffCurrencies []string; CostUSD float64;
    HasCost bool; NearUsed, NearLimit int64; NearCap capID }` — raw parts
    only; the page builds the figures.
  - `func accountMoneyRows(facts []billingFact, exemptID int64, earned map[int64]int64, monthRows []paymentRow, costUSD map[string]float64, near map[int64]capState, r eurRates) []accountMoney`
  - `func accountFigures(figs *[]opMoneyFigure, a accountMoney, covered bool, in moneyInputs, r eurRates, prefix string) (earns, costs, margin opMoneyFigure)`
    — the per-account figures, used by the overview and the accounts
    page alike. Earns declares `inPayments|ratesUse(OnceOffCurrencies...)`
    and is refused with the history reason when `!covered` (the stored
    days decide that, not today's gate); costs declare
    `inEconomics|inRates` with `Currencies: ["usd"]`; margin declares the
    union and the history condition.
- Decision recorded: the earned view subtracts refunds, matching the
  per-account rule (spec §4.6 per-account says "less refunds").

- [ ] **Step 1: Write the failing tests**
  - `TestSweepUsageCountsReadFailures` (through the real `sweepUsage`, on
    a `release.Store` wrapper that fails one box's metrics day `Get` with
    an injected error while that day's edge object reads fine) →
    `CoveredDays == PeriodDays` and `ReadFailures == 1`; through
    `LoadEconomics` the view's `ReadFailures` is 1 and `econComplete` is
    false. An absent metrics object (`os.ErrNotExist`) adds no failure.
  - `TestEconComplete`: good → true; a `Warning`, a `ScenarioWarning`,
    `ReadFailures 1`, `CoveredDays < PeriodDays`, an error → false each.
  - `TestEURText` (0, 2400, 120000, −18800); `TestMinorText`.
  - `TestOpMoneyRefusesAndRecords`: ready → `Shown`, `Text` from `format`;
    a declared input broken → not shown, `format` not called, `Reason`
    the approved text; an undeclared input broken → shown;
    `moneyWhyPlatform` → `Reason` is the month's `Hint`; every call
    appended to `figs`.
  - `TestMoneyFormattersOnlyInsideOpMoney` (source test over
    `opbilling*.go`, `go/ast`): every call to `eurText` or `minorText` sits
    inside a function literal passed as `opMoney`'s last argument, and the
    template func map names neither.
  - `TestMoneyByMonth`: a 2800 usd first payment settled 2610 eur fee 106,
    a 504-tax eur once-off, a refund, a fee row of −45 in one month →
    exact columns; an empty month → zeros.
  - `TestMoneyByMonthRefundTaxExclusive`: a 12000 eur charge with 2000 tax,
    fully refunded with refund tax -2000 → `OnceOff 10000`, `Refunds
    -10000`, `Tax 0`, `Net` = −fees.
  - `TestEarnedSoFar`: ARR 2400 on 9 Nov → MRR `round(200 × 9 / 30) = 60`.
  - `TestAccountEarningsOctober`: complete snapshots for every October day,
    account A `InARR` with `AnnualEUR 120000` (€1,200) each day →
    `by[A] == 10000` (€100.00).
  - `TestAccountEarningsNovemberSignup`: October covered without account
    B, B first paid 7 Nov → `by[B] == 0`.
  - `TestAccountEarningsNovemberTermination`: October covered with C
    `InARR` €1,200 every day, C ended 3 Nov (today's fact not paying) →
    `by[C] == 10000`.
  - `TestAccountEarningsCancelling`: an October row `Paying` but not
    `InARR` → 0.
  - `TestAccountEarningsNotCovered`: first snapshot 9 Nov → October and
    November not covered; one incomplete day in an otherwise complete
    month → not covered; one missing day in an otherwise complete month →
    not covered.
  - `TestAccountFiguresGateInvariant`: `checkGateInvariant` over
    `accountFigures` for a paying usd account with an October once-off in
    gbp and a cost row (inputs: facts, payments, rates, amounts, economics,
    platform; only the declared ones refuse), plus `covered false` →
    earns and margin refused with the history reason whatever the gate.
  - `TestPlatformCostEUR` (bills seeded as Plan 3's tests seed them): a
    110 usd `account` bill at usd 1.10 → `OK`, `Cents 10000`, `Label` C1;
    an unstated bill under the zero scope → not `OK`, `Hint` C3; a manual
    `whole` bill under `CostScope{AccountCarlosOnly: true}` → not `OK`,
    `Hint` C7; no bill → not `OK`, `Hint` C4.
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestSweepUsageCountsReadFailures|TestEconComplete|TestEURText|TestMinorText|TestOpMoney|TestMoneyFormatters|TestMoneyByMonth|TestEarnedSoFar|TestAccountEarnings|TestAccountFigures|TestPlatformCostEUR' -count=1` → FAIL.
- [ ] **Step 3: Implement.** Run `TestPlan9B8RecordWriteCensus`; if
  `sweepUsage` or `buildEconomicsView` is pinned, re-pin it in this
  plan's census file.
- [ ] **Step 4: Run** the same plus `-run 'Economics'` → PASS.
- [ ] **Step 5: Commit** `console: billing money figures, the gate helper, full Economics reads`.

### Task 4: The overview

**Files:**
- Modify: `internal/console/opbilling.go` (`buildOpBillingView`,
  `handleOpBilling`)
- Create: `internal/console/opbilling_store.go`
- Modify: `internal/console/templates/ops_billing.html`,
  `internal/console/static/ops.css`
- Test: `internal/console/opbilling_test.go`, `internal/console/opbilling_store_test.go`

**Interfaces:**
- Consumes: Task 3; Plan 1 `billingRevenueNow`, `Payments`, `ARRSnapshots`;
  `LoadEconomics(ctx, "last")` (`Accounts[].Account` sqid, `CostUSD`).
- Produces:
  - `func (s *Store) BillingFunnel(now time.Time) (signedUp, withApp, active30 int, err error)`
    — live accounts; those with a live app; those where a member's
    `users.last_seen` or a session's `created_at` is within 30 days, or an
    audit row of `deployActions` for the account is.
  - `func (s *Store) NearestCaps() (map[int64]capState, error)` — per
    account, the `plan_cap_state` row with the highest `used / cap_limit`
    among `cap_limit > 0`.
  - `type opBillingInput struct { Now time.Time; Rev billingRevenue; Gate
    moneyInputs /* Rev.Inputs plus EconomicsComplete (econComplete) and
    PlatformOK (by month) */; Facts []billingFact; ExemptID int64; Rates
    eurRates; Months []moneyMonth /* 6, newest first, from the Kind "all"
    read */; LastMonth string; LastRows []paymentRow /* last complete
    month, Kind "" */; Snaps []arrSnapshot /* the last 90 days */; Earned
    map[int64]int64; Covered bool; Recent []paymentRow /* 5 */; CostUSD
    map[string]float64; Platform map[string]platformCost; Funnel [3]int;
    Near map[int64]capState }` — the gate travels in `Gate`, explicitly.
  - Row types the later tasks reuse: `type opBillingAccountRow struct {
    Href, Name, Plan, PlanNote string; Apps int; Earns, Costs, Margin,
    Renews, Joined string; Status opPill }` (`PlanNote` the packs and seats
    line, or "paying since" on the overview); `type opBillingPaymentRow
    struct { Href /* "" when not a link */, When, Account, What string;
    Charged, Net, Fee opMoneyFigure; Status opPill }`; `type
    opBillingReasonRow struct { Href, Label string; Count int; Cost
    opMoneyFigure; Biggest string }`. In the account row, `Earns`, `Costs`
    and `Margin` are `opMoneyFigure`s too. Every money cell is an
    `opMoneyFigure` from `opMoney`; templates print `.Text`, and `.Why`
    beside it when not shown.
  - `opBillingView.Figures []opMoneyFigure`: every figure the builder made,
    in order (the guard test's inventory).
  - `func buildOpBillingView(in opBillingInput) *opBillingView` (pure) and
    `opBillingView`'s sections, in the mockup's order (spec §5.2):
    Each figure below names what it declares (`R(c)` is
    `ratesUse(c...)` with those currencies).
    1. `Tiles []opStat`: ARR (`tile.arr`: `inFacts|inPayments|inAmounts|
       R(ARR currencies)`; note = each currency in `ByCurrency`,
       `minorText`, joined, plus the rate note; delta = now −
       `MonthStart.EUR`, a figure of its own with the same inputs, shown
       only when `MonthStart` is stored `Complete`), MRR (`tile.mrr`, as
       ARR), Received this month (`tile.received`: `inPayments|R(that
       month's settled currencies)`), Paying accounts (`tile.paying`:
       `inFacts|inPayments`; change vs a `Complete` `MonthStart`), Needs
       attention (`tile.attention`: `inFacts|inPayments`).
    1a. **ARR over time** (directly under the tiles and above Paying
       accounts; nothing moves or goes): one slot per day from the first
       snapshot (at most 90); a day's point is shown iff its stored
       snapshot is `Complete` (no live input declared: `arr.<day>` with an
       empty `moneyUse`); a missing or incomplete day has no bar (height 0)
       and is "not available yet" in the screen-reader table; a note
       counts those days. The `co-bars` markup and screen-reader table
       follow the Dashboard's new-people chart. With no snapshot yet,
       `op_empty` with the approved line.
    2. `Paying []opBillingAccountRow`: the 5 most recent `FirstPaid` among
       paying accounts (the list itself declares `inFacts|inPayments`;
       refused, the section shows the reason in place of rows), with plan,
       packs and seats, earns, costs (estimate) and margin from
       `accountFigures` for `LastMonth`, renews (`PeriodEnd`), status
       (Payment failing for `past_due`, Cancels at renewal, else Paid).
    3. `Earned` beside `Funnel` (signed up, made an app, active last 30
       days, paying): recurring (`inFacts|inPayments|inAmounts|R(ARR
       currencies)`), once-off and refunds (`inPayments|R(month)`), AWS
       bill (`inPlatform|inRates` usd, this month), profit (the union).
       The funnel's paying count `inFacts|inPayments`; the other funnel
       counts are not money.
    4. `Months`: per month, the revenue columns, tax, fees and net
       (`inPayments|R(that month's settled currencies)`); AWS bill
       (`inPlatform|inRates` usd, that month); cash after costs (the
       union); each row links to `/fleet/billing/payments?month=YYYY-MM`.
    5. `Recent`: when, account, what (reason word, plan label for
       subscription rows, detail for domain rows), amount as charged
       (`minorText`, `inPayments` only: no conversion), status.
    6. `Weeks []dashBar`: `dashBars` over 12 `DayCount`s, one per week
       ending today, counting `FirstPaid` (a figure declaring
       `inFacts|inPayments`).
    7. `Reasons []opBillingReasonRow`: Free, Sponsored, House, Ours with
       count, cost to run (last month, estimate, `inEconomics|inRates`
       usd) and the costliest account; then Shared and idle
       (`Platform[LastMonth] − Σ all accounts' costs`,
       `inEconomics|inPlatform|inRates` usd, `LastMonth`). Rows link to
       `/fleet/billing/accounts?tab=<group>`.
    8. `NearLimits`: Free accounts in `Near`, highest ratio first, 5, with
       the cap's label (`billingCopy["usage.label.*"]` as
       `billingusage.go:193` maps them) and `capAmount` for used and limit
       (usage, not money: shown as is), and cost to run
       (`inEconomics|inRates` usd).
  - `handleOpBilling` gathers the inputs: `Payments(paymentFilter{From:
    six months back, To: now, Kind: "all"})` for the money table and the
    current month, `Payments(paymentFilter{From, To: last month, Kind:
    ""})` for per-account once-off, `ARRSnapshots` for 90 days,
    `AccountDays` for `accountEarnings` over the last complete month,
    `LoadEconomics(ctx, "last")` (an error is logged; `econComplete`
    decides), and `platformCostEUR` for the six months, then builds
    `Gate`; renders `ops_billing`.
  - `static/ops.css`: `[co-rowlink]` rows are `position: relative` with a
    hover tint, and their first `a.rst-nm::after` covers the row
    (`position: absolute; inset: 0`), so the whole row opens the link and
    the link stays the one focus stop. Column sets `co-cols="billpaying"`,
    `"billmonths"`, `"billpayments"`, `"billreasons"`, `"billlimits"`, with
    the narrow-screen hiding rules the other `co-cols` have.

- [ ] **Step 1: Write the failing tests**
  - `TestBuildOpBillingView`: one eur paying account (2400, first paid 7
    Nov), 37 others across groups, every gate input good, an `account`
    bill → tile values and notes as approved, `Paying` one row with status
    Paid, `Weeks` with 1 in the last bar, `Reasons` four rows plus Shared
    and idle.
  - `TestOverviewGateInvariant` (the guard): a pinned list of figure names
    the overview must produce (tiles and the delta, ARR points, earned
    lines and profit, funnel paying, every month's columns and cash,
    recent amounts, the paying list and its earns, costs and margins,
    weekly bars, reason costs, Shared and idle, limit costs) equals the
    names in `v.Figures`, so a figure built outside `opMoney` fails;
    then `checkGateInvariant` over `buildOpBillingView` with a world
    holding an eur and a usd paying account, a gbp once-off, a cost per
    account, an `account` bill and complete snapshots: every figure is
    refused iff it declares the flipped input. ARR points declare no live
    input, so no flip refuses them.
  - `TestOverviewCostsNeedUSD`: Economics complete and the platform cost
    `OK`, but the usd rate missing (then, separately, the rates 27 h
    stale) → every cost, margin, AWS bill, cash, profit and Shared and
    idle figure is refused with the rates reason; recorded eur charges
    still show.
  - `TestOverviewAfterMidnightFailure` (handler to store): snapshots for D
    stored `complete 0` and D+1 `complete 1`, a fresh reconcile now →
    tiles shown; D has no ARR bar and is counted in the note; the month
    holding D shows paying-list earns and margins with the history reason.
  - `TestOverviewMoneyIncludesFeeRows` (handler to store): a stored fee
    row of −45 eur and nothing else in the month → the month's Stripe fees
    cell is €0.45 and Net −€0.45.
  - `TestOverviewARRChart`: four days, the second stored incomplete and
    the third missing → bars for the first and fourth only, the note
    counts two days; no snapshots → the empty line.
  - `TestOverviewEmpty`: no payments, no paying accounts, every input good
    → empty states, `0 of N (0%)`, six €0.00 months.
  - `TestOverviewCapsAtFive`: seven paying accounts → five rows, newest
    first, and the "All paying accounts" link.
  - `TestOverviewRowsAreLinks`: rendered HTML: each list row has
    `co-rowlink` and a first `a.rst-nm` with the documented href.
  - `TestBillingFunnel`, `TestNearestCaps` (store).
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestBuildOpBillingView|TestOverview|TestBillingFunnel|TestNearestCaps' -count=1` → FAIL.
- [ ] **Step 3: Implement.** Check the page at 390 px and at desktop width.
- [ ] **Step 4: Run** the same plus `-run 'TestBillingRoutes'` → PASS.
- [ ] **Step 5: Commit** `console: the billing overview`.

### Task 5: The accounts list

**Files:**
- Modify: `internal/console/opbilling.go` (`buildOpBillingAccounts`,
  `handleOpBillingAccounts`), `templates/ops_billing_accounts.html`,
  `static/ops.css` (`co-cols="billaccounts"`)
- Test: `internal/console/opbilling_test.go`

**Interfaces:**
- Consumes: Task 3 `accountEarnings`, `accountMoneyRows` and
  `accountFigures` (for the last complete month, as on the overview),
  Task 4 `NearestCaps`.
- Produces:
  - Query `tab` (a `billingGroup`, default `paying`), `sort` (`earns`,
    `costs`, `margin`, `joined`, `limit`; default `costs`), `page` (1-based).
  - `type opBillingAccountsView struct { Tabs opTabs /* billingGroupOrder,
    each label with its count */; Sort opTabs; Rows []opBillingAccountRow;
    Prev, Next string; TestMode bool; RateNote string; MonthName string }`
  - `func buildOpBillingAccounts(rows []accountMoney, covered bool, in moneyInputs, r eurRates, group billingGroup, sort string, page int, q url.Values) opBillingAccountsView`
    — the gate inputs are an argument, so the same rows give different
    pages for different inputs; the view carries `Figures
    []opMoneyFigure`.
    — 50 per page; sorts descending except `joined` (newest first) and
    `limit` (highest ratio first, accounts with no cap row last); ties by
    account id. Columns: account, plan, apps, earns, costs (estimate),
    margin, joined; the money columns come from `accountFigures`. The
    tab counts declare `inFacts|inPayments` (the paying group depends on
    both). When a sort's column is refused for any row (the gate, or the
    month not covered), the list sorts by `joined` and says so with that
    column's reason. An unknown `tab` or
    `sort` falls back to the default.

- [ ] **Step 1: Write the failing tests**: `TestBillingAccountsTabsAndCounts`,
  `TestBillingAccountsSorts` (each sort key, ties stable),
  `TestBillingAccountsGateInvariant` (`checkGateInvariant` over
  `buildOpBillingAccounts` with fixed rows; and `sort=earns` with the
  reconcile flipped falls back to joined with the payments reason),
  `TestBillingAccountsPages` (120 free accounts → 50, 50, 20; Prev/Next
  keep `tab` and `sort`), `TestBillingAccountsBadQuery` (defaults).
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestBillingAccounts' -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same → PASS.
- [ ] **Step 5: Commit** `console: the billing accounts list`.

### Task 6: The payments list

**Files:**
- Modify: `internal/console/opbilling.go` (`buildOpBillingPayments`,
  `handleOpBillingPayments`), `templates/ops_billing_payments.html`
- Test: `internal/console/opbilling_test.go`

**Interfaces:**
- Consumes: Plan 1 `Store.Payments(paymentFilter)`; Task 3 text helpers.
- Produces:
  - Query `month` (`YYYY-MM`, empty: all), `kind` (`subscription`,
    `once_off`, `refund`, `unmatched`; empty: every kind but fees), `page`.
    A malformed `month` or unknown `kind` is ignored (all), never a 400:
    this is a page, not a door.
  - `type opBillingPaymentsView struct { Month, Kind string; Kinds opTabs;
    Rows []opBillingPaymentRow; Prev, Next string; Total int; TestMode
    bool; RateNote string }`; a row: when, account (link unless unmatched or
    deleted), what, charged (`minorText(Amount, Currency)`), net in euros
    (`Settled − SettledTax − Fee`, refunds and reversals alike), fee,
    status. Charged declares `inPayments` only (no conversion); net and
    fee declare `inPayments|R(SettledCurrency)` (so an eur-settled row
    needs no rate). `func buildOpBillingPayments(rows []paymentRow, total
    int, in moneyInputs, r eurRates, month, kind string, page int, q
    url.Values) opBillingPaymentsView` takes the gate inputs explicitly.
    Reads `Payments` with `Kind ""` (no fee rows).
  - 50 per page, newest first.

- [ ] **Step 1: Write the failing tests**: `TestBillingPaymentsFilters`
  (month, each kind, both), `TestBillingPaymentsPages`,
  `TestPaymentsUnmatchedAndDeleted`, `TestBillingPaymentsBadQuery`,
  `TestBillingPaymentsGateInvariant` (`checkGateInvariant` over
  `buildOpBillingPayments` with an eur-settled and a usd-settled row; rows
  stay listed when their cells are refused).
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestBillingPayments|TestPaymentsUnmatched' -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same → PASS.
- [ ] **Step 5: Commit** `console: the billing payments list`.

### Task 7: The Dashboard tile

**Files:**
- Modify: `internal/console/opparts.go` (`opStat.Href`),
  `internal/console/templates/opparts.html` (`op_stat`: an `<a rst-stat
  ...>` when `Href` is set), `internal/console/opdashboard.go`
  (`handleDashboard`)
- Test: `internal/console/opdashboard_test.go`

**Interfaces:**
- Consumes: Plan 1 `billingRevenueNow`.
- Produces: `func billingDashStat(rev billingRevenue, in moneyInputs) (opStat, []opMoneyFigure)` — label
  Paying accounts, value the paying count (`inFacts|inPayments`), note
  the ARR in euros `a year` (`inFacts|inPayments|inAmounts|R(ARR
  currencies)`), both through `opMoney` (refused: the not-available text
  and the reason), the test-mode word when `TestMode`, `Href:
  "/fleet/billing"`. `handleDashboard` appends it to `d.Stats` only when
  `s.billing != nil`; a `billingRevenueNow` error is logged and the tile
  left out.

- [ ] **Step 1: Write the failing tests**: `TestDashboardTileOnlyWithBilling`
  (off → five stats, no `/fleet/billing` link; on → six, the last links
  to Billing with the approved note), `TestDashStatGateInvariant`
  (`checkGateInvariant` over `billingDashStat`), `TestOpStatLinks` (an `opStat` with `Href` renders
  as one link; without, unchanged markup).
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestDashboardTile|TestOpStat|TestDashboard' -count=1` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same → PASS.
- [ ] **Step 5: Commit** `console: paying accounts tile on the dashboard`.
- [ ] **Step 6: The landing gate** (AGENTS.md "Build & test"), once, on
  the branch tip: `go build ./...` and `make test` → both clean. Fix
  anything they find in its own commit before the branch is described and
  merged.

---

## Known limitations at launch

- **Past-month margins wait for a whole recorded month.** Per-account
  earnings for a past month need a complete snapshot for every day of
  it, and history starts on the day this ships (9 November 2026 if it
  ships then). So the first month with per-account earnings and margins
  is December 2026, first shown in January 2027. Until then the earns and
  margin columns say plainly why (the approved line), and costs still
  show.
- **One bad day hides a month.** A day whose snapshot was stored
  incomplete (a reconcile, subscription-read or rate outage lasting past
  the day's last pass), or a day with no snapshot at all, makes that
  month's per-account earnings unavailable for good. Today's figures
  recover as soon as the inputs do.

## After the plan

- Done means (spec §7, the parts this plan owns): on flagship the Billing
  rail item and tile appear and the first customer shows as paying with
  the right ARR and their payment's fee and euros; on dev the same, marked
  test mode; on a console without `CARLOS_BILLING`, no rail item, no tile,
  and the routes answer 404. The platform cost and both profit views show
  on a console whose bill is CARLOS-only (Carloku, once Plan 3's
  `CONSOLE_COST_ACCOUNT_CARLOS_ONLY` is on), with the basis line; anywhere
  else Plan 3's hint shows in their place.
