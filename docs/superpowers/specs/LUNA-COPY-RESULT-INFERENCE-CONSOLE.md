## 1. Copy review

| key | new | why |
|---|---|---|
| `usage.alias` | `usage: carlos inference alias set <name> -vendor <v> -model <m> -input-cap <n> -max-tokens <n> -max-tokens-cap <n> [-reasoning -efforts <list> -reasoning-in-cap]` | Usage syntax is clear and matches the command. |
| `usage.price` | `usage: carlos inference price set -alias <a> (-currency <c> \| -vendor) -input <n> -output <n> [-cached-input <n>]` | Usage syntax is clear and matches the command. |
| `usage.authority` | `usage: carlos inference authority recover [-confirm]` | Usage syntax is clear and matches the command. |
| `usage.enable` | `usage: carlos inference enable -app <app> [-account <sqid\|name>] [-json]` | Usage syntax is clear and matches the command. |
| `usage.disable` | `usage: carlos inference disable -app <app> [-account <sqid\|name>] [-json]` | Usage syntax is clear and matches the command. |
| `usage.status` | `usage: carlos inference status [-app <app>] [-account <sqid\|name>] [-json]` | Usage syntax is clear and matches the command. |
| `usage.models` | `usage: carlos inference models [-account <sqid\|name>] [-json]` | Usage syntax is clear and matches the command. |
| `usage.credit` | `usage: carlos inference credit -account <sqid> -amount <n> [-currency <c>] [-note <text>] [-no-wait]` | Usage syntax is clear and matches the command. |
| `flag.app` | `the app's name` | Clear. |
| `flag.json` | `print the console's answer as JSON` | Clear. |
| `flag.credit_account` | `the account to credit, by its id` | Clear. |
| `flag.amount` | `amount in the account's currency, at most six decimal places; negative to correct an earlier credit` | Clear and accurate. |
| `flag.currency` | `usd, eur or gbp; only for an account's first credit (default: its billing currency)` | Clear and accurate. |
| `flag.note` | `a note kept with the credit, at most 200 bytes` | Clear. |
| `flag.no_wait` | `do not wait for the gateway to apply the credit` | Clear. |
| `flag.vendor` | `the vendor that serves this alias, as named in the gateway's vendor key file` | “Vendor key file” is an internal term for CLI help. |
| `flag.model` | `the vendor's model id` | Clear. |
| `flag.input_cap` | `the largest prompt a request may send, in tokens` | Clear. |
| `flag.max_tokens` | `output tokens a request gets when it does not ask for a number` | Clear. |
| `flag.max_tokens_cap` | `the most output tokens a request may ask for` | Clear. |
| `flag.reasoning` | `the model reasons; needs -efforts and -reasoning-in-cap` | Clear. |
| `flag.efforts` | `reasoning efforts a request may ask for: low, medium, high, comma-separated` | Clear. |
| `flag.reasoning_in_cap` | `confirm that the vendor counts reasoning tokens inside max_completion_tokens` | The technical field name is required to explain the flag’s meaning. |
| `flag.price_alias` | `the alias to price` | Clear. |
| `flag.price_currency` | `the currency this price sells in: usd, eur or gbp` | Clear. |
| `flag.price_vendor` | `set what the vendor charges you, in usd, instead of a selling price` | Clear. |
| `flag.input` | `price per million input tokens` | Clear. |
| `flag.cached_input` | `price per million cached input tokens (default: the input price)` | Clear. |
| `flag.output` | `price per million output tokens` | Clear. |
| `flag.confirm` | `carry out the recovery; without it, only the plan is shown` | Clear. |
| `enable.done` | `inference enabled for %s` | Clear. |
| `enable.already` | `inference is already enabled for %s; nothing changed` | Clear. |
| `label.identity` | `identity` | Clear. |
| `label.delivered` | `delivered` | Clear. |
| `enable.delivered_value` | `CARLOS_INFERENCE, in the app's config` | Clear. |
| `enable.next` | `each route picks up the key when the platform restarts it with the new config; a hibernating route waits until it wakes. to follow it, run:` | Clear and accurate. |
| `enable.next_cmd` | `carlos inference status -app %s` | Clear. |
| `disable.done` | `inference disabled for %s` | Clear. |
| `disable.already` | `inference is already disabled for %s; nothing changed` | Clear. |
| `disable.unset` | `CARLOS_INFERENCE is removed from the app's config` | Clear. |
| `cutoff.title` | `after a disable, the gateway stops accepting the key:` | Clear. |
| `cutoff.reachable` | `bucket reachable` | Clear. |
| `cutoff.reachable_value` | `in about 60 s, at its next read` | Clear. |
| `cutoff.failing` | `bucket reads failing` | Clear. |
| `cutoff.failing_value` | `within 15 min, when its lease runs out` | Clear. |
| `cutoff.replay` | `an older list replayed` | Clear. |
| `cutoff.replay_value` | `within 1 hour, when that list expires` | Clear. |
| `status.head_enabled` | `inference for %s: enabled` | Clear. |
| `status.head_disabled` | `inference for %s: disabled` | Clear. |
| `status.head_not_enabled` | `inference for %s: not enabled` | Clear. |
| `status.enable_hint` | `to turn it on, run carlos inference enable -app %s` | Clear. |
| `status.turning_on` | `still turning on: the console finishes this within a few minutes` | Clear. |
| `status.turning_off` | `still turning off: the console finishes this within a few minutes` | Clear. |
| `status.cleanup_failing` | `updating the app's config failed at %s: %s; the console retries every 5 minutes` | Clear. |
| `label.enabled_at` | `enabled at` | Clear. |
| `label.routes` | `routes` | Clear. |
| `route.adopted` | `adopted` | Clear. |
| `route.hibernating` | `hibernating: picks up the key when it wakes` | Clear. |
| `route.restart_failed` | `restart failed: %s` | Clear. |
| `route.pending` | `pending: not running with this key yet` | Clear. |
| `route.agent_too_old` | `cannot report: its box runs an older agent` | Clear. |
| `route.no_delivery` | `no delivery: this route cannot receive config files, so it cannot use the key` | Clear. |
| `status.no_routes` | `no routes yet; the key waits in the app's config for the first one` | Clear. |
| `label.gateway` | `gateway` | Clear. |
| `label.gateway_box` | `gateway box` | Clear. |
| `box.same` | `%s, as expected` | Clear. |
| `box.other` | `%s, but the console expects %s; the gateway serves nothing until they match` | Clear. |
| `box.unseen` | `%s expected; no heartbeat from it yet` | Clear. |
| `box.unset` | `not set (CONSOLE_INFERENCE_BOX); heartbeats seen from %s` | Clear. |
| `box.unset_none` | `not set (CONSOLE_INFERENCE_BOX); no heartbeat seen` | Clear. |
| `label.published` | `published` | Clear. |
| `published.value` | `revision %d at %s` | Clear. |
| `published.never` | `nothing yet` | Clear. |
| `status.publish_owed` | `not yet published; the console retries every minute` | Clear. |
| `status.behind_since` | `behind since %s` | Clear. |
| `label.last_recover` | `last recover` | Clear. |
| `label.last_restore` | `last detected restore` | Clear. |
| `value.never` | `never` | Clear. |
| `value.none_detected` | `none` | Clear. |
| `acct.head` | `inference for account %s` | Clear. |
| `label.currency` | `currency` | Clear. |
| `acct.currency_unset` | `not set yet; the first credit sets it` | Clear. |
| `label.balance` | `balance` | Clear. |
| `acct.balance_unknown` | `unknown: the gateway has not written a heartbeat yet` | Clear. |
| `acct.stale` | `the gateway's last heartbeat is over 15 minutes old, so these figures may be out of date` | Clear. |
| `label.open_grants` | `open grants` | Clear. |
| `label.heartbeat` | `heartbeat` | Clear. |
| `acct.heartbeat_value` | `written %s ago by %s` | Clear. |
| `label.unapplied` | `not yet applied` | Clear. |
| `acct.unapplied_none` | `none` | Clear. |
| `acct.unknown` | `%d credits are older than 90 days; the gateway no longer reports them, so whether they were applied is unknown` | Clear. |
| `label.apps` | `apps` | Clear. |
| `app.adopted` | `enabled, %d of %d routes adopted` | Clear. |
| `app.no_routes` | `enabled, no routes yet` | Clear. |
| `app.disabled` | `disabled` | Clear. |
| `app.changing` | `changing; see carlos inference status -app for details` | Clear. |
| `app.drifted` | `enabled, bundle drifted` | “Bundle” may be unfamiliar, but this summary links to the detailed status line. |
| `models.head` | `models priced in %s, per million tokens` | Clear. |
| `models.billing_standin` | `the account has no inference currency yet; these are priced in its billing currency, %s, which its first credit uses by default` | Clear. |
| `models.col_model` | `model` | Clear. |
| `models.col_input` | `input` | Clear. |
| `models.col_cached` | `cached` | Clear. |
| `models.col_output` | `output` | Clear. |
| `models.col_max` | `max tokens` | Clear. |
| `models.col_efforts` | `reasoning` | Clear. |
| `models.max_value` | `%d (cap %d)` | Clear in the table context. |
| `models.no_reasoning` | `none` | Clear. |
| `models.no_currency` | `no balance yet: once an operator credits this account, the models priced in its currency are listed here` | Clear. |
| `models.none_priced` | `no models are priced in %s yet` | Clear. |
| `credit.saved` | `saved credit %s: %s to account %s` | Clear. |
| `credit.waiting` | `waiting up to 2 min for the gateway to apply it` | Clear. |
| `credit.applied` | `applied: the balance is now %s` | Clear. |
| `credit.refused` | `refused by the gateway: its currency is not the account's, so it is never applied` | Clear. |
| `credit.pending` | `pending: the gateway has not applied it yet; carlos inference status for the account lists it under not yet applied until it does` | Clear. |
| `alias.saved` | `alias %s saved` | Clear. |
| `label.vendor` | `vendor` | Clear. |
| `label.model` | `model` | Clear. |
| `label.input_cap` | `input cap` | Clear. |
| `alias.input_cap_value` | `%d tokens` | Clear. |
| `label.max_tokens` | `max tokens` | Clear. |
| `alias.max_tokens_value` | `%d by default, up to %d` | Clear. |
| `label.reasoning` | `reasoning` | Clear. |
| `alias.reasoning_value` | `%s; counted inside max tokens` | Clear. |
| `alias.reasoning_none` | `none` | Clear. |
| `price.saved` | `price for %s in %s saved` | Clear. |
| `price.vendor_saved` | `vendor cost for %s saved, in usd` | Clear. |
| `label.input` | `input` | Clear. |
| `label.cached_input` | `cached input` | Clear. |
| `label.output` | `output` | Clear. |
| `price.per_million` | `%s per million tokens` | Clear. |
| `label.price_version` | `price version` | Clear. |
| `pub.done` | `published: revision %d` | Clear. |
| `recover.plan_head` | `recover plan: nothing has changed yet` | Clear. |
| `label.bucket_rev` | `bucket revision` | Clear. |
| `label.console_rev` | `console revision` | Clear. |
| `label.publishes_as` | `publishes as` | Clear. |
| `label.signed_object` | `signed list` | Clear. |
| `recover.obj_verified` | `verified` | Clear. |
| `recover.obj_none` | `none in the bucket` | Clear. |
| `recover.obj_bad` | `does not verify, so it is treated as none and overwritten: %s` | Clear. |
| `recover.retire_head` | `app keys it retires (%d); each owner must enable the app again:` | Clear. |
| `recover.import_head` | `credits it imports from the signed list (%d):` | Clear. |
| `recover.import_row` | `%d credits, %s in total` | Clear. |
| `recover.accounts_head` | `account currencies it imports (%d):` | Clear. |
| `recover.aliases_head` | `aliases it signs as they stand (%d):` | Clear. |
| `recover.prices_head` | `prices it signs as they stand (version %s):` | Clear. |
| `recover.none` | `none` | Clear. |
| `recover.run` | `to recover, run:` | Clear. |
| `recover.confirm_cmd` | `carlos inference authority recover -confirm` | Clear. |
| `recover.done` | `recovered: published revision %d` | Clear. |
| `recover.done_retired` | `%d app keys retired; tell each owner to run carlos inference enable -app <app>` | Clear. |
| `recover.done_imported` | `%d credits imported` | Clear. |
| `recover.publish_failed` | `recovered, but publishing failed: %s; the console retries every minute` | Clear. |
| `b.no_gateway` | `this deployment runs no inference gateway (CONSOLE_INFERENCE_URL is not set); ask the operator to set one up` | Clear next step. |
| `b.no_box` | `no gateway box is set (CONSOLE_INFERENCE_BOX), so the console publishes nothing; ask the operator to set it` | Clear next step. |
| `b.no_signing_key` | `this console has no signing key (CARLOS_RELEASE_KEY), so it cannot publish inference keys; ask the operator` | Clear next step. |
| `b.no_bucket` | `no deployment bucket on this host; this console cannot serve inference` | A member cannot fix this; add an operator next step. |
| `b.behind_enable` | `the console cannot enable inference until an operator runs carlos inference authority recover` | Clear next step. |
| `b.lease_held` | `another console (%s) publishes inference for this deployment until %s; use that console, or try again after that` | Clear. |
| `b.lease_held_no_owner` | `another console publishes inference for this deployment until %s; try again after that` | Clear. |
| `b.lease_unavailable` | `could not take the publishing lease; try again` | Clear. |
| `b.lease_lost` | `this console lost the publishing lease during the change; run carlos inference status to see what was saved before you retry` | Clear. |
| `b.undeliverable` | `route %s is a TCP address the platform does not own, and its config does not use file delivery, so it cannot receive the key; turn on file delivery with carlos env exec-delivery file first` | Clear next step. |
| `b.no_seal_key` | `this console has no secrets key (CARLOS_SECRETS_PUBKEY), so it cannot deliver an inference key and will not mint one` | “Secrets key” may be unfamiliar, but the reason and consequence are clear. |
| `b.keyless_fleet` | `%s has no secrets key, so the console cannot deliver an inference key to %s; run carlos fleets secrets-key %s <pubkey>` | Clear next step. |
| `b.not_enabled` | `inference is not enabled for %s` | Fix is clear. |
| `b.no_app` | `%s is not a live app; restore it from the trash first` | Clear next step. |
| `b.not_operator` | `inference credits, aliases, prices and recovery need a system operator (CARLOS_SYSTEM_OPERATORS)` | Operator-only refusal; role is identified. |
| `b.unknown_account` | `no such account` | Fix is clear from the refusal. |
| `b.currency_needed` | `this account has no inference currency and no billing currency; add -currency usd, eur or gbp` | Clear next step. |
| `b.currency_fixed` | `this account's inference currency is already %s and cannot change; leave out -currency` | Clear next step. |
| `b.currency_unoffered` | `%s is not offered; use usd, eur or gbp` | Clear next step. |
| `b.amount_invalid` | `%s is not an amount: use a number with at most six decimal places` | Clear next step. |
| `b.amount_zero` | `the amount must not be zero` | Fix is clear. |
| `b.amount_too_large` | `the amount must be between -1000000 and 1000000` | Fix is clear. |
| `b.note_invalid` | `the note must be at most 200 bytes of printable text` | Fix is clear. |
| `b.alias_refused` | `alias %s refused: %s; nothing was saved` | Clear. |
| `b.reasoning_needs_cap` | `-reasoning needs -reasoning-in-cap: confirm that the vendor counts reasoning tokens inside max_completion_tokens` | Clear. |
| `b.effort_unknown` | `reasoning effort %s is not one of low, medium, high` | Clear next step. |
| `b.price_refused` | `price for %s refused: %s; nothing was saved` | Clear. |
| `b.price_unknown_alias` | `no alias named %s; create it with carlos inference alias set first` | Clear next step. |
| `b.recover_conflict` | `recover refused: account %s has currency %s in the console and %s in the signed list; nothing changed` | Clear. |
| `b.recover_clash` | `recover refused: credit %s differs between the console and the signed list; nothing changed` | Clear. |
| `b.saved_retry` | `saved; publishing failed, and the console retries every minute` | Clear. |
| `b.enabled_unpublished` | `enabled, not yet published: the gateway accepts the key once the console publishes; carlos inference status shows when` | Clear. |
| `b.disabled_cleanup` | `disabled, but removing CARLOS_INFERENCE from the app's config failed: %s; the key is retired either way, and the console retries the removal every 5 minutes` | Clear. |
| `b.disabled_unpublished` | `disabled, not yet published: the gateway's current list expires within an hour, so the key stops working by then at the latest` | Clear. |
| `b.unsignable` | `the authority object cannot be signed: %s; the console tries again when a setting changes` | Required opening retained; clear. |
| `cli.needs_console` | `carlos inference %s needs a console; unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then set CARLOS_CONSOLE or run carlos login` | Clear. |
| `cli.needs_flag` | `carlos inference %s needs %s` | Clear. |
| `cli.alias_needs_name` | `alias set needs the alias name first: carlos inference alias set <name> -vendor <v> ...` | Clear. |
| `cli.price_one_of` | `price set needs -currency or -vendor, not both` | Clear. |
| `c.rename_page` | `Inference is on for this app, or still turning off, so it cannot be renamed. Run carlos inference disable, wait until carlos inference status shows it disabled, then rename. Enabling it again afterwards gives the app a new key.` | Clear. |
| `c.move_page` | `Inference is on for this app, or still turning off, so it cannot move to another account. Run carlos inference disable, wait until carlos inference status shows it disabled, then move it. Enabling it again afterwards gives the app a new key.` | Clear. |
| `c.err` | `inference is enabled for this app, or its disable has not finished; run carlos inference disable and wait for it to finish first` | Clear next step. |
| `c.place_stale` | `CARLOS_INFERENCE cannot be sealed again: run carlos inference disable --app %[1]s, run this command again, then carlos inference enable --app %[1]s` | Clear. |
| `c.fleet_stale_key` | `for CARLOS_INFERENCE, run carlos inference disable --app <app>, then carlos inference enable --app <app>; the app gets a new key` | Clear. |
| `d.drifted` | `bundle drifted: run disable then enable` | Fixed wording retained. |
| `d.drifted_since` | `CARLOS_INFERENCE in the app's config is not the key the console wrote; drifted since %s` | Clear. |
| `d.behind` | `console behind the bucket: run carlos inference authority recover` | Fixed wording retained. |
| `e.job_label` | `Inference publishing` | Clear short noun phrase. |
| `log.off_claim` | `inference publisher: off on a host-claim console` | Required terms retained. |
| `log.off` | `inference publisher: off: %s` | Clear. |
| `log.bad_url` | `CONSOLE_INFERENCE_URL %q is not an https origin with no path; inference stays off` | Clear. |
| `log.bad_box` | `CONSOLE_INFERENCE_BOX %q is not a valid box label; inference stays off` | Clear. |
| `log.unverifiable` | `inference publisher: the list in the bucket does not verify (%s); overwriting it at revision %d` | Clear. |
| `env.dir_store` | `CARLOS_DEPLOYMENT_DIR is set but CARLOS_DEPLOYMENT_BUCKET is not; the gateway needs a deployment bucket and does not run on a directory store` | Accurate and clear. |
| `flush.check` | `the replica's copy failed its check, so a restore from it would be refused: %s; delete nothing; start both units, then stop them again` | Clear operator action, though the underlying check error will need context. |

