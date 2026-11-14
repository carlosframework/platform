package console

// The billing pages' words (billing dashboard plan 2), one constant per row
// of the approved copy record,
// docs/superpowers/plans/2026-11-09-billing-dashboard-2-copy.md, each with
// its BDP id. Templates and builders take every user-facing string from
// here; none is typed anywhere else. A %s is a format verb: the brand, a
// date, a month or a figure, filled in where the row is used.
//
// approved_billing_dashboard_copy_test.go (the repo root) checks the text of
// every row the pages render against this file (billingPagesCopyBuilt).

// Rail and overview header.
const (
	// BDP-1: the rail label, directly under Dashboard; the overview's h1 uses the same row.
	billCopyRail = "Billing"
	// BDP-2: the overview's subhead.
	billCopyOverviewSub = "Who pays, how much, and whether it covers what %s costs to run."
)

// Every billing page.
const (
	// BDP-3: every billing page, under the subhead, only in test mode.
	billCopyTestMode = "Test mode: these are Stripe test-mode figures, not real money."
	// BDP-4: after a converted total, for example the ARR note.
	billCopyRateNote = "estimated at ECB rates of %s"
	// BDP-5: under the subhead of the accounts and payments pages.
	billCopyRateNoteLine = "Euro figures converted from another currency are estimated at ECB rates of %s."
	// BDP-6: beside per-account costs and cost to run.
	billCopyEstimate = "estimate"
	// BDP-7: in place of any money figure the console can't stand behind.
	billCopyNotAvailable = "Not available yet"
	// BDP-8: beside Not available yet.
	billCopyWhyFacts = "The hourly read of subscriptions from Stripe is more than two hours old."
	// BDP-9: beside Not available yet.
	billCopyWhyPayments = "The payment record has not caught up with Stripe in the last two hours."
	// BDP-10: beside Not available yet.
	billCopyWhyRates = "There is no current ECB rate for one of the currencies."
	// BDP-11: beside Not available yet.
	billCopyWhyAmounts = "A subscription's yearly amount is not known yet."
	// BDP-12: beside Not available yet.
	billCopyWhyEconomics = "Economics does not have complete usage figures for last month."
	// BDP-13: beside Not available yet, for a month's per-account earnings and margins.
	billCopyWhyHistory = "Not every day of %s has a complete daily record."
	// BDP-14: under the per-account lists while the history is shorter than a month.
	billCopyHistoryShort = "Earnings and margins for a past month show once every day of that month has been recorded."
	// BDP-15: the full lists' pager.
	billCopyPagerPage = "Page %s of %s"
	// BDP-16: the full lists' pager.
	billCopyPagerPrev = "Previous"
	// BDP-17: the full lists' pager.
	billCopyPagerNext = "Next"
)

// Overview: tiles.
const (
	// BDP-18: the first tile.
	billCopyTileARR = "ARR"
	// BDP-19: under the ARR figure; the rate note follows after a comma when a total was converted.
	billCopyARRNote = "%s before tax"
	// BDP-20: under the ARR and Paying accounts tiles.
	billCopyDeltaUp = "+%s this month"
	// BDP-21: under the ARR and Paying accounts tiles.
	billCopyDeltaDown = "−%s this month"
	// BDP-22: under the ARR and Paying accounts tiles.
	billCopyDeltaNone = "no change this month"
	// BDP-23: the second tile.
	billCopyTileMRR = "MRR"
	// BDP-24: under the MRR figure.
	billCopyMRRNote = "ARR ÷ 12"
	// BDP-25: the third tile.
	billCopyTileReceived = "Received this month"
	// BDP-26: under the Received this month figure.
	billCopyReceivedNote = "after refunds and Stripe fees, before tax"
	// BDP-27: the fourth tile; also the heading of the newest paying accounts list.
	billCopyTilePaying = "Paying accounts"
	// BDP-28: under the Paying accounts figure.
	billCopyPayingNote = "%s of %s (%s)"
	// BDP-29: the fifth tile.
	billCopyTileAttention = "Needs attention"
	// BDP-30: under the Needs attention figure.
	billCopyAttentionNote = "failing renewals or pending cancellations"
)

// Overview: ARR by day.
const (
	// BDP-31: the chart under the tiles.
	billCopyARRChart = "ARR by day"
	// BDP-32: the chart axis's last label; the first is a date, like 9 Nov.
	billCopyChartToday = "Today"
	// BDP-33: the chart's hidden table caption.
	billCopyARRTableCaption = "ARR in euros at the end of each day"
	// BDP-34: the chart's hidden table.
	billCopyARRTableDay = "Day"
	// BDP-35: the chart's hidden table.
	billCopyARRTableEUR = "ARR in euros"
	// BDP-36: under the chart.
	billCopyARRGapOne = "1 day has no complete record and shows no bar."
	// BDP-37: under the chart.
	billCopyARRGapMany = "%s days have no complete record and show no bar."
	// BDP-38: in place of the chart.
	billCopyARRChartEmpty = "No daily record yet. The first is written within a day."
)

