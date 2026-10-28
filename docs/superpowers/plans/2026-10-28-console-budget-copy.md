# Console budget: copy record

Every user-facing string the two-tier console budget writes (branch
`console-budget-cold-warm`, spec `2026-10-25-console-ux-perf-design.md`,
Part 2): the Console speed tables on the operator-only metrics page, the
line under them, and the S3 columns of the background jobs table on Boxes
and the dashboard. The gate is `approved_console_perf_copy_test.go` at the
repo root, which reads this record beside `2026-10-25-console-perf-copy.md`;
the rules are that record's. Ids continue from CPF-20 and are never
renumbered.

The budget: a warm request (GET or HEAD that made no S3 or box request
before its first byte) has 150 ms to its first byte; a cold one 500 ms; a
change (POST, PUT, PATCH or DELETE) 500 ms from when its request body had
been read.

This record replaces two rows of the 2026-10-25 record, which stay there as
history and are no longer built: CPF-2 (the table's explanation) by CPF-20,
and CPF-11 (the line under the table) by CPF-27. CPF-1, CPF-3, CPF-4, CPF-5,
CPF-6, CPF-7, CPF-8, CPF-9 and CPF-10 are unchanged and still built.

Luna's review is `LUNA-COPY-REVIEW-CONSOLE-BUDGET.md` (brief
`LUNA-COPY-BRIEF-CONSOLE-BUDGET.md`): 4 rows changed (CPF-20, CPF-25,
CPF-27, CPF-29), none flagged, 6 left alone. Every row below is approved by
delegation to Luna, 2026-10-28, with Luna's text applied verbatim.

Retired the same day: CPF-20 said "the last 2,048 page requests", but the
console keeps its last 2,048 measured requests of every method, and the
table shows the page requests among them (Astra's review, P2 5). CPF-30
replaces it; Luna's one-string check
(`LUNA-COPY-BRIEF-CONSOLE-BUDGET-CPF30.md`, result
`LUNA-COPY-REVIEW-CONSOLE-BUDGET-CPF30.md`) returned the draft unchanged.
CPF-20's row stays as history and is no longer built.

Placeholders: `<n>` a whole number.

## Console speed tables

| id | file | text | status |
|---|---|---|---|
| CPF-20 | internal/console/templates/metrics.html | This page shows the time to first byte for the last 2,048 page requests. Warm requests make no S3 or box requests before the first byte. They use memory and the console database and have a 150 ms budget. Cold requests make at least one S3 or box request before the first byte and have a 500 ms budget. | approved |
| CPF-30 | internal/console/templates/metrics.html | This page shows the time to first byte for page requests among the last 2,048 measured requests. Warm requests make no S3 or box requests before the first byte. They use memory and the console database and have a 150 ms budget. Cold requests make at least one S3 or box request before the first byte and have a 500 ms budget. | approved |
| CPF-21 | internal/console/templates/metrics.html | Warm | approved |
| CPF-22 | internal/console/templates/metrics.html | Cold | approved |
| CPF-23 | internal/console/templates/metrics.html | Over 500 ms | approved |
| CPF-24 | internal/console/templates/metrics.html | Changes | approved |
| CPF-25 | internal/console/templates/metrics.html | Each change is timed from when the console has read the whole request to its first byte. Upload time does not count. The budget is 500 ms. | approved |
| CPF-26 | internal/console/templates/metrics.html | No changes measured since the console started. | approved |
| CPF-27 | internal/console/templates/metrics.html | The console has made <n> S3 requests since it started outside page requests and background jobs. | approved |

## Background jobs table

| id | file | text | status |
|---|---|---|---|
| CPF-28 | internal/console/templates/opparts.html | S3 requests | approved |
| CPF-29 | internal/console/templates/opparts.html | Average S3 requests | approved |
