# Billing dashboard plan 2: copy record

Every user-facing string plan 2 of the billing dashboard writes (`2026-11-09-billing-dashboard-2-pages.md`, spec `2026-11-09-billing-dashboard-design.md` §4.1 and §5): the Billing item in the operator rail, the overview at `/fleet/billing`, the accounts list at `/fleet/billing/accounts`, the payments list at `/fleet/billing/payments` and the Paying accounts tile on the Dashboard. Two Plan 1 rows its controller parked for this review (BDC-20, BDC-36) are at the end. The gate is `approved_billing_dashboard_copy_test.go` at the repo root (this record's inventory and `billingPagesCopyBuilt`); the format is the operator pages record's (`2026-10-25-operator-pages-copy.md`): one table per heading, columns id, file, text, status.

Approved unchanged by Paul on 2026-11-09 in copy review `qvntfzakoafxuulgbactxeeka4` (all 152 rows; result kept as `2026-11-09-billing-dashboard-2-copy-approved.json`). BDC-20 and BDC-36 replace Plan 1's approved wording in `billing_cli_copy.go`, `docs/site/cli.md` and Plan 1's record in the Task 2 commit.

Where the strings show. The pages are for the people who run the platform and nobody else, and only on a console with billing switched on: without billing there is no rail item and no tile, and the three routes answer as unknown routes do, to operators too. A person without the operator role sees the missing-route 404. The rail label (BDP-1) is also the overview's `<h1>`. Strings shared by every billing page (BDP-3 to BDP-17) come first, then the overview top to bottom (BDP-18 to BDP-115), the accounts page (BDP-116 to BDP-135), the payments page (BDP-136 to BDP-144) and the Dashboard tile (BDP-145 to BDP-148). A row whose file note says "also" is reused in those places: one constant, the same words.

The rules:

- A row is `pending` until Paul approves it in copy review. The approved edits are applied to the text here verbatim and the row becomes `approved`.
- No pending string reaches code or templates. The task that writes a row's text adds its id to `billingPagesCopyBuilt` in the gate in the same commit.
- The file cell is a path relative to `internal/console/` (the follow-ups name theirs from the repo root), with a note in parentheses saying where the string shows. Every page row lives in `opbilling_copy.go` as one `const` or `var` named `billCopy<Thing>`, with its id in a comment; templates and builders take it from there.
- In a Go file the text is one string literal or one `fmt.Sprintf` format, equal to the row; `%s` in a row is a format verb. No trailing newline inside the literal.
- No em dashes. Brand via `.Brand` (`%s` in BDP-2). Neutral names only (shop, example.com).
- Plan 3's basis labels and hints (C1 to C4, C7, `platformcost.go`) are not rows here; the pages show them beside or in place of platform cost figures. Neither are data values: plan labels, cap labels, dates and amounts.

## Rail and overview header

| id | file | text | status |
|---|---|---|---|
| BDP-1 | opbilling_copy.go (the rail label, directly under Dashboard; the overview's h1 uses the same row) | Billing | approved |
| BDP-2 | opbilling_copy.go (the overview's subhead) | Who pays, how much, and whether it covers what %s costs to run. | approved |

## Every billing page

| id | file | text | status |
|---|---|---|---|
| BDP-3 | opbilling_copy.go (every billing page, under the subhead, only in test mode) | Test mode: these are Stripe test-mode figures, not real money. | approved |
| BDP-4 | opbilling_copy.go (after a converted total, for example the ARR note) | estimated at ECB rates of %s | approved |
| BDP-5 | opbilling_copy.go (under the subhead of the accounts and payments pages) | Euro figures converted from another currency are estimated at ECB rates of %s. | approved |
| BDP-6 | opbilling_copy.go (beside per-account costs and cost to run) | estimate | approved |
| BDP-7 | opbilling_copy.go (in place of any money figure the console can't stand behind) | Not available yet | approved |
| BDP-8 | opbilling_copy.go (beside Not available yet) | The hourly read of subscriptions from Stripe is more than two hours old. | approved |
| BDP-9 | opbilling_copy.go (beside Not available yet) | The payment record has not caught up with Stripe in the last two hours. | approved |
| BDP-10 | opbilling_copy.go (beside Not available yet) | There is no current ECB rate for one of the currencies. | approved |
| BDP-11 | opbilling_copy.go (beside Not available yet) | A subscription's yearly amount is not known yet. | approved |
| BDP-12 | opbilling_copy.go (beside Not available yet) | Economics does not have complete usage figures for last month. | approved |
| BDP-13 | opbilling_copy.go (beside Not available yet, for a month's per-account earnings and margins) | Not every day of %s has a complete daily record. | approved |
| BDP-14 | opbilling_copy.go (under the per-account lists while the history is shorter than a month) | Earnings and margins for a past month show once every day of that month has been recorded. | approved |
| BDP-15 | opbilling_copy.go (the full lists' pager) | Page %s of %s | approved |
| BDP-16 | opbilling_copy.go (the full lists' pager) | Previous | approved |
| BDP-17 | opbilling_copy.go (the full lists' pager) | Next | approved |

BDP-8 to BDP-12 are the texts for the `moneyWhy*` codes `facts`, `payments`, `rates`, `amounts` and `economics`, in that order (`billingmoney.go`). The code `platform` has no row: its text is Plan 3's hint (C3, C4 or C7) for that month. BDP-13 is the history reason for per-account earnings and margins of a month not fully recorded. The page shows BDP-7 with the reason beside it.

## Overview: tiles

| id | file | text | status |
|---|---|---|---|
| BDP-18 | opbilling_copy.go (the first tile) | ARR | approved |
| BDP-19 | opbilling_copy.go (under the ARR figure; the rate note follows after a comma when a total was converted) | %s before tax | approved |
| BDP-20 | opbilling_copy.go (under the ARR and Paying accounts tiles) | +%s this month | approved |
| BDP-21 | opbilling_copy.go (under the ARR and Paying accounts tiles) | −%s this month | approved |
| BDP-22 | opbilling_copy.go (under the ARR and Paying accounts tiles) | no change this month | approved |
| BDP-23 | opbilling_copy.go (the second tile) | MRR | approved |
| BDP-24 | opbilling_copy.go (under the MRR figure) | ARR ÷ 12 | approved |
| BDP-25 | opbilling_copy.go (the third tile) | Received this month | approved |
| BDP-26 | opbilling_copy.go (under the Received this month figure) | after refunds and Stripe fees, before tax | approved |
| BDP-27 | opbilling_copy.go (the fourth tile; also the heading of the newest paying accounts list) | Paying accounts | approved |
| BDP-28 | opbilling_copy.go (under the Paying accounts figure) | %s of %s (%s) | approved |
| BDP-29 | opbilling_copy.go (the fifth tile) | Needs attention | approved |
| BDP-30 | opbilling_copy.go (under the Needs attention figure) | failing renewals or pending cancellations | approved |

## Overview: ARR by day

| id | file | text | status |
|---|---|---|---|
| BDP-31 | opbilling_copy.go (the chart under the tiles) | ARR by day | approved |
| BDP-32 | opbilling_copy.go (the chart axis's last label; the first is a date, like 9 Nov) | Today | approved |
| BDP-33 | opbilling_copy.go (the chart's hidden table caption) | ARR in euros at the end of each day | approved |
| BDP-34 | opbilling_copy.go (the chart's hidden table) | Day | approved |
| BDP-35 | opbilling_copy.go (the chart's hidden table) | ARR in euros | approved |
| BDP-36 | opbilling_copy.go (under the chart) | 1 day has no complete record and shows no bar. | approved |
| BDP-37 | opbilling_copy.go (under the chart) | %s days have no complete record and show no bar. | approved |
| BDP-38 | opbilling_copy.go (in place of the chart) | No daily record yet. The first is written within a day. | approved |

## Overview: paying accounts list

| id | file | text | status |
|---|---|---|---|
| BDP-39 | opbilling_copy.go (beside the heading) | All paying accounts | approved |
| BDP-40 | opbilling_copy.go (the account column in every list on all three pages) | Account | approved |
| BDP-41 | opbilling_copy.go (every list's plan column) | Plan | approved |
| BDP-42 | opbilling_copy.go (the paying list and the accounts page) | Earns a month | approved |
| BDP-43 | opbilling_copy.go (the paying list and the accounts page; the estimate label sits beside it) | Costs a month | approved |
| BDP-44 | opbilling_copy.go (the paying list and the accounts page) | Margin | approved |
| BDP-45 | opbilling_copy.go (the paying list) | Renews | approved |
| BDP-46 | opbilling_copy.go (the paying list, recent payments and the payments page) | Status | approved |
| BDP-47 | opbilling_copy.go (the paying list's status, and a payment's status) | Paid | approved |
| BDP-48 | opbilling_copy.go (the paying list's status) | Cancels at renewal | approved |
| BDP-49 | opbilling_copy.go (the paying list's status) | Payment failing | approved |
| BDP-50 | opbilling_copy.go (under the account name in the paying list) | paying since %s | approved |
| BDP-51 | opbilling_copy.go (under the paying list) | The 5 newest, with %s's figures. Earnings are the yearly price ÷ 12 plus once-off payments less refunds, before tax. Costs are estimates from Economics. | approved |
| BDP-52 | opbilling_copy.go (in place of the paying list; also the accounts page's Paying tab) | No account pays yet. | approved |

## Overview: earned this month

| id | file | text | status |
|---|---|---|---|
| BDP-53 | opbilling_copy.go (the earned panel's heading) | %s so far, earned | approved |
| BDP-54 | opbilling_copy.go (the earned panel) | Recurring (MRR) | approved |
| BDP-55 | opbilling_copy.go (the earned panel; also the money table's column and the payments page's kind filter) | Once-off | approved |
| BDP-56 | opbilling_copy.go (the earned panel; also the money table's column and the payments page's kind filter) | Refunds | approved |
| BDP-57 | opbilling_copy.go (the earned panel; the cost basis label (Plan 3's C1) sits beside it) | AWS bill (month to date) | approved |
| BDP-58 | opbilling_copy.go (the earned panel's last line) | Profit | approved |
| BDP-59 | opbilling_copy.go (under the earned panel) | The steady view: yearly payments spread across the year and counted to today, before tax. | approved |

## Overview: sign-up to paying

| id | file | text | status |
|---|---|---|---|
| BDP-60 | opbilling_copy.go (beside the earned panel) | From sign-up to paying | approved |
| BDP-61 | opbilling_copy.go (the funnel) | Signed up | approved |
| BDP-62 | opbilling_copy.go (the funnel) | Made an app | approved |
| BDP-63 | opbilling_copy.go (the funnel) | Active, last 30 days | approved |
| BDP-64 | opbilling_copy.go (the funnel; also the accounts page's first tab) | Paying | approved |

## Overview: money received by month

| id | file | text | status |
|---|---|---|---|
| BDP-65 | opbilling_copy.go (the money table) | Money received, by month | approved |
| BDP-66 | opbilling_copy.go (the money table; also the payments page's month filter label) | Month | approved |
| BDP-67 | opbilling_copy.go (the money table; also the payments page's kind filter) | Subscriptions | approved |
| BDP-68 | opbilling_copy.go (the money table) | Tax | approved |
| BDP-69 | opbilling_copy.go (the money table) | Stripe fees | approved |
| BDP-70 | opbilling_copy.go (the money table) | Net received | approved |
| BDP-71 | opbilling_copy.go (the money table) | AWS bill | approved |
| BDP-72 | opbilling_copy.go (the money table) | Cash after costs | approved |
| BDP-73 | opbilling_copy.go (the money table's first row) | %s so far | approved |
| BDP-74 | opbilling_copy.go (under the money table) | Straight from Stripe: what customers paid before tax, what was refunded and what Stripe kept. Tax is shown on its own and never counts as revenue. | approved |

## Overview: recent payments

| id | file | text | status |
|---|---|---|---|
| BDP-75 | opbilling_copy.go (the recent payments list) | Recent payments | approved |
| BDP-76 | opbilling_copy.go (beside the heading) | All payments | approved |
| BDP-77 | opbilling_copy.go (recent payments and the payments page) | When | approved |
| BDP-78 | opbilling_copy.go (recent payments and the payments page) | What | approved |
| BDP-79 | opbilling_copy.go (recent payments) | Amount | approved |
| BDP-80 | opbilling_copy.go (after the plan's name, like Personal, first year) | first year | approved |
| BDP-81 | opbilling_copy.go (after the plan's name) | renewal | approved |
| BDP-82 | opbilling_copy.go (after the plan's name) | plan change | approved |
| BDP-83 | opbilling_copy.go (a domain payment; the domain follows after a comma) | Domain | approved |
| BDP-84 | opbilling_copy.go (a once-off payment with no plan or domain) | Once-off payment | approved |
| BDP-85 | opbilling_copy.go (a refund) | Refund | approved |
| BDP-86 | opbilling_copy.go (a refund that failed and came back) | Refund reversed | approved |
| BDP-87 | opbilling_copy.go (a charge that succeeded and later failed, like a returned bank debit) | Payment returned | approved |
| BDP-88 | opbilling_copy.go (a payment's status) | Refunded | approved |
| BDP-89 | opbilling_copy.go (a payment's status; also the payments page's kind filter) | Unmatched | approved |
| BDP-90 | opbilling_copy.go (the account cell of a payment whose account is deleted) | Deleted account | approved |
| BDP-91 | opbilling_copy.go (in place of recent payments; also the payments page with no filter) | No payments yet. | approved |

BDP-80 to BDP-82 follow the plan's name and a comma (`Personal, first year`) and start in lower case; BDP-83 to BDP-87 stand alone, BDP-83 followed by a comma and the domain. They are the What words for the payment reasons `first`, `renewal`, `change`, `domain`, `other`, the refund kind, `reversed` and `payment_failed`.

## Overview: new paying accounts by week

| id | file | text | status |
|---|---|---|---|
| BDP-92 | opbilling_copy.go (the weekly chart) | New paying accounts, by week | approved |
| BDP-93 | opbilling_copy.go (the chart axis's last label; the first is the date the first week starts, like 18 Aug) | This week | approved |
| BDP-94 | opbilling_copy.go (the chart's hidden table caption) | New paying accounts each week, last 12 weeks | approved |
| BDP-95 | opbilling_copy.go (the chart's hidden table) | Week starting | approved |
| BDP-96 | opbilling_copy.go (the chart's hidden table) | New paying accounts | approved |

## Overview: not paying, by reason

| id | file | text | status |
|---|---|---|---|
| BDP-97 | opbilling_copy.go (the reasons table) | Not paying, by reason | approved |
| BDP-98 | opbilling_copy.go (beside the heading) | All accounts | approved |
| BDP-99 | opbilling_copy.go (the reasons table) | Why | approved |
| BDP-100 | opbilling_copy.go (the reasons table; also the accounts page's title) | Accounts | approved |
| BDP-101 | opbilling_copy.go (the reasons table and the free accounts list) | Cost to run, %s | approved |
| BDP-102 | opbilling_copy.go (the reasons table) | Costliest | approved |
| BDP-103 | opbilling_copy.go (the reasons table) | Free plan | approved |
| BDP-104 | opbilling_copy.go (the reasons table) | Sponsored | approved |
| BDP-105 | opbilling_copy.go (the reasons table) | House (free by arrangement) | approved |
| BDP-106 | opbilling_copy.go (the reasons table) | Ours (ops) | approved |
| BDP-107 | opbilling_copy.go (the reasons table's last row) | Shared and idle | approved |
| BDP-108 | opbilling_copy.go (under the reasons table) | Shared and idle is the AWS bill less every account's estimated cost: idle boxes and shared overhead. | approved |

## Overview: free accounts closest to their limits

| id | file | text | status |
|---|---|---|---|
| BDP-109 | opbilling_copy.go (the limits list) | Free accounts closest to their limits | approved |
| BDP-110 | opbilling_copy.go (beside the heading) | All free accounts | approved |
| BDP-111 | opbilling_copy.go (the limits list) | Nearest limit | approved |
| BDP-112 | opbilling_copy.go (the limits list) | Used | approved |
| BDP-113 | opbilling_copy.go (the limits list's used cell) | %s of %s | approved |
| BDP-114 | opbilling_copy.go (under the limits list) | The accounts most likely to upgrade next. | approved |
| BDP-115 | opbilling_copy.go (in place of the limits list) | No free account is close to a limit. | approved |

## Accounts page

| id | file | text | status |
|---|---|---|---|
| BDP-116 | opbilling_copy.go (the accounts page's subhead (its h1 reuses the reasons table's Accounts row)) | What each account earns and costs a month. | approved |
| BDP-117 | opbilling_copy.go (above or under the accounts list) | Figures are for %s, the last complete month. Costs are estimates from Economics. | approved |
| BDP-118 | opbilling_copy.go (the tabs' screen-reader label) | Group | approved |
| BDP-119 | opbilling_copy.go (the accounts tabs (the Paying tab uses Paying, above)) | Free | approved |
| BDP-120 | opbilling_copy.go (the accounts tabs) | Sponsored | approved |
| BDP-121 | opbilling_copy.go (the accounts tabs) | House | approved |
| BDP-122 | opbilling_copy.go (the accounts tabs) | Ours | approved |
| BDP-123 | opbilling_copy.go (the accounts list) | Apps | approved |
| BDP-124 | opbilling_copy.go (the accounts list) | Joined | approved |
| BDP-125 | opbilling_copy.go (before the sort choices) | Sort by | approved |
| BDP-126 | opbilling_copy.go (a sort choice) | Earnings | approved |
| BDP-127 | opbilling_copy.go (a sort choice (the default)) | Costs | approved |
| BDP-128 | opbilling_copy.go (a sort choice) | Margin | approved |
| BDP-129 | opbilling_copy.go (a sort choice) | Newest | approved |
| BDP-130 | opbilling_copy.go (a sort choice) | Closest to a limit | approved |
| BDP-131 | opbilling_copy.go (above the list when the chosen sort's column is not available) | Sorted by newest instead. %s | approved |
| BDP-132 | opbilling_copy.go (the Free tab with no rows) | No account is on the free plan. | approved |
| BDP-133 | opbilling_copy.go (the Sponsored tab with no rows) | No account is sponsored. | approved |
| BDP-134 | opbilling_copy.go (the House tab with no rows) | No account is free by arrangement. | approved |
| BDP-135 | opbilling_copy.go (the Ours tab with no rows) | There is no operations account. | approved |

## Payments page

| id | file | text | status |
|---|---|---|---|
| BDP-136 | opbilling_copy.go (the payments page's h1) | Payments | approved |
| BDP-137 | opbilling_copy.go (the payments page's subhead) | Every payment Stripe has taken or paid back, newest first. | approved |
| BDP-138 | opbilling_copy.go (the month filter's first choice) | All months | approved |
| BDP-139 | opbilling_copy.go (the kind filter's label) | Kind | approved |
| BDP-140 | opbilling_copy.go (the kind filter's first choice) | All kinds | approved |
| BDP-141 | opbilling_copy.go (the payments list) | Charged | approved |
| BDP-142 | opbilling_copy.go (the payments list) | Net in euros | approved |
| BDP-143 | opbilling_copy.go (the payments list) | Fee | approved |
| BDP-144 | opbilling_copy.go (in place of the list when a month or kind is chosen) | No payments match these filters. | approved |

## Dashboard tile

| id | file | text | status |
|---|---|---|---|
| BDP-145 | opbilling_copy.go (opdashboard.go's extra tile (the text lives in opbilling_copy.go)) | Paying accounts | approved |
| BDP-146 | opbilling_copy.go (under the tile's count) | %s a year | approved |
| BDP-147 | opbilling_copy.go (after the note) | Billing | approved |
| BDP-148 | opbilling_copy.go (after the note, only in test mode) | Stripe test mode | approved |
| BDP-149 | opbilling_copy.go (overview and accounts page, under the plan name) | %s seats | approved |
| BDP-150 | opbilling_copy.go (overview and accounts page, under the plan name, after BDP-149 joined by a comma) | %s packs | approved |

## Billing sync line

Added on branch `billing-overview-speed` (2026-11-10): the Billing pages render from what the background billing sync stored and say when it ran. Approved unchanged by Paul in copy review `7pxsdmchqyyn6haqatm7nx3o6a`.

| id | file | text | status |
|---|---|---|---|
| BDP-151 | opbilling_copy.go (every billing page, under the subhead, beside a spinner while a sync runs, before its first step) | Syncing billing… | approved |
| BDP-152 | opbilling_copy.go (every billing page, the same line once a step runs: the step name, then step n of total) | Syncing billing… %s · %s of %s | approved |
| BDP-153 | opbilling_copy.go (the sync line's step name: re-reading every subscription (hourly sync only)) | Subscriptions | approved |
| BDP-154 | opbilling_copy.go (the sync line's step name: recording payments, refunds and fees) | Payments | approved |
| BDP-155 | opbilling_copy.go (the sync line's step name: fetching the ECB euro rates) | Exchange rates | approved |
| BDP-156 | opbilling_copy.go (the sync line's step name: writing today's daily record) | Daily record | approved |
| BDP-157 | opbilling_copy.go (the sync line's step name: last month's usage costs and the AWS bills) | Costs | approved |
| BDP-158 | opbilling_copy.go (the sync progress bar's accessible name, not shown) | Billing sync progress | approved |
| BDP-159 | opbilling_copy.go (every billing page, under the subhead when no sync runs; %s is the age, like 12m ago) | Synced %s | approved |
| BDP-160 | opbilling_copy.go (every billing page, under the subhead before the console's first sync) | Not synced since the console started. | approved |
| BDP-161 | opbilling_copy.go (every billing page, the button beside the Synced line) | Sync now | approved |
| BDP-162 | opbilling_copy.go (beside Not available yet on cost figures before the first sync) | Costs show after the first billing sync. | approved |

## Plan 1 follow-ups

Two rows of Plan 1's record (`2026-11-09-billing-dashboard-1-copy.md`), parked by Plan 1's controller for this review. They keep their ids; files are from the repo root. When approved, the new text replaces the row in Plan 1's record.

| id | file | text | status |
|---|---|---|---|
| BDC-20 | billing_cli_copy.go | a subscription's yearly amount is not known yet | approved |
| BDC-36 | docs/site/cli.md | `payments` lists the money Stripe has taken and paid back, newest first, up to 500 lines: when it happened (UTC), the account, the kind, the amount charged, the tax, what settled in the currency Stripe pays out in, and Stripe's fee. `-month 2026-11` keeps one month. `-kind` keeps one of `subscription`, `once-off`, `refund`, `fee` or `unmatched`, a payment from a Stripe customer the console can't match to an account. | approved |

BDC-20 was "a paying account's yearly amount is not known yet"; the reason now also fires for a live trial, which is not a paying account. BDC-36 said "what settled in euros"; the CLI prints the settlement currency, whatever it is.
