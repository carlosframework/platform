# PDF service copy deck

Every user-facing string the PDF service plan (`docs/superpowers/plans/2026-11-03-pdf-service.md`)
writes in Tasks 1 to 5. Implementers copy strings from this file.

**Status:** APPROVED 2026-11-03 by delegated Luna pass (Paul's standing rule for
platform UI and CLI copy inside a plan). Luna changed five strings; its one
open flag (the banner left out the plan-change exit the spec gives) was settled
by adding it.

Placeholders: `pdf.busy_account` %d is the configured per-account in-flight
limit. `pdf.rate` is (per-minute limit); the exact wait is in the Retry-After header.
Amended 2026-11-03 by the controller: at the default rate the wait is 1 s, and
"try again in 1 seconds" read wrongly.
`cli.cap.pdf_renders` is (rendered this month, monthly limit).

CLI and JSON errors are lower case with no trailing full stop. Browser strings
are sentence case. `%d` and `%s` are filled by code.

| Key | Draft |
|---|---|
| `pdf.unconfigured` (503) | `no PDF engine is configured for this deployment (CARLOS_PDF_ADDR)` |
| `pdf.unknown_route` (404) | `that is not a PDF route. the PDFs docs page lists the routes this door carries` |
| `pdf.webhook` (400) | `webhooks are not available here. send the PDF request without a webhook header` |
| `pdf.too_large` (413) | `the request is over 32 MiB. send a smaller request` |
| `pdf.busy_app` (429, #1816) | `this app already has %d PDFs rendering. wait for one to finish and try again` |
| `pdf.busy_account` (429, #1816) | `this account's apps already have %d PDFs rendering between them. wait for one to finish and try again` |
| `pdf.rate` (429) | `this account has asked for more than %d PDFs in a minute. try again in a moment` |
| `pdf.busy_engine` (503) | `the PDF engine is busy. try again in a few seconds` |
| `pdf.engine_down` (502) | `the PDF engine did not answer. try again shortly` |
| `pdf.engine_timeout` (504) | `the PDF engine took more than 60 seconds and was stopped. try again` |
| `pdf.engine_bad_request` (400, #1816) | `the PDF engine could not use this request: %s. check the form fields and files you sent` |
| `pdf.engine_page_failed` (409, #1816) | `the page failed while rendering: %s. fix the page or the files it loads and try again` |
| `pdf.engine_unavailable` (503, #1816) | `the PDF engine could not finish this request: %s. try again in a few seconds` |
| `pdf.limits_invalid` (console startup, #1816) | `CARLOS_PDF_LIMITS must be four or five whole numbers separated by commas, with no spaces. The first four must be above 0; the fifth may be 0` |
| `cli.cap.pdf_renders` (402) | `this account has rendered %d PDFs this month, twice its monthly limit of %d. rendering starts again on the 1st of the UTC month, or move to a larger plan` |
| `usage.label.pdf` | `PDFs` |
| `limit.pdf` | `%s PDFs a month` |
| `usage.pdf` (notice) | `%d of %d PDFs this month` |
| `banner.pdf_refused` | `This account has used twice its PDF allowance this month. New PDFs are refused until the 1st of the UTC month, or until it moves to a larger plan.` |
| `banner.pdf_over` | `This account is over its PDF allowance: %s. At twice the allowance, new PDFs are refused until %s. Move to a larger plan for more.` |
| `cli.pdf_over` | `this account is over its PDF allowance: %s. at twice the allowance, new PDFs are refused until %s. move to a larger plan for more` |
| `cli.pdf_refused` | `this account has used twice its PDF allowance this month. new PDFs are refused until the 1st of the UTC month, or until it moves to a larger plan` |
| CLI status lines | `engine: configured at %s` / `engine: not configured` / `health: ok (Gotenberg %s)` / `health: not answering (%s)` / `last 24 hours: %d rendered, %d refused, %d failed` |
| CLI status lines (#1816) | `limits: %d running per app, %d per account, %d across the deployment; %d a minute per account, burst %d` / `limits: %d running per app, no account cap, %d across the deployment; %d a minute per account, burst %d` / `running now: %d` |

Added 2026-11-03 after Task 4's review: `banner.pdf_over`, `cli.pdf_over` and
`cli.pdf_refused` (the generic over lines offer a pack, and PDFs have none). Luna
passed the drafts; its lower-casing of PDF and UTC was not taken, to match the
rest of this deck. `pdf_over` placeholders: (usage text, date of the 1st of next
month).

Added 2026-12-08 for #1816 (per-app limits): `pdf.busy_app`, the reworded
`pdf.busy_account`, the three engine-error strings, `pdf.limits_invalid` and
the two CLI status lines. Approved unchanged by Paul's copy review
(review emcrhm72p6ygvpxjmzlhl2ytk4), with the PDFs docs page's limits,
engine-errors and "Setting the limits" text and the CLI reference line.
`pdf.busy_app` %d is the per-app limit, `pdf.busy_account` %d the account
cap; the engine strings' %s is the engine's reason, folded to one line.
The PDFs page sentence on what the app receives (engine 400, 409 and 503
bodies are JSON) was approved unchanged in review 2nhyha2iyojeuupjexbuj5t4iy.

Added 2026-12-10 for #1870 (door health check, refused breakdown). Approved
unchanged by Paul's copy review (review jnnd2v22rdqy67jnak72eyze3a), with the
PDFs docs page's "Checking the door" section, its changed Routes sentence and
its added "Setting the limits" sentence, the CLI reference paragraph and the
release-note draft (`release-notes-pdf-health-1870.md`). The health check's
`error` reuses `pdf.unconfigured` and `pdf.engine_down`; the `--json` help
reuses the existing "print the console's answer as JSON".

| Key | Text |
|---|---|
| CLI status lines (#1870) | `refused by reason:` / `refused by app and credential, most first:` |
| Reason labels (#1870) | `not a PDF route` (unknown_route) / `webhook header` (webhook) / `no engine configured` (unconfigured) / `over 32 MiB` (too_large) / `over the monthly allowance` (plan_cap) / `app at its running limit` (app_inflight) / `account at its running limit` (account_inflight) / `over the rate limit` (rate) / `engine busy` (total_inflight) / `reason not recorded` ("", rows from before #1870) |