// Overview: paying accounts list.
const (
	// BDP-39: beside the heading.
	billCopyAllPaying = "All paying accounts"
	// BDP-40: the account column in every list on all three pages.
	billCopyColAccount = "Account"
	// BDP-41: every list's plan column.
	billCopyColPlan = "Plan"
	// BDP-42: the paying list and the accounts page.
	billCopyColEarns = "Earns a month"
	// BDP-43: the paying list and the accounts page; the estimate label sits beside it.
	billCopyColCosts = "Costs a month"
	// BDP-44: the paying list and the accounts page.
	billCopyColMargin = "Margin"
	// BDP-45: the paying list.
	billCopyColRenews = "Renews"
	// BDP-46: the paying list, recent payments and the payments page.
	billCopyColStatus = "Status"
	// BDP-47: the paying list's status, and a payment's status.
	billCopyStatusPaid = "Paid"
	// BDP-48: the paying list's status.
	billCopyStatusCancels = "Cancels at renewal"
	// BDP-49: the paying list's status.
	billCopyStatusFailing = "Payment failing"
	// BDP-50: under the account name in the paying list.
	billCopyPayingSince = "paying since %s"
	// BDP-51: under the paying list.
	billCopyPayingListNote = "The 5 newest, with %s's figures. Earnings are the yearly price ÷ 12 plus once-off payments less refunds, before tax. Costs are estimates from Economics."
	// BDP-52: in place of the paying list; also the accounts page's Paying tab.
	billCopyPayingEmpty = "No account pays yet."
)

// Overview: earned this month.
const (
	// BDP-53: the earned panel's heading.
	billCopyEarnedHeading = "%s so far, earned"
	// BDP-54: the earned panel.
	billCopyEarnedRecurring = "Recurring (MRR)"
	// BDP-55: the earned panel; also the money table's column and the payments page's kind filter.
	billCopyOnceOff = "Once-off"
	// BDP-56: the earned panel; also the money table's column and the payments page's kind filter.
	billCopyRefunds = "Refunds"
	// BDP-57: the earned panel; the cost basis label (Plan 3's C1) sits beside it.
	billCopyEarnedAWS = "AWS bill (month to date)"
	// BDP-58: the earned panel's last line.
	billCopyEarnedProfit = "Profit"
	// BDP-59: under the earned panel.
	billCopyEarnedNote = "The steady view: yearly payments spread across the year and counted to today, before tax."
)

// Overview: sign-up to paying.
const (
	// BDP-60: beside the earned panel.
	billCopyFunnelHeading = "From sign-up to paying"
	// BDP-61: the funnel.
	billCopyFunnelSignedUp = "Signed up"
	// BDP-62: the funnel.
	billCopyFunnelMadeApp = "Made an app"
	// BDP-63: the funnel.
	billCopyFunnelActive = "Active, last 30 days"
	// BDP-64: the funnel; also the accounts page's first tab.
	billCopyFunnelPaying = "Paying"
)

// Overview: money received by month.
const (
	// BDP-65: the money table.
	billCopyMoneyHeading = "Money received, by month"
	// BDP-66: the money table; also the payments page's month filter label.
	billCopyColMonth = "Month"
	// BDP-67: the money table; also the payments page's kind filter.
	billCopyColSubscriptions = "Subscriptions"
	// BDP-68: the money table.
	billCopyColTax = "Tax"
	// BDP-69: the money table.
	billCopyColFees = "Stripe fees"
	// BDP-70: the money table.
	billCopyColNet = "Net received"
	// BDP-71: the money table.
	billCopyColAWS = "AWS bill"
	// BDP-72: the money table.
	billCopyColCash = "Cash after costs"
	// BDP-73: the money table's first row.
	billCopyMonthSoFar = "%s so far"
	// BDP-74: under the money table.
	billCopyMoneyNote = "Straight from Stripe: what customers paid before tax, what was refunded and what Stripe kept. Tax is shown on its own and never counts as revenue."
)

