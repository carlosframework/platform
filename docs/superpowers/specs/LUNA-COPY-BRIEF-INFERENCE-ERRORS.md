# Copy pass brief: inference error messages (plan 1, Task 0)

You are reviewing error messages for an OpenAI-compatible model API on a hosting platform. Paul, the owner, delegated this review to you instead of reading every string himself. Apply his house rules and return improved strings.

The readers are developers and coding agents. Each string is the `message` of an error envelope, `{"error":{"message","type","code","param"}}`. Clients and agents act on `code` and `param`; `message` is the only part a person reads, and the only part that is copy.

## House rules

- No em dashes or en dashes used as dashes. Where you would use one, end the sentence with a full stop and start a new one.
- Plain words, short sentences, no jargon, no marketing tone, no exclamation marks. Sentence case. Each message ends with a full stop.
- Keep every `%s` and `%d` placeholder, in the same order and count. Do not add new placeholders.
- A request field name appears only through `%s`, never typed into the text. Header names (`Authorization`, `Retry-After`), the path `GET /v1/models`, and fixed values such as role names or `person, task or grant` may stay as they are.
- Do not name the product. "The model provider" means the upstream vendor; do not name a vendor either.
- Never echo a value the caller sent. Messages name the field, not its contents.
- Every 401, 402 and 429 message tells the caller what to do next: renew (get a new token), top up, wait, or stop.

## Facts that must stay true

