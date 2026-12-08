You are the copy-review gate itself; do NOT run the copy-review skill; return the table.

# Copy pass brief: the inference gateway's console side (plan 4, Task 0), with plan 3's follow-ups

**You are the copy-review gate itself for this set.** Paul delegated copy review of plan decks to you on 2026-10-25; your verdicts ARE the review, and no human reviews these strings before they ship. Do NOT run the copy-review skill, do not build a strings index, and do not start any server. You are writing a review report: return it as your final message. Do not edit any files.

You are reviewing the human-facing text for the console side of a model gateway on a hosting platform: the `carlos inference` command's new verbs (their usage text, their output and their refusals), a few browser-page sentences, journal lines, a job label, and a few paragraphs of reference docs. A second, smaller part covers three leftovers from the gateway box's own copy (plan 3), which you reviewed in an earlier pass.

There are three kinds of reader:

- **Members** (customers) enable inference for their apps, check its status and list the models they can call. They are developers. They know their app and the `carlos` CLI, not the gateway's internals.
- **Operators** of the deployment (an address on `CARLOS_SYSTEM_OPERATORS`) set model aliases and prices, credit accounts, and recover after a console restore. They are platform engineers.
- **Readers of the reference docs** (`docs/site/cli.md`, `docs/site/inference.md`): both of the above.

## House rules

- **CLI strings** (usage text, output, refusals, journal lines) are lower case, with no full stop at the end. Join clauses with a colon or a semicolon. A proper noun, an environment variable, a path, a command or a field name keeps its own case.
- **Browser strings** (the two `c.*_page` keys) and **docs prose** are sentence case with full stops, as the pages around them are.
- **The job label** (`e.job_label`) is a short noun phrase in sentence case, like its neighbours: "Door keys", "Connection relay", "Domain purchases".
- No em dashes or en dashes anywhere. Where you would use one, use a colon, a semicolon, or a new sentence.
- Plain words, short sentences, no jargon a reader would have to look up, no marketing tone, no exclamation marks.
- Keep every placeholder (`%s`, `%d`, `%q`, `%[1]s`) in the same order and count. Do not add new ones.
- No product name in CLI strings beyond command names (`carlos inference ...`). "The model provider" or "the vendor" is the upstream model vendor. Never name a vendor.
- Neutral examples only: `shop`, `api`, `worker` for apps, `shop.example.com` for routes, `inference.example.com`, `box-a1`, account ids like `k3x9a`, aliases `fast` and `deep`, vendor names `fast-vendor`, models `small-1` and `large-2`. No real customer or tenant names.
- Every refusal says what to do next, unless the fix is obvious from the refusal itself or is the operator's, not the reader's.
- Never echo a secret. No output may contain the app key (`cik1.` and what follows).
- **Fixed words.** Two lines are the design spec's own words and keep their wording: `d.drifted` (`bundle drifted: run disable then enable`) and `d.behind` (`console behind the bucket: run carlos inference authority recover`). Review them for layout only (where they sit in the status output). `b.unsignable` keeps its opening "the authority object cannot be signed:" (a ruling). `log.off_claim` must contain "inference publisher" and "host-claim console" (a test reads both).
- **The usage text** (`usage.inference`) extends text you approved for plan 3. Its first line and its last three entries (`restore confirm`, `serve`, `replicate`) are already approved and pinned byte for byte by a test: do not change them. Review only the new entries and the footer. Keep every line within 80 columns.

## Facts that must stay true

### Enabling, the key and the routes

- `carlos inference enable -app <app>` gives one app a key for the gateway. The console mints a random key, keeps only its hash, and writes it once, sealed, into the app's default config as the variable `CARLOS_INFERENCE` (base64 JSON with `url`, `key` and `identity`). The key is never shown, stored in clear or logged.
- The identity is `<account>:<app>:<incarnation>:<generation>`. The incarnation changes only on disable followed by enable; a repeated enable keeps everything and writes nothing.
- Each route of the app (a host the app serves, or a worker) picks up the key when the platform restarts it with the new config. A hibernating route picks it up when it next wakes. A route whose restart failed has the config but is not running it. A route whose box runs an older agent cannot report whether it took the key. A route that is a TCP address the platform does not own, and whose config does not opt into file delivery, cannot receive the key at all: `enable` refuses while such a route exists (fix: `carlos env exec-delivery file`).
- Enable and disable mint and retire a credential that spends money, so only a person signed in with `carlos login` can run them; an app or service credential is refused. `status -app` also accepts an admin credential. Account `status` and `models` need a person.
- **Disable** takes the key out of the console's list, publishes the list, and removes `CARLOS_INFERENCE` from the app's config. If removing the variable fails, the key is still retired and published; the console retries the removal every 5 minutes. The gateway stops accepting the key in one of three times:
  - bucket reachable: about 60 seconds, at the gateway's next read;
  - the gateway's bucket reads failing: at most 15 minutes, when its lease (its permission to keep serving without a fresh read) runs out;
  - a platform box replaying an older signed list over the newer one: at most one hour, when that older list expires.
