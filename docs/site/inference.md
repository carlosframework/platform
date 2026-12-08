# Inference

Your app can call language models through the deployment's inference gateway
without its own model provider key. The gateway speaks the OpenAI chat
completions API. Each request is charged to your account's inference
balance.

## What your app receives

Turn it on for an app with `carlos inference enable -app <app>`.
Enabling inference for an app adds one config variable, `CARLOS_INFERENCE`.
Its value is base64-encoded JSON:

```json
{"url": "https://inference.example.com/v1",
 "key": "cik1.<account>.<app>.<generation>.<secret>",
 "identity": "<account>:<app>:<incarnation>:<generation>"}
```

Set `url` as the base URL in any OpenAI SDK and use `key` as the API key.

The key is shared by the app's instances and every `carlos run` job. If the
app runs code you do not trust, keep the key away from that code and give it
a task token instead (see below).

The host name, `inference.example.com` here, stays the same for a
deployment. If you use an egress proxy, allow that name rather than an
address because moving the gateway changes its address. The gateway serves
HTTPS on port 443 with a publicly trusted certificate. It never redirects
and streams as server-sent events.

## Calling a model

The gateway serves two paths:

- `POST /v1/chat/completions` for streaming and non-streaming requests;
- `GET /v1/models` for the models priced in your account's currency.

Each response's `model` is the name you requested, not the model provider's
model id.

### Fields

The gateway checks every request field. An unknown field gets a 400 response
that names it.

Forwarded to the model provider: `model`, `messages`,
`max_completion_tokens` (`max_tokens` is accepted as its old name),
`temperature`, `top_p`, `stop`, `seed`, `presence_penalty`,
`frequency_penalty`, `stream`, `stream_options`, `response_format`, `tools`
(function tools only, including `strict`), `tool_choice`,
`parallel_tool_calls`, `reasoning_effort` and `prompt_cache_key`.
`reasoning_effort` is accepted only for a reasoning model, and only with a
value that model lists. `prompt_cache_key` is dropped when the model
provider does not support it.

Accepted and dropped: `metadata`, `user`, `store: false` and
`prompt_cache_retention`. The gateway forwards `prompt_cache_retention` only
when the model provider supports it.

Refused with a 400 response naming the field: `n` above 1, `logprobs`,
`top_logprobs`, image and audio content, custom tools, the legacy
`functions` and `function_call`, `modalities`, `audio`, `prediction`,
`service_tier`, `web_search_options`, `store: true`, and provider extras:
`thinking`, `enable_thinking`, `chat_template_kwargs`, `chat_template_args`,
a `reasoning` object, thinking-budget fields, `provider`, `providerOptions`,
`tool_stream` and `priority`.

### Messages

- Roles: `system`, `developer`, `user`, `assistant` and `tool`.
- Content: a string or an array of `text` parts.
- An assistant message may carry `tool_calls` and one of
  `reasoning_content`, `reasoning` or `reasoning_text`. When it carries
  either, `content` may be `null`, empty or absent.
- A tool message carries `tool_call_id` and may include `name`.
- Any other key on a message gets a 400 response.

The gateway reads only the `Authorization`, `Content-Type` and `Accept`
headers. It does not forward client headers to the model provider.

### Token limits

`max_completion_tokens` sets the maximum number of tokens in a completion.
If omitted, the model's default applies. A value above the model's limit is
refused, never silently lowered: a shorter completion could look complete
when it is not.

A request body can be up to 4 MiB. The first reply byte must arrive within
60 seconds. The gap between bytes can be at most 120 seconds, and a stream
can run for at most 20 minutes.

### Errors

Every error uses OpenAI's shape,
`{"error":{"message","type","code","param"}}`. Act on `code`; `message` is
for people.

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

A stream that fails after it starts cannot change its status because that
status was already sent. The gateway sends one `data: {"error":{...}}`
event, then closes the stream.

## Task tokens for code you do not trust

Your app can start a grant for one piece of work, then give that work a task
token. The token can call models within the grant's spend cap, model list
and deadline. It cannot start grants, renew itself or read its grant; those
requests get 403 responses. Every path below requires the app key.

### Starting a grant

```http
POST /carlos/v1/grants
{"cap": "2.50", "labels": {"person": "u_7f3a", "task": "t_91c2"},
 "models": ["fast"], "max_inflight": 2, "expires_in": 86400, "token_ttl": 900}
```

The response is 201 and includes `grant`, `token`, `token_expires_at`,
`grant_expires_at` and `currency`.

- `cap` is required. It is an amount in your account's currency, written as
  a decimal string with at most six decimal places. It sets a ceiling, not
  money set aside; the account balance still applies.
- `labels` is optional: `person` and `task`, each at most 64 characters
  containing letters, digits, `.`, `_`, `:` or `-`. Use your own
  pseudonymous ids, not names or email addresses. Labels appear only in
  usage reports.