## 2. Usage text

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

## 3. Output layout changes

- In account status, align `last recover` and `last detected restore` values in the same label and value columns as the other rows.
- In the recovery dry run, keep all section headings and their contents aligned with the same label/value indentation; wrap the aliases’ reasoning list under the value column.

## 4. Docs text (section F)

```markdown
```sh
carlos inference enable -app shop
carlos inference status -app shop
carlos inference models
carlos inference disable -app shop
```

`enable` gives an app a key for the gateway. The key is added to the app's config as `CARLOS_INFERENCE`. Each route picks it up when the platform restarts it with the new config. A hibernating route gets it when it wakes. `status -app` shows which routes are running with the current key. `status` shows the account's inference currency, balance, open grants, and credits the gateway has not applied. `models` lists the models the account can call, their prices per million tokens in that currency, and each model's default and maximum `max_completion_tokens`. `disable` retires the key. The gateway stops accepting it within about a minute when it can read the bucket; if it cannot, `disable` shows how long it may take. The [inference guide](inference.md) explains how an app calls the gateway.

`enable`, `disable`, `models`, and `status` without `-app` require you to sign in with `carlos login`. App and service credentials cannot run them. `status -app` also accepts an admin credential.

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

`credit` adds an entry to an account's balance. A negative amount corrects an earlier entry. The first credit fixes the account's inference currency, which cannot change afterwards. By default, it uses the account's billing currency; `-currency` sets a different one. `credit` waits up to two minutes for the gateway to apply the entry and prints the new balance. If it prints `pending`, the credit is saved and the gateway will apply it later.

**After a console restore or move.** Run `carlos inference authority recover` after every restore of `console.db` and every console move. This step is required. If the console finds a newer list in the bucket than its database knows about, it publishes nothing, refuses `enable` and new credits, and `status` prints `console behind the bucket: run carlos inference authority recover`. The gateway keeps serving the last published list for at most an hour, then stops. Run `recover` even if the console does not look behind: an older replayed list can hide a restore.

Without `-confirm`, `recover` shows its plan and changes nothing. The plan lists the app keys it will retire, the credits and account currencies it will import from the signed list in the bucket, and the aliases and prices it will sign as they stand. With `-confirm`, it retires every app key, imports those entries, and publishes. No key from before the restore will work again. Tell each listed app's owner to run `carlos inference enable -app <app>`. `recover` refuses without changing anything if an account's currency or a credit differs between the console and the signed list.
```

```markdown
Turn it on for an app with `carlos inference enable -app <app>`.
```

## 5. Plan 3 follow-ups

**Directory paragraph**

```markdown
**A box with `CARLOS_DEPLOYMENT_DIR`.** The gateway needs a deployment bucket, so it does not run on a directory store.
```

**Step 5**

```markdown
5. On the new box, add the registry route row that lets the edge reach the gateway at `inference.<domain>`: address `127.0.0.1:8470`, kind `service`, unit `carlos-inference.service`, hibernation off. Check that the row is there before you move the `A` record.
```

## Flags

- The `b.no_bucket` refusal has no next step. The brief says every refusal should tell the reader what to do unless the fix is obvious or belongs to the operator. If this refusal is visible to an operator, add a concrete step to configure a deployment bucket; if it is visible to a member, identify how they should reach an operator.
- The `flag.vendor` text refers to a “vendor key file,” which is not explained in the supplied facts. Confirm whether that is the intended term for the file.
- The layout sample shows `recover.prices_head` using a numeric version, but the placeholder notes say its `%s` is the price version. Confirm the value format expected by the code.