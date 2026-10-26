# Copy review brief: console navigation deck (delegated by Paul, 2026-10-25)

Paul delegated copy review for plan copy to you. You are the copy editor; your
edits will be applied as approved copy.

Read `docs/superpowers/plans/2026-10-25-console-ux-nav-copy.md` (44 rows, ids
NAV-C01 to NAV-C66, with gaps). The `new` column is yours to change. The ids,
`where` and `checked by` columns are fixed. For what the strings are for, read
Part 1 of `docs/superpowers/specs/2026-10-25-console-ux-perf-design.md`
(sections 1.1 to 1.4 and 1.6; ignore 1.5).

## What the change is

The console (the web app people use to manage their apps) is getting a flatter
navigation. One tab bar per app, with these tabs: Overview, Running, Releases,
Logs, Errors, Availability, Analytics, Settings.

- Deployments and Release history become one tab called Releases. It has a
  "What's next" callout, a "Live now" section (what should run and what does
  run, plus a Roll back button), and a "Versions" list with Older versions and
  Newer versions links. Channels, canaries and tags sit in a closed fold at
  the bottom.
- The Instances tab becomes Running. Its Restart button becomes "Restart app".
- App Settings gets two sections, Placement and Errors and analytics. The
  Advanced section goes.
- Account pages (Apps, Trash, New account) get a small eyebrow line above the
  heading. `<name>` is the account's name.
- Help text that points at another tab or section now names it.

An app can have one release channel or several. Apps with one channel never
see the words "channel", "promote" or the promotion ladder, so the text that
all apps see must not use them.

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence. Page text starts the
  new sentence with a capital, as drafted. The `old` column holds em dashes
  because it quotes the old text; do not copy them, and do not edit `old`.
- Plain words. No jargon a reader would not know. Short. Say what to do next.
- Neutral names only (shop, example.com). Never a tenant's name.
- Human text only. If a string is not human text (a log line, a route
  pattern, a header name, a JSON key, an error fragment), flag it rather than
  edit it.
- Keep every placeholder exactly (`<n>`, `<app>`, `<name>`), every `<a>` and
  `</a>` boundary where it is, and every backticked command exactly. Keep
  `**on**` as bold.
- Do not change meaning or the facts a string states. If a fact looks wrong or
  conflicts with another row, flag it, do not rewrite it.
- NAV-C26 and NAV-C28 must not use the words "Promote", "edge" or "ladder",
  because apps with one channel hide that vocabulary.
- Tab and section labels stay short nouns (NAV-C01 to C04, C10, C21, C22, C29
  to C33, C40, C41, C50, C60 to C63). Change one only if it is wrong, and say
  why.
- A row whose `new` is `(removed)` or starts `(removed` is a string that goes.
  Leave it alone.

## One question to answer

On the Logs, Errors, Availability and Analytics tabs, a row of filter controls
sits above the list: a search box, a level or channel select, a Follow button
and so on. Each control has a text label. The plan's default is to keep the
label visible beside its control on one line (for example "Level" then the
select). The alternative is to stack the label above the control, as Logs does
today.

Which should it be? Answer in the flags list with the id `Q-LOGS-LABELS`, one
line: "beside" or "stacked", and one short reason. NAV-C50 (the new Logs level
label, "Level") is the string this affects.

## Output

Markdown, in this shape:

1. A table of changes only: `ID | current | new | why` (a few words in why).
   Leave unchanged rows out. "current" is the deck's `new` text.
2. A list of flagged rows: `id | problem` (fact conflict, not human text,
   placeholder unclear), plus the `Q-LOGS-LABELS` answer.
3. One line of counts: how many rows you changed, flagged and left alone.
