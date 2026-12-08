# Inference gateway, plan 4: approved console copy and docs text

Approved by delegated Luna pass per Paul's standing rule of 2026-10-24/25
(memory: large-copy-decks-delegated). The controller ruled that a delegated
Luna pass replaces the human copy-review server for plan 4 Task 0. Only the
strings Luna flags go back to Paul; this pass flagged none that needs him
(below).

Luna (gpt-6-luna) reviewed 206 keyed strings, the extended `carlos inference`
usage text, the output layouts, and the new docs text (section F) on
2026-12-01. The same pass covered plan 3's follow-ups (two strings and two
docs passages), recorded under "Follow-up" in
`docs/superpowers/notes/inference-box-copy.md`. Brief:
`docs/superpowers/specs/LUNA-COPY-BRIEF-INFERENCE-CONSOLE.md`; result,
unedited: `docs/superpowers/specs/LUNA-COPY-RESULT-INFERENCE-CONSOLE.md`.

Luna kept all 206 keyed strings as drafted; one carries a fact fix (below).
It changed three entries in the usage text and rewrote the section F docs
text; both are taken as Luna wrote them, the docs with the same fact fix. The layouts are as drafted, with Luna's two
alignment notes (below).

Tasks 2 and 4 to 9 use this text verbatim. The `task` column names the task
that creates each constant; later tasks reuse it. Pinning (preflight F15):
`internal/console/approved_inference_copy_test.go` (Task 2 creates it for C;
Tasks 4 to 8 add D, E, the journal lines and B), and the root package's
`approved_inference_copy_test.go` (Task 9) pins A. No em or en dashes.

Carried rulings this text holds: `models` prints each alias's max_tokens
default and cap (`models.max_value`); a heartbeat is stale only when it is
more than 15 minutes old (`acct.stale`); grants have no `closing` state
(account status counts open grants only); status shows the inference
currency (`label.currency`); the behind line names
`carlos inference authority recover` (`d.behind`). Preflight F5 gives
`b.unsignable`'s opening, F8 the no-gateway split, F24 `b.no_box`, F28
`credit.pending`.

## How the strings are used

- **CLI refusals and door answers** print after the leaf's prefix,
  `carlos inference <verb>: `. The door's JSON error text is printed as it
  comes.
- **With no gateway** (`CONSOLE_INFERENCE_URL` unset or invalid; preflight
  F8): `enable` answers 503 `b.no_gateway`; `disable` does its table write
  and var unset and answers 202 `b.disabled_unpublished`; app and account
  status answer 200 with `Gateway: ""` and print `b.no_gateway` as a line;
  `models` answers 200 from the tables.
- **Behind**: enable 409 `b.behind_enable`; credit 409 `d.behind`; disable
  202 `b.disabled_unpublished`; status prints `d.behind` right under line 1,
  then `status.behind_since`, and the `last recover` and
  `last detected restore` rows. The publisher's failed run carries `d.behind`.
- **Status lines from the deployment** (app and account status): `b.no_box`
  when `CONSOLE_INFERENCE_BOX` is unset, `b.unsignable` when the projection
  hash equals `unsignable_hash`, `status.publish_owed` when `publish_due > 0`.
- **Route states** (Task 8's first-match order): `no-delivery`
  `route.no_delivery`; `agent-too-old` `route.agent_too_old`; `pending`
  `route.pending`; `hibernating` `route.hibernating`; `restart-failed`
  `route.restart_failed`; `adopted` `route.adopted`.
- **App summary** in account status: `app.drifted` over `app.changing` over
  `app.adopted` or `app.no_routes`; `app.disabled` for a disabled, `done`
  row.
- **Rows not `done`**: `status.turning_on` (enabled) or `status.turning_off`
  (disabled); with `resume_error` set, `status.cleanup_failing` too.
- **The cut-off rows** (`cutoff.*`) are Task 8's `CutOff`, carried by the
  disable answer and app status, printed under `cutoff.title` in both.
- **Box label** (`label.gateway_box`): `box.same`, `box.other` (a warning),
  `box.unseen` (expected box set, no heartbeat), `box.unset` (labels from
  the bounded list), `box.unset_none`.
- **credit**: `credit.saved`, then `credit.waiting` and one of
  `credit.applied`, `credit.refused`, `credit.pending`. With `-no-wait`:
  `credit.saved`, then `pub.done`, or `b.saved_retry` on a 202.
- **alias set, price set**: the echo, then `pub.done`, or `b.saved_retry` on
  a 202.
- **recover**: the dry run prints the plan and `recover.run`,
  `recover.confirm_cmd`. A 409 prints the plan, then one `b.recover_conflict`
  or `b.recover_clash` line each. `-confirm` prints `recover.done`,
  `recover.done_retired`, `recover.done_imported`, or
  `recover.publish_failed`.
- **C**: `c.rename_page` and `c.move_page` come from `renameAdvice` and
  `moveAdvice` on `errInferenceEnabled` (the move page puts its own
  "Could not move the record. Nothing changed." first). `c.err` is
  `errInferenceEnabled`'s text, which `console move-app` prints.
  `c.place_stale` is appended to `staleSealedRefusal` when its vars include
  `CARLOS_INFERENCE`; `c.fleet_stale_key` follows `printFleetKeyStale`'s
  fix line when any app's minted list includes `CARLOS_INFERENCE`.
- **E and journal**: `e.job_label` is `jobLabels["StartInferencePublisher"]`.
  `log.off_claim` and `log.off` are the publisher's Off line; `log.bad_url`
  and `log.bad_box` are `applyInferenceConfig`'s; `log.unverifiable` is
  `publishInference`'s step 1 log.

## How the placeholders fill

- Every time is UTC, `2006-01-02 15:04:05Z`. Every amount is
  `inference.FormatMicro` (six decimals), a space and the currency code
  (`41.250000 eur`). Ages are whole minutes (`2 min`) or, under a minute,
  seconds (`45 s`).
- `cli.needs_console`, `cli.needs_flag`: the verb (`enable`, `alias set`),
  then the flag (`-app`).
- `b.lease_held`: the holder's name, then a time. `b.lease_held_no_owner`:
  a time. `b.undeliverable`: the route. `b.keyless_fleet`: fleet, app,
  fleet. `b.not_enabled`, `b.no_app`: the app.
- `b.currency_fixed`, `b.currency_unoffered`: a currency code.
  `b.amount_invalid`: the amount as sent.
- `b.alias_refused`, `b.price_refused`: the alias, then the validator's
  rule text with plan 2's `authority:` prefix stripped (it names a rule,
  never an id or a key). `b.effort_unknown`: the effort as sent.
  `b.price_unknown_alias`: the alias.