- The `code` (the key's first part, before any dot) is machine-read and never changes. Only `message` is copy. Each status means one thing:
  - 400 `invalid_request_error`: an unknown or refused field, or a bad value; `param` names it.
  - 401 `invalid_api_key`: the key or token is unknown, retired or revoked (a security event, not billing). Also a missing bearer.
  - 401 `token_expired`: a task token is past its expiry; the holder should renew. This is split out so a runner can tell "renew" from "stop".
  - 402 `insufficient_balance`: the account's available balance cannot cover the request's hold. Fixed by a top-up. The body also carries the remaining balance.
  - 402 `spend_cap_reached`: the grant's remaining cap cannot cover the hold. The body carries what remains.
  - 403 `permission_denied`: a task token on a management path, or a model the grant does not allow.
  - 404 `model_not_found`: unknown model alias, or one not priced in the account's currency.
  - 404 `not_found`: grant unknown, or another app's grant (the two must read identically, so the message must not hint which), or an unknown path.
  - 409 `grant_closed`: renewing a grant that is closing, revoked or expired.
  - 413 `request_too_large`: request body over the 4 MiB cap.
  - 429 `rate_limit_exceeded`: an in-flight cap (account or grant) is full, or the app's mint rate (20 grant creations and renewals per second) or open-grant limit (2,000) is reached.
  - 502 `vendor_error`: the vendor failed after the first byte of a non-streaming response.
  - 503 `service_unavailable`: the vendor refused before any token, the service's access list is stale, the service is starting or draining, or a revoke could not be saved. A `Retry-After` header is always set.
- A 400 over a token cap is refused, never silently clamped. Leaving the field out uses the model's default.
- Only text content is supported. Completions are never stored (`store: true` is refused).
- `n` above 1 is refused. Function tools are the only tool type.
- Grant limits: `cap` is a positive decimal string with at most six decimal places; labels are `person` and `task`, each at most 64 characters of letters, digits, `.`, `_`, `:` and `-` (apps should use opaque ids; the charset rules out email addresses); `max_inflight` is 1 to 16; `expires_in` at most 86,400 seconds (24 hours); `token_ttl` at most 900 seconds (15 minutes).
- Usage reports take `from` and `to` as `YYYY-MM-DD`, inclusive, spanning at most 35 days; `group_by` is `person`, `task` or `grant`.
- A task token cannot renew itself. Only the app, holding the app key, mints a new token or a new grant.
- When a revoke cannot be saved (503), the grant is already refused in memory, and repeating the same request retries the save.

## How the strings combine

`%s` is filled with the error's `param`: a field path such as `max_completion_tokens`, `messages[2].content`, `messages[1].content[0].type`, `tools[0].type`, `labels.team` or `to`. In `invalid_request_error.max_tokens_conflict` the two `%s` are `max_tokens` and `max_completion_tokens`, in that order.

Example renderings (current text):

- `Unknown field messages[2].reasoning_details. Remove it and try again.`
- `max_completion_tokens is above this model's limit. Lower it, or leave it out to use the model's default.`
- `expires_in must be a positive whole number of seconds, at most 86400 (24 hours).`

The in-stream message (`stream.vendor_error`) arrives as a `data: {"error":{...}}` event after a 200 has already started; the stream closes after it.

## Strings

| key | current |
|---|---|
| `invalid_request_error.not_json` | The request body must be a single JSON object. |
| `invalid_request_error.unknown_field` | Unknown field %s. Remove it and try again. |
| `invalid_request_error.required` | %s is required. |
| `invalid_request_error.invalid_value` | %s has an invalid value. |
| `invalid_request_error.refused_n` | %s must be 1 or left out. Send one request for each completion you need. |
| `invalid_request_error.refused_logprobs` | Log probabilities are not available. Remove %s and try again. |
| `invalid_request_error.refused_media` | Only text content is supported, and %s is not text. Send text parts only. |
| `invalid_request_error.refused_tool_kind` | %s is not supported. Use function tools instead. |
| `invalid_request_error.refused_vendor_extra` | %s is a provider-specific setting and is not supported. Remove it and try again. |
| `invalid_request_error.refused_feature` | %s is not supported. Remove it and try again. |
| `invalid_request_error.refused_store` | Completions are never stored, so %s must be false or left out. |
| `invalid_request_error.unknown_role` | %s is not a supported role. Use system, developer, user, assistant or tool. |
| `invalid_request_error.empty_assistant` | %s is empty. An assistant message needs content, tool calls or reasoning. |
| `invalid_request_error.two_reasoning_fields` | %s is a second reasoning field. An assistant message can carry only one. |
| `invalid_request_error.input_cap` | The request is too long for this model. Shorten %s or the tool definitions and try again. |
| `invalid_request_error.token_cap` | %s is above this model's limit. Lower it, or leave it out to use the model's default. |
| `invalid_request_error.reasoning_not_supported` | %s is not supported on this model. Remove it, or use a reasoning model. |
| `invalid_request_error.reasoning_value` | %s has a value this model does not accept. |
| `invalid_request_error.max_tokens_conflict` | %s and %s have different values. Send only one of them. |
| `invalid_request_error.vendor_rejected` | The model provider rejected this request as invalid. Check the request and try again. |
| `invalid_request_error.grant_cap` | %s must be a positive amount as a decimal string, with at most six decimal places. |
| `invalid_request_error.grant_cap_too_large` | %s is above the largest spend cap allowed. |
| `invalid_request_error.grant_label_key` | %s is not a supported label. |
| `invalid_request_error.grant_label_value` | %s must be at most 64 characters of letters, digits, dots, underscores, colons or hyphens. Use an opaque id, not a name or email address. |
| `invalid_request_error.grant_models` | %s names a model that does not exist or is not offered in this account's currency. |
| `invalid_request_error.grant_max_inflight` | %s must be a whole number from 1 to 16. |
| `invalid_request_error.grant_expires_in` | %s must be a positive whole number of seconds, at most 86400 (24 hours). For longer work, start a new grant. |
| `invalid_request_error.grant_token_ttl` | %s must be a positive whole number of seconds, at most 900 (15 minutes). |
| `invalid_request_error.usage_date` | %s must be a date in the form YYYY-MM-DD. |
| `invalid_request_error.usage_order` | %s is before the start of the range. |
| `invalid_request_error.usage_window` | %s makes the range longer than 35 days. Ask for 35 days or fewer at a time. |
| `invalid_request_error.usage_group_by` | %s must be person, task or grant. |
| `invalid_api_key.missing` | No key or token was sent. Send one as a bearer token in the Authorization header. |
| `invalid_api_key` | This key or token is unknown, retired or revoked. Stop using it. |
| `token_expired` | This task token has expired. Get a new token for the grant and try again. |
| `insufficient_balance` | The account balance cannot cover this request. Top up the account, then try again. |
| `spend_cap_reached` | What is left of this grant's spend cap cannot cover this request. Stop this task, or start a new grant with a larger cap. |
| `permission_denied.task_token` | A task token cannot be used on this path. Use the app key. |
| `permission_denied.model` | This grant does not allow this model. Use a model the grant lists. |
| `model_not_found` | This model does not exist, or is not offered in this account's currency. GET /v1/models lists the models you can use. |
| `not_found.grant` | This grant does not exist. |
| `not_found.path` | Nothing is served at this path. |
| `grant_closed` | This grant is closing, revoked or expired, so it cannot be renewed. Start a new grant. |
| `request_too_large` | The request body is over the 4 MiB limit. Shorten the request and try again. |
| `rate_limit_exceeded.account_inflight` | This account has too many requests in progress. Wait for one to finish, then try again. |
| `rate_limit_exceeded.grant_inflight` | This grant has too many requests in progress. Wait for one to finish, then try again. |
| `rate_limit_exceeded.mint_rate` | This app is creating grants and tokens too quickly. Wait a second, then try again. |
| `rate_limit_exceeded.open_grants` | This app has too many open grants. Revoke the ones you no longer need, or wait for them to expire. |
| `vendor_error` | The model provider failed partway through the response. Try again. |
| `service_unavailable.vendor_refused` | The model provider could not take this request. Wait for the time in the Retry-After header, then try again. |
| `service_unavailable.authority_stale` | Access cannot be checked right now. Wait for the time in the Retry-After header, then try again. |
| `service_unavailable.not_ready` | The service is starting or restarting. Wait for the time in the Retry-After header, then try again. |
| `service_unavailable.model_unavailable` | This model is not available right now. Wait for the time in the Retry-After header, then try again. |
| `service_unavailable.retry` | The request could not be started. Wait for the time in the Retry-After header, then try again. |
| `service_unavailable.revoke_not_saved` | The grant is closed for now, but the revocation was not saved. Send the same request again to finish it. |
| `stream.vendor_error` | The model provider failed partway through the response, and the stream has ended. Try again. |

## Answer

Return a Markdown table with columns `key`, `new`, `why` for every key, `new` equal to `current` where no change is needed, and `why` one line. Then a section `Flags` listing anything you think Paul must decide (facts you could not verify, conflicts with the facts above, ambiguous placeholders). Do not edit any files.
