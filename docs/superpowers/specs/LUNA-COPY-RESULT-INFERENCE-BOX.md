## Strings

| key | new | why |
|---|---|---|
| `usage.restore` | usage: carlos inference restore confirm [-accept <fingerprint>] | Already clear and follows CLI case rules. |
| `flag.accept` | the fingerprint printed by restore confirm; the gateway then serves that database | Makes the link between the fingerprint and the confirmed database clearer. |
| `flag.flush` | wait for the replica to hold the database's final write, then exit (the replicator unit's stop step) | Uses a direct verb while preserving the stop-step context. |
| `env.no_store` | neither CARLOS_DEPLOYMENT_BUCKET nor CARLOS_DEPLOYMENT_DIR is set; this gateway runs only on a platform box | Replaces the indirect explanation with the required configuration and next step. |
| `env.fleet` | CARLOS_FLEET is set; this gateway runs only on a platform box because its store must write to the deployment bucket | Explains why a fleet box cannot run the gateway. |
| `env.no_pubkey` | CARLOS_RELEASE_PUBKEY is not set; add it to /etc/carlos/host.env, then restart carlos-inference.service | Already clear and gives the next step. |
| `env.root` | refusing to run as root: root-owned -wal or -shm files would lock carlos-inference out of its database; run this as carlos-inference | Gives the reason and a direct next step. |
| `keyfile.missing` | %s does not exist; place the vendor key file there (mode 0640, owner root:carlos-inference), then start carlos-inference.service | “Place” is more direct than “stage.” |
| `keyfile.too_large` | %s is over 64 KiB; check that the vendor key file contains only the required settings | Gives a useful next step without assuming a file size. |
| `keyfile.mode` | %s has mode %s; set it to 0640 | States the required mode as the next step. |
| `keyfile.owner` | %s is owned by %s; set its owner to root:carlos-inference | States the required owner as the next step. |
| `keyfile.syntax` | %s is not valid JSON (error at byte %d); fix the JSON at that position | Gives a next step while preserving the byte offset. |
| `keyfile.unknown_field` | %s has an unknown field %s; remove it or use a supported field | Gives a clear next step. |
| `keyfile.version` | %s: v must be 1; set v to 1 | Gives a clear next step. |
| `keyfile.no_vendors` | %s names no vendor; add a vendor under vendors | Already clear and gives the next step. |
| `keyfile.bad_name` | %s: vendor name %s must be 1 to 32 lower-case letters, digits or hyphens; rename it | Adds a direct next step. |
| `keyfile.empty_key` | %s: vendor %s has an empty key; add its key | Gives a direct next step without echoing any secret. |
| `keyfile.no_caps` | %s: vendor %s has no caps; add the caps object for its provider | Already clear and gives the next step. |
| `keyfile.bad_caps` | %s: vendor %s: caps: %s | The underlying caps error should explain the fix; no extra wording is needed. |
| `keyfile.bad_base_url` | %s: vendor %s: base_url must start with https://, or use http:// only for a loopback address | Makes the loopback exception easier to scan. |
| `keyfile.alert` | vendor key file %s not reloaded: %s; the previously loaded keys remain in use | Removes the all-caps alert and clarifies which keys remain active. |
| `keyfile.restart` | vendor key file %s: vendor %s was added or removed, or its base_url or caps changed; restart carlos-inference.service to apply the change | Replaces “it” with the specific change being applied. |
| `serve.label_empty` | waiting for this box's label; the gateway starts when the label is set | Makes the condition and next step clearer. |
| `serve.label_invalid` | waiting for a valid box label: %s is not valid; set a valid label | Replaces “is not one” with plain wording and a next step. |
| `serve.pending` | restore pending (%s): the gateway serves nothing until root runs carlos inference restore confirm on this box | Already clear and gives the required action. |
| `serve.vendor` | vendor %s: %s | The vendor error supplies the detail; the wrapper is already concise. |
| `serve.recover` | recovery at start failed: %s; the unit will restart and try again | Makes the unit's next action direct. |
| `ensure.remove` | cannot remove %s before restoring: %s; check the error, then retry the restore | Adds a next step while retaining the underlying error. |
| `ensure.list` | cannot list the replica, so no database was created: %s; fix replica access, then retry | Explains the consequence and gives a next step. |
| `ensure.restore` | restoring from the replica failed: %s; fix the error, then retry | Adds a direct next step. |
| `ensure.check` | the restored database failed its check and was not used: %s; fix the cause, then restore again | Preserves the refusal and gives a next step. |
| `replicate.waiting` | waiting for carlos inference restore confirm: nothing is replicated until the database is confirmed | Already clear and follows CLI case rules. |
| `replicate.confirm_error` | cannot read whether the database is confirmed: %s; checking again in 10 s | Already clear and gives the next step. |
| `replicate.old_litestream` | %s reports %s; the replicator needs litestream 0.5 or later (0.5.15 is tested); install a supported version | Adds the needed next step. |
| `replicate.config_header` | # generated by carlos inference replicate at every start; do not edit | Uses lower case as required for CLI and journal text. |
| `flush.nothing` | nothing to ship: the database is not confirmed, so it was never replicated | Already clear and gives the reason. |
| `flush.shipped` | final WAL shipped: write_seq %d | Already concise and clear. |
| `flush.behind` | replica behind: local %d (marker %s), replica %d (marker %s); delete nothing; fix bucket access, start both units, then stop them again | Makes the recovery sequence easier to follow. |
| `flush.confirm_error` | cannot read whether the database is confirmed: %s | The underlying error provides the detail; the operator can retry the stop step. |
| `reason.new` | new database | Required phrase; already concise. |
| `reason.restored` | restored from the replica | Required phrase; already concise. |
| `reason.changed` | file changed | Keeps the required journal and test substring. |
| `confirm.not_root` | run this as root: only root can confirm a restore | Already clear and gives the next step. |
| `confirm.gateway_down` | the gateway is not running on this box; start carlos-inference.service, then run this again | Uses a semicolon to join the clauses. |
| `confirm.forbidden` | the gateway refused this user; only root can confirm a restore | Uses a semicolon and states who can act. |
| `confirm.not_pending` | nothing to confirm: the database on this box is already confirmed | Already clear and concise. |
| `confirm.mismatch` | that fingerprint does not match this database; run carlos inference restore confirm and check the facts again | Uses the required semicolon and gives the next step. |
| `confirm.ok` | confirmed: the gateway starts serving this database, and the replicator ships it within 10 s | Removes “now” and keeps the timing. |
| `confirm.recovery_failed` | confirmed, but recovery failed: %s; the gateway retries every 30 s and the replicator ships the database meanwhile; see journalctl -u carlos-inference.service | Already gives the state, retry behavior and where to look. |
| `confirm.not_confirmed` | not confirmed: %s; run carlos inference restore confirm again to check the state | Removes the indirect “does not show as confirmed yet.” |
| `confirm.unknown` | confirm sent, but the result is unknown: %s; run carlos inference restore confirm to check the state | Replaces “whether it took” with direct wording. |
| `print.header` | restore pending: %s | Already concise and preserves the required reason phrases. |
| `print.serves_nothing` | the gateway on this box serves nothing until this database is confirmed | Already clear and direct. |
| `print.this_box` | this box       %s | Already clear. |
| `print.gateway_box_same` | gateway_box    %s (the signed object names this box) | Already clear. |
| `print.gateway_box_other` | gateway_box    %s (the signed object names another box) | Already clear. |
| `print.gateway_box_unknown` | gateway_box    unknown | Already clear. |
| `print.move_hint` | moving the gateway here? confirm, then set CONSOLE_INFERENCE_BOX to %s | Already gives the two actions in order. |
| `print.not_move` | otherwise, do not confirm on this box | The comma makes the conditional easier to read. |
| `print.src_restored` | restored database | Already clear. |
| `print.src_hb` | heartbeat %s | Already clear. |
| `print.fact_restored` | last settlement %s, revision %d | Already clear. |
| `print.fact_hb` | written %s, revision %d | Already clear. |
| `print.newest` | (newest; compared below) | Uses the required separator between clauses. |
| `print.hb_missing` | none in the bucket | Already clear. |
| `print.hb_unreadable` | could not be read: %s | Already clear and preserves the read error. |
| `print.hb_pending` | written %s by this gateway while pending; it shows the restored database, not the state before the restore | Uses a semicolon and keeps the key caveat. |
| `print.no_comparison` | no heartbeat from before the restore to compare with | Already clear. |
| `print.none` | none | Already clear. |
| `print.balances_title` | available balance, by account | Already clear. |
| `print.col_account` | account | Already clear. |
| `print.col_restored` | restored | Already clear. |
| `print.col_hb` | heartbeat | Already clear. |
| `print.credits_title` | credit ids applied, by account | Already clear. |
| `print.col_cr_restored` | restored / all time | Already clear. |
| `print.col_cr_hb` | heartbeat / 90 days | Already clear. |
| `print.col_cr_object` | signed / object | Already clear. |
| `print.col_cr_missing` | signed, not / restored | Already clear. |
| `print.signed_will_apply` | the gateway applies signed credits it has not restored once it serves | Already clear. |
| `print.refused` | refused credit ids, not counted above: %s | Already clear. |
| `print.object_expired` | signed object revision %d expired at %s; its credits are shown for comparison only | Already clear and uses a semicolon. |
| `print.object_bad` | signed object not shown: %s | Already clear and preserves the verification error. |
| `print.captured` | facts captured at %s, when the gateway started | Already clear. |
| `print.run` | to serve this database, run: | Already clear. |
| `print.accept_line` | carlos inference restore confirm -accept %s | Already clear. |
| `print.dont` | if anything looks wrong, do not confirm; stop carlos-inference.service and restore again | Uses a semicolon and keeps the safe next steps. |