- `b.recover_conflict`: account, console currency, signed list currency.
  `b.recover_clash`: credit id. `b.disabled_cleanup`: the config write's
  error. `b.unsignable`: `unsignable_reason` (preflight F5).
- `c.place_stale`: `%[1]s` is the app, twice.
- `route.restart_failed`: the ack's `RestartError`.
  `status.cleanup_failing`: `resume_failed_at`, then `resume_error`.
  `d.drifted_since`: `drifted_at`. `status.behind_since`: `behind_since`.
- `box.same`, `box.unseen`: a label. `box.other`: label seen, then label
  expected. `box.unset`: labels seen, sorted, joined by `, `.
- `published.value`: revision, then time. `acct.heartbeat_value`: age, then
  box label. `acct.unknown`: `Unknown`. `app.adopted`: adopted routes, then
  all routes.
- `models.head`, `models.billing_standin`, `models.none_priced`: a currency
  code. `models.max_value`: `MaxTokensDefault`, then `MaxTokensCap`.
- `credit.saved`: id, amount with currency, account. `credit.applied`:
  balance with currency. `credit.pending`: the credit id (follow-up 2).
- `alias.saved`: alias. `alias.input_cap_value`: `input_cap`.
  `alias.max_tokens_value`: default, then cap. `alias.reasoning_value`:
  efforts joined by `, `. `price.saved`: alias, then currency.
  `price.vendor_saved`: alias. `price.per_million`: a `FormatMicro` value.
  `pub.done`: the revision.
- `recover.retire_head`, `recover.import_head`, `recover.accounts_head`,
  `recover.aliases_head`: counts. `recover.import_row`: count, then the sum
  with currency. `recover.prices_head`: `Prices.Version`, a string of digits
  (preflight F4). `recover.obj_bad`: the verification error. `recover.done`:
  the published revision. `recover.done_retired`, `recover.done_imported`:
  counts. `recover.publish_failed`: the error.
- `log.off`: the `inferenceConfigured` refusal text (`b.no_gateway`,
  `b.no_box`, `b.no_signing_key`, `b.no_bucket`). `log.bad_url`,
  `log.bad_box`: the value as set (`%q`). `log.unverifiable`: the
  verification error, then the revision it writes.

## A. The usage text, as approved (Task 9, `usage.inference`)

Task 9 replaces `inferencebox.UsageInference` and the `usage.inference`
block in `docs/superpowers/notes/inference-box-copy.md` with this text
together, so `TestApprovedUsageInference` still pins one text (preflight
F1). The first line and the last three entries are plan 3's, unchanged.
Each new branch (`alias`, `price`, `authority`) gets
`FallbackErr: usageFallback(<its usage.* string>)`; each leaf prints its
`usage.*` line on a bad flag.

```text
usage: carlos inference <command>

  enable -app <app>
      give an app a key to call models; it arrives as CARLOS_INFERENCE in
      the app's config
  disable -app <app>
      retire the app's key and remove CARLOS_INFERENCE from its config
  status [-app <app>]
      show the account's balance and apps, or one app's key and routes
  models
      list the models your account can call, with prices per million tokens
  credit -account <sqid> -amount <n> [-currency <c>] [-note <text>]
      operator: add credit to an account and wait for the gateway to apply
      it
  credit wait <id>
      operator: wait again for the gateway to apply a saved credit
  alias set <name> -vendor <v> -model <m> -input-cap <n> -max-tokens <n>
      -max-tokens-cap <n> [-reasoning -efforts <list> -reasoning-in-cap]
      operator: set a model name and its vendor model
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

## A. The output layouts, as approved (Task 9)

State first, then label and value pairs. Labels sit in a column; a value
that runs past column 80 wraps with a hanging indent to the value column.
Warnings (`d.*`, `box.other`, `acct.stale`, a failed or undeliverable
route) use the warning colour on a terminal. Luna's two layout notes are
taken: in account status, `last recover` and `last detected restore` align
with the other rows; in the recover dry run, every section's rows share one
indentation, and a long alias row wraps under the value column.

```text
inference enabled for shop
  identity    k3x9a:shop:9f2c4e1a0b3d5c7e:4a1b2c3d4e5f6a7b
  delivered   CARLOS_INFERENCE, in the app's config
each route picks up the key when the platform restarts it with the new
config; a hibernating route waits until it wakes. to follow it, run:
  carlos inference status -app shop
```

```text
inference disabled for shop
after a disable, the gateway stops accepting the key:
  bucket reachable        in about 60 s, at its next read
  bucket reads failing    within 15 min, when its lease runs out
  an older list replayed  within 1 hour, when that list expires
CARLOS_INFERENCE is removed from the app's config
```

App status, enabled and adopted:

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

The other six states (Task 9's `TestInferenceStatusOutputs`, one fixture
each):

- a route hibernating: its row reads `hibernating: picks up the key when it
  wakes`;
- a route whose restart failed: `restart failed: <RestartError>`;
- drifted: `d.drifted`, then `d.drifted_since`, right under line 1;
- console behind: `d.behind`, then `status.behind_since`, right under
  line 1; the rows gain `last recover` and `last detected restore`;
- no gateway: `inference for shop: not enabled`, then `b.no_gateway`; no
  gateway, box or published rows;
- config cleanup failing: `inference for shop: disabled`,
  `status.turning_off`, `status.cleanup_failing`.

Account status:

```text
inference for account k3x9a
  currency                eur
  balance                 41.250000 eur
  open grants             3
  heartbeat               written 2 min ago by box-a1
  not yet applied         3f9a0c1d2e4b5a6978c1d2e3f4a5b6c7
                          7d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a
  2 credits are older than 90 days; the gateway no longer reports them, so
  whether they were applied is unknown
  apps
    shop                  enabled, 2 of 2 routes adopted
    api                   enabled, no routes yet
    worker                disabled
  gateway                 https://inference.example.com
  gateway box             box-a1, as expected
  last recover            never
  last detected restore   none