// Overview: recent payments.
const (
	// BDP-75: the recent payments list.
	billCopyRecentHeading = "Recent payments"
	// BDP-76: beside the heading.
	billCopyAllPayments = "All payments"
	// BDP-77: recent payments and the payments page.
	billCopyColWhen = "When"
	// BDP-78: recent payments and the payments page.
	billCopyColWhat = "What"
	// BDP-79: recent payments.
	billCopyColAmount = "Amount"
	// BDP-80: after the plan's name, like Personal, first year.
	billCopyWhatFirst = "first year"
	// BDP-81: after the plan's name.
	billCopyWhatRenewal = "renewal"
	// BDP-82: after the plan's name.
	billCopyWhatChange = "plan change"
	// BDP-83: a domain payment; the domain follows after a comma.
	billCopyWhatDomain = "Domain"
	// BDP-84: a once-off payment with no plan or domain.
	billCopyWhatOnceOff = "Once-off payment"
	// BDP-85: a refund.
	billCopyWhatRefund = "Refund"
	// BDP-86: a refund that failed and came back.
	billCopyWhatReversed = "Refund reversed"
	// BDP-87: a charge that succeeded and later failed, like a returned bank debit.
	billCopyWhatReturned = "Payment returned"
	// BDP-88: a payment's status.
	billCopyStatusRefunded = "Refunded"
	// BDP-89: a payment's status; also the payments page's kind filter.
	billCopyStatusUnmatched = "Unmatched"
	// BDP-90: the account cell of a payment whose account is deleted.
	billCopyDeletedAccount = "Deleted account"
	// BDP-91: in place of recent payments; also the payments page with no filter.
	billCopyPaymentsEmpty = "No payments yet."
)

// Overview: new paying accounts by week.
const (
	// BDP-92: the weekly chart.
	billCopyWeeklyHeading = "New paying accounts, by week"
	// BDP-93: the chart axis's last label; the first is the date the first week starts, like 18 Aug.
	billCopyChartThisWeek = "This week"
	// BDP-94: the chart's hidden table caption.
	billCopyWeeklyTableCaption = "New paying accounts each week, last 12 weeks"
	// BDP-95: the chart's hidden table.
	billCopyWeeklyTableWeek = "Week starting"
	// BDP-96: the chart's hidden table.
	billCopyWeeklyTableCount = "New paying accounts"
)

// Overview: not paying, by reason.
const (
	// BDP-97: the reasons table.
	billCopyReasonsHeading = "Not paying, by reason"
	// BDP-98: beside the heading.
	billCopyAllAccounts = "All accounts"
	// BDP-99: the reasons table.
	billCopyColWhy = "Why"
	// BDP-100: the reasons table; also the accounts page's title.
	billCopyAccounts = "Accounts"
	// BDP-101: the reasons table and the free accounts list.
	billCopyColCostToRun = "Cost to run, %s"
	// BDP-102: the reasons table.
	billCopyColCostliest = "Costliest"
	// BDP-103: the reasons table.
	billCopyReasonFree = "Free plan"
	// BDP-104: the reasons table.
	billCopyReasonSponsored = "Sponsored"
	// BDP-105: the reasons table.
	billCopyReasonHouse = "House (free by arrangement)"
	// BDP-106: the reasons table.
	billCopyReasonOurs = "Ours (ops)"
	// BDP-107: the reasons table's last row.
	billCopyReasonShared = "Shared and idle"
	// BDP-108: under the reasons table.
	billCopyReasonsNote = "Shared and idle is the AWS bill less every account's estimated cost: idle boxes and shared overhead."
)

// Overview: free accounts closest to their limits.
const (
	// BDP-109: the limits list.
	billCopyLimitsHeading = "Free accounts closest to their limits"
	// BDP-110: beside the heading.
	billCopyAllFree = "All free accounts"
	// BDP-111: the limits list.
	billCopyColNearestLimit = "Nearest limit"
	// BDP-112: the limits list.
	billCopyColUsed = "Used"
	// BDP-113: the limits list's used cell.
	billCopyUsedOf = "%s of %s"
	// BDP-114: under the limits list.
	billCopyLimitsNote = "The accounts most likely to upgrade next."
	// BDP-115: in place of the limits list.
	billCopyLimitsEmpty = "No free account is close to a limit."
)

