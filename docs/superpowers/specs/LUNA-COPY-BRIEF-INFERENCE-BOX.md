# Copy pass brief: the inference gateway's box plumbing (plan 3, Task 0)

**You are the copy-review gate itself for this set.** Paul delegated copy review of plan decks to you on 2026-10-25; your verdicts ARE the review, and no human reviews these strings before they ship. Do NOT run the copy-review skill, do not build a strings index, and do not start any server. You are writing a review report: return it as your final message.

You are reviewing the human-facing text for the box side of a model gateway on a hosting platform: the command-line text an operator reads on the box that runs the gateway, the journal lines of its two systemd units, a reference section for the command, and a guide page for developers whose apps call the gateway. Paul, the owner, delegated this review to you instead of reading every string himself. Apply his house rules and return improved text.

There are three kinds of reader:

- **Operators** run `carlos inference restore confirm` as root on the gateway box, and read the units' journal lines and refusals. They are platform engineers. They know systemd, SQLite and S3, but not this gateway's internals.
- **The same operators** read the `### carlos inference` reference section.
- **App developers and coding agents** read the guide page, `docs/site/inference.md`. They know the OpenAI API. They do not run boxes.

## House rules

- **CLI strings** (usage text, refusals, journal lines, the printout) are lower case, with no full stop at the end. Join clauses with a colon or a semicolon. A proper noun, an environment variable, a path, a command or a field name keeps its own case.
- **Docs prose** is sentence case with full stops.
- No em dashes or en dashes anywhere. Where you would use one, use a colon, a semicolon, or a new sentence.
- Plain words, short sentences, no jargon a reader would have to look up, no marketing tone, no exclamation marks.
- Keep every `%s` and `%d` placeholder, in the same order and count. Do not add new ones.
- No product name in CLI strings beyond command names (`carlos inference ...`) and unit names (`carlos-inference.service`). On the docs page, the product name appears only in command names and in the retention sentence, which is fixed (below).
- "The model provider" means the upstream model vendor. Never name a vendor.
- Neutral examples only: `inference.example.com`, `box-a1`, `box-old`, account ids like `k3x9a`, labels like `u_7f3a`. No real customer or tenant names.
- Every refusal says what to do next, unless the fix is obvious from the refusal itself.
- Never echo a secret. A key file refusal may name the file and the vendor name, never a key byte.

## Facts that must stay true

### The box

- The gateway runs as `carlos-inference.service`, user `carlos-inference`, on one platform box per deployment. A fleet box (the customer's own hardware, `CARLOS_FLEET` set) cannot run it, because its only store refuses the gateway's writes. A platform box has `CARLOS_DEPLOYMENT_BUCKET` set, or `CARLOS_DEPLOYMENT_DIR` (a directory instead of a bucket, for self-hosters); the bucket wins if both are set.
- Its replicator is `carlos-inference-litestream.service`, also user `carlos-inference`. It runs `carlos inference replicate`, which writes a litestream config and hands over to litestream. When the unit stops, systemd runs `carlos inference replicate -flush` first: it waits until a restore of the replica carries the database's final write, up to 12 tries 2 s apart, inside a 30 s limit.
- The units start only when `/etc/carlos-inference/vendor-key` exists. That file is JSON naming each vendor's `base_url`, `key` and `caps`; mode exactly 0640, owner `root:carlos-inference`, at most 64 KiB. A changed key reloads on its own. A vendor added or removed, or a changed `base_url` or `caps`, needs a restart.
- Neither command may run as root: SQLite's `-wal` and `-shm` files created by root would lock user `carlos-inference` out of its own database.
- The database is `/var/lib/carlos-inference/inference.db`. Beside it, `inference.db.home` (the "sidecar") records which file was last confirmed on this box.
- **The restore gate.** A database serves and replicates only if an operator confirmed it on this box. A new database, one restored from the replica, and one swapped in by hand are all "restore pending" until root runs `carlos inference restore confirm -accept <fingerprint>`. A gateway that restarts while pending stays pending, and its reason then reads as "file changed" because it can no longer tell why.
- `restore confirm` with no flag prints the facts captured when the gateway started (before anything ran): the restored database's last settlement, balances and applied credit ids, beside the newest heartbeats (status objects the gateway writes every minute) and the credit entries in the signed authority object (the console's signed list of who may spend, and the credits to apply). The fingerprint is the first 16 hex characters of a hash of the restored facts. `-accept` must equal it, so an operator can only confirm the facts they saw.
- A heartbeat written by this gateway while pending reads the restored database, so it matches it trivially and says nothing about the state before the restore. The printout must say so.
- An expired signed object is still shown (it is common after the console has been down for an hour), with when it expired. An object whose signature fails is not shown.
- After confirm: the store clears the flag, then the gateway runs recovery (it settles requests the last run left open). If recovery fails, the database is still confirmed and replicating, and the gateway retries recovery every 30 s. If the confirm itself fails, the database may still show as confirmed a few seconds later (a retry of the sidecar write), so the CLI tells the operator to run the command again to see the state. If the gateway cannot read its own flag after a failure, the state is unknown.
- The replicator checks for a confirmed database every 10 s, and starts shipping within 10 s of a confirm.
- The replicator refuses litestream older than 0.5 (0.5.15 is the tested version); 0.3 and 0.5 replicas cannot restore across versions.
- The gateway listens on `127.0.0.1:8470` only. The edge on its box fronts it.
- On SIGTERM the gateway stops admitting, reads open upstreams for up to 30 s, and exits within 35 s.