```

A heartbeat more than 15 minutes old: `acct.stale` right under line 1.

```text
models priced in eur, per million tokens
  model   input      cached     output      max tokens         reasoning
  fast    0.150000   0.075000   0.600000    4096 (cap 16384)   none
  deep    1.250000   0.125000   10.000000   8192 (cap 65536)   low,medium,high
```

```text
saved credit 3f9a0c1d2e4b5a6978c1d2e3f4a5b6c7: 25.000000 eur to account k3x9a
waiting up to 2 min for the gateway to apply it
applied: the balance is now 66.250000 eur
```

```text
alias deep saved
  vendor        fast-vendor
  model         large-2
  input cap     100000 tokens
  max tokens    8192 by default, up to 65536
  reasoning     low, medium, high; counted inside max tokens
published: revision 413
```

```text
price for fast in eur saved
  input           0.150000 per million tokens
  cached input    0.075000 per million tokens
  output          0.600000 per million tokens
  price version   12
published: revision 414
```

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

```text
recovered: published revision 413
2 app keys retired; tell each owner to run carlos inference enable -app <app>
2 credits imported
```

## A. Approved strings: usage, flags, output and CLI-side refusals

`status`: `unchanged` is the draft, which Luna kept; `fact fix` is the
draft with one fact corrected after the pass (below).

| key | task | where | status | approved |
|---|---|---|---|---|
| `usage.alias` | 9 | `carlos inference alias` with no verb or a bad one | unchanged | usage: carlos inference alias set <name> -vendor <v> -model <m> -input-cap <n> -max-tokens <n> -max-tokens-cap <n> [-reasoning -efforts <list> -reasoning-in-cap] |
| `usage.price` | 9 | `carlos inference price` with no verb or a bad one | unchanged | usage: carlos inference price set -alias <a> (-currency <c> \| -vendor) -input <n> -output <n> [-cached-input <n>] |
| `usage.authority` | 9 | `carlos inference authority` with no verb or a bad one | unchanged | usage: carlos inference authority recover [-confirm] |
| `usage.enable` | 9 | `enable` with a bad flag | unchanged | usage: carlos inference enable -app <app> [-account <sqid\|name>] [-json] |
| `usage.disable` | 9 | `disable` with a bad flag | unchanged | usage: carlos inference disable -app <app> [-account <sqid\|name>] [-json] |
| `usage.status` | 9 | `status` with a bad flag | unchanged | usage: carlos inference status [-app <app>] [-account <sqid\|name>] [-json] |
| `usage.models` | 9 | `models` with a bad flag | unchanged | usage: carlos inference models [-account <sqid\|name>] [-json] |
| `usage.credit` | 9 | `credit` with a bad flag | unchanged | usage: carlos inference credit -account <sqid> -amount <n> [-currency <c>] [-note <text>] [-no-wait] |
| `flag.app` | 9 | `-app` help | unchanged | the app's name |
| `flag.json` | 9 | `-json` help | unchanged | print the console's answer as JSON |
| `flag.credit_account` | 9 | `credit -account` help | unchanged | the account to credit, by its id |
| `flag.amount` | 9 | `-amount` help | unchanged | amount in the account's currency, at most six decimal places; negative to correct an earlier credit |
| `flag.currency` | 9 | `credit -currency` help | unchanged | usd, eur or gbp; only for an account's first credit (default: its billing currency) |
| `flag.note` | 9 | `-note` help | unchanged | a note kept with the credit, at most 200 bytes |
| `flag.no_wait` | 9 | `-no-wait` help | unchanged | do not wait for the gateway to apply the credit |
| `flag.vendor` | 9 | `alias set -vendor` help | unchanged | the vendor that serves this alias, as named in the gateway's vendor key file |
| `flag.model` | 9 | `-model` help | unchanged | the vendor's model id |
| `flag.input_cap` | 9 | `-input-cap` help | unchanged | the largest prompt a request may send, in tokens |
| `flag.max_tokens` | 9 | `-max-tokens` help | unchanged | output tokens a request gets when it does not ask for a number |
| `flag.max_tokens_cap` | 9 | `-max-tokens-cap` help | unchanged | the most output tokens a request may ask for |
| `flag.reasoning` | 9 | `-reasoning` help | unchanged | the model reasons; needs -efforts and -reasoning-in-cap |
| `flag.efforts` | 9 | `-efforts` help | unchanged | reasoning efforts a request may ask for: low, medium, high, comma-separated |
| `flag.reasoning_in_cap` | 9 | `-reasoning-in-cap` help | unchanged | confirm that the vendor counts reasoning tokens inside max_completion_tokens |
| `flag.price_alias` | 9 | `price set -alias` help | unchanged | the alias to price |
| `flag.price_currency` | 9 | `price set -currency` help | unchanged | the currency this price sells in: usd, eur or gbp |
| `flag.price_vendor` | 9 | `price set -vendor` help | unchanged | set what the vendor charges you, in usd, instead of a selling price |
| `flag.input` | 9 | `-input` help | unchanged | price per million input tokens |
| `flag.cached_input` | 9 | `-cached-input` help | unchanged | price per million cached input tokens (default: the input price) |
| `flag.output` | 9 | `-output` help | unchanged | price per million output tokens |
| `flag.confirm` | 9 | `authority recover -confirm` help | unchanged | carry out the recovery; without it, only the plan is shown |
| `enable.done` | 9 | enable, line 1 | unchanged | inference enabled for %s |
| `enable.already` | 9 | enable on an enabled app, line 1 | unchanged | inference is already enabled for %s; nothing changed |
| `label.identity` | 9 | row label | unchanged | identity |
| `label.delivered` | 9 | row label | unchanged | delivered |
| `enable.delivered_value` | 9 | value of `delivered` | unchanged | CARLOS_INFERENCE, in the app's config |
| `enable.next` | 9 | enable, after the rows | unchanged | each route picks up the key when the platform restarts it with the new config; a hibernating route waits until it wakes. to follow it, run: |
| `enable.next_cmd` | 9 | enable, last line | unchanged | carlos inference status -app %s |
| `disable.done` | 9 | disable, line 1 | unchanged | inference disabled for %s |
| `disable.already` | 9 | disable on a disabled app | unchanged | inference is already disabled for %s; nothing changed |
| `disable.unset` | 9 | disable, last line | unchanged | CARLOS_INFERENCE is removed from the app's config |
| `cutoff.title` | 8 | disable and app status, above the three rows | unchanged | after a disable, the gateway stops accepting the key: |
| `cutoff.reachable` | 8 | first row label | unchanged | bucket reachable |
| `cutoff.reachable_value` | 8 | first row value | unchanged | in about 60 s, at its next read |
| `cutoff.failing` | 8 | second row label | unchanged | bucket reads failing |
| `cutoff.failing_value` | 8 | second row value | unchanged | within 15 min, when its lease runs out |
| `cutoff.replay` | 8 | third row label | unchanged | an older list replayed |
| `cutoff.replay_value` | 8 | third row value | unchanged | within 1 hour, when that list expires |
| `status.head_enabled` | 9 | app status, line 1 | unchanged | inference for %s: enabled |
| `status.head_disabled` | 9 | app status, line 1 | unchanged | inference for %s: disabled |
| `status.head_not_enabled` | 9 | app status, line 1 | unchanged | inference for %s: not enabled |
| `status.enable_hint` | 9 | app status, not enabled, line 2 | unchanged | to turn it on, run carlos inference enable -app %s |
| `status.turning_on` | 9 | app status, enable not finished | unchanged | still turning on: the console finishes this within a few minutes |
| `status.turning_off` | 9 | app status, disable not finished | unchanged | still turning off: the console finishes this within a few minutes |
| `status.cleanup_failing` | 9 | app status, the row's last config write failed | unchanged | updating the app's config failed at %s: %s; the console retries every 5 minutes |
| `label.enabled_at` | 9 | row label | unchanged | enabled at |
| `label.routes` | 9 | row label | unchanged | routes |
| `route.adopted` | 9 | route state | unchanged | adopted |
| `route.hibernating` | 9 | route state | unchanged | hibernating: picks up the key when it wakes |
| `route.restart_failed` | 9 | route state | unchanged | restart failed: %s |
| `route.pending` | 9 | route state | unchanged | pending: not running with this key yet |
| `route.agent_too_old` | 9 | route state | unchanged | cannot report: its box runs an older agent |
| `route.no_delivery` | 9 | route state | unchanged | no delivery: this route cannot receive config files, so it cannot use the key |
| `status.no_routes` | 9 | app status, enabled with no routes | unchanged | no routes yet; the key waits in the app's config for the first one |
| `label.gateway` | 9 | row label | unchanged | gateway |
| `label.gateway_box` | 9 | row label | unchanged | gateway box |
| `box.same` | 9 | value | unchanged | %s, as expected |
| `box.other` | 9 | value, a warning | unchanged | %s, but the console expects %s; the gateway serves nothing until they match |
| `box.unseen` | 9 | value | unchanged | %s expected; no heartbeat from it yet |
| `box.unset` | 9 | value | unchanged | not set (CONSOLE_INFERENCE_BOX); heartbeats seen from %s |
| `box.unset_none` | 9 | value | unchanged | not set (CONSOLE_INFERENCE_BOX); no heartbeat seen |
| `label.published` | 9 | row label | unchanged | published |
| `published.value` | 9 | value | unchanged | revision %d at %s |
| `published.never` | 9 | value | unchanged | nothing yet |
| `status.publish_owed` | 9 | app or account status, a publication is owed | unchanged | not yet published; the console retries every minute |
| `status.behind_since` | 9 | under `d.behind` | unchanged | behind since %s |
| `label.last_recover` | 9 | row label | unchanged | last recover |
| `label.last_restore` | 9 | row label | unchanged | last detected restore |
| `value.never` | 9 | value of `last recover` | unchanged | never |
| `value.none_detected` | 9 | value of `last detected restore` | unchanged | none |
| `acct.head` | 9 | account status, line 1 | unchanged | inference for account %s |
| `label.currency` | 9 | row label | unchanged | currency |
| `acct.currency_unset` | 9 | value of `currency` | unchanged | not set yet; the first credit sets it |
| `label.balance` | 9 | row label | unchanged | balance |
| `acct.balance_unknown` | 9 | value of `balance` | unchanged | unknown: the gateway has not written a heartbeat yet |
| `acct.stale` | 9 | account status, a heartbeat more than 15 minutes old | unchanged | the gateway's last heartbeat is over 15 minutes old, so these figures may be out of date |
| `label.open_grants` | 9 | row label | unchanged | open grants |
| `label.heartbeat` | 9 | row label | unchanged | heartbeat |
| `acct.heartbeat_value` | 9 | value | unchanged | written %s ago by %s |
| `label.unapplied` | 9 | row label, followed by one credit id per line | unchanged | not yet applied |
| `acct.unapplied_none` | 9 | value of `not yet applied` | unchanged | none |
| `acct.unknown` | 9 | account status, under `not yet applied` | unchanged | %d credits are older than 90 days; the gateway no longer reports them, so whether they were applied is unknown |
| `label.apps` | 9 | row label | unchanged | apps |
| `app.adopted` | 9 | one app's summary | unchanged | enabled, %d of %d routes adopted |
| `app.no_routes` | 9 | one app's summary | unchanged | enabled, no routes yet |
| `app.disabled` | 9 | one app's summary | unchanged | disabled |
| `app.changing` | 9 | one app's summary | unchanged | changing; see carlos inference status -app for details |
| `app.drifted` | 9 | one app's summary | unchanged | enabled, bundle drifted |
| `models.head` | 9 | models, line 1 | unchanged | models priced in %s, per million tokens |
| `models.billing_standin` | 9 | models, line 2, when no credit has fixed the currency | unchanged | the account has no inference currency yet; these are priced in its billing currency, %s, which its first credit uses by default |
| `models.col_model` | 9 | column heading | unchanged | model |
| `models.col_input` | 9 | column heading | unchanged | input |
| `models.col_cached` | 9 | column heading | unchanged | cached |
| `models.col_output` | 9 | column heading | unchanged | output |
| `models.col_max` | 9 | column heading | unchanged | max tokens |
| `models.col_efforts` | 9 | column heading | unchanged | reasoning |
| `models.max_value` | 9 | `max tokens` value | unchanged | %d (cap %d) |
| `models.no_reasoning` | 9 | `reasoning` value | unchanged | none |
| `models.no_currency` | 8 | models, no inference and no billing currency | unchanged | no balance yet: once an operator credits this account, the models priced in its currency are listed here |
| `models.none_priced` | 9 | models, a currency with nothing priced | unchanged | no models are priced in %s yet |
| `credit.saved` | 9 | credit, line 1 | unchanged | saved credit %s: %s to account %s |
| `credit.waiting` | 9 | credit, line 2 | unchanged | waiting up to 2 min for the gateway to apply it |
| `credit.applied` | 9 | credit, last line | unchanged | applied: the balance is now %s |
| `credit.refused` | 9 | credit, last line | unchanged | refused by the gateway: its currency is not the account's, so it is never applied |
| `credit.pending` | 9 | credit and credit wait, last line after 2 min; the wait door's message | follow-up 2 | pending: the gateway has not applied it yet; check again with carlos inference credit wait %s |
| `alias.saved` | 9 | alias set, line 1 | unchanged | alias %s saved |
| `label.vendor` | 9 | row label | unchanged | vendor |
| `label.model` | 9 | row label | unchanged | model |
| `label.input_cap` | 9 | row label | unchanged | input cap |
| `alias.input_cap_value` | 9 | value | unchanged | %d tokens |
| `label.max_tokens` | 9 | row label | unchanged | max tokens |
| `alias.max_tokens_value` | 9 | value | unchanged | %d by default, up to %d |
| `label.reasoning` | 9 | row label | unchanged | reasoning |
| `alias.reasoning_value` | 9 | value | unchanged | %s; counted inside max tokens |
| `alias.reasoning_none` | 9 | value | unchanged | none |
| `price.saved` | 9 | price set, line 1 | unchanged | price for %s in %s saved |
| `price.vendor_saved` | 9 | price set -vendor, line 1 | unchanged | vendor cost for %s saved, in usd |
| `label.input` | 9 | row label | unchanged | input |
| `label.cached_input` | 9 | row label | unchanged | cached input |
| `label.output` | 9 | row label | unchanged | output |
| `price.per_million` | 9 | value | unchanged | %s per million tokens |
| `label.price_version` | 9 | row label | unchanged | price version |
| `pub.done` | 9 | alias set, price set, credit -no-wait: last line | unchanged | published: revision %d |
| `recover.plan_head` | 9 | recover dry run, line 1 | unchanged | recover plan: nothing has changed yet |
| `label.bucket_rev` | 9 | row label | unchanged | bucket revision |
| `label.console_rev` | 9 | row label | unchanged | console revision |
| `label.publishes_as` | 9 | row label | unchanged | publishes as |
| `label.signed_object` | 9 | row label | unchanged | signed list |
| `recover.obj_verified` | 9 | value | unchanged | verified |
| `recover.obj_none` | 9 | value | unchanged | none in the bucket |
| `recover.obj_bad` | 9 | value | unchanged | does not verify, so it is treated as none and overwritten: %s |
| `recover.retire_head` | 9 | section title | unchanged | app keys it retires (%d); each owner must enable the app again: |
| `recover.import_head` | 9 | section title | unchanged | credits it imports from the signed list (%d): |
| `recover.import_row` | 9 | one account's row value | unchanged | %d credits, %s in total |
| `recover.accounts_head` | 9 | section title | unchanged | account currencies it imports (%d): |
| `recover.aliases_head` | 9 | section title | unchanged | aliases it signs as they stand (%d): |
| `recover.prices_head` | 9 | section title | unchanged | prices it signs as they stand (version %s): |
| `recover.none` | 9 | under an empty section | unchanged | none |
| `recover.run` | 9 | dry run, before the command | unchanged | to recover, run: |
| `recover.confirm_cmd` | 9 | dry run, last line | unchanged | carlos inference authority recover -confirm |
| `recover.done` | 9 | recover -confirm, line 1 | unchanged | recovered: published revision %d |
| `recover.done_retired` | 9 | recover -confirm | unchanged | %d app keys retired; tell each owner to run carlos inference enable -app <app> |
| `recover.done_imported` | 9 | recover -confirm | unchanged | %d credits imported |
| `recover.publish_failed` | 9 | recover -confirm, publish failed | unchanged | recovered, but publishing failed: %s; the console retries every minute |
| `cli.needs_console` | 9 | any verb in bucket mode or signed out | fact fix | carlos inference %s needs a console; unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then set CARLOS_CONSOLE or run carlos auth login |
| `cli.needs_flag` | 9 | a required flag is missing | unchanged | carlos inference %s needs %s |
| `cli.alias_needs_name` | 9 | alias set with no name | unchanged | alias set needs the alias name first: carlos inference alias set <name> -vendor <v> ... |
| `cli.price_one_of` | 9 | price set with both or neither | unchanged | price set needs -currency or -vendor, not both |

## B. Approved strings: refusals and door answers

| key | task | where | status | approved |
|---|---|---|---|---|
| `b.no_gateway` | 4 | enable, 503; status line with no gateway | unchanged | this deployment runs no inference gateway (CONSOLE_INFERENCE_URL is not set); ask the operator to set one up |
| `b.no_box` | 4 | enable, 503; status line | unchanged | no gateway box is set (CONSOLE_INFERENCE_BOX), so the console publishes nothing; ask the operator to set it |
| `b.no_signing_key` | 4 | enable, 503 | unchanged | this console has no signing key (CARLOS_RELEASE_KEY), so it cannot publish inference keys; ask the operator |
| `b.no_bucket` | 4 | enable and operator doors, 503 | unchanged | no deployment bucket on this host; this console cannot serve inference |
| `b.behind_enable` | 5 | enable while behind, 409 | unchanged | the console cannot enable inference until an operator runs carlos inference authority recover |
| `b.lease_held` | 5 | any write, 503 | unchanged | another console (%s) publishes inference for this deployment until %s; use that console, or try again after that |
| `b.lease_held_no_owner` | 5 | any write, 503 | unchanged | another console publishes inference for this deployment until %s; try again after that |
| `b.lease_unavailable` | 5 | any write, 503 | unchanged | could not take the publishing lease; try again |
| `b.lease_lost` | 5 | any write, 503 | unchanged | this console lost the publishing lease during the change; run carlos inference status to see what was saved before you retry |
| `b.undeliverable` | 5 | enable, 409 | unchanged | route %s is a TCP address the platform does not own, and its config does not use file delivery, so it cannot receive the key; turn on file delivery with carlos env exec-delivery file first |
| `b.no_seal_key` | 5 | enable, 503 | unchanged | this console has no secrets key (CARLOS_SECRETS_PUBKEY), so it cannot deliver an inference key and will not mint one |
| `b.keyless_fleet` | 5 | enable, 409 | unchanged | %s has no secrets key, so the console cannot deliver an inference key to %s; run carlos fleets secrets-key %s <pubkey> |
| `b.not_enabled` | 5 | disable with no row, 404 | unchanged | inference is not enabled for %s |
| `b.no_app` | 5 | enable, the app was trashed meanwhile, 404 | unchanged | %s is not a live app; restore it from the trash first |
| `b.not_operator` | 6 | operator doors, 403 | unchanged | inference credits, aliases, prices and recovery need a system operator (CARLOS_SYSTEM_OPERATORS) |
| `b.unknown_account` | 6 | credit, 404 | unchanged | no such account |
| `b.currency_needed` | 6 | credit, 400 | unchanged | this account has no inference currency and no billing currency; add -currency usd, eur or gbp |
| `b.currency_fixed` | 6 | credit, 409 | unchanged | this account's inference currency is already %s and cannot change; leave out -currency |
| `b.currency_unoffered` | 6 | credit or price set, 400 | unchanged | %s is not offered; use usd, eur or gbp |
| `b.amount_invalid` | 6 | credit or price set, 400 | unchanged | %s is not an amount: use a number with at most six decimal places |
| `b.amount_zero` | 6 | credit, 400 | unchanged | the amount must not be zero |
| `b.amount_too_large` | 6 | credit, 400 | unchanged | the amount must be between -1000000 and 1000000 |
| `b.note_invalid` | 6 | credit, 400 | unchanged | the note must be at most 200 bytes of printable text |
| `b.alias_refused` | 6 | alias set, 400 | unchanged | alias %s refused: %s; nothing was saved |
| `b.reasoning_needs_cap` | 6 | alias set, 400; also the CLI before any request | unchanged | -reasoning needs -reasoning-in-cap: confirm that the vendor counts reasoning tokens inside max_completion_tokens |
| `b.effort_unknown` | 6 | alias set, 400 | unchanged | reasoning effort %s is not one of low, medium, high |
| `b.price_refused` | 6 | price set, 400 | unchanged | price for %s refused: %s; nothing was saved |
| `b.price_unknown_alias` | 6 | price set, 404 | unchanged | no alias named %s; create it with carlos inference alias set first |
| `b.recover_conflict` | 7 | recover, 409, after the plan | unchanged | recover refused: account %s has currency %s in the console and %s in the signed list; nothing changed |
| `b.recover_clash` | 7 | recover, 409, after the plan | unchanged | recover refused: credit %s differs between the console and the signed list; nothing changed |
| `b.saved_retry` | 6 | alias set, price set, credit: saved, publish failed, 202 | unchanged | saved; publishing failed, and the console retries every minute |
| `b.enabled_unpublished` | 5 | enable: delivered, publish failed or behind, 202 | unchanged | enabled, not yet published: the gateway accepts the key once the console publishes; carlos inference status shows when |
| `b.disabled_cleanup` | 5 | disable: published, config removal failed, 202 | unchanged | disabled, but removing CARLOS_INFERENCE from the app's config failed: %s; the key is retired either way, and the console retries the removal every 5 minutes |
| `b.disabled_unpublished` | 5 | disable while behind or with no gateway, 202 | unchanged | disabled, not yet published: the gateway's current list expires within an hour, so the key stops working by then at the latest |
| `b.unsignable` | 4 | status line; publisher's failed run | unchanged | the authority object cannot be signed: %s; the console tries again when a setting changes |

## C. Approved strings: rename, move and fleet lines

Browser strings (`c.*_page`) are sentence case with full stops. `c.place_stale` and `c.fleet_stale_key` keep `--app` because they join sentences that use it.

| key | task | where | status | approved |
|---|---|---|---|---|
| `c.rename_page` | 2 | browser rename page, the error shown | unchanged | Inference is on for this app, or still turning off, so it cannot be renamed. Run carlos inference disable, wait until carlos inference status shows it disabled, then rename. Enabling it again afterwards gives the app a new key. |
| `c.move_page` | 2 | browser move page, after "Could not move the record. Nothing changed." | unchanged | Inference is on for this app, or still turning off, so it cannot move to another account. Run carlos inference disable, wait until carlos inference status shows it disabled, then move it. Enabling it again afterwards gives the app a new key. |
| `c.err` | 2 | the store's refusal, printed by the operator tool `console move-app` | unchanged | inference is enabled for this app, or its disable has not finished; run carlos inference disable and wait for it to finish first |
| `c.place_stale` | 2 | appended to the refusal of `carlos apps place` onto a fleet with another key, when CARLOS_INFERENCE is one of the values | unchanged | CARLOS_INFERENCE cannot be sealed again: run carlos inference disable --app %[1]s, run this command again, then carlos inference enable --app %[1]s |
| `c.fleet_stale_key` | 2 | `carlos fleets secrets-key`, after the list of values the boxes cannot open, when CARLOS_INFERENCE is listed | unchanged | for CARLOS_INFERENCE, run carlos inference disable --app <app>, then carlos inference enable --app <app>; the app gets a new key |

## D. Approved strings: the spec's two status lines

`d.drifted` and `d.behind` are spec §6.2 and §12 word for word; Luna reviewed their layout only.

| key | task | where | status | approved |
|---|---|---|---|---|
| `d.drifted` | 5 | app status, right under line 1 | unchanged | bundle drifted: run disable then enable |
| `d.drifted_since` | 8 | app status, under `d.drifted` | unchanged | CARLOS_INFERENCE in the app's config is not the key the console wrote; drifted since %s |
| `d.behind` | 4 | app and account status, right under line 1; credit 409 | unchanged | console behind the bucket: run carlos inference authority recover |

## E. Approved strings: the job label and the journal lines

`log.off_claim` contains "inference publisher" and "host-claim console", which `claimLogWorkerProbe` reads.

| key | task | where | status | approved |
|---|---|---|---|---|
| `e.job_label` | 4 | the console's jobs page, the publisher's row | unchanged | Inference publishing |
| `log.off_claim` | 4 | publisher at start on a host-claim console | unchanged | inference publisher: off on a host-claim console |
| `log.off` | 4 | publisher at start, a setting missing | unchanged | inference publisher: off: %s |
| `log.bad_url` | 4 | console start | unchanged | CONSOLE_INFERENCE_URL %q is not an https origin with no path; inference stays off |
| `log.bad_box` | 4 | console start | unchanged | CONSOLE_INFERENCE_BOX %q is not a valid box label; inference stays off |
| `log.unverifiable` | 4 | publisher | unchanged | inference publisher: the list in the bucket does not verify (%s); overwriting it at revision %d |

## F. The docs text, as approved (Task 9)

Preflight F3: only new text. Plan 3 already published the management
plane, the Pi block, the 7.5-minute note, retries, pseudonyms,
cross-region prompts and the retention claim in `docs/site/inference.md`;
they are not repeated.

Under `### carlos inference` in `docs/site/cli.md`, after its first
paragraph and before the box commands. Lines may be rewrapped; words may
not change.

