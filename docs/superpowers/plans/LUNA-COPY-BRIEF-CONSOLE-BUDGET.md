# Copy review brief: the two-tier console budget (2026-10-28)

Paul delegated copy review for this work to you. You are the copy editor;
your edits will be applied as approved copy, verbatim.

Read `docs/superpowers/plans/2026-10-28-console-budget-copy.md` (10 rows, ids
CPF-20 to CPF-29). The draft text in each row is yours to change. The ids and
files are fixed. For context, the strings already on the page are in
`docs/superpowers/plans/2026-10-25-console-perf-copy.md` (CPF-1 to CPF-11:
"Console speed", "Route", "Requests", "Over 150 ms", "p50", "p95",
"S3 requests", "No requests measured since the console started.").

## Where the strings appear

Operator-only pages of the console. Only people who run the platform see
them. They know what a first byte, a percentile and an S3 request are, but
the words should still be plain. Many read these pages on a phone, where
only the first few columns show.

- The metrics page's Console speed section now has two tables.
  - The first is pages (GET and HEAD). CPF-20 is the sentence under the
    "Console speed" heading. It explains the two budgets: a request that
    made no S3 or box request before its first byte (served from memory and
    the console's own database) has 150 ms; one that made at least one has
    500 ms. 2,048 is how many recent requests the console remembers.
  - Its columns, in order: Route, CPF-21 (how many warm requests), "Over
    150 ms" (how many warm requests were over 150 ms), CPF-22 (how many cold
    requests), CPF-23 (how many cold requests were over 500 ms), p50, p95,
    S3 requests. On a phone only Route, "Over 150 ms", CPF-23 and p95 show,
    so those headings must make sense on their own.
  - The second table is changes: form posts and API writes (POST, PUT,
    PATCH, DELETE). CPF-24 is its heading. CPF-25 is the sentence under it:
    a change is timed from the moment the console has read the whole request
    to its first byte, so a slow upload does not count against the console,
    and the budget is 500 ms. Its columns: Route, Requests, CPF-23 (reused:
    how many changes were over 500 ms), p50, p95, S3 requests. CPF-26 shows
    instead of the table when nothing has been measured yet.
  - CPF-27 is the line under both tables: S3 requests the console made since
    it started that neither a page request nor a background job made (for
    example a cache filling itself). Background jobs now show their own S3
    requests on the jobs table. `<n>` is a whole number.
- The background jobs table on the Boxes page and the dashboard gains two
  columns, after Job, Status and Last ran, before Note. CPF-28 is the S3
  requests the job has made since the console started. CPF-29 is the
  average S3 requests per finished run of the job. Both hold a whole number.
  On a phone these columns are hidden.

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence instead.
- Plain words. No jargon a reader would not know. Short.
- Headings and labels in sentence case with a capital first letter.
- Human text only. If a string is not human text (a log line, a route
  pattern, a header name, a JSON key), flag it rather than edit it.
- Neutral names only (shop, example.com). Never a tenant's name.
- Keep every placeholder exactly (`<n>`).
- Do not change the facts a string states (2,048 requests, 150 ms, 500 ms,
  "since the console started", served from memory, S3 or a box, the whole
  request read). If a fact looks wrong or conflicts with another row, flag
  it, don't rewrite it.
- A column heading must stay short enough to scan.

## Output

Markdown, in this shape:

1. A table of changes only: `id | current | new | why` (a few words in why).
   Leave unchanged rows out. The `new` cell is the exact text to apply.
2. A list of flagged rows: `id | problem`.
3. One line of counts: how many rows you changed, flagged and left alone.
