# Billing dashboard plan 1: copy record

Every user-facing string plan 1 of the billing dashboard writes (spec `2026-11-09-billing-dashboard-design.md` §4.2 to §4.4): the `carlos billing revenue` and `carlos billing payments` verbs, the console door's refusals, the docs and the Stripe setup script. Paul approved all 38 rows unchanged on 2026-11-09 in copy review `il22ckkydvo2n7onrbwviz3sfq` (`2026-11-09-billing-dashboard-1-copy-approved.json`). Paul approved new text for BDC-6 and BDC-35 on 2026-11-09 in copy review `udf3zvfpk3xj3tlmj43qusluku` (`2026-11-09-billing-dashboard-1-copy-approved-2.json`), after the task review found converted figures were not labelled as estimates. Paul approved new text for BDC-20 and BDC-36 on 2026-11-09 in plan 2's copy review `qvntfzakoafxuulgbactxeeka4` (`2026-11-09-billing-dashboard-2-copy.md`, Plan 1 follow-ups). The gate is `approved_billing_dashboard_copy_test.go` at the repo root, in the asset copy record's format: one table per heading, columns id, file, text, status.

The rules are the asset copy record's (`2026-10-24-edge-asset-cache-copy.md`): a row's Go text is one literal or one `fmt.Sprintf`/`fmt.Errorf`/`errors.New` format, with a verb where the row has a placeholder (`<eur>`, `<amounts>`, `<day>` and `<reason>` are `%s`; `<n>` and `<all>` are `%d`); docs rows are one line per paragraph or code line in `docs/site/cli.md` and `docs/site/plans.md`; the task that writes a row adds its id to `billingDashboardCopyBuilt` in the same commit. Amounts are formatted by the code (`€24.00`, `$28.00`); `<amounts>` is each currency's own total joined with ` + `. A revenue line prints as its label, two spaces, then its value, or the label, two spaces, BDC-13 and the reason's text when the door refuses the figure.

## CLI: usage and flags

| id | file | text | status |
|---|---|---|---|
| BDC-1 | billing_cli_copy.go | usage: carlos billing problems [-all] \| revenue \| payments [-month YYYY-MM] [-kind K] \| close -id N -note "..." \| house -account A -on\|-off -note "..." | approved |
| BDC-2 | billing_cli_copy.go | only payments in this month (UTC), as YYYY-MM | approved |
| BDC-3 | billing_cli_copy.go | only this kind: subscription, once-off, refund, fee or unmatched | approved |

## CLI: carlos billing revenue

| id | file | text | status |
|---|---|---|---|
| BDC-4 | billing_cli_copy.go | arr | approved |
| BDC-5 | billing_cli_copy.go | <eur> a year before tax (<amounts>) | approved |
| BDC-6 | billing_cli_copy.go | , estimated at ecb rates of <day> | approved |
| BDC-7 | billing_cli_copy.go | mrr | approved |
| BDC-8 | billing_cli_copy.go | <eur> a month before tax | approved |
| BDC-9 | billing_cli_copy.go | paying | approved |
| BDC-10 | billing_cli_copy.go | <n> of <all> accounts | approved |
| BDC-11 | billing_cli_copy.go | needs attention | approved |
| BDC-12 | billing_cli_copy.go | <n> paying accounts with a failing renewal or a cancellation | approved |
| BDC-13 | billing_cli_copy.go | not available yet: <reason> | approved |
| BDC-14 | billing_cli_copy.go | groups | approved |
| BDC-15 | billing_cli_copy.go | <n> paying, <n> free, <n> sponsored, <n> house, <n> ours | approved |
| BDC-16 | billing_cli_copy.go | test mode: these come from stripe test payments, not real money | approved |

## CLI: reasons a figure is not available yet

| id | file | text | status |
|---|---|---|---|
| BDC-17 | billing_cli_copy.go | the hourly read of subscriptions from stripe is more than two hours old | approved |
| BDC-18 | billing_cli_copy.go | the payment record has not caught up with stripe in the last two hours | approved |
| BDC-19 | billing_cli_copy.go | there is no current ecb rate for one of the currencies | approved |
| BDC-20 | billing_cli_copy.go | a subscription's yearly amount is not known yet | approved |