- `models` defaults to every model.
- `max_inflight` defaults to 2, with a maximum of 16.
- `expires_in` defaults to 86400 seconds (24 hours), which is also the
  maximum. For longer work, start a new grant.
- `token_ttl` defaults to 900 seconds (15 minutes), which is also the
  maximum.

### Renewing

```http
POST /carlos/v1/grants/{grant}/tokens
{"token_ttl": 900}
```

The response is 201 and includes a new `token` and `token_expires_at`.
Renewal mints a new token; it never extends an old one. A grant can have at
most two live tokens, so you can install the new one while the old one still
works. A third token retires the oldest and ends its streams.

### How long a stream can run

A request lasts no longer than the token that started it. Its stream is
cut when the token expires or is retired. Minting a third token retires the
oldest live token, even if it has time left. Renewing does not extend a
request that is already running. With the 15-minute default, renewing
every 7.5 minutes and starting each request on the newest token gives it at
least 7.5 minutes of token life. Renewing more often does not give streams
more time. Since only two tokens can be live, it retires tokens sooner and
cuts their streams. For longer completions, ask for fewer tokens with
`max_completion_tokens`, or coordinate renewal with active streams: do not
mint a third token while the oldest live token still has a stream running.

### Checking a grant

```http
GET /carlos/v1/grants/{grant}
```

The response is 200 and includes `grant`, `state` (`open`, `revoked` or
`expired`), `cap`, `spent`, `held`, `in_flight`, `settling`, `labels`,
`models`, `tokens` (each with its `expires_at`), `grant_expires_at` and
`revoked_at`.

### Revoking

```http
DELETE /carlos/v1/grants/{grant}
```

The response is 200 and includes `revoked_at`, `cut` and `settling`. From
then on, no request on the grant receives another byte and no new request is
admitted, even across a gateway restart. Requests already running still
settle, charged using the model provider's own usage figures.

`settling` is a count at that moment and is advisory. `GET` is the authority
on finality: once it shows `revoked` with `settling` at 0, `spent` is final.

A 503 means the revocation was not saved; send the same `DELETE` again. If
you get no answer, the grant ends when its last token expires, no more than
15 minutes after it was minted.

### Usage by person and task

```http
GET /carlos/v1/usage?from=2026-11-01&to=2026-11-30&group_by=person
```

The response is 200 and includes `currency` and `rows`. Each row has `key`,
`requests`, `input_tokens`, `cached_input_tokens`, `output_tokens` and
`charge`. `from` and `to` are UTC dates, both included, and the range covers
at most 35 days. `group_by` is `person`, `task` or `grant` (the default).
You see only your app's usage. Labels are cleared after 90 days; totals
remain.

### Limits

Each app can create grants and renew tokens at a rate of 20 per second, and
can have 2,000 open grants. Exceed either limit and the gateway returns 429.

## Using Pi

[Pi](https://github.com/earendil-works/pi) is a coding agent that talks to
OpenAI-compatible APIs. This block in Pi's `models.json` configures it to
send only fields the gateway accepts (checked with Pi 1.7.0):

```json
{
  "providers": {
    "inference": {
      "baseUrl": "https://inference.example.com/v1",
      "api": "openai-completions",
      "apiKey": "API_KEY",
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

- Replace the model ids with your deployment's models.
- Set each model's `maxTokens` at or below its limit. Without it, Pi asks
  for 16,384 tokens, which a model with a lower limit refuses.
- `supportsStore: true` makes Pi send `store: false` regardless of the base
  URL.
- Set `supportsReasoningEffort: true` only for a reasoning model.
- Do not add `samplingParams`. Pi applies it last and can overwrite any
  field above.

Put the app key in `apiKey` only if Pi runs code you trust; the app key
does not expire. A task token expires within 15 minutes, so one pasted into
`apiKey` soon stops working. To give Pi a task token, run a small local
relay between Pi and the gateway. Point `baseUrl` at the relay. Your
trusted code outside Pi's sandbox renews the token, and the relay attaches
the current token to each request. `apiKey` is a placeholder that the relay
replaces. The gateway does not provide the relay.

## Where requests go

A deployment has one gateway, on one box in one region. If your app runs in
another region, its prompts travel to that region and the replies come back
from it.

## What is kept

Our retention claim is exact: the CARLOS gateway retains no prompt or
completion. It records each request's usage: its token counts and its
charge. It never asks the model provider to keep a completion, which is why
`store: true` is refused.

## Retries and boundaries

Every retry, whether sent by an SDK or by your app, is a new request and a
new charge. There are no idempotency keys. Many SDKs retry automatically, so
set their retry count to what you are willing to pay for.

A task token limits spend, models and time. It does not limit where the code
holding it can connect. If a sandbox should reach only the gateway, set that
boundary yourself, for example with an egress proxy that allows only
`inference.example.com`.