````markdown
```sh
carlos inference enable -app shop
carlos inference status -app shop
carlos inference models
carlos inference disable -app shop
```

`enable` gives an app a key for the gateway. The key is added to the app's config as `CARLOS_INFERENCE`. Each route picks it up when the platform restarts it with the new config. A hibernating route gets it when it wakes. `status -app` shows which routes are running with the current key. `status` shows the account's inference currency, balance, open grants, and credits the gateway has not applied. `models` lists the models the account can call, their prices per million tokens in that currency, and each model's default and maximum `max_completion_tokens`. `disable` retires the key. The gateway stops accepting it within about a minute when it can read the bucket; if it cannot, `disable` shows how long it may take. The [inference guide](inference.md) explains how an app calls the gateway.

`enable`, `disable`, `models`, and `status` without `-app` require you to sign in with `carlos auth login`. App and service credentials cannot run them. `status -app` also accepts an admin credential.

While inference is enabled for an app, you cannot rename it or move it to another account. Disable it and wait for `status` to show it disabled. Enabling it again gives the app a new key.

If `status` prints `bundle drifted: run disable then enable`, the app's `CARLOS_INFERENCE` was changed outside the console, for example with `carlos secrets set`. The console keeps only a hash of the key, so it cannot restore the old key. Disable and enable the app to issue a new one.