BDC-17 to BDC-20 are the texts for the door's `why` codes `facts`, `payments`, `rates` and `amounts`, in that order.

## CLI: carlos billing payments

| id | file | text | status |
|---|---|---|---|
| BDC-21 | billing_cli_copy.go | when (utc)  account  kind  reason  charged  tax  settled  fee  detail | approved |
| BDC-22 | billing_cli_copy.go | no payments to show | approved |
| BDC-23 | billing_cli_copy.go | unmatched | approved |
| BDC-24 | billing_cli_copy.go | subscription | approved |
| BDC-25 | billing_cli_copy.go | once-off | approved |
| BDC-26 | billing_cli_copy.go | refund | approved |
| BDC-27 | billing_cli_copy.go | fee | approved |
| BDC-28 | billing_cli_copy.go | give -month as YYYY-MM, for example 2026-11 | approved |
| BDC-29 | billing_cli_copy.go | give -kind as subscription, once-off, refund, fee or unmatched | approved |

BDC-23 fills the account column when the door's `account` is empty: a payment from a Stripe customer the console can't match to an account, or one whose account is deleted. BDC-24 to BDC-27 are the kind column's words for `subscription`, `once_off`, `refund` and `fee`.

## Console: the payments door

| id | file | text | status |
|---|---|---|---|
| BDC-30 | internal/console/apibilling_copy.go | month must be YYYY-MM, for example 2026-11 | approved |
| BDC-31 | internal/console/apibilling_copy.go | kind must be subscription, once_off, refund, fee or unmatched | approved |

## Docs: CLI reference, carlos billing

| id | file | text | status |
|---|---|---|---|
| BDC-32 | docs/site/cli.md | carlos billing revenue | approved |
| BDC-33 | docs/site/cli.md | carlos billing payments -month 2026-11 | approved |
| BDC-34 | docs/site/cli.md | carlos billing payments -kind unmatched | approved |
| BDC-35 | docs/site/cli.md | `revenue` prints what the paying accounts bring in, before tax: ARR and MRR in euros, with each currency's own total beside ARR. When a total converts another currency, it is an estimate at the ECB rates of the day it names, for example `arr  €2,425.00 a year before tax (€2,400.00 + $28.00), estimated at ecb rates of 2026-11-06`. Then it prints how many accounts pay, how many of those have a failing renewal or are cancelling, and how many accounts are paying, free, sponsored, house and ours. A figure the console can't stand behind yet, because a read from Stripe is behind or a rate is missing, says `not available yet` and why, instead of a wrong number. In test mode it says so. | approved |
| BDC-36 | docs/site/cli.md | `payments` lists the money Stripe has taken and paid back, newest first, up to 500 lines: when it happened (UTC), the account, the kind, the amount charged, the tax, what settled in the currency Stripe pays out in, and Stripe's fee. `-month 2026-11` keeps one month. `-kind` keeps one of `subscription`, `once-off`, `refund`, `fee` or `unmatched`, a payment from a Stripe customer the console can't match to an account. | approved |

BDC-32 to BDC-34 are new lines in the section's `sh` block, after `carlos billing problems -all`.

## Docs: Plans, Turning it on

| id | file | text | status |
|---|---|---|---|
| BDC-37 | docs/site/plans.md | So the console can record the money it receives, the restricted key also needs read access to Balance, Balance Transaction Sources, Charges and Refunds, and Invoices. The webhook also needs `charge.succeeded`, `charge.captured` and `charge.refunded`. | approved |

BDC-37 goes straight after the paragraph that starts "If any of them is wrong", which follows the variables table.

## Script: stripe-setup.sh

| id | file | text | status |
|---|---|---|---|
| BDC-38 | scripts/stripe-setup.sh | its events are not the nine the console reads | approved |
