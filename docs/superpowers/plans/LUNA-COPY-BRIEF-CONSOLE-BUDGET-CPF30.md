# Copy check brief: one string, CPF-30 (2026-10-28)

Paul delegated copy review for this work to you. Your wording is applied
verbatim.

A reviewer found a factual error in CPF-20, the sentence under "Console
speed" on the operator-only metrics page
(`docs/superpowers/plans/2026-10-28-console-budget-copy.md`). It says "the
last 2,048 page requests", but the console keeps its last 2,048 measured
requests of every method (pages and changes together), and the table shows
the page requests (GET and HEAD) among them. Changes can push page requests
out of the 2,048.

CPF-30 replaces CPF-20. Draft:

> This page shows the time to first byte for page requests among the last 2,048 measured requests. Warm requests make no S3 or box requests before the first byte. They use memory and the console database and have a 150 ms budget. Cold requests make at least one S3 or box request before the first byte and have a 500 ms budget.

Only the first sentence changes; the rest is CPF-20 as you approved it. Keep
the facts: page requests among the last 2,048 measured requests, warm 150 ms,
cold 500 ms, S3 or box.

House rules: no em dashes ever (a full stop and a new sentence instead);
plain words; short; sentence case.

Reply with only one line: the exact final text of CPF-30, then a second line
starting "why:" with a few words. If the draft is already right, return it
unchanged.