**Operator commands.** These require an address on `CARLOS_SYSTEM_OPERATORS`.

```sh
carlos inference alias set fast -vendor fast-vendor -model small-1 -input-cap 100000 -max-tokens 4096 -max-tokens-cap 16384
carlos inference price set -alias fast -currency eur -input 0.15 -output 0.60
carlos inference price set -alias fast -vendor -input 0.10 -output 0.40
carlos inference credit -account k3x9a -amount 25 -note "first top-up"
```

`alias set` defines the model name apps can request and the vendor's model behind it. A reasoning model also needs `-reasoning`, `-efforts`, and `-reasoning-in-cap`. The last flag confirms that the vendor counts reasoning tokens inside `max_completion_tokens`. `price set` sets what an alias costs per million tokens in one currency. With `-vendor`, it records what the vendor charges you, in usd. An alias without a price in an account's currency is hidden from that account.

`credit` adds an entry to an account's balance. A negative amount corrects an earlier entry. The first credit fixes the account's inference currency, which cannot change afterwards. By default, it uses the account's billing currency; `-currency` sets a different one. `credit` waits up to two minutes for the gateway to apply the entry and prints the new balance. If it prints `pending`, the credit is saved and the gateway will apply it later. To check again, run `carlos inference credit wait <id>` with the id printed on the first line of the original `credit` command.