### The restore procedure (exactly these steps)

1. `systemctl stop carlos-inference carlos-inference-litestream`, one command. systemd stops the gateway first (it drains and commits its final settlements), then the replicator, whose stop step waits for the final write to reach the replica.
2. `systemctl show -p Result --value carlos-inference-litestream` must print `success`. Anything else: delete nothing, start both units, fix the box's access to the bucket, and repeat from step 1.
3. Remove `inference.db`, `inference.db-wal`, `inference.db-shm` **and** `inference.db.home`, then start both units. The gateway finds no database, restores it from the replica, and is pending.
4. `carlos inference restore confirm`, check, then `-accept`.

The residual window, in one sentence: a copy put in place by hand while keeping `inference.db.home` is detected, unless the copy was taken within 10 seconds before an unclean stop.

A move: steps 1 and 2 on the old box; remove the database files and the vendor key from the old box (the key alone does not stop a second gateway replicating); stage the key on the new box and start both units (the gateway restores from the replica); confirm there; set the console's `CONSOLE_INFERENCE_BOX` to the new box's label; move the `A` record. Open grants move with the database. First start on a deployment: the replica is empty, so the gateway creates an empty database, which is pending too.

A `CARLOS_DEPLOYMENT_DIR` box needs a systemd drop-in on both units adding that directory to `ReadWritePaths=`. The directory must not be under `/data`, `/etc/carlos` or `/run/carlos`: the units hide those, and `ReadWritePaths=` cannot reach inside a hidden path.

### The app-facing API (the docs page)