- **Drift.** If `CARLOS_INFERENCE` in the app's config is no longer what the console wrote (a member ran `carlos secrets set`, say), the console cannot write the old key again: it keeps only a hash. It records when the drift began and reports it; the fix is disable, then enable, which issues a new key. `enable` on a drifted app refuses and changes nothing.
- While inference is enabled for an app, or its disable has not finished, the app cannot be renamed or moved to another account. After a finished disable it can; enabling again afterwards gives a new key.
- Moving an app onto a fleet (the customer's own boxes) with another secrets key is refused while `CARLOS_INFERENCE` is set, because a random key cannot be sealed again for the new boxes. The fix is disable, place the app, then enable.

### The deployment

- A deployment runs one gateway at most. `CONSOLE_INFERENCE_URL` (an `https://` origin such as `https://inference.example.com`) says it runs one; unset means it runs none. `CONSOLE_INFERENCE_BOX` names the box label of the gateway box.
- With no gateway (`CONSOLE_INFERENCE_URL` unset), only `enable` refuses. `disable` still works and answers "disabled, not yet published". Status and `models` still answer; status says the deployment runs no gateway.
- The console signs one list ("the authority object": every enabled app's key hash, the aliases, the prices, the account currencies and the last 90 days of credits) with its signing key (`CARLOS_RELEASE_KEY`) and writes it to the deployment bucket, every 15 minutes and after every change. Publishing needs the bucket, the signing key, the gateway box and the console's publishing lease (one console publishes at a time; the lease is shared with the console's policy writer).
- If a change is saved but publishing fails, the console's publisher retries every minute until it succeeds.
- A list the signer refuses (too large, or a setting it cannot sign) is not retried until a setting changes. Status shows the signer's reason.
- **Behind.** If the bucket holds a newer list than the console's database knows about, the console's database was restored (or a console move went wrong). The console then stops: it publishes nothing, refuses `enable` and new credits, and status says so. The gateway keeps serving the last list until it expires, at most one hour. The only way out is `carlos inference authority recover`. `disable` is still allowed while behind; it is published after `recover`, and the old list expires within an hour anyway.
- **Recover** (`carlos inference authority recover`, operator) is mandatory after any restore of `console.db` and after any console move, even if the console does not look behind (a replayed old list can hide a restore). Without `-confirm` it prints a plan and changes nothing. With `-confirm`: it retires every app's key (each app must be enabled again by its owner, and gets a new key; no key from before the restore ever works again); it imports account currencies and credit entries from the signed list in the bucket, matched by credit id; it signs aliases and prices as they stand in the console; it sets the revision past the bucket's and publishes. It refuses and changes nothing when an account's currency differs between the console and the signed list, or when one credit id has different contents on the two sides. A list in the bucket that does not verify is treated as none and overwritten. An expired list is still used, because its signature proves it.
- The gateway writes a heartbeat to the bucket about once a minute (at least every 10 minutes when nothing changes): each account's balance and currency, open grants, the credit ids it applied in the last 90 days, and any credits it refused. Status reads it on demand. A heartbeat counts as stale only when it is more than 15 minutes old. Status shows only the caller's own account.
- Status shows the time of the last `recover` and the time of the last restore it detected.
- Status shows the box label the gateway's heartbeat reports beside the label the console expects. With no expected label set, it lists the labels it finds in recent heartbeats (at most 10).

### Money

- Each account has one inference currency, `usd`, `eur` or `gbp`, fixed by its first credit and never changed. The first credit defaults to the account's billing currency; `-currency` overrides that on the first credit only. With neither, the first credit needs `-currency`.
- Credits are entries with a random 32-hex id. An amount has at most six decimal places, is not zero, and is at most 1,000,000 in either direction; a negative entry is a correction. The note is optional, at most 200 bytes of printable text.
- Credits are refused while the console is behind.
- The gateway applies each credit exactly once, by id. `credit` waits up to 2 minutes, polling every 5 seconds, then prints `applied` with the new balance, `refused` (the gateway refused it because its currency is not the account's; it is never applied), or `pending`. A pending credit is still saved and still published; the gateway applies it later. Account status lists credits the gateway has not applied within 90 days; older ones it can no longer report, so their state is unknown.
- Prices are per million tokens, in each currency, never converted. An alias with no price in an account's currency is invisible to that account. `cached input` defaults to the input price. `-vendor` sets what the vendor charges the operator, always in usd.
- An alias has a vendor (the adapter named in the gateway box's key file), the vendor's model id, an input cap (the largest prompt a request may send, in tokens, estimated from its size), a default number of output tokens (used when a request does not ask) and a cap on output tokens (a request asking for more is refused). A reasoning alias lists the efforts a request may ask for (`low`, `medium`, `high`) and needs `-reasoning-in-cap`: the operator's confirmation that the vendor counts reasoning tokens inside `max_completion_tokens`.
- `models` lists the aliases priced in the account's inference currency, or in its billing currency until a credit fixes one; with neither, it lists nothing and says so. It shows each alias's prices, its default and largest `max_completion_tokens`, and its reasoning efforts.
- Amounts print as six decimals, a space, and the currency code: `41.250000 eur`. Times print in UTC as `2026-11-30 14:02:11Z`.

### Grants

A grant (a task token's spending limit) is open, revoked or expired. There is no "closing" state. Account status counts open grants only.

## How the placeholders fill

- App names: `shop`. Account ids (sqids): `k3x9a`. Routes: `shop.example.com`. Box labels: `box-a1`. Aliases: `fast`. Currencies: `eur`. Credit ids: 32 hex characters. Revisions and counts: `%d`.
- `cli.needs_console`, `cli.needs_flag`: the verb (`enable`, `alias set`), then the flag (`-app`).
- `b.lease_held`: the other console's name, then a UTC time. `b.lease_held_no_owner`: a UTC time.
- `b.undeliverable`: the route. `b.keyless_fleet`: the fleet, the app, the fleet again.
- `b.currency_fixed`, `b.currency_unoffered`: a currency code. `b.amount_invalid`: the amount as typed.
- `b.alias_refused`: alias name, then the signer's rule in its own words (for example `model must be 1 to 128 characters`). `b.price_refused`: alias name, then the rule. `b.effort_unknown`: the effort as typed. `b.price_unknown_alias`: alias name.
- `b.recover_conflict`: account, console's currency, signed list's currency. `b.recover_clash`: credit id.
- `b.disabled_cleanup`: the config write's error. `b.unsignable`: the signer's reason, a rule name, never an id or a key.
- `c.place_stale`: `%[1]s` is the app, used twice. `c.fleet_stale_key`: no placeholder.
- `route.restart_failed`: the box agent's restart error. `status.cleanup_failing`: a UTC time, then the error.
- `box.same`: a label. `box.other`: the label seen, then the label expected. `box.unseen`: the expected label. `box.unset`: labels seen, comma-separated.
- `acct.heartbeat_value`: an age (`2 min`, `45 s`), then a box label. `acct.unknown`: a count. `app.adopted`: adopted routes, then all routes.
- `models.head`, `models.billing_standin`, `models.none_priced`: a currency code. `models.max_value`: default, then cap.
- `credit.saved`: credit id, amount with currency, account. `credit.applied`: balance with currency.
- `alias.saved`, `price.saved`, `price.vendor_saved`: alias name; `price.saved` adds a currency. `label.*` values below them are filled by the code.
- `recover.*_head`: a count; `recover.prices_head`: the price version. `recover.obj_bad`: the verification error. `recover.done`: the published revision. `recover.done_retired`, `recover.done_imported`: counts. `recover.publish_failed`: the error.
- `log.off`: one of the B refusal texts for a missing setting. `log.bad_url`, `log.bad_box`: the value as set, quoted. `log.unverifiable`: the verification error, then the revision it writes.
- `pub.done`: a revision.

## Strings

The CLI prints each refusal after the prefix `carlos inference <verb>: `; the approved text is what follows.

### A1. Usage and flag help

| key | where | current |
|---|---|---|
| `usage.alias` | `carlos inference alias` with no verb or a bad one | usage: carlos inference alias set <name> -vendor <v> -model <m> -input-cap <n> -max-tokens <n> -max-tokens-cap <n> [-reasoning -efforts <list> -reasoning-in-cap] |
| `usage.price` | `carlos inference price` with no verb or a bad one | usage: carlos inference price set -alias <a> (-currency <c> \| -vendor) -input <n> -output <n> [-cached-input <n>] |
| `usage.authority` | `carlos inference authority` with no verb or a bad one | usage: carlos inference authority recover [-confirm] |
| `usage.enable` | `enable` with a bad flag | usage: carlos inference enable -app <app> [-account <sqid\|name>] [-json] |
| `usage.disable` | `disable` with a bad flag | usage: carlos inference disable -app <app> [-account <sqid\|name>] [-json] |
| `usage.status` | `status` with a bad flag | usage: carlos inference status [-app <app>] [-account <sqid\|name>] [-json] |
| `usage.models` | `models` with a bad flag | usage: carlos inference models [-account <sqid\|name>] [-json] |
| `usage.credit` | `credit` with a bad flag | usage: carlos inference credit -account <sqid> -amount <n> [-currency <c>] [-note <text>] [-no-wait] |
| `flag.app` | `-app` help | the app's name |
| `flag.json` | `-json` help | print the console's answer as JSON |
| `flag.credit_account` | `credit -account` help | the account to credit, by its id |
| `flag.amount` | `-amount` help | amount in the account's currency, at most six decimal places; negative to correct an earlier credit |
| `flag.currency` | `credit -currency` help | usd, eur or gbp; only for an account's first credit (default: its billing currency) |
| `flag.note` | `-note` help | a note kept with the credit, at most 200 bytes |
| `flag.no_wait` | `-no-wait` help | do not wait for the gateway to apply the credit |
| `flag.vendor` | `alias set -vendor` help | the vendor that serves this alias, as named in the gateway's vendor key file |
| `flag.model` | `-model` help | the vendor's model id |
| `flag.input_cap` | `-input-cap` help | the largest prompt a request may send, in tokens |
| `flag.max_tokens` | `-max-tokens` help | output tokens a request gets when it does not ask for a number |
| `flag.max_tokens_cap` | `-max-tokens-cap` help | the most output tokens a request may ask for |
| `flag.reasoning` | `-reasoning` help | the model reasons; needs -efforts and -reasoning-in-cap |
| `flag.efforts` | `-efforts` help | reasoning efforts a request may ask for: low, medium, high, comma-separated |
| `flag.reasoning_in_cap` | `-reasoning-in-cap` help | confirm that the vendor counts reasoning tokens inside max_completion_tokens |
| `flag.price_alias` | `price set -alias` help | the alias to price |
| `flag.price_currency` | `price set -currency` help | the currency this price sells in: usd, eur or gbp |
| `flag.price_vendor` | `price set -vendor` help | set what the vendor charges you, in usd, instead of a selling price |
| `flag.input` | `-input` help | price per million input tokens |
| `flag.cached_input` | `-cached-input` help | price per million cached input tokens (default: the input price) |
| `flag.output` | `-output` help | price per million output tokens |
| `flag.confirm` | `authority recover -confirm` help | carry out the recovery; without it, only the plan is shown |

### A2. Output

| key | where | current |
|---|---|---|
| `enable.done` | enable, line 1 | inference enabled for %s |
| `enable.already` | enable on an enabled app, line 1 | inference is already enabled for %s; nothing changed |
| `label.identity` | row label | identity |
| `label.delivered` | row label | delivered |
| `enable.delivered_value` | value of `delivered` | CARLOS_INFERENCE, in the app's config |
| `enable.next` | enable, after the rows | each route picks up the key when the platform restarts it with the new config; a hibernating route waits until it wakes. to follow it, run: |
| `enable.next_cmd` | enable, last line | carlos inference status -app %s |
| `disable.done` | disable, line 1 | inference disabled for %s |
| `disable.already` | disable on a disabled app | inference is already disabled for %s; nothing changed |
| `disable.unset` | disable, last line | CARLOS_INFERENCE is removed from the app's config |
| `cutoff.title` | disable and app status, above the three rows | after a disable, the gateway stops accepting the key: |
| `cutoff.reachable` | first row label | bucket reachable |
| `cutoff.reachable_value` | first row value | in about 60 s, at its next read |
| `cutoff.failing` | second row label | bucket reads failing |
| `cutoff.failing_value` | second row value | within 15 min, when its lease runs out |
| `cutoff.replay` | third row label | an older list replayed |
| `cutoff.replay_value` | third row value | within 1 hour, when that list expires |
| `status.head_enabled` | app status, line 1 | inference for %s: enabled |
| `status.head_disabled` | app status, line 1 | inference for %s: disabled |
| `status.head_not_enabled` | app status, line 1 | inference for %s: not enabled |
| `status.enable_hint` | app status, not enabled, line 2 | to turn it on, run carlos inference enable -app %s |
| `status.turning_on` | app status, enable not finished | still turning on: the console finishes this within a few minutes |
| `status.turning_off` | app status, disable not finished | still turning off: the console finishes this within a few minutes |
| `status.cleanup_failing` | app status, the row's last config write failed | updating the app's config failed at %s: %s; the console retries every 5 minutes |
| `label.enabled_at` | row label | enabled at |
| `label.routes` | row label | routes |
| `route.adopted` | route state | adopted |
| `route.hibernating` | route state | hibernating: picks up the key when it wakes |
| `route.restart_failed` | route state | restart failed: %s |
| `route.pending` | route state | pending: not running with this key yet |
| `route.agent_too_old` | route state | cannot report: its box runs an older agent |
| `route.no_delivery` | route state | no delivery: this route cannot receive config files, so it cannot use the key |
| `status.no_routes` | app status, enabled with no routes | no routes yet; the key waits in the app's config for the first one |
| `label.gateway` | row label | gateway |
| `label.gateway_box` | row label | gateway box |
| `box.same` | value | %s, as expected |
| `box.other` | value, a warning | %s, but the console expects %s; the gateway serves nothing until they match |
| `box.unseen` | value | %s expected; no heartbeat from it yet |
| `box.unset` | value | not set (CONSOLE_INFERENCE_BOX); heartbeats seen from %s |
| `box.unset_none` | value | not set (CONSOLE_INFERENCE_BOX); no heartbeat seen |
| `label.published` | row label | published |
| `published.value` | value | revision %d at %s |
| `published.never` | value | nothing yet |
| `status.publish_owed` | app or account status, a publication is owed | not yet published; the console retries every minute |
| `status.behind_since` | under `d.behind` | behind since %s |
| `label.last_recover` | row label | last recover |
| `label.last_restore` | row label | last detected restore |
| `value.never` | value of `last recover` | never |
| `value.none_detected` | value of `last detected restore` | none |
| `acct.head` | account status, line 1 | inference for account %s |
| `label.currency` | row label | currency |
| `acct.currency_unset` | value of `currency` | not set yet; the first credit sets it |
| `label.balance` | row label | balance |
| `acct.balance_unknown` | value of `balance` | unknown: the gateway has not written a heartbeat yet |
| `acct.stale` | account status, a heartbeat more than 15 minutes old | the gateway's last heartbeat is over 15 minutes old, so these figures may be out of date |
| `label.open_grants` | row label | open grants |
| `label.heartbeat` | row label | heartbeat |
| `acct.heartbeat_value` | value | written %s ago by %s |
| `label.unapplied` | row label, followed by one credit id per line | not yet applied |
| `acct.unapplied_none` | value of `not yet applied` | none |
| `acct.unknown` | account status, under `not yet applied` | %d credits are older than 90 days; the gateway no longer reports them, so whether they were applied is unknown |
| `label.apps` | row label | apps |
| `app.adopted` | one app's summary | enabled, %d of %d routes adopted |
| `app.no_routes` | one app's summary | enabled, no routes yet |
| `app.disabled` | one app's summary | disabled |
| `app.changing` | one app's summary | changing; see carlos inference status -app for details |
| `app.drifted` | one app's summary | enabled, bundle drifted |
| `models.head` | models, line 1 | models priced in %s, per million tokens |
| `models.billing_standin` | models, line 2, when no credit has fixed the currency | the account has no inference currency yet; these are priced in its billing currency, %s, which its first credit uses by default |
| `models.col_model` | column heading | model |
| `models.col_input` | column heading | input |
| `models.col_cached` | column heading | cached |
| `models.col_output` | column heading | output |
| `models.col_max` | column heading | max tokens |
| `models.col_efforts` | column heading | reasoning |
| `models.max_value` | `max tokens` value | %d (cap %d) |
| `models.no_reasoning` | `reasoning` value | none |
| `models.no_currency` | models, no inference and no billing currency | no balance yet: once an operator credits this account, the models priced in its currency are listed here |
| `models.none_priced` | models, a currency with nothing priced | no models are priced in %s yet |
| `credit.saved` | credit, line 1 | saved credit %s: %s to account %s |
| `credit.waiting` | credit, line 2 | waiting up to 2 min for the gateway to apply it |
| `credit.applied` | credit, last line | applied: the balance is now %s |
| `credit.refused` | credit, last line | refused by the gateway: its currency is not the account's, so it is never applied |
| `credit.pending` | credit, last line after 2 min | pending: the gateway has not applied it yet; carlos inference status for the account lists it under not yet applied until it does |
| `alias.saved` | alias set, line 1 | alias %s saved |
| `label.vendor` | row label | vendor |
| `label.model` | row label | model |
| `label.input_cap` | row label | input cap |
| `alias.input_cap_value` | value | %d tokens |
| `label.max_tokens` | row label | max tokens |
| `alias.max_tokens_value` | value | %d by default, up to %d |
| `label.reasoning` | row label | reasoning |
| `alias.reasoning_value` | value | %s; counted inside max tokens |
| `alias.reasoning_none` | value | none |
| `price.saved` | price set, line 1 | price for %s in %s saved |
| `price.vendor_saved` | price set -vendor, line 1 | vendor cost for %s saved, in usd |
| `label.input` | row label | input |
| `label.cached_input` | row label | cached input |
| `label.output` | row label | output |
| `price.per_million` | value | %s per million tokens |
| `label.price_version` | row label | price version |
| `pub.done` | alias set, price set, credit -no-wait: last line | published: revision %d |
| `recover.plan_head` | recover dry run, line 1 | recover plan: nothing has changed yet |
| `label.bucket_rev` | row label | bucket revision |
| `label.console_rev` | row label | console revision |
| `label.publishes_as` | row label | publishes as |
| `label.signed_object` | row label | signed list |
| `recover.obj_verified` | value | verified |
| `recover.obj_none` | value | none in the bucket |
| `recover.obj_bad` | value | does not verify, so it is treated as none and overwritten: %s |
| `recover.retire_head` | section title | app keys it retires (%d); each owner must enable the app again: |
| `recover.import_head` | section title | credits it imports from the signed list (%d): |
| `recover.import_row` | one account's row value | %d credits, %s in total |
| `recover.accounts_head` | section title | account currencies it imports (%d): |
| `recover.aliases_head` | section title | aliases it signs as they stand (%d): |
| `recover.prices_head` | section title | prices it signs as they stand (version %s): |
| `recover.none` | under an empty section | none |
| `recover.run` | dry run, before the command | to recover, run: |
| `recover.confirm_cmd` | dry run, last line | carlos inference authority recover -confirm |
| `recover.done` | recover -confirm, line 1 | recovered: published revision %d |
| `recover.done_retired` | recover -confirm | %d app keys retired; tell each owner to run carlos inference enable -app <app> |
| `recover.done_imported` | recover -confirm | %d credits imported |
| `recover.publish_failed` | recover -confirm, publish failed | recovered, but publishing failed: %s; the console retries every minute |

### B. Refusals and door answers

The console's doors return these; the CLI prints them as they come.

| key | where | current |
|---|---|---|
| `b.no_gateway` | enable, 503; status line with no gateway | this deployment runs no inference gateway (CONSOLE_INFERENCE_URL is not set); ask the operator to set one up |
| `b.no_box` | enable, 503; status line | no gateway box is set (CONSOLE_INFERENCE_BOX), so the console publishes nothing; ask the operator to set it |
| `b.no_signing_key` | enable, 503 | this console has no signing key (CARLOS_RELEASE_KEY), so it cannot publish inference keys; ask the operator |
| `b.no_bucket` | enable and operator doors, 503 | no deployment bucket on this host; this console cannot serve inference |
| `b.behind_enable` | enable while behind, 409 | the console cannot enable inference until an operator runs carlos inference authority recover |
| `b.lease_held` | any write, 503 | another console (%s) publishes inference for this deployment until %s; use that console, or try again after that |
| `b.lease_held_no_owner` | any write, 503 | another console publishes inference for this deployment until %s; try again after that |
| `b.lease_unavailable` | any write, 503 | could not take the publishing lease; try again |
| `b.lease_lost` | any write, 503 | this console lost the publishing lease during the change; run carlos inference status to see what was saved before you retry |
| `b.undeliverable` | enable, 409 | route %s is a TCP address the platform does not own, and its config does not use file delivery, so it cannot receive the key; turn on file delivery with carlos env exec-delivery file first |
| `b.no_seal_key` | enable, 503 | this console has no secrets key (CARLOS_SECRETS_PUBKEY), so it cannot deliver an inference key and will not mint one |
| `b.keyless_fleet` | enable, 409 | %s has no secrets key, so the console cannot deliver an inference key to %s; run carlos fleets secrets-key %s <pubkey> |
| `b.not_enabled` | disable with no row, 404 | inference is not enabled for %s |
| `b.no_app` | enable, the app was trashed meanwhile, 404 | %s is not a live app; restore it from the trash first |
| `b.not_operator` | operator doors, 403 | inference credits, aliases, prices and recovery need a system operator (CARLOS_SYSTEM_OPERATORS) |
| `b.unknown_account` | credit, 404 | no such account |
| `b.currency_needed` | credit, 400 | this account has no inference currency and no billing currency; add -currency usd, eur or gbp |
| `b.currency_fixed` | credit, 409 | this account's inference currency is already %s and cannot change; leave out -currency |
| `b.currency_unoffered` | credit or price set, 400 | %s is not offered; use usd, eur or gbp |
| `b.amount_invalid` | credit or price set, 400 | %s is not an amount: use a number with at most six decimal places |
| `b.amount_zero` | credit, 400 | the amount must not be zero |
| `b.amount_too_large` | credit, 400 | the amount must be between -1000000 and 1000000 |
| `b.note_invalid` | credit, 400 | the note must be at most 200 bytes of printable text |
| `b.alias_refused` | alias set, 400 | alias %s refused: %s; nothing was saved |
| `b.reasoning_needs_cap` | alias set, 400; also the CLI before any request | -reasoning needs -reasoning-in-cap: confirm that the vendor counts reasoning tokens inside max_completion_tokens |
| `b.effort_unknown` | alias set, 400 | reasoning effort %s is not one of low, medium, high |
| `b.price_refused` | price set, 400 | price for %s refused: %s; nothing was saved |
| `b.price_unknown_alias` | price set, 404 | no alias named %s; create it with carlos inference alias set first |
| `b.recover_conflict` | recover, 409, after the plan | recover refused: account %s has currency %s in the console and %s in the signed list; nothing changed |
| `b.recover_clash` | recover, 409, after the plan | recover refused: credit %s differs between the console and the signed list; nothing changed |
| `b.saved_retry` | alias set, price set, credit: saved, publish failed, 202 | saved; publishing failed, and the console retries every minute |
| `b.enabled_unpublished` | enable: delivered, publish failed or behind, 202 | enabled, not yet published: the gateway accepts the key once the console publishes; carlos inference status shows when |
| `b.disabled_cleanup` | disable: published, config removal failed, 202 | disabled, but removing CARLOS_INFERENCE from the app's config failed: %s; the key is retired either way, and the console retries the removal every 5 minutes |
| `b.disabled_unpublished` | disable while behind or with no gateway, 202 | disabled, not yet published: the gateway's current list expires within an hour, so the key stops working by then at the latest |
| `b.unsignable` | status line; publisher's failed run | the authority object cannot be signed: %s; the console tries again when a setting changes |

### CLI-side refusals (before any request)

| key | where | current |
|---|---|---|
| `cli.needs_console` | any verb in bucket mode or signed out | carlos inference %s needs a console; unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then set CARLOS_CONSOLE or run carlos login |
| `cli.needs_flag` | a required flag is missing | carlos inference %s needs %s |
| `cli.alias_needs_name` | alias set with no name | alias set needs the alias name first: carlos inference alias set <name> -vendor <v> ... |
| `cli.price_one_of` | price set with both or neither | price set needs -currency or -vendor, not both |

### C. Rename, move and fleet lines

| key | where | current |
|---|---|---|
| `c.rename_page` | browser rename page, the error shown | Inference is on for this app, or still turning off, so it cannot be renamed. Run carlos inference disable, wait until carlos inference status shows it disabled, then rename. Enabling it again afterwards gives the app a new key. |
| `c.move_page` | browser move page, after "Could not move the record. Nothing changed." | Inference is on for this app, or still turning off, so it cannot move to another account. Run carlos inference disable, wait until carlos inference status shows it disabled, then move it. Enabling it again afterwards gives the app a new key. |
| `c.err` | the store's refusal, printed by the operator tool `console move-app` | inference is enabled for this app, or its disable has not finished; run carlos inference disable and wait for it to finish first |
| `c.place_stale` | appended to the refusal of `carlos apps place` onto a fleet with another key, when CARLOS_INFERENCE is one of the values | CARLOS_INFERENCE cannot be sealed again: run carlos inference disable --app %[1]s, run this command again, then carlos inference enable --app %[1]s |
| `c.fleet_stale_key` | `carlos fleets secrets-key`, after the list of values the boxes cannot open, when CARLOS_INFERENCE is listed | for CARLOS_INFERENCE, run carlos inference disable --app <app>, then carlos inference enable --app <app>; the app gets a new key |

(`c.place_stale` and `c.fleet_stale_key` join existing sentences that use `--app`; keep `--app` there.)

### D. The spec's two status lines (layout only)

| key | where | current |
|---|---|---|
| `d.drifted` | app status, right under line 1 | bundle drifted: run disable then enable |
| `d.drifted_since` | app status, under `d.drifted` | CARLOS_INFERENCE in the app's config is not the key the console wrote; drifted since %s |
| `d.behind` | app and account status, right under line 1; credit 409 | console behind the bucket: run carlos inference authority recover |

### E. The job label

| key | where | current |
|---|---|---|
| `e.job_label` | the console's jobs page, the publisher's row | Inference publishing |

### Journal lines (console log)

| key | where | current |
|---|---|---|
| `log.off_claim` | publisher at start on a host-claim console | inference publisher: off on a host-claim console |
| `log.off` | publisher at start, a setting missing | inference publisher: off: %s |
| `log.bad_url` | console start | CONSOLE_INFERENCE_URL %q is not an https origin with no path; inference stays off |
| `log.bad_box` | console start | CONSOLE_INFERENCE_BOX %q is not a valid box label; inference stays off |
| `log.unverifiable` | publisher | inference publisher: the list in the bucket does not verify (%s); overwriting it at revision %d |

### Plan 3 follow-ups (the gateway box)

These replace text from your plan 3 pass that a later fix made wrong.

| key | where | current |
|---|---|---|
| `env.dir_store` | `serve`, `replicate` and `replicate -flush` refusal on a box whose only store is `CARLOS_DEPLOYMENT_DIR` (until now it reused `env.no_store`, which says neither variable is set) | CARLOS_DEPLOYMENT_DIR is set but CARLOS_DEPLOYMENT_BUCKET is not; the gateway needs a deployment bucket and does not run on a directory store |
| `flush.check` | `replicate -flush` (the replicator unit's stop step) error, when the replica's copy matches the final write but fails the same check a restore runs (until now it reused `ensure.check`, whose "restore again" reads oddly at stop time) | the replica's copy failed its check, so a restore from it would be refused: %s; delete nothing; start both units, then stop them again |

Facts for these two: the gateway now refuses a directory store outright (`CARLOS_DEPLOYMENT_DIR` with no bucket), because its replica and heartbeats would sit in a shared tree it cannot write. The bucket wins if both are set. `flush.check`'s `%s` is the check's error. When `-flush` fails, the replicator unit's `Result` is not `success`, and the documented restore procedure tells the operator to delete nothing, start both units, fix the cause, and stop them again (step 2). A failed check means the replica's latest copy would not restore; the local database is intact.

## The usage text (`usage.inference`)

Printed by `carlos inference -h` and on a bad verb. Keep the first line and the last three entries exactly as they are.

```text
usage: carlos inference <command>

  enable -app <app>
      give an app a key to call models; it arrives as CARLOS_INFERENCE in
      the app's config
  disable -app <app>
      retire the app's key and remove CARLOS_INFERENCE from its config
  status [-app <app>]
      the account's balance and apps, or one app's key and routes
  models
      the models your account can call, with prices per million tokens
  credit -account <sqid> -amount <n> [-currency <c>] [-note <text>]
      operator: add credit to an account and wait for the gateway to apply
      it
  alias set <name> -vendor <v> -model <m> -input-cap <n> -max-tokens <n>
      -max-tokens-cap <n> [-reasoning -efforts <list> -reasoning-in-cap]
      operator: add or change a model alias
  price set -alias <a> (-currency <c> | -vendor) -input <n> -output <n>
      [-cached-input <n>]
      operator: set an alias's price per million tokens, or its vendor cost
  authority recover [-confirm]
      operator: after a console restore or move, retire every app key and
      publish again; without -confirm, show the plan only
  restore confirm [-accept <fingerprint>]
      show what a new or restored database holds; with -accept, let the
      gateway serve it (as root, on the gateway box)
  serve
      run the gateway; carlos-inference.service runs this, not you
  replicate [-flush]
      run the gateway's replicator; carlos-inference-litestream.service
      runs this, and -flush as its stop step, not you

enable, disable, status and models also take -account <sqid|name> and
-json. credit, alias, price and authority need a system operator
(CARLOS_SYSTEM_OPERATORS).
```

## The output layouts

State first, then label and value pairs. Labels sit in a column; values that run past column 80 wrap with a hanging indent. Check each at 80 columns. Warnings (the D lines, `box.other`, `acct.stale`, a failed route) print in the warning colour on a terminal; the words are the same without colour.

**enable** (new key):

```text
inference enabled for shop
  identity    k3x9a:shop:9f2c4e1a0b3d5c7e:4a1b2c3d4e5f6a7b
  delivered   CARLOS_INFERENCE, in the app's config
each route picks up the key when the platform restarts it with the new
config; a hibernating route waits until it wakes. to follow it, run:
  carlos inference status -app shop
```

**disable:**

```text
inference disabled for shop
after a disable, the gateway stops accepting the key:
  bucket reachable        in about 60 s, at its next read
  bucket reads failing    within 15 min, when its lease runs out
  an older list replayed  within 1 hour, when that list expires
CARLOS_INFERENCE is removed from the app's config
```

**app status**, state 1, enabled and every route adopted:

```text
inference for shop: enabled
  identity        k3x9a:shop:9f2c4e1a0b3d5c7e:4a1b2c3d4e5f6a7b
  enabled at      2026-11-30 14:02:11Z
  routes
    shop.example.com        adopted
    api.shop.example.com    adopted
  gateway         https://inference.example.com
  gateway box     box-a1, as expected
  published       revision 412 at 2026-11-30 14:15:03Z
after a disable, the gateway stops accepting the key:
  bucket reachable        in about 60 s, at its next read
  bucket reads failing    within 15 min, when its lease runs out
  an older list replayed  within 1 hour, when that list expires
```

The other six states change only these lines:

- state 2, a route hibernating: `    api.shop.example.com    hibernating: picks up the key when it wakes`
- state 3, a route whose restart failed: `    api.shop.example.com    restart failed: exit status 1`
- state 4, drifted: right under line 1, `bundle drifted: run disable then enable`, then `CARLOS_INFERENCE in the app's config is not the key the console wrote; drifted since 2026-11-30 16:40:00Z`
- state 5, console behind: right under line 1, `console behind the bucket: run carlos inference authority recover`, then `behind since 2026-11-30 16:41:00Z`; the rows gain `last recover  never` and `last detected restore  2026-11-30 16:41:00Z`
- state 6, no gateway: `inference for shop: not enabled`, then `this deployment runs no inference gateway (CONSOLE_INFERENCE_URL is not set); ask the operator to set one up`; no gateway, box or published rows
- state 7, config cleanup failing (a disable whose config removal keeps failing): `inference for shop: disabled`, `still turning off: the console finishes this within a few minutes`, `updating the app's config failed at 2026-11-30 16:45:00Z: bundle unreadable; the console retries every 5 minutes`

**account status:**

```text
inference for account k3x9a
  currency          eur
  balance           41.250000 eur
  open grants       3
  heartbeat         written 2 min ago by box-a1
  not yet applied   3f9a0c1d2e4b5a6978c1d2e3f4a5b6c7
                    7d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a
  2 credits are older than 90 days; the gateway no longer reports them, so
  whether they were applied is unknown
  apps
    shop            enabled, 2 of 2 routes adopted
    api             enabled, no routes yet
    worker          disabled
  gateway           https://inference.example.com
  gateway box       box-a1, as expected
  last recover      never
  last detected restore   none
```

With a heartbeat more than 15 minutes old, `the gateway's last heartbeat is over 15 minutes old, so these figures may be out of date` prints right under line 1.

**models:**

```text
models priced in eur, per million tokens
  model   input      cached     output      max tokens         reasoning
  fast    0.150000   0.075000   0.600000    4096 (cap 16384)   none
  deep    1.250000   0.125000   10.000000   8192 (cap 65536)   low,medium,high
```

**credit:**

```text
saved credit 3f9a0c1d2e4b5a6978c1d2e3f4a5b6c7: 25.000000 eur to account k3x9a
waiting up to 2 min for the gateway to apply it
applied: the balance is now 66.250000 eur
```

**alias set:**

```text
alias deep saved
  vendor        fast-vendor
  model         large-2
  input cap     100000 tokens
  max tokens    8192 by default, up to 65536
  reasoning     low, medium, high; counted inside max tokens
published: revision 413
```

**price set:**

```text
price for fast in eur saved
  input           0.150000 per million tokens
  cached input    0.075000 per million tokens
  output          0.600000 per million tokens
  price version   12
published: revision 414
```

**authority recover**, dry run:

```text
recover plan: nothing has changed yet
  bucket revision     412
  console revision    398
  publishes as        413
  signed list         verified
app keys it retires (2); each owner must enable the app again:
  k3x9a   shop
  p7q2m   api
credits it imports from the signed list (2):
  k3x9a   2 credits, 30.000000 eur in total
  p7q2m   1 credits, 5.000000 usd in total
account currencies it imports (1):
  zz81c   eur
aliases it signs as they stand (2):
  fast    fast-vendor small-1, max tokens 4096 (cap 16384)
  deep    fast-vendor large-2, max tokens 8192 (cap 65536), reasoning
          low, medium, high
prices it signs as they stand (version 12):
  fast    eur      input 0.150000   cached 0.075000   output 0.600000
  fast    vendor   input 0.100000   cached 0.050000   output 0.400000
to recover, run:
  carlos inference authority recover -confirm
```

Confirmed:

```text
recovered: published revision 413
2 app keys retired; tell each owner to run carlos inference enable -app <app>
2 credits imported
```

## Docs text (section F, new text only)

The reference page `docs/site/cli.md` already has a `### carlos inference` section for the gateway box (you approved it for plan 3). This text goes under that heading, after its first paragraph and before the box commands. It covers only what is new: the member and operator verbs, `recover` as a required step, and a pointer to the inference guide. Lines may be rewrapped.

````markdown
```sh
carlos inference enable -app shop
carlos inference status -app shop
carlos inference models
carlos inference disable -app shop
```

`enable` gives an app a key for the gateway. The key arrives in the app's config as `CARLOS_INFERENCE`, and each route picks it up when the platform restarts it with the new config. `status -app` shows which routes run the current key. `status` on its own shows the account's inference currency, its balance, its open grants and any credits the gateway has not applied yet. `models` lists the models your account can call, with their prices per million tokens in the account's currency and each model's default and largest `max_completion_tokens`. `disable` retires the key: the gateway refuses it within about a minute, and `disable` prints how long it can take when the gateway cannot read the bucket. The [inference guide](inference.md) explains how an app calls the gateway.

`enable`, `disable`, `models` and `status` without `-app` need you signed in as yourself with `carlos login`; an app or service credential is refused. `status -app` also accepts an admin credential.

While inference is enabled for an app, the app cannot be renamed or moved to another account. Disable it first and wait for `status` to show it disabled. Enabling it again afterwards gives the app a new key.

If `status` prints `bundle drifted: run disable then enable`, the app's `CARLOS_INFERENCE` was changed outside the console, for example with `carlos secrets set`. The console keeps only a hash of the key, so it cannot write the old key again. Disable and enable the app to issue a new one.

**Operator commands.** These need an address on `CARLOS_SYSTEM_OPERATORS`.

```sh
carlos inference alias set fast -vendor fast-vendor -model small-1 -input-cap 100000 -max-tokens 4096 -max-tokens-cap 16384
carlos inference price set -alias fast -currency eur -input 0.15 -output 0.60
carlos inference price set -alias fast -vendor -input 0.10 -output 0.40
carlos inference credit -account k3x9a -amount 25 -note "first top-up"
```

`alias set` defines a model name that apps can ask for and the vendor model behind it. A reasoning model also needs `-reasoning`, `-efforts` and `-reasoning-in-cap`, which confirms that the vendor counts reasoning tokens inside `max_completion_tokens`. `price set` sets what an alias costs per million tokens in one currency; with `-vendor`, it records what the vendor charges you, in usd. An alias with no price in an account's currency is invisible to that account.

`credit` adds an entry to an account's balance; a negative amount corrects an earlier one. The first credit fixes the account's inference currency, which never changes afterwards: by default it is the account's billing currency, or the one `-currency` names. `credit` waits up to two minutes for the gateway to apply the entry and prints the new balance. If it prints `pending`, the credit is saved and the gateway applies it later.

**After a console restore or move.** Run `carlos inference authority recover` after any restore of `console.db` and after any console move. This step is required. A console that finds a newer list in the bucket than its own database knows about publishes nothing, refuses `enable` and new credits, and `status` prints `console behind the bucket: run carlos inference authority recover`. The gateway keeps serving the last published list for at most an hour, then stops. Run `recover` even if the console does not look behind: a replayed old list can hide a restore.

Without `-confirm`, `recover` prints its plan and changes nothing: the apps whose keys it retires, the credits and account currencies it imports from the signed list in the bucket, and the aliases and prices it signs as they stand. With `-confirm`, it retires every app key, imports those entries and publishes. No key from before the restore works again, so tell each listed app's owner to run `carlos inference enable` again. `recover` refuses, and changes nothing, if an account's currency or a credit differs between the console and the signed list.
````

And one sentence added to the inference guide, `docs/site/inference.md`, at the start of "What your app receives", before "Enabling inference for an app adds one config variable, `CARLOS_INFERENCE`.":

```markdown
Turn it on for an app with `carlos inference enable -app <app>`.
```

## Plan 3 follow-up: two passages of `docs/site/cli.md`, as they stand

Both sit in the gateway box part of the `### carlos inference` section. Review them as written now.

The directory paragraph:

```markdown
**A box with `CARLOS_DEPLOYMENT_DIR`.** The gateway needs a deployment bucket. It does not run on a box whose deployment uses a directory instead.
```

Step 5 of "Moving the gateway to another box" (step 6, after it, sets `CONSOLE_INFERENCE_BOX` and moves the `A` record):

```markdown
5. On the new box, add the registry route row the edge fronts the gateway with, for `inference.<domain>`: address `127.0.0.1:8470`, kind `service`, unit `carlos-inference.service`, hibernation off. Check that the row is there before you move the `A` record.
```

Step 5 must keep these exact phrases, which a test reads: `registry route row`, `127.0.0.1:8470`, ``kind `service` ``, ``unit `carlos-inference.service` ``, `hibernation off`, and ``move the `A` record`` after them. Facts: the edge on the gateway box fronts the gateway through a route row in the box's registry; nothing writes that row automatically, so the operator adds it on the new box before public traffic moves there.

## Answer

Return, in this order:

1. A Markdown table with columns `key`, `new`, `why` for every key in every Strings table above (A1, A2, B, CLI-side, C, D, E, journal, plan 3 follow-ups), `new` equal to `current` where no change is needed, and `why` one line.
2. The usage text, improved, in a fenced block.
3. Any change to the output layouts, one line each (the words come from the table; this is for order and alignment).
4. The docs text (section F), improved, in full, and the one inference guide sentence.
5. The two plan 3 docs passages, improved.
6. A section `Flags` listing only what Paul must decide: a fact in the text that conflicts with the facts above, a fact you could not verify, or a placeholder whose filling is unclear. Do not list style choices there.

Do not edit any files.