**After a console restore or move.** Run `carlos inference authority recover` after every restore of `console.db` and every console move. This step is required. If the console finds a newer list in the bucket than its database knows about, it publishes nothing, refuses `enable` and new credits, and `status` prints `console behind the bucket: run carlos inference authority recover`. The gateway keeps serving the last published list for at most an hour, then stops. Run `recover` even if the console does not look behind: an older replayed list can hide a restore.

Without `-confirm`, `recover` shows its plan and changes nothing. The plan lists the app keys it will retire, the credits and account currencies it will import from the signed list in the bucket, and the aliases and prices it will sign as they stand. With `-confirm`, it retires every app key, imports those entries, and publishes. No key from before the restore will work again. Tell each listed app's owner to run `carlos inference enable -app <app>`. `recover` refuses without changing anything if an account's currency or a credit differs between the console and the signed list.
````

In `docs/site/inference.md`, the first sentence of "What your app
receives", before "Enabling inference for an app adds one config
variable":

```markdown
Turn it on for an app with `carlos inference enable -app <app>`.
```

## Where the approved text differs from Luna's

- `cli.needs_console` and section F's sign-in sentence said `carlos login`.
  There is no such verb: signing in is `carlos auth login` (`auth.go`, the
  `### carlos auth` section of `docs/site/cli.md`). The error was in the
  draft and in the brief's facts, so Luna kept it. Both now say
  `carlos auth login`; no other word changed.