// Accounts page.
const (
	// BDP-116: the accounts page's subhead (its h1 reuses the reasons table's Accounts row).
	billCopyAccountsSub = "What each account earns and costs a month."
	// BDP-117: above or under the accounts list.
	billCopyAccountsMonthNote = "Figures are for %s, the last complete month. Costs are estimates from Economics."
	// BDP-118: the tabs' screen-reader label.
	billCopyTabsLabel = "Group"
	// BDP-119: the accounts tabs (the Paying tab uses Paying, above).
	billCopyTabFree = "Free"
	// BDP-120: the accounts tabs.
	billCopyTabSponsored = "Sponsored"
	// BDP-121: the accounts tabs.
	billCopyTabHouse = "House"
	// BDP-122: the accounts tabs.
	billCopyTabOurs = "Ours"
	// BDP-123: the accounts list.
	billCopyColApps = "Apps"
	// BDP-124: the accounts list.
	billCopyColJoined = "Joined"
	// BDP-125: before the sort choices.
	billCopySortBy = "Sort by"
	// BDP-126: a sort choice.
	billCopySortEarnings = "Earnings"
	// BDP-127: a sort choice (the default).
	billCopySortCosts = "Costs"
	// BDP-128: a sort choice.
	billCopySortMargin = "Margin"
	// BDP-129: a sort choice.
	billCopySortNewest = "Newest"
	// BDP-130: a sort choice.
	billCopySortLimit = "Closest to a limit"
	// BDP-131: above the list when the chosen sort's column is not available.
	billCopySortFallback = "Sorted by newest instead. %s"
	// BDP-132: the Free tab with no rows.
	billCopyFreeEmpty = "No account is on the free plan."
	// BDP-133: the Sponsored tab with no rows.
	billCopySponsoredEmpty = "No account is sponsored."
	// BDP-134: the House tab with no rows.
	billCopyHouseEmpty = "No account is free by arrangement."
	// BDP-135: the Ours tab with no rows.
	billCopyOursEmpty = "There is no operations account."
)

// Payments page.
const (
	// BDP-136: the payments page's h1.
	billCopyPaymentsTitle = "Payments"
	// BDP-137: the payments page's subhead.
	billCopyPaymentsSub = "Every payment Stripe has taken or paid back, newest first."
	// BDP-138: the month filter's first choice.
	billCopyAllMonths = "All months"
	// BDP-139: the kind filter's label.
	billCopyKindLabel = "Kind"
	// BDP-140: the kind filter's first choice.
	billCopyAllKinds = "All kinds"
	// BDP-141: the payments list.
	billCopyColCharged = "Charged"
	// BDP-142: the payments list.
	billCopyColNetEUR = "Net in euros"
	// BDP-143: the payments list.
	billCopyColFee = "Fee"
	// BDP-144: in place of the list when a month or kind is chosen.
	billCopyPaymentsNoMatch = "No payments match these filters."
)

// Dashboard tile.
const (
	// BDP-145: opdashboard.go's extra tile (the text lives in opbilling_copy.go).
	billCopyDashTile = "Paying accounts"
	// BDP-146: under the tile's count.
	billCopyDashTileNote = "%s a year"
	// BDP-147: after the note.
	billCopyDashTileLink = "Billing"
	// BDP-148: after the note, only in test mode.
	billCopyDashTileTestMode = "Stripe test mode"
	// BDP-149: overview and accounts page, under the plan name. Unused
	// since per-member plans went (#1033); kept because the approved
	// record pins it.
	billCopySeats = "%s seats"
	// BDP-150: overview and accounts page, under the plan name, after BDP-149 joined by a comma.
	billCopyPacks = "%s packs"
)

// The billing sync line (opbilling_sync.go), every billing page; approved
// unchanged by Paul in copy review 7pxsdmchqyyn6haqatm7nx3o6a (2026-11-10).
const (
	// BDP-151: every billing page, under the subhead, beside a spinner while a sync runs, before its first step.
	billCopySyncing = "Syncing billing…"
	// BDP-152: every billing page, the same line once a step runs: the step name, then step n of total.
	billCopySyncingStep = "Syncing billing… %s · %s of %s"
	// BDP-153: the sync line's step name: re-reading every subscription (hourly sync only).
	billCopySyncStepSubscriptions = "Subscriptions"
	// BDP-154: the sync line's step name: recording payments, refunds and fees.
	billCopySyncStepPayments = "Payments"
	// BDP-155: the sync line's step name: fetching the ECB euro rates.
	billCopySyncStepRates = "Exchange rates"
	// BDP-156: the sync line's step name: writing today's daily record.
	billCopySyncStepSnapshot = "Daily record"
	// BDP-157: the sync line's step name: last month's usage costs and the AWS bills.
	billCopySyncStepCosts = "Costs"
	// BDP-158: the sync progress bar's accessible name, not shown.
	billCopySyncBar = "Billing sync progress"
	// BDP-159: every billing page, under the subhead when no sync runs; %s is the age, like 12m ago.
	billCopySynced = "Synced %s"
	// BDP-160: every billing page, under the subhead before the console's first sync.
	billCopyNotSynced = "Not synced since the console started."
	// BDP-161: every billing page, the button beside the Synced line.
	billCopySyncNow = "Sync now"
	// BDP-162: beside Not available yet on cost figures before the first sync.
	billCopyWhyNotSynced = "Costs show after the first billing sync."
)