- An enabled app gets one config variable, `CARLOS_INFERENCE`: base64 of JSON `{"url","key","identity"}`. `url` is `https://inference.<domain>/v1`; `key` is the app key `cik1.<account>.<app>.<generation>.<secret>`; `identity` names the app's enablement. Any OpenAI SDK works with `url` as base URL and `key` as the bearer. The key is app-wide: every instance and every `carlos run` job of the app holds the same key.
- The name `inference.<domain>` never changes for a deployment; moving the gateway changes the address only. HTTPS on 443 only, a publicly trusted certificate, no redirects ever, HTTP/1.1 (HTTP/2 where negotiated), streaming as server-sent events, no WebSockets.
- Model plane: `POST /v1/chat/completions` (streaming and not) and `GET /v1/models` (lists only the models priced in the account's currency). The response's `model` is the alias asked for, never the provider's model id.
- Fields forwarded: `model`, `messages`, `max_completion_tokens` (`max_tokens` accepted as its old spelling), `temperature`, `top_p`, `stop`, `seed`, `presence_penalty`, `frequency_penalty`, `stream`, `stream_options`, `response_format`, `tools` (function tools only, `strict` included), `tool_choice`, `parallel_tool_calls`, `reasoning_effort` (only on a reasoning model, only a value it lists), `prompt_cache_key` (dropped if the provider lacks it).
- Accepted and dropped: `metadata`, `user`, `store: false`, `prompt_cache_retention` (unless the provider supports it).
- Refused with a 400 naming the field: `n` above 1, `logprobs`, `top_logprobs`, image and audio parts, `type: "custom"` tools, `functions`, `function_call`, the vendor extras (`thinking`, `enable_thinking`, `chat_template_kwargs`, `chat_template_args`, a `reasoning` object, thinking-budget fields, `provider`, `providerOptions`, `tool_stream`, `priority`), `modalities`, `audio`, `prediction`, `service_tier`, `web_search_options`, `store: true`. Any unknown field is a 400.
- Messages: roles `system`, `developer`, `user`, `assistant`, `tool`. Content is a string or an array of `text` parts. An assistant message may carry `tool_calls` and one of `reasoning_content`, `reasoning` or `reasoning_text`; its `content` may be `null`, `""` or absent when it carries tool calls or reasoning. A tool message carries `tool_call_id` and optionally `name`. Any other key on a message is a 400.
- Headers: only `Authorization`, `Content-Type` and `Accept` are read. No client header reaches the provider.
- `max_completion_tokens`: absent takes the model's default; above the model's limit is refused, never silently lowered.
- Limits: request body 4 MiB; 60 s to the first byte; 120 s idle gap; 20 minutes per stream at most.
- Statuses: 400 `invalid_request_error`; 401 `invalid_api_key` (unknown, retired or revoked, a security event); 401 `token_expired` (renew); 402 `insufficient_balance` (top up); 402 `spend_cap_reached` (grant cap); 403 `permission_denied` (task token on a management path, or a model the grant does not allow); 404 `model_not_found`; 404 `not_found` (management plane); 409 `grant_closed` (renewing a revoked or expired grant); 413 `request_too_large`; 429 `rate_limit_exceeded`; 502 `vendor_error` (non-streaming only, failure after the first byte); 503 `service_unavailable` with `Retry-After` always set. Every error uses `{"error":{"message","type","code","param"}}`. A stream that fails after it started gets one `data: {"error":{...}}` event, then closes.
- Management plane, under `/carlos/v1/`, app key only (a task token gets 403): `POST /carlos/v1/grants` (201: `grant`, `token`, `token_expires_at`, `grant_expires_at`, `currency`); `POST /carlos/v1/grants/{grant}/tokens` (201: `token`, `token_expires_at`); `GET /carlos/v1/grants/{grant}` (200: `grant`, `state` one of `open`, `revoked`, `expired`, `cap`, `spent`, `held`, `in_flight`, `settling`, `labels`, `models`, `tokens` (each `expires_at`), `grant_expires_at`, `revoked_at`); `DELETE /carlos/v1/grants/{grant}` (200: `revoked_at`, `cut`, `settling`); `GET /carlos/v1/usage?from=&to=&group_by=` (200: `currency`, `rows` of `key`, `requests`, `input_tokens`, `cached_input_tokens`, `output_tokens`, `charge`).
- Grant fields: `cap` required, a decimal string in the account's currency, at most six decimal places, a ceiling not a reservation (the account balance still applies). `labels` optional, `person` and `task`, each at most 64 characters of letters, digits, `.`, `_`, `:`, `-`; the gateway treats them as opaque; apps should use their own pseudonymous ids (the charset rules out email addresses). `models` defaults to every model. `max_inflight` default 2, at most 16. `expires_in` default and maximum 86,400 s. `token_ttl` default and maximum 900 s.
- A grant has at most two live tokens; a third mint retires the oldest and cuts that token's streams. Renewal mints a new secret, never extends an old one. Only the app key renews; a task token cannot renew itself or read its grant.
- A request lives no longer than the token that admitted it. Renewing at half life (7.5 minutes with the 15-minute default) means every request starts with at least 7.5 minutes left, and that is the longest a stream can then run. Longer completions: renew more often, or ask for fewer tokens.
- `DELETE`'s 200 promises: from that response on, no request on the grant gets another byte and none is admitted, across a restart too. Requests already running still settle on the provider's own usage figures. `DELETE`'s `settling` is a count at that moment and is advisory. `GET` is the authority on finality: once it shows `revoked` with `settling` 0, `spent` is final. A 503 on `DELETE` means the revocation was not saved; repeat it. With no answer at all, the grant ends when its last token expires, at most 15 minutes after it was minted.
- Usage: `from` and `to` are `YYYY-MM-DD` dates in UTC, inclusive, at most 35 days; `group_by` is `person`, `task` or `grant` (the default). Only the calling app's usage. Labels stay in the gateway and are cleared after 90 days; totals survive.
- Management limits: 20 grant creations and renewals per second per app; 2,000 open grants per app; a 429 above either.
- The Pi block (Pi is an open-source coding agent; checked against `@earendil-works/pi-coding-agent` 1.7.0) must set: `api: "openai-completions"`; `supportsDeveloperRole: false`; `supportsStore: true`; `maxTokensField: "max_completion_tokens"`; `thinkingFormat: "openai"`; per model `supportsReasoningEffort`, `input: ["text"]`, and `maxTokens` at or below that model's limit (without it Pi asks for 16,384 tokens, which a model with a lower limit refuses); no `samplingParams` (Pi applies it last, and it can overwrite any field). Do not change the JSON's keys or values.
- Residency: one gateway per deployment, on one box in one region. Apps in other regions send their prompts to it.
- Retention, fixed text that must appear word for word, lower-case "the" included: `the CARLOS gateway retains no prompt or completion`. `store: true` is refused because of it: the gateway never asks a provider to keep a completion.
- Every retry, by an SDK or by the app, is a new request and a new charge; there are no idempotency keys. A task token limits spend, models and time. It does not limit where the code holding it can connect.

## How the placeholders fill

- `%s` in the key file strings: first the file path (`/etc/carlos-inference/vendor-key`), then the vendor name where there is a second one (`openai-compatible`, `fast-vendor`), never the key.
- `keyfile.mode`: path, then the mode as `-rw-r--r--`. `keyfile.owner`: path, then `uid:gid` as `1000:1000`. `keyfile.syntax`: path, then a byte offset (`%d`). `keyfile.unknown_field`: path, then the field name as JSON quotes it (`"DeveloperRole"`). `keyfile.bad_caps`: path, vendor, then the caps check's own text.
- `keyfile.alert`: path, then which check failed, in the same words as the refusals above.
- `serve.label_invalid`: the label as read. `serve.pending`: a restore reason (below). `serve.vendor`: vendor name, then the adapter's error. `serve.recover`, `ensure.*`, `replicate.confirm_error`, `flush.confirm_error`: the underlying error. `ensure.remove`: a path, then the error.
- `replicate.old_litestream`: `/usr/local/bin/litestream`, then its version output (`litestream v0.3.13`).
- `flush.shipped`: the database's final `write_seq` (a commit counter). `flush.behind`: local `write_seq`, local marker (16 hex), the replica's `write_seq`, the replica's marker.
- `print.header`: a restore reason. The reasons are `reason.new`, `reason.restored`, `reason.changed`; the journal and a test match the substrings "new database", "restored from the replica" and "file changed", so keep those three phrases.
- `confirm.recovery_failed`, `confirm.not_confirmed`, `confirm.unknown`: the gateway's error text.
- `print.this_box`, `print.gateway_box_*`, `print.move_hint`, `print.src_hb`: box labels (`box-a1`). `print.fact_restored`, `print.fact_hb`: a UTC time, then a revision (`%d`). `print.hb_pending`: a UTC time. `print.hb_unreadable`: the read error. `print.object_expired`: revision (`%d`), then a UTC time. `print.object_bad`: the verification error. `print.accept_line`: the 16-hex fingerprint. `print.captured`: a UTC time. `print.refused`: a list like `k3x9a 1, p7q2m 2`.
- The CLI prints refusals after a prefix it adds, `carlos inference serve: `, `carlos inference replicate: ` or `carlos inference restore confirm: `.

## Strings

| key | where | current |
|---|---|---|
| `usage.restore` | `carlos inference restore` with no verb | usage: carlos inference restore confirm [-accept <fingerprint>] |
| `flag.accept` | `-accept` flag help | the fingerprint restore confirm printed; the gateway then serves the database it showed |
| `flag.flush` | `replicate -flush` flag help | wait until the replica holds the database's final write, then exit (the replicator unit's stop step) |
| `env.no_store` | serve, replicate, flush refusal | neither CARLOS_DEPLOYMENT_BUCKET nor CARLOS_DEPLOYMENT_DIR is set, so this is not a platform box; the gateway runs only on a platform box |
| `env.fleet` | same, when `CARLOS_FLEET` is set | this is a fleet box, and the gateway runs only on a platform box: its store must be able to write the deployment bucket |
| `env.no_pubkey` | same | CARLOS_RELEASE_PUBKEY is not set; add it to /etc/carlos/host.env, then restart carlos-inference.service |
| `env.root` | same, as root | refusing to run as root: root-owned -wal or -shm files would lock carlos-inference out of its database; the units run this as carlos-inference |
| `keyfile.missing` | serve, no key file | %s does not exist; stage the vendor key file there (mode 0640, owner root:carlos-inference), then start carlos-inference.service |
| `keyfile.too_large` | serve, and key reload | %s is over 64 KiB; a vendor key file is a few hundred bytes |
| `keyfile.mode` | same | %s has mode %s; it must be a regular file with mode 0640 |
| `keyfile.owner` | same | %s is owned by %s; it must be owned by root:carlos-inference |
| `keyfile.syntax` | same | %s is not valid JSON (error at byte %d) |
| `keyfile.unknown_field` | same | %s has an unknown field %s |
| `keyfile.version` | same | %s: v must be 1 |
| `keyfile.no_vendors` | same | %s names no vendor; add one under vendors |
| `keyfile.bad_name` | same | %s: vendor name %s must be 1 to 32 lower-case letters, digits or hyphens |
| `keyfile.empty_key` | same | %s: vendor %s has an empty key |
| `keyfile.no_caps` | same | %s: vendor %s has no caps; add the caps object for its provider |
| `keyfile.bad_caps` | same | %s: vendor %s: caps: %s |
| `keyfile.bad_base_url` | same | %s: vendor %s: base_url must start with https://, or http:// to a loopback address |
| `keyfile.alert` | gateway journal, a bad rewrite of the key file | ALERT: vendor key file %s not reloaded: %s; the keys loaded before stay in use |
| `keyfile.restart` | gateway journal, a structural change | vendor key file %s: vendor %s was added or removed, or its base_url or caps changed; restart carlos-inference.service to apply it |
| `serve.label_empty` | gateway journal, at start | waiting for this box's label; the gateway starts once it is known |
| `serve.label_invalid` | gateway journal, at start | waiting for a valid box label: %s is not one |
| `serve.pending` | gateway journal, at start | restore pending (%s): the gateway serves nothing until root runs carlos inference restore confirm on this box |
| `serve.vendor` | serve refusal | vendor %s: %s |
| `serve.recover` | serve refusal (the unit restarts) | recovery at start failed: %s; the unit restarts and tries again |
| `ensure.remove` | serve refusal, before a restore | cannot remove %s before restoring: %s |
| `ensure.list` | serve refusal | cannot list the replica, so no database was created: %s |
| `ensure.restore` | serve refusal | restoring from the replica failed: %s |
| `ensure.check` | serve refusal | the restored database failed its check and was not used: %s |
| `replicate.waiting` | replicator journal, once | waiting for carlos inference restore confirm: nothing is replicated until the database is confirmed |
| `replicate.confirm_error` | replicator journal | cannot read whether the database is confirmed: %s; checking again in 10 s |
| `replicate.old_litestream` | replicate refusal | %s reports %s; the replicator needs litestream 0.5 or later (0.5.15 is tested) |
| `replicate.config_header` | first line of the generated litestream config | # GENERATED by carlos inference replicate at every start; do not edit |
| `flush.nothing` | replicator journal, at stop | nothing to ship: the database is not confirmed, so it was never replicated |
| `flush.shipped` | replicator journal, at stop | final WAL shipped: write_seq %d |
| `flush.behind` | replicator stop error (unit Result not success) | replica behind: local %d (marker %s), replica %d (marker %s); delete nothing, fix bucket access, start both units, then stop them again |
| `flush.confirm_error` | replicator stop error | cannot read whether the database is confirmed: %s |
| `reason.new` | restore reason | new database |
| `reason.restored` | restore reason | restored from the replica |
| `reason.changed` | restore reason | the file changed, or the gateway restarted before a confirm |
| `confirm.not_root` | restore confirm refusal | run this as root: only root can confirm a restore |
| `confirm.gateway_down` | restore confirm, socket absent or refused | the gateway is not running on this box: start carlos-inference.service, then run this again |
| `confirm.forbidden` | restore confirm, the socket answers 403 | the gateway refused this user: only root can confirm a restore |
| `confirm.not_pending` | restore confirm, 409 | nothing to confirm: the database on this box is already confirmed |
| `confirm.mismatch` | restore confirm -accept, 409 | that fingerprint does not match this database: run carlos inference restore confirm and check the facts again |
| `confirm.ok` | restore confirm -accept, 200 | confirmed: the gateway now starts serving this database, and the replicator ships it within 10 s |
| `confirm.recovery_failed` | -accept, 200 with recovery_error; exit 1 | confirmed, but recovery failed: %s; the gateway retries every 30 s and the replicator ships the database meanwhile; see journalctl -u carlos-inference |
| `confirm.not_confirmed` | -accept, 503 confirmed:false; exit 1 | not confirmed: %s; the database does not show as confirmed yet; run carlos inference restore confirm again to see its state |
| `confirm.unknown` | -accept, 503 state:unknown; exit 1 | confirm sent, but whether it took is unknown: %s; run carlos inference restore confirm to see the state |
| `print.header` | printout line 1 | restore pending: %s |
| `print.serves_nothing` | printout line 2 | the gateway on this box serves nothing until this database is confirmed |
| `print.this_box` | printout | this box       %s |
| `print.gateway_box_same` | printout | gateway_box    %s (the signed object names this box) |
| `print.gateway_box_other` | printout | gateway_box    %s (the signed object names another box) |
| `print.gateway_box_unknown` | printout, no verified object | gateway_box    unknown |
| `print.move_hint` | printout, gateway_box is another box | moving the gateway here? confirm, then set CONSOLE_INFERENCE_BOX to %s |
| `print.not_move` | printout, after `print.move_hint` | otherwise do not confirm on this box |
| `print.src_restored` | summary row label | restored database |
| `print.src_hb` | summary row label, one per heartbeat (gateway_box's, then this box's if different) | heartbeat %s |
| `print.fact_restored` | summary row value | last settlement %s, revision %d |
| `print.fact_hb` | summary row value | written %s, revision %d |
| `print.newest` | appended to the heartbeat the tables compare with | (newest, compared below) |
| `print.hb_missing` | summary row value | none in the bucket |
| `print.hb_unreadable` | summary row value | could not be read: %s |
| `print.hb_pending` | summary row value (the heartbeat's authority_error says restore_pending) | written %s by this gateway while pending, so it shows the restored database, not the state before the restore |
| `print.no_comparison` | printout, when no heartbeat from before the restore exists | no heartbeat from before the restore to compare with |
| `print.none` | a missing value | none |
| `print.balances_title` | section title | available balance, by account |
| `print.col_account` | column heading | account |
| `print.col_restored` | column heading | restored |
| `print.col_hb` | column heading | heartbeat |
| `print.credits_title` | section title | credit ids applied, by account |
| `print.col_cr_restored` | credits column heading, two lines | restored / all time |
| `print.col_cr_hb` | credits column heading, two lines | heartbeat / 90 days |
| `print.col_cr_object` | credits column heading, two lines | signed / object |
| `print.col_cr_missing` | credits column heading, two lines | signed, not / restored |
| `print.signed_will_apply` | printout, under credits | the gateway applies signed credits it has not restored once it serves |
| `print.refused` | printout, when any | refused credit ids, not counted above: %s |
| `print.object_expired` | printout | signed object revision %d expired at %s; its credits are shown for comparison only |
| `print.object_bad` | printout | signed object not shown: %s |
| `print.captured` | printout | facts captured at %s, when the gateway started |
| `print.run` | printout | to serve this database, run: |
| `print.accept_line` | printout | carlos inference restore confirm -accept %s |
| `print.dont` | printout, last line | if anything looks wrong, do not confirm: stop carlos-inference.service and restore again |

## The usage text (`usage.inference`)

Printed by `carlos inference -h` and on a bad verb. Keep it within 80 columns. Plan 4 later adds customer verbs above these.

```
usage: carlos inference <command>

  restore confirm [-accept <fingerprint>]
      show what a new or restored database holds; with -accept, let the
      gateway serve it (as root, on the gateway box)
  serve
      run the gateway; carlos-inference.service runs this, not you
  replicate [-flush]
      run the gateway's replicator; carlos-inference-litestream.service
      runs this, and -flush as its stop step, not you
```

## The printout layout

`carlos inference restore confirm` with no flag. This example has a move (the signed object names `box-old`, this box is `box-a1`), three accounts, and the strings above in place. It must fit 80 columns; a line longer than that wraps with a hanging indent, as the heartbeat row below does. "revision" is the signed object's revision that each source had last seen. Comment on the order and wording; do not change the facts shown.

```
restore pending: restored from the replica
the gateway on this box serves nothing until this database is confirmed

this box       box-a1
gateway_box    box-old (the signed object names another box)
moving the gateway here? confirm, then set CONSOLE_INFERENCE_BOX to box-a1
otherwise do not confirm on this box

restored database    last settlement 2026-11-30 14:02:11Z, revision 412
heartbeat box-old    written 2026-11-30 14:03:05Z, revision 412 (newest,
                     compared below)
heartbeat box-a1     none in the bucket

available balance, by account
  account    restored            heartbeat
  k3x9a      41.250000 eur       41.250000 eur
  p7q2m      0.000000 usd        0.000000 usd
  zz81c      1200.500000 eur     1180.500000 eur

credit ids applied, by account
             restored   heartbeat   signed    signed, not
  account    all time   90 days     object    restored
  k3x9a      12         12          12        0
  p7q2m      3          3           4         1
  zz81c      40         40          40        0
the gateway applies signed credits it has not restored once it serves
refused credit ids, not counted above: k3x9a 1

facts captured at 2026-11-30 14:05:40Z, when the gateway started

to serve this database, run:
  carlos inference restore confirm -accept 3f9a0c1d2e4b5a69
if anything looks wrong, do not confirm: stop carlos-inference.service and
restore again
```

## The reference section (`### carlos inference` in `docs/site/cli.md`)

The first paragraph is the section's intro; the rest follows it.

````markdown
### carlos inference

The inference gateway lets your apps call language models without a model
provider key of their own. One platform box per deployment runs it, as
`carlos-inference.service`, with its replicator,
`carlos-inference-litestream.service`, beside it. The inference guide
covers calling it from an app.

```sh
carlos inference restore confirm
carlos inference restore confirm -accept 3f9a0c1d2e4b5a69
```

`serve` and `replicate` are what the two units run; you never type them.
`restore confirm` is the one command you type, as root on the gateway box.
The gateway starts with its database pending and serves nothing until you
confirm it: after the first start, after any restore and after a move.
With no flag, the command prints what the database holds beside the newest
heartbeats and the credits in the signed authority object, then the exact
command that accepts it. `-accept` takes the fingerprint printed there, so
you can only confirm the facts you saw.

On the first start the replica is empty, so the gateway creates an empty
database. It is pending like any other: confirm it once.

**Restoring the database.** Every restore, whether a rollback on the same
box or a recovery after a loss, takes these steps:

1. Stop both units with one command:
   `systemctl stop carlos-inference carlos-inference-litestream`. The
   gateway stops first and commits its final settlements. The replicator
   then waits until the replica holds the final write.
2. Run `systemctl show -p Result --value carlos-inference-litestream`. It
   must print `success`. If it prints anything else, delete nothing: start
   both units, fix the box's access to the deployment bucket, and go back
   to step 1.
3. In `/var/lib/carlos-inference`, remove `inference.db`,
   `inference.db-wal`, `inference.db-shm` and `inference.db.home`, then
   start both units. The gateway restores the database from the replica.
4. Run `carlos inference restore confirm`, check the facts, then run it
   again with `-accept`.

Removing `inference.db.home` is what marks the restored file as
unconfirmed. If you put a copy in place by hand and keep that file, the
gateway still notices, unless the copy was taken within 10 seconds before
an unclean stop.

**Moving the gateway to another box.**

1. On the old box, take steps 1 and 2 above.
2. On the old box, remove the database files as in step 3, and the vendor
   key, `/etc/carlos-inference/vendor-key`. Both must go: the key alone
   does not stop a second gateway from replicating.
3. On the new box, stage the vendor key at
   `/etc/carlos-inference/vendor-key` (mode 0640, owner
   `root:carlos-inference`), then start both units. The gateway finds no
   database and restores it from the replica.
4. On the new box, run `carlos inference restore confirm`, then
   `-accept`.
5. Set the console's `CONSOLE_INFERENCE_BOX` to the new box's label, which
   the printout shows, and move the `A` record for `inference.<domain>` to
   the new box.

Open grants move with the database. Task tokens keep working once the `A`
record has moved.

**A box with `CARLOS_DEPLOYMENT_DIR`.** If the deployment uses a
directory instead of a bucket, add it to both units with a drop-in:

```ini
# /etc/systemd/system/carlos-inference.service.d/deployment-dir.conf
# and /etc/systemd/system/carlos-inference-litestream.service.d/deployment-dir.conf
[Service]
ReadWritePaths=/srv/deploy
```

The directory must not be under `/data`, `/etc/carlos` or `/run/carlos`.
The units hide those, and `ReadWritePaths=` cannot reach inside a hidden
path.
````

## The guide page (`docs/site/inference.md`)

The whole page. Improve the prose; keep every fact, every endpoint, every number and the JSON blocks' keys and values. The retention sentence stays word for word.

````markdown
# Inference

Your app can call language models through the deployment's inference
gateway, with no model provider key of its own. The gateway speaks the
OpenAI chat completions API and charges each request to your account's
inference balance.

## What your app receives

Turning inference on for an app adds one variable to its config,
`CARLOS_INFERENCE`. It is base64-encoded JSON:

```json
{"url": "https://inference.example.com/v1",
 "key": "cik1.<account>.<app>.<generation>.<secret>",
 "identity": "<account>:<app>:<incarnation>:<generation>"}
```

Point any OpenAI SDK at `url`, with `key` as the API key. Nothing else is
needed.

The key is app-wide. Every instance of the app and every `carlos run` job
holds the same key. If your app runs code you do not trust, keep the key
away from that code and give it a task token instead (below).

The host name, `inference.example.com` here, never changes for a
deployment. If you run an egress proxy, allow that name, not an address:
moving the gateway changes the address. It serves HTTPS on port 443 with
a publicly trusted certificate, never redirects, and streams as
server-sent events.

## Calling a model

Two paths are served:

- `POST /v1/chat/completions`, streaming or not;
- `GET /v1/models`, which lists the models priced in your account's
  currency.

The `model` in each response is the name you asked for, not the model
provider's.

### Fields

The gateway checks every request field. An unknown field is a 400 that
names it.

Forwarded to the model provider: `model`, `messages`,
`max_completion_tokens` (`max_tokens` is accepted as its old name),
`temperature`, `top_p`, `stop`, `seed`, `presence_penalty`,
`frequency_penalty`, `stream`, `stream_options`, `response_format`,
`tools` (function tools only, `strict` included), `tool_choice`,
`parallel_tool_calls`, `reasoning_effort` and `prompt_cache_key`.
`reasoning_effort` works only on a reasoning model, with a value that
model lists. `prompt_cache_key` is dropped if the model provider does not
support it.

Accepted and dropped: `metadata`, `user`, `store: false` and
`prompt_cache_retention` (forwarded where the model provider supports it).

Refused with a 400 that names the field: `n` above 1, `logprobs`,
`top_logprobs`, image and audio content, custom tools, the legacy
`functions` and `function_call`, `modalities`, `audio`, `prediction`,
`service_tier`, `web_search_options`, `store: true`, and these provider
extras: `thinking`, `enable_thinking`, `chat_template_kwargs`,
`chat_template_args`, a `reasoning` object, thinking-budget fields,
`provider`, `providerOptions`, `tool_stream` and `priority`.

### Messages

- Roles are `system`, `developer`, `user`, `assistant` and `tool`.
- Content is a string or an array of `text` parts.
- An assistant message may carry `tool_calls` and one of
  `reasoning_content`, `reasoning` or `reasoning_text`. When it carries
  either, its `content` may be `null`, empty or left out.
- A tool message carries `tool_call_id`, and `name` if you like.
- Any other key on a message is a 400.

Only the `Authorization`, `Content-Type` and `Accept` headers are read.
No header you send reaches the model provider.

### Token limits

`max_completion_tokens` sets the most tokens a completion may use. Leave
it out to get the model's default. Above the model's limit, the request is
refused, never quietly lowered: a shortened completion would look like a
finished one.

A request body may be up to 4 MiB. The first byte of a reply must come
within 60 seconds, the gap between bytes is at most 120 seconds, and a
stream runs for at most 20 minutes.

### Errors

Every error uses OpenAI's shape,
`{"error":{"message","type","code","param"}}`. Act on `code`; `message`
is for people.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `invalid_request_error` | A field is unknown, refused or has a bad value; `param` names it. |
| 401 | `invalid_api_key` | The key or token is unknown, retired or revoked. Stop using it. |
| 401 | `token_expired` | The task token has expired. Get a new one. |
| 402 | `insufficient_balance` | The account balance cannot cover the request. Top up. |
| 402 | `spend_cap_reached` | The grant's spend cap cannot cover the request. |
| 403 | `permission_denied` | A task token on a management path, or a model the grant does not allow. |
| 404 | `model_not_found` | The model does not exist, or is not priced in your account's currency. |
| 404 | `not_found` | The grant or path does not exist. |
| 409 | `grant_closed` | The grant is revoked or expired, so it cannot be renewed. |
| 413 | `request_too_large` | The body is over 4 MiB. |
| 429 | `rate_limit_exceeded` | Too many requests in progress, or too many grants. |
| 502 | `vendor_error` | The model provider failed partway through a non-streaming reply. |
| 503 | `service_unavailable` | Try again after the `Retry-After` header's wait. |

A stream that fails after it has started cannot change its status, which
was already sent. It gets one `data: {"error":{...}}` event instead, then
closes.

## Task tokens for code you do not trust

With its key, your app can start a grant for one piece of work and hand
the work a task token. A task token can call models, within the grant's
spend cap, models and deadline. It cannot start grants, renew itself or
read its grant: those paths answer 403 to a task token. Every path below
takes the app key.

### Starting a grant

```
POST /carlos/v1/grants
{"cap": "2.50", "labels": {"person": "u_7f3a", "task": "t_91c2"},
 "models": ["fast"], "max_inflight": 2, "expires_in": 86400, "token_ttl": 900}
```

It answers 201 with `grant`, `token`, `token_expires_at`,
`grant_expires_at` and `currency`.

- `cap` is required: an amount in your account's currency, as a decimal
  string with at most six decimal places. It is a ceiling, not money set
  aside: the account balance still applies.
- `labels` is optional: `person` and `task`, each at most 64 letters,
  digits, `.`, `_`, `:` or `-`. Use your own pseudonymous ids, never names
  or email addresses. Labels appear only in usage reports.
- `models` defaults to every model.
- `max_inflight` defaults to 2, at most 16.
- `expires_in` defaults to 86400 seconds (24 hours), which is also the
  most. Longer work starts a new grant.
- `token_ttl` defaults to 900 seconds (15 minutes), which is also the
  most.

### Renewing

```
POST /carlos/v1/grants/{grant}/tokens
{"token_ttl": 900}
```

It answers 201 with a new `token` and `token_expires_at`. Renewing mints
a new token; it never extends an old one. A grant has at most two live
tokens, so you can install the new one while the old one still works. A
third mint retires the oldest and ends that token's streams.

### How long a stream can run

A request lives no longer than the token that started it. Renewing later
does not extend a request already running. If you renew at half the
token's life, every 7.5 minutes with the 15-minute default, each request
starts with at least 7.5 minutes left, and that is the longest a stream
can run. If your completions run longer, renew more often so each request
starts with a fresh token, or ask for fewer tokens with
`max_completion_tokens`.

### Checking a grant

```
GET /carlos/v1/grants/{grant}
```

It answers 200 with `grant`, `state` (`open`, `revoked` or `expired`),
`cap`, `spent`, `held`, `in_flight`, `settling`, `labels`, `models`,
`tokens` (each with its `expires_at`), `grant_expires_at` and
`revoked_at`.

### Revoking

```
DELETE /carlos/v1/grants/{grant}
```

It answers 200 with `revoked_at`, `cut` and `settling`. From that answer
on, no request on the grant receives another byte and none is started,
across a gateway restart too. Requests that were running still settle:
each is charged on the model provider's own usage figures.

`settling` in that answer is a count at that moment, as a hint. `GET` is
the authority: once it shows `revoked` with `settling` at 0, `spent` is
final.

A 503 means the revocation was not saved. Send the same `DELETE` again.
If no answer comes at all, the grant ends when its last token expires, at
most 15 minutes after you minted it.

### Usage by person and task

```
GET /carlos/v1/usage?from=2026-11-01&to=2026-11-30&group_by=person
```

It answers 200 with `currency` and `rows`, each with `key`, `requests`,
`input_tokens`, `cached_input_tokens`, `output_tokens` and `charge`.
`from` and `to` are dates in UTC, both included, at most 35 days apart.
`group_by` is `person`, `task` or `grant` (the default). You see only
your own app's usage. Labels are cleared after 90 days; totals stay.

### Limits

Each app may create or renew 20 grants and tokens a second, and hold
2,000 open grants. Above either, the answer is a 429.

## Using Pi

[Pi](https://github.com/earendil-works/pi) is a coding agent that talks
to OpenAI-compatible APIs. This block in Pi's `models.json` makes it send
only what the gateway accepts (checked with Pi 1.7.0):

```json
{
  "providers": {
    "inference": {
      "baseUrl": "https://inference.example.com/v1",
      "api": "openai-completions",
      "apiKey": "TASK_TOKEN",
      "compat": {
        "supportsDeveloperRole": false,
        "supportsStore": true,
        "maxTokensField": "max_completion_tokens",
        "thinkingFormat": "openai"
      },
      "models": [
        {"id": "fast", "input": ["text"], "maxTokens": 8192,
         "compat": {"supportsReasoningEffort": false}},
        {"id": "think", "reasoning": true, "input": ["text"], "maxTokens": 32000,
         "compat": {"supportsReasoningEffort": true}}
      ]
    }
  }
}
```

- Replace `TASK_TOKEN` with a task token, and the model ids with your
  deployment's models.
- Set `maxTokens` for each model at or below that model's limit. Without
  it, Pi asks for 16,384 tokens, which a model with a lower limit refuses.
- `supportsStore: true` makes Pi send `store: false` whatever the base
  URL.
- Mark a model `supportsReasoningEffort: true` only if it is a reasoning
  model.
- Do not add `samplingParams`. Pi applies it last, and it can overwrite
  any field above.

## Where requests go

A deployment has one gateway, on one box in one region. If your app runs
in another region, its prompts travel to that region and the replies come
back from it.

## What is kept

Our retention claim is exact: the CARLOS gateway retains no prompt or
completion. It records usage, the token counts and the charge, against
the grant a request ran under. It never asks the model provider to keep a
completion, which is why `store: true` is refused.

## Retries and boundaries

Every retry is a new request and a new charge, whether your code or your
SDK sends it. There are no idempotency keys. Many SDKs retry on their
own, so set their retry count to what you are willing to pay for.

A task token limits spend, models and time. It does not limit where the
code holding it can connect. If a sandbox should reach nothing but the
gateway, build that boundary yourself, for example with an egress proxy
that allows only `inference.example.com`.
````

## Answer

Return, in this order:

1. A Markdown table with columns `key`, `new`, `why` for every key in the Strings table, `new` equal to `current` where no change is needed, and `why` one line.
2. The usage text, improved, in a fenced block.
3. The printout layout, improved, in a fenced block, with one line per change made below it.
4. The reference section, improved, in full.
5. The guide page, improved, in full.
6. A section `Flags` listing only what Paul must decide: a fact in the text that conflicts with the facts above, a fact you could not verify, or a placeholder whose filling is unclear. Do not list style choices there.

Do not edit any files.