## Luna's flags, and how they were settled

None needs Paul. All three are settled from the facts and the built code.

- `b.no_bucket` has no next step. It is the deployment's configuration
  fact, worded as the relay's and object storage's own no-bucket refusals
  (`errRelayNoBucket`, `storeNoBucket`); only an operator can act on it.
  No change.
- `flag.vendor`'s "vendor key file": that is the file's approved name in
  plan 3's copy (`keyfile.*`, the `### carlos inference` section,
  `/etc/carlos-inference/vendor-key`). No change.
- `recover.prices_head`'s `%s`: `Prices.Version` is a string of digits
  (`strconv.FormatInt` of the highest row version, preflight F4), so `%s`
  printing `12` is right. No change.

## Open points for the coordinator (not copy; outside Luna's brief)

- **`credit.pending` points to `carlos inference status` for the account**
  (preflight F28), but decision 13 says the operator need not be a member
  of the credited account, and account status is person-only on
  `apiAccount`. An operator who is not a member cannot run it. Either the
  operator re-polls with the credit wait door (no verb for that yet), or
  the line names the account's owner. The text is approved as F28 ruled;
  Task 9 may want a `credit -wait <id>` form, or the ruling revisited.
- **`carlos usage`'s approved `usageNeedsConsole`** (`usage_cmd.go`, copy
  record `instance-usage-copy.md` §E) also says `run carlos login`, a verb
  that does not exist. Outside this pass; it needs its own copy fix.

