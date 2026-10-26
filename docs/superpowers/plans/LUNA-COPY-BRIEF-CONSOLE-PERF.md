# Copy review brief: the Console speed table (delegated by Paul, 2026-10-25)

Paul delegated copy review for plan copy to you. You are the copy editor; your
edits will be applied as approved copy.

Read `docs/superpowers/plans/2026-10-25-console-perf-copy.md` (11 rows, ids
CPF-1 to CPF-11). The draft text in each row is yours to change. The ids and
files are fixed.

## Where the strings appear

The operator-only metrics page of the console (`metrics.html`). Only people who
run the platform see it. They know what a first byte, a percentile and an S3
request are, but the words should still be plain.

- CPF-1 and CPF-2: the heading and the one-sentence explanation of a new
  table placed under the existing box metrics. The table shows how fast the
  console starts answering each page. 2,048 is the number of recent requests
  the console remembers. 150 ms is the budget a page should meet.
- CPF-3 to CPF-7: the column headings. Route is the page's name, Requests is
  how many requests were measured, Over 150 ms is how many took longer than the
  budget, p50 and p95 are the median and 95th percentile times.
- CPF-8: shown instead of the table when nothing has been measured yet.
- CPF-9: how one time in a cell is written, `<n> ms`. `<n>` is a whole number
  of milliseconds.
- CPF-10 and CPF-11: a separate line under the table. CPF-10 is its label.
  CPF-11 is the sentence beside it. It counts S3 requests the console made
  that no page request caused (background work), since the console started.
  `<n>` is a whole number.

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence, and keep the new
  sentence lower case if the surrounding strings do that. Headings and labels
  here are in sentence case with a capital first letter, as drafted. Keep that
  style across the rows unless a row reads better otherwise.
- Plain words. No jargon a reader would not know. Short.
- Human text only. If a string is not human text (a log line, a route pattern,
  a header name, a JSON key), flag it rather than edit it.
- Neutral names only (shop, example.com). Never a tenant's name.
- Keep every placeholder exactly (`<n>`).
- Do not change meaning or the facts a string states (2,048 requests, 150 ms,
  "since the console started"). If a fact looks wrong or conflicts with
  another row, flag it, don't rewrite it.
- Keep CPF-6 and CPF-7 as column headings readers can scan. If you change
  them, say why.

## Output

Markdown, in this shape:

1. A table of changes only: `id | current | new | why` (a few words in why).
   Leave unchanged rows out.
2. A list of flagged rows: `id | problem`.
3. One line of counts: how many rows you changed, flagged and left alone.