## Usage text

```text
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

## Printout layout

```text
restore pending: restored from the replica
the gateway on this box serves nothing until this database is confirmed

this box       box-a1
gateway_box    box-old (the signed object names another box)
moving the gateway here? confirm, then set CONSOLE_INFERENCE_BOX to box-a1
otherwise do not confirm on this box

restored database    last settlement 2026-11-30 14:02:11Z, revision 412
heartbeat box-old    written 2026-11-30 14:03:05Z, revision 412 (newest;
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
if anything looks wrong, do not confirm; stop carlos-inference.service and
restore again
```

Changes: the heartbeat annotation now uses a semicolon; the final warning uses a semicolon between the refusal and the recovery steps. The section order is useful: restore state and box identity come first, followed by the comparison facts and the exact confirmation command.

## Reference section

### carlos inference

The inference gateway lets your apps call language models without a model provider key of their own. One platform box per deployment runs it as `carlos-inference.service`, with the replicator `carlos-inference-litestream.service` beside it. The inference guide explains how apps call it.

```sh
carlos inference restore confirm
carlos inference restore confirm -accept 3f9a0c1d2e4b5a69
```

The two units run `serve` and `replicate`; you do not type those commands. The command you run is `restore confirm`, as root on the gateway box. The gateway starts with its database pending and serves nothing until you confirm it. This applies after the first start, any restore and any move.

With no flag, the command prints the database facts beside the newest heartbeats and the credits in the signed authority object. It then prints the exact command to confirm the database. Use the printed fingerprint with `-accept` to confirm the facts you checked.

On first start, the replica is empty, so the gateway creates an empty database. It is pending like any other database; confirm it once.

**Restoring the database.** Use these steps for every restore, including a rollback on the same box or recovery after a loss:

1. Stop both units with one command: `systemctl stop carlos-inference carlos-inference-litestream`. The gateway stops first and commits its final settlements. The replicator then waits for the replica to hold the final write.
2. Run `systemctl show -p Result --value carlos-inference-litestream`. It must print `success`. If it prints anything else, delete nothing. Start both units, fix the box's access to the deployment bucket, then return to step 1.
3. In `/var/lib/carlos-inference`, remove `inference.db`, `inference.db-wal`, `inference.db-shm` and `inference.db.home`, then start both units. The gateway restores the database from the replica.
4. Run `carlos inference restore confirm`, check the facts, then run it again with `-accept`.

Removing `inference.db.home` marks the restored file as unconfirmed. If you put a copy in place by hand and keep that file, the gateway still detects the change, unless the copy was taken within 10 seconds before an unclean stop.

**Moving the gateway to another box.**

1. On the old box, take steps 1 and 2 above.
2. On the old box, remove the database files as in step 3 and remove `/etc/carlos-inference/vendor-key`. Remove both: the key alone does not stop a second gateway from replicating.
3. On the new box, stage the vendor key at `/etc/carlos-inference/vendor-key` with mode 0640 and owner `root:carlos-inference`. Then start both units. The gateway finds no database and restores it from the replica.
4. On the new box, run `carlos inference restore confirm`, check the facts, then run it again with `-accept`.
5. Set the console's `CONSOLE_INFERENCE_BOX` to the new box's label shown in the printout, then move the `A` record for `inference.<domain>` to the new box.

Open grants move with the database. Task tokens keep working once the `A` record has moved.

**A box with `CARLOS_DEPLOYMENT_DIR`.** If the deployment uses a directory instead of a bucket, add it to both units with a drop-in:

```ini
# /etc/systemd/system/carlos-inference.service.d/deployment-dir.conf
# and /etc/systemd/system/carlos-inference-litestream.service.d/deployment-dir.conf
[Service]
ReadWritePaths=/srv/deploy
```

The directory must not be under `/data`, `/etc/carlos` or `/run/carlos`. The units hide those paths, and `ReadWritePaths=` cannot reach inside a hidden path.

## Guide page

# Inference

Your app can call language models through the deployment's inference gateway without its own model provider key. The gateway speaks the OpenAI chat completions API. Each request is charged to your account's inference balance.

## What your app receives

Enabling inference for an app adds one config variable, `CARLOS_INFERENCE`. Its value is base64-encoded JSON:

```json
{"url": "https://inference.example.com/v1",
 "key": "cik1.<account>.<app>.<generation>.<secret>",
 "identity": "<account>:<app>:<incarnation>:<generation>"}
```

Set `url` as the base URL in any OpenAI SDK and use `key` as the API key.

The key is shared by the app's instances and every `carlos run` job. If the app runs code you do not trust, keep the key away from that code and give it a task token instead (see below).

The host name, `inference.example.com` here, stays the same for a deployment. If you use an egress proxy, allow that name rather than an address because moving the gateway changes its address. The gateway serves HTTPS on port 443 with a publicly trusted certificate. It never redirects and streams as server-sent events.

## Calling a model

The gateway serves two paths:

- `POST /v1/chat/completions` for streaming and non-streaming requests;
- `GET /v1/models` for the models priced in your account's currency.

Each response's `model` is the name you requested, not the model provider's model id.

### Fields

The gateway checks every request field. An unknown field gets a 400 response that names it.

Forwarded to the model provider: `model`, `messages`, `max_completion_tokens` (`max_tokens` is accepted as its old name), `temperature`, `top_p`, `stop`, `seed`, `presence_penalty`, `frequency_penalty`, `stream`, `stream_options`, `response_format`, `tools` (function tools only, including `strict`), `tool_choice`, `parallel_tool_calls`, `reasoning_effort` and `prompt_cache_key`. `reasoning_effort` is accepted only for a reasoning model, and only with a value that model lists. `prompt_cache_key` is dropped when the model provider does not support it.

Accepted and dropped: `metadata`, `user`, `store: false` and `prompt_cache_retention`. The gateway forwards `prompt_cache_retention` only when the model provider supports it.

Refused with a 400 response naming the field: `n` above 1, `logprobs`, `top_logprobs`, image and audio content, custom tools, the legacy `functions` and `function_call`, `modalities`, `audio`, `prediction`, `service_tier`, `web_search_options`, `store: true`, and provider extras: `thinking`, `enable_thinking`, `chat_template_kwargs`, `chat_template_args`, a `reasoning` object, thinking-budget fields, `provider`, `providerOptions`, `tool_stream` and `priority`.

### Messages

- Roles: `system`, `developer`, `user`, `assistant` and `tool`.
- Content: a string or an array of `text` parts.
- An assistant message may carry `tool_calls` and one of `reasoning_content`, `reasoning` or `reasoning_text`. When it carries either, `content` may be `null`, empty or absent.
- A tool message carries `tool_call_id` and may include `name`.
- Any other key on a message gets a 400 response.

The gateway reads only the `Authorization`, `Content-Type` and `Accept` headers. It does not forward client headers to the model provider.

### Token limits

`max_completion_tokens` sets the maximum number of tokens in a completion. If omitted, the model's default applies. A value above the model's limit is refused, never silently lowered: a shorter completion could look complete when it is not.

A request body can be up to 4 MiB. The first reply byte must arrive within 60 seconds. The gap between bytes can be at most 120 seconds, and a stream can run for at most 20 minutes.

### Errors

Every error uses OpenAI's shape, `{"error":{"message","type","code","param"}}`. Act on `code`; `message` is for people.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `invalid_request_error` | A field is unknown, refused or has a bad value; `param` names it. |
| 401 | `invalid_api_key` | The key or token is unknown, retired or revoked. Stop using it. |
| 401 | `token_expired` | The task token has expired. Get a new one. |
| 402 | `insufficient_balance` | The account balance cannot cover the request. Top up. |
| 402 | `spend_cap_reached` | The grant's spend cap cannot cover the request. |
| 403 | `permission_denied` | A task token was used on a management path, or the grant does not allow the model. |
| 404 | `model_not_found` | The model does not exist or is not priced in your account's currency. |
| 404 | `not_found` | The grant or path does not exist. |
| 409 | `grant_closed` | The grant is revoked or expired, so it cannot be renewed. |
| 413 | `request_too_large` | The body is over 4 MiB. |
| 429 | `rate_limit_exceeded` | Too many requests are in progress, or too many grants exist. |
| 502 | `vendor_error` | The model provider failed partway through a non-streaming reply. |
| 503 | `service_unavailable` | Try again after the wait in the `Retry-After` header. |

A stream that fails after it starts cannot change its status because that status was already sent. The gateway sends one `data: {"error":{...}}` event, then closes the stream.

## Task tokens for code you do not trust

Your app can start a grant for one piece of work, then give that work a task token. The token can call models within the grant's spend cap, model list and deadline. It cannot start grants, renew itself or read its grant; those requests get 403 responses. Every path below requires the app key.

### Starting a grant

```
POST /carlos/v1/grants
{"cap": "2.50", "labels": {"person": "u_7f3a", "task": "t_91c2"},
 "models": ["fast"], "max_inflight": 2, "expires_in": 86400, "token_ttl": 900}
```

The response is 201 and includes `grant`, `token`, `token_expires_at`, `grant_expires_at` and `currency`.

- `cap` is required. It is an amount in your account's currency, written as a decimal string with at most six decimal places. It sets a ceiling, not money set aside; the account balance still applies.
- `labels` is optional: `person` and `task`, each at most 64 characters containing letters, digits, `.`, `_`, `:` or `-`. Use your own pseudonymous ids, not names or email addresses. Labels appear only in usage reports.
- `models` defaults to every model.
- `max_inflight` defaults to 2, with a maximum of 16.
- `expires_in` defaults to 86400 seconds (24 hours), which is also the maximum. For longer work, start a new grant.
- `token_ttl` defaults to 900 seconds (15 minutes), which is also the maximum.

### Renewing

```
POST /carlos/v1/grants/{grant}/tokens
{"token_ttl": 900}
```

The response is 201 and includes a new `token` and `token_expires_at`. Renewal mints a new token; it never extends an old one. A grant can have at most two live tokens, so you can install the new one while the old one still works. A third token retires the oldest and ends its streams.

### How long a stream can run

A request lasts no longer than the token that started it. Renewing a token does not extend an existing request. With the 15-minute default, renewing every 7.5 minutes means each request starts with at least 7.5 minutes left. That is the longest a stream can run. For longer completions, renew more often so each request starts with a fresh token, or ask for fewer tokens with `max_completion_tokens`.

### Checking a grant

```
GET /carlos/v1/grants/{grant}
```

The response is 200 and includes `grant`, `state` (`open`, `revoked` or `expired`), `cap`, `spent`, `held`, `in_flight`, `settling`, `labels`, `models`, `tokens` (each with its `expires_at`), `grant_expires_at` and `revoked_at`.

### Revoking

```
DELETE /carlos/v1/grants/{grant}
```

The response is 200 and includes `revoked_at`, `cut` and `settling`. From then on, no request on the grant receives another byte and no new request is admitted, even across a gateway restart. Requests already running still settle, charged using the model provider's own usage figures.

`settling` is a count at that moment and is advisory. `GET` is the authority on finality: once it shows `revoked` with `settling` at 0, `spent` is final.

A 503 means the revocation was not saved; send the same `DELETE` again. If you get no answer, the grant ends when its last token expires, no more than 15 minutes after it was minted.

### Usage by person and task

```
GET /carlos/v1/usage?from=2026-11-01&to=2026-11-30&group_by=person
```

The response is 200 and includes `currency` and `rows`. Each row has `key`, `requests`, `input_tokens`, `cached_input_tokens`, `output_tokens` and `charge`. `from` and `to` are UTC dates, both included, at most 35 days apart. `group_by` is `person`, `task` or `grant` (the default). You see only your app's usage. Labels are cleared after 90 days; totals remain.

### Limits

Each app can create grants and renew tokens at a rate of 20 per second, and can have 2,000 open grants. Exceed either limit and the gateway returns 429.

## Using Pi

[Pi](https://github.com/earendil-works/pi) is a coding agent that talks to OpenAI-compatible APIs. This block in Pi's `models.json` configures it to send only fields the gateway accepts (checked with Pi 1.7.0):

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

- Replace `TASK_TOKEN` with a task token, and the model ids with your deployment's models.
- Set each model's `maxTokens` at or below its limit. Without it, Pi asks for 16,384 tokens, which a model with a lower limit refuses.
- `supportsStore: true` makes Pi send `store: false` regardless of the base URL.
- Set `supportsReasoningEffort: true` only for a reasoning model.
- Do not add `samplingParams`. Pi applies it last and can overwrite any field above.

## Where requests go

Each deployment has one gateway, on one box in one region. Apps in other regions send prompts to that region and receive the replies there.

## What is kept

the CARLOS gateway retains no prompt or completion. It records usage, token counts and the charge against the grant used for each request. It never asks the model provider to keep a completion, which is why `store: true` is refused.

## Retries and boundaries

Every retry, whether sent by an SDK or by your app, is a new request and a new charge. There are no idempotency keys. Many SDKs retry automatically, so set their retry count to what you are willing to pay for.

A task token limits spend, models and time. It does not limit where the code holding it can connect. If a sandbox should reach only the gateway, set that boundary yourself, for example with an egress proxy that allows only `inference.example.com`.

## Flags

- The guide's grant response lists `state` as only `open`, `revoked` or `expired`, but the facts above also name `cap`, `spent`, `held`, `in_flight`, `settling` as states. Please confirm the complete set of possible values.
- The guide says usage dates may be at most 35 days apart. The facts say “at most 35 days” without clarifying whether that means the interval between dates or the number of inclusive dates; confirm the intended limit.
- The `keyfile.too_large` row says a vendor key file is “a few hundred bytes,” but the stated limit is 64 KiB. I removed the size estimate because the brief does not otherwise establish it as a fact.
- The key file names `base_url`, `key` and `caps`, while the cap error refers to “its provider.” Confirm whether the caps are provider-specific or model-specific.