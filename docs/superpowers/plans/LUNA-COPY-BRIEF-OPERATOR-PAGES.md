# Copy review brief: the operator pages (delegated by Paul, 2026-10-26)

Paul delegated copy review for plan copy to you. You are the copy editor; your
edits will be applied as approved copy.

Read these three files:

- `docs/superpowers/plans/2026-10-25-operator-pages-copy.md` (153 rows, ids
  OPS-1 to OPS-153). The `text` column is yours to change. The ids and the
  `file` column are fixed. The `file` cell's note in parentheses says where a
  string shows, or which background job a label is for.
- `docs/superpowers/specs/2026-10-25-console-ux-perf-design.md`, sections 3.2
  to 3.5, for what each page is for.
- `/home/paulca/.cache/tmp/console-ux-perf/.superpowers/brainstorm/2160157-1792951277/content/fleet-dashboard.html`,
  the dashboard mockup Paul approved. Its names and numbers are made up.

## What the change is

The console is the web app people use to manage their apps. Its operator
pages (under `/fleet`) are for the few people who run the platform; nobody
else can see them. They are getting a proper shell: a bar across the top, a
rail down the side, and a new dashboard that answers Paul's question: how
many people use it, who is new, what happened lately, and is everything
running. The readers are operators. They know what a box, a region, a
background job and a storage request are, but the words should still be plain
and short.

- OPS-1 to OPS-19: the shell. The bar, the rail, and the search and paging
  parts shared by the list pages. OPS-8 to OPS-15 are the rail labels. They
  are also each page's heading.
- OPS-20 to OPS-82: the dashboard. A "needs attention" box at the top lists
  what is wrong, or says everything is running (OPS-21 to OPS-31). Then
  headline numbers (OPS-33 to OPS-45): a number, a short label, and a note
  beside it comparing with last week or this week. Then a chart of new
  people per day for 30 days, then four small tables: newest people, latest
  activity, boxes, background jobs.
- OPS-83 to OPS-102 and OPS-149 to OPS-153: one human label for each
  background job the console runs. The job's code name is in the `file` cell's
  note. Make each label say what the job does in two or three plain words.
  Do not copy the code name.
- OPS-103 to OPS-118: People and accounts. OPS-119 to OPS-136: Activity and
  its stored wording. OPS-137 to OPS-153: subheads and labels on the other
  pages.
- OPS-131 to OPS-136 are saved with each action when it happens. They read
  as a line in the activity feed, for example "Created the account shop" shown
  next to the person who did it.

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence, continuing in lower
  case where the record already does. The row `text` has none; do not add one.
- Plain words. Short. No jargon a reader would not know. Say what to do next
  where the string is a message.
- Neutral names only (shop, example.com). Never a tenant's name.
- Human text only. If a string is not human text (a log line, a route
  pattern, a job code name, a JSON key, an error fragment, a data value), flag
  it rather than edit it.
- Keep every placeholder exactly: `<n>`, `<box>`, `<age>`, `<brand>`,
  `<service>`, `<rule>`, `<job>`, `<kind>`, `<account>`, `<address>`,
  `<name>`, `<position>`. A placeholder is not renamed, dropped, added or
  moved to a place where it reads wrongly. `<n>` is a whole number of 2 or
  more wherever a singular row sits beside it (OPS-22 and OPS-23, OPS-29 and
  OPS-30, OPS-44 and OPS-45). Keep the singular and plural pairs as pairs.
- Rail and tab labels stay short nouns (OPS-8 to OPS-15, OPS-105, OPS-142,
  OPS-143). Change one only if it is wrong, and say why.
- Status words stay one word (OPS-72 to OPS-75, and OK, Failed, Not run yet
  in OPS-80 to OPS-82). They sit in a small pill.
- Table column headings stay one or two words.

## Keep the facts

Do not change what a string says, only how it is said. A rewrite must not
drop a condition, change what a number means, or swap one thing for a
neighbour. An earlier round rewrote a line and lost "when you make it live";
that is the failure to avoid. Check these in particular:

- OPS-34: the count is of people active in the last 30 days.
- OPS-35 to OPS-39 and OPS-41, OPS-42: each note compares this week with last
  week. "On last week" means the change compared with the week before.
  OPS-38 uses a true minus sign, not a hyphen; keep it.
- OPS-43 to OPS-45: deploys made today, and how many apps they covered.
- OPS-25: the fleet summary is the file the boxes publish; `<age>` is how old
  it is, written like "2 hours". The warning is that box readings may be
  stale.
- OPS-22 and OPS-23 say how many things need attention; each item below them
  is one of OPS-24 to OPS-31.
- OPS-50: the last label under the chart; the first label is the date.
- OPS-56: the word shown where a person has no account or an action has no
  app.
- OPS-70 and OPS-147: when the box last sent a report.
- OPS-108 to OPS-110: three filters on how recently a person was seen.
- OPS-126 and OPS-148: the filter line on Activity; OPS-148 is the account's
  name when that account has since been deleted.
- OPS-131 to OPS-136: who did what; `<address>` is the invited person's
  address, `<account>` and `<name>` are account names.

If a fact looks wrong or two rows conflict, flag it. Do not rewrite it.

## Output

Markdown, in this shape:

1. A table of changes only: `ID | current | new | why` (a few words in why).
   Leave unchanged rows out. "current" is the record's `text`.
2. A list of flagged rows: `id | problem` (fact conflict, not human text,
   placeholder unclear, scope question for Paul).
3. A line for each changed row that has a condition, number or comparison in
   it: `id | facts kept: yes`, or `no` with what moved.
4. One line of counts: how many rows you changed, flagged and left alone.
   The three add up to 153.
