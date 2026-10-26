# Copy pass brief: carlos apps region (branch app-region-set)

You are reviewing user-facing strings for a hosting platform's CLI, console
and docs. Paul, the owner, delegated this review to you. Apply his house
rules and return improved strings.

The feature: an app has a stored **region**, the place its NEW instances
start when a create names no region. Until now it could only be set when the
app was created. `carlos apps region --app <x>` now shows it, and `--set
<code>` changes it; the console's app Settings > General page has a small
Region control that does the same. The deck with every string, its id, kind
and placeholders is `docs/superpowers/notes/copy-app-region-set.md`.

## House rules

- Plain words, short sentences, no jargon, no marketing tone, no
  exclamation marks.
- No em dashes or en dashes used as dashes. Where you would use one, end the
  sentence with a full stop and start a separate sentence that **continues
  in lower case**, the way Go error strings and this CLI write. Paul's own
  example: "could not provision the store — re-run `carlos store create` to
  resume" becomes "could not provision the store. re-run `carlos store
  create` to resume". If the second half is a bare command with no verb,
  give it a verb. Semicolons are fine; the rule is about em dashes.
- Casing by kind:
  - **door refusals, CLI lines, CLI refusals, the usage line, the flag help
    and the activity row**: lower case at the start (a placeholder that
    starts the string is fine) and after every full stop, and no full stop
    at the very end. The newest approved CLI strings read this way, for
    example "default size for %s set to %s. instances with their own size
    are unchanged". Command names, flag names, `Trash` (a page name) and
    environment variable names keep their own spelling.
  - **flash, browser sentence, form label, button, help paragraph** and
    **docs**: ordinary sentence case with full stops, as the surrounding
    console and docs text has. Still no em dashes.
  - AR-38 is a help paragraph inside the CLI's usage text: keep its
    indentation and line breaks (`<br>`), and the lower-case style of the
    usage text around it.
- Keep every placeholder (`%s`) and their order. Go cannot reorder them. If
  a placeholder must move, say so in Flags instead.
- Leave flag names (`--set`, `--app`, `--account`, `--account-id`,
  `--console`, `--region`), command names (`carlos apps region`, `carlos
  apps place`, `carlos apps list`, `carlos deploy`, `carlos move`, `carlos
  auth login --console <url>`) and environment variable names exactly as
  they are.
- Do not name the product. Use neutral examples only (`shop`, `hello`,
  `uk`, `ie`); never a real customer.
- Human text only. Log lines and JSON keys are out of scope and not listed.

## Facts that must stay true

- The region is ONLY the default for the app's new instances. Changing it
  moves nothing: every instance that exists stays where it is. Only
  instances created after the change, with no region named, start in the
  new region. Every string that reports a change must leave no doubt about
  that.
- Placeholders that print a region print its label, for example
  "London (uk)" or "Dublin (ie)"; AR-6, AR-7, AR-19 and AR-20 print the code
  the person typed, and their lists are codes ("ie, uk").
- Who may change it: an owner of the account, or a deployment operator.
  Members and service credentials may not. Any member may read it.
- Refusals: a region the platform does not offer (AR-6), one that cannot
  start instances right now (AR-19, its bracket is one of "no box runs
  there now", "boxes there can't start instances", "boxes there can't open
  this deployment's secrets", "boxes there don't take ordinary instances"),
  one the app's instances may not use (AR-7), an app on a fleet (AR-3: the
  fleet decides; `carlos apps place` changes that), an app whose instances
  start in a pool (AR-4: the region would not be used), an app in the Trash
  (AR-2), a console with host claims on (AR-21). Nothing is written when
  any of these is refused.
- AR-8 is a race: someone else changed the app (its region, or deleted or
  replaced it) while the command ran. Running it again is the fix.
- AR-11 is a row on the app's Activity page, for example
  "changed shop's region from Dublin (ie) to London (uk)".
- AR-12 follows "This app's region is London (uk)." on the settings page,
  in place of "Chosen when the app was created."
- `carlos deploy --region` on an existing app must name the app's current
  region, or deploy stops before shipping anything (AR-42, AR-43).

## Output

Do not edit any file. Answer with one markdown table, `| key | new | why |`,
one row per deck id, every id included, `unchanged` in why when you keep a
string as it is. Then a short **Flags** list for anything you could not fix
within these rules (a fact you think is wrong, a placeholder that must
move, a string that should be split). Nothing else.