## Follow-up 2

Approved by delegated Luna pass per Paul's standing rule of 2026-10-24/25
(memory: large-copy-decks-delegated); no human reviewed these before they
ship. Luna (gpt-6-luna) reviewed seven messages the build found with no
approved wording, plus the three lines the new `credit wait <id>` verb
needs, on 2026-12-01. Brief:
`docs/superpowers/specs/LUNA-COPY-BRIEF-INFERENCE-CONSOLE-2.md`; result,
unedited: `docs/superpowers/specs/LUNA-COPY-RESULT-INFERENCE-CONSOLE-2.md`.
Luna raised no flags.

- `credit.pending` now points the operator at `carlos inference credit
  wait <id>` (the credit-wait door, decision 13), not account status, which
  an operator who is not a member cannot run. Its row in section A is
  updated in place; it gains the credit id as `%s`.
- The usage entry for `credit wait <id>` is in section A's usage text,
  after `credit`. The docs sentence is at the end of section F's `credit`
  paragraph. Both are Luna's words.
- The door lines replace stand-ins: `b.price_one_of` replaces the reused
  `cli.price_one_of` at the price door; `b.recover_busy` replaces
  `b.lease_unavailable` for a held lock or moving rows; `b.recover_timeout`
  and `b.enable_timeout` replace a 500 "internal error". Each answers 503.

| key | task | where | status | approved |
|---|---|---|---|---|
| `usage.credit_wait` | 9 | `credit wait` with a bad flag or no id | unchanged | usage: carlos inference credit wait <id> |
| `b.price_one_of` | 6 | price set door, 400, both `currency` and `vendor` or neither | unchanged | price set needs exactly one of -currency and -vendor |
| `b.recover_busy` | 7 | recover -confirm, 503, a lock stayed held or rows kept changing | Luna | recover could not finish while inference changes were running; nothing changed, so try again |
| `b.recover_timeout` | 7 | recover (plan or -confirm), 503, a bucket or database read ran past the budget | unchanged | recover timed out reading the bucket or the console's database; nothing changed, so try again |
| `label.refused` | 9 | account status, row label, followed by one credit id per line | unchanged | refused, never applied |
| `acct.balance_not_listed` | 9 | account status, value of `balance` when the heartbeat does not list the account (`balance_state` not-listed) | Luna | unknown: the gateway has not read this account's first credit or currency yet |
| `b.enable_timeout` | 8 | enable, 503, the change ran past its 30-second budget | unchanged | enable did not finish in time; carlos inference status -app %s shows whether it went through, and running enable again is safe |

## Follow-up 3

Plan 4 Task 13 (the whole-branch fix wave, 2026-12-01). These strings are
the implementer's drafts, written in this note's voice, and await one Luna
pass before release; the `status` column says so. Account status now shows
the gateway's lease freshness (spec §12, Astra final P2-4): a
`last bucket read` row under `heartbeat` (its value `never` reuses
`value.never`), and, for a heartbeat that is not stale while the lease has
run out or the gateway has never read the bucket, `acct.lease_lapsed` right
under line 1. A stale heartbeat keeps `acct.stale` alone.

A disable while the publisher is off (no gateway, no box or no signing
key, so no tick ever runs) now finishes in the door (Fable final P2-1). Its
one failure, a removal of `CARLOS_INFERENCE` that fails, is retried by
running disable again rather than by the worker, so that answer and the
two status lines for it make no retry promise:
`b.disabled_cleanup_rerun`, `status.turning_off_rerun` and
`status.cleanup_failed`.

The recover dry run's last line (`recover.confirm_cmd`, unchanged) is now
followed by ` --console <origin>`, the console the plan came from,
shell-quoted (Astra final P1-2).

| key | task | where | status | approved |
|---|---|---|---|---|
| `label.bucket_read` | 13 | account status, row label under `heartbeat` | Luna 2026-12-02 | last bucket read |
| `acct.bucket_read_value` | 13 | value of `last bucket read`: the age of the gateway's last good read | Luna 2026-12-02 | %s ago |
| `acct.lease_lapsed` | 13 | account status, right under line 1: a fresh heartbeat, the lease run out | Luna 2026-12-02 | the gateway's lease is no longer valid: it is serving no requests; ask an operator to check bucket access and console publishing |
| `b.disabled_cleanup_rerun` | 13 | disable, 202, the removal failed while the publisher is off | Luna 2026-12-02 | disabled, but removing CARLOS_INFERENCE from the app's config failed: %s; the key is retired either way, so run disable again to retry the removal |
| `status.turning_off_rerun` | 13 | app status, a disable left unfinished while the publisher is off; %s is the app | Luna 2026-12-02 | still turning off: the console publishes nothing here, so run carlos inference disable -app %s again to finish |
| `status.cleanup_failed` | 13 | app status, under `status.turning_off_rerun`: time, then the error | Luna 2026-12-02 | updating the app's config failed at %s: %s |
