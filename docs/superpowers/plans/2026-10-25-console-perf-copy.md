# Console perf: copy record

Every user-facing string plan 1 of the console perf work writes (spec
`2026-10-25-console-ux-perf-design.md`, Part 2): the Console speed table on
the operator-only metrics page and the S3 requests line. The gate is
`approved_console_perf_copy_test.go` at the repo root. It reuses the moves
gate's parser, so the format is the moves record's: one table per heading,
columns id, file, text, status.

The rules:

- A row is `pending` until it is approved. For this record Paul delegated the
  review to Luna (2026-10-25). Luna's text is applied here verbatim and the
  row becomes `approved`, with the note "approved by delegation to Luna,
  2026-10-25". Rows Luna flags go to Paul.
- No pending string reaches code or docs. The task that writes a row's text
  adds its id to `consolePerfCopyBuilt` in the gate in the same commit, and
  from then on the gate fails unless the row is `approved` and its text is in
  the file it names.
- In a Go file the text is one string literal, or one `fmt.Sprintf` format,
  equal to the row with a format verb where the row has a `<placeholder>`. In
  a template the text is in the file as written, with the placeholder
  replaced by the template's own action.
- A row names one file, the one the gate searches.
- A table cell holds one line.
- No em dashes. A full stop and a new sentence instead, continuing in lower
  case.
- Human text only. Log lines, route patterns, header names and JSON keys are
  not copy and have no row.
- Ids are not renumbered. Plan 2 adds rows from CPF-20.

Luna's review is `LUNA-COPY-REVIEW-CONSOLE-PERF.md` (2 rows changed, none
flagged, 9 left alone). Every row below is approved by delegation to Luna,
2026-10-25.

Placeholders: `<n>` a whole number. In CPF-9 it is a time in whole
milliseconds.

Retired 2026-10-28: the two-tier budget (`2026-10-28-console-budget-copy.md`)
replaced CPF-2 with CPF-20 and CPF-11 with CPF-27. Their rows stay below as
history; the gate no longer builds them.

## Console speed table (plan 1)

| id | file | text | status |
|---|---|---|---|
| CPF-1 | internal/console/templates/metrics.html | Console speed | approved |
| CPF-2 | internal/console/templates/metrics.html | How long the console took to send the first byte of each page over its last 2,048 requests. Pages should answer within 150 ms. | approved |
| CPF-3 | internal/console/templates/metrics.html | Route | approved |
| CPF-4 | internal/console/templates/metrics.html | Requests | approved |
| CPF-5 | internal/console/templates/metrics.html | Over 150 ms | approved |
| CPF-6 | internal/console/templates/metrics.html | p50 | approved |
| CPF-7 | internal/console/templates/metrics.html | p95 | approved |
| CPF-8 | internal/console/templates/metrics.html | No requests measured since the console started. | approved |
| CPF-9 | internal/console/perfspeed.go | <n> ms | approved |

## S3 requests (plan 1)

| id | file | text | status |
|---|---|---|---|
| CPF-10 | internal/console/templates/metrics.html | S3 requests | approved |
| CPF-11 | internal/console/templates/metrics.html | The console has made <n> S3 requests that no page request caused since it started. | approved |
