# Copy pass brief: billing problems and billing configuration (plans 6a)

You are reviewing user-facing strings for a hosting console (the carlos platform). Paul, the owner, delegated this review to you. Apply his house rules and return improved strings.

Every string here is read by a deployment operator, not by a customer. The operator runs the console, keeps its billing configuration, and settles billing problems by hand in the Stripe Dashboard.

## House rules

- No em dashes or en dashes used as dashes. Where you would use one, end the sentence with a full stop and start a new one.
- Plain words, short sentences, no jargon, no marketing tone, no exclamation marks.
- Strings whose key starts `cli.` or `door.` are entirely lower case (variable names, flag names and command names keep their own spelling), with no full stop at the very end. A string with a line break keeps its line breaks.
- Keep every placeholder (`%s`, `%d`, `%q`) and its order.
- Do not name the product. Naming Stripe, the billing provider, is fine.
- Leave flag names (`-id`, `-note`, `-all`), command names (`carlos billing problems`, `carlos billing close`, `carlos auth login --console <url>`), variable names (`CARLOS_BILLING`, `CARLOS_DEPLOYMENT_BUCKET`, `CARLOS_DEPLOYMENT_DIR`) and the words `problems | close` in the usage text exactly as they are.
- Facts that must stay true:
  - billing is off unless the console's `CARLOS_BILLING` is set;
  - a problem can be closed only once the subscription is no longer live at Stripe: the operator cancels it there first;
  - closing a problem needs a note saying what the operator did in Stripe, given with `-note`; the console cannot see refunds, so the note is the record;
  - `carlos billing` works only through a console, never in direct bucket mode;
  - a price book is never edited in place: changing one means a new version;
  - a configuration error names the variable that is wrong, never its value.

## How the strings appear

Door strings come back from the console and the CLI prints them after `billing: `. Examples:

- `door.off`: `billing: billing is off on this deployment. set CARLOS_BILLING on the console to turn it on`
- `door.still_live`: `billing: the subscription is still live at the provider. cancel it there, then close the problem`
- `cli.problems_line` is not a string under review. A problem prints as `12  bab  unrecognised  sub_1Abc  2026-10-25 12:00  price price_9 is not in the price map`.
- `cli.closed`: `problem 12 closed`
- `start.config_invalid` is a fatal log line when the console starts: `console: billing configuration invalid: CARLOS_STRIPE_SECRET_KEY`. Keep the `console: ` prefix.
- `start.book_edited`: `console: price book 2026-11-01-v1 changed without a new version`. Keep the `console: ` prefix.
- `usage.billing` is one line in `carlos help`, after a 16-character command column: `  billing         billing problems the console could not settle: problems | close`. Keep it under 60 characters.
- Flag help (`cli.flag_*`) prints under the flag in `carlos billing close -h`.

## Strings

| key | current |
|---|---|
| `door.off` | billing is off on this deployment. set CARLOS_BILLING on the console to turn it on |
| `door.still_live` | the subscription is still live at the provider. cancel it there, then close the problem |
| `door.note_required` | say what you did in stripe with -note |
| `door.closed` | this problem is already closed |
| `door.provider_down` | the billing provider did not answer. try again in a minute |
| `door.failed` | could not read or save billing problems. try again |
| `cli.usage` | usage: carlos billing problems [-all] \| close -id N -note "..." |
| `cli.flag_all` | include closed problems |
| `cli.flag_id` | the problem to close, from carlos billing problems |
| `cli.flag_note` | what you did in stripe. it is kept with the problem |
| `cli.note_required` | say what you did in stripe with -note |
| `cli.id_required` | say which problem to close with -id |
| `cli.no_problems` | no open billing problems |
| `cli.closed` | problem %d closed |
| `cli.needs_console` | carlos billing works through a console, and this shell is in direct bucket mode<br>(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). billing is kept by the console.<br>unset the store env and run: carlos auth login --console \<url\> |
| `start.config_invalid` | console: billing configuration invalid: %s |
| `start.book_edited` | console: price book %s changed without a new version |
| `usage.billing` | billing problems the console could not settle: problems \| close |

(`<br>` in `cli.needs_console` is a line break. Keep the breaks where they are.)

## Answer

Return a Markdown table with columns `key`, `new`, `why` for every key, `new` equal to `current` where no change is needed. Write `<br>` for a line break. Then a section `Flags` for anything Paul must decide. Do not edit any files.
