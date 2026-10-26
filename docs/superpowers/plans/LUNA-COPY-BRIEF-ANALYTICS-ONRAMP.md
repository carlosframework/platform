# Copy review brief: analytics on-ramp deck (delegated by Paul, 2026-10-26)

Paul delegated copy review for plan copy to you. You are the copy editor; your
edits will be applied as approved copy. This is round 1 of at most three; a
round with no fact problem ends the review.

Read `docs/superpowers/plans/2026-10-26-analytics-onramp-copy.md` (28 rows,
ids AN-C01 to AN-C41, with gaps). The `new` column is yours to change. The
ids, `where` and `checked by` columns are fixed. The deck's own "What the
strings are for" section says what each group of strings does. The plan is
`docs/superpowers/plans/2026-10-26-analytics-onramp.md`.

## What the change is

CARLOS is a hosting platform. Its console is the web app people use to manage
their apps; `carlos` is its command line. Analytics counts page views at the
edge (the server in front of the app), with no JavaScript, no cookie and no
stored IP. Until now it was off unless an owner turned it on in Settings.

- The app's Analytics tab, when analytics is off, gets a one-click
  "Turn on analytics" button for owners. Members (non-owners) see a line
  saying an owner can turn it on.
- The Create an app form gets an analytics checkbox, ticked from the
  account's default. Owners can also make their choice the account default.
  The account default applies to every app without its own setting, existing
  apps included, so the note beside that button must say so.
- New accounts start with analytics on. Existing accounts keep what they had.
  Two settings pages and the CLI docs said "off until you turn it on", which
  is no longer true for new accounts.
- `carlos apps create` gets `--analytics` and `--no-analytics`.

## House rules (Paul's, all binding)

- No em dashes, ever. Use a full stop and a new sentence. The `old` column may
  hold old text; do not copy its punctuation, and do not edit `old`.
- Plain words. No jargon a reader would not know. Short. Say what to do next.
- Neutral names only (shop, example.com). Never a tenant's name.
- Human text only. If a string is not human text (a log line, a route
  pattern, a header name, a JSON key, an error fragment), flag it rather than
  edit it.
- Keep every placeholder exactly (`<app>`, `<state>`, `<count>`), every `<a>`
  and `</a>` boundary where it is, and every command and flag exactly
  (`carlos analytics --app <app> --set-count <count>`, `--analytics`,
  `--no-analytics`).
- CLI flag help (AN-C30, AN-C31) and CLI errors (AN-C34 to AN-C36) start with
  a lower-case letter, as Go's flag and error conventions want. Page text
  starts with a capital.
- Button labels (AN-C03, AN-C14) stay short verb phrases.
- Do not change meaning or the facts a string states. If a fact looks wrong or
  conflicts with another row, flag it, do not rewrite it. In particular the
  facts in AN-C15 (the account default covers existing apps without their own
  setting), AN-C17 (nothing was created) and AN-C21/AN-C22/AN-C40 (new
  accounts start with it on) are true and must stay.
- A row whose `new` is `(removed)` is a string that goes. Leave it alone.

## Output

Markdown, in this shape:

1. A table of changes only: `ID | current | new | why` (a few words in why).
   Leave unchanged rows out. "current" is the deck's `new` text.
2. A list of flagged rows: `id | problem` (fact conflict, not human text,
   placeholder unclear), or "Flagged rows: none."
3. One line of counts: how many rows you changed, flagged and left alone.
