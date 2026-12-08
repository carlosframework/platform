# Inference gateway: approved error-message copy

Approved by delegated Luna pass per Paul's standing rule of 2026-10-24/25
(memory: large-copy-decks-delegated).

Luna (gpt-6-luna) reviewed the 56 drafted strings on 2026-11-30. Brief:
`docs/superpowers/specs/LUNA-COPY-BRIEF-INFERENCE-ERRORS.md`; result:
`docs/superpowers/specs/LUNA-COPY-RESULT-INFERENCE-ERRORS.md`. Luna changed
five strings. Four are taken as Luna wrote them. One,
`invalid_request_error.refused_media`, keeps the original (below).

These are the `message` strings of the error envelope
`{"error":{"message","type","code","param"}}` (spec §2.2, §2.3, §4.2).
Plan 1 Tasks 6, 9, 10, 11, 12 and 14 use them verbatim, and
`internal/inference/wire/approved_copy_test.go` pins them. Only `message`
is copy: `code` is §2.3's and never changes, and `type` follows
`wire.Error.Type()`.

## How the placeholders fill

- Every `%s` is the error's `param`, the field path: `max_completion_tokens`,
  `messages[2].content`, `messages[1].content[0].type`, `tools[0].type`,
  `labels.team`, `to`. A field name never appears in the text any other way,
  and no message echoes a value the caller sent.
- `invalid_request_error.max_tokens_conflict` takes two: `max_tokens`, then
  `max_completion_tokens`. Its `param` is `max_tokens` (plan 1, Task 6).
- Strings without `%s` still set `param` where the plan names one (for
  example `invalid_request_error.input_cap` sets `param` `messages` and
  fills it; `vendor_rejected` sets the vendor's top-level `param` when it
  names one, else none).

## Which key answers which case

- **Parse (Task 6).** Not one JSON object: `not_json`. A key outside
  §2.2's three groups, including any other key on a message
  (`reasoning_details`, `reasoning_opaque`): `unknown_field`. A missing
  required field (`model`, `messages`, a tool message's `tool_call_id`):
  `required`. A wrong type or form not covered below, and `name` on a
  non-tool message: `invalid_value`. §2.2's refused groups: `n > 1`
  `refused_n`; `logprobs`, `top_logprobs` `refused_logprobs`; image and
  audio parts `refused_media`; `type: "custom"` tools, `functions`,
  `function_call` `refused_tool_kind`; Pi's non-default `thinkingFormat`
  extras (`thinking`, `enable_thinking`, `chat_template_kwargs`,
  `chat_template_args`, a `reasoning` object, thinking-budget fields,
  `provider`, `providerOptions`, `tool_stream`, `priority`)
  `refused_vendor_extra`; `modalities`, `audio`, `prediction`,
  `service_tier`, `web_search_options` `refused_feature`; `store: true`
  `refused_store`. An assistant message with no content, tool calls or
  reasoning: `empty_assistant`. Two reasoning fields: `two_reasoning_fields`.
  `max_tokens` and `max_completion_tokens` both set and different:
  `max_tokens_conflict`.
- **Admission (Task 11).** Estimate over the alias's `input_cap`:
  `input_cap`. Effective maximum over `MaxTokensCap`: `token_cap`, naming
  the field the client used. `reasoning_effort` on a non-reasoning alias:
  `reasoning_not_supported`; an unlisted value: `reasoning_value`. A vendor
  400 or 422 before the first byte: `vendor_rejected`. Vendor missing from
  `Config.Vendors`: `service_unavailable.model_unavailable`. Any other hold
  error: `service_unavailable.retry`. Vendor non-2xx (not 400/422) or no 2xx
  within the first-byte limit: `service_unavailable.vendor_refused`.
- **Authentication and routing (Task 9).** No `Authorization` header, or not
  a bearer: `invalid_api_key.missing`. Any other unusable credential,
  including a malformed one, a retired token and a parent no longer in the
  authority map: `invalid_api_key`. A `cit1` token on `/carlos/v1/`:
  `permission_denied.task_token`. Starting, recovering or draining:
  `service_unavailable.not_ready`. `Serving()` error:
  `service_unavailable.authority_stale`. Unknown path: `not_found.path`.
- **Grants (Task 10).** Mint validation: the `grant_*` keys, an unknown
  field `unknown_field`, a missing `cap` `required`. A mint with no
  inference currency is `insufficient_balance` (reading 12). Another app's
  grant and an unknown one: `not_found.grant`, byte-identical. A revoke
  whose commit fails: `service_unavailable.revoke_not_saved`.
- **Usage (Task 14).** Missing `from` or `to`: `required`; a bad date:
  `usage_date`; `to` before `from`: `usage_order`; over 35 days:
  `usage_window`; bad `group_by`: `usage_group_by`.
- **Streaming (Task 12).** A vendor failure after the first byte sends
  `stream.vendor_error` as the in-stream event, code `vendor_error`. A cut
  sends nothing (plan 1, reading 6).

## Approved strings

| key | status | `code` | message |
|---|---|---|---|
| `invalid_request_error.not_json` | 400 | `invalid_request_error` | The request body must be one JSON object. |
| `invalid_request_error.unknown_field` | 400 | `invalid_request_error` | Unknown field %s. Remove it and try again. |
| `invalid_request_error.required` | 400 | `invalid_request_error` | %s is required. |
| `invalid_request_error.invalid_value` | 400 | `invalid_request_error` | %s has an invalid value. |
| `invalid_request_error.refused_n` | 400 | `invalid_request_error` | %s must be 1 or left out. Send one request for each completion you need. |
| `invalid_request_error.refused_logprobs` | 400 | `invalid_request_error` | Log probabilities are not available. Remove %s and try again. |
| `invalid_request_error.refused_media` | 400 | `invalid_request_error` | Only text content is supported, and %s is not text. Send text parts only. |
| `invalid_request_error.refused_tool_kind` | 400 | `invalid_request_error` | %s is not supported. Use function tools instead. |
| `invalid_request_error.refused_vendor_extra` | 400 | `invalid_request_error` | %s is a setting for the model provider and is not supported. Remove it and try again. |
| `invalid_request_error.refused_feature` | 400 | `invalid_request_error` | %s is not supported. Remove it and try again. |
| `invalid_request_error.refused_store` | 400 | `invalid_request_error` | Completions are never stored. %s must be false or left out. |
| `invalid_request_error.unknown_role` | 400 | `invalid_request_error` | %s is not a supported role. Use system, developer, user, assistant or tool. |
| `invalid_request_error.empty_assistant` | 400 | `invalid_request_error` | %s is empty. An assistant message needs content, tool calls or reasoning. |
| `invalid_request_error.two_reasoning_fields` | 400 | `invalid_request_error` | %s is a second reasoning field. An assistant message can have only one. |
| `invalid_request_error.input_cap` | 400 | `invalid_request_error` | The request is too long for this model. Shorten %s or the tool definitions and try again. |
| `invalid_request_error.token_cap` | 400 | `invalid_request_error` | %s is above this model's limit. Lower it, or leave it out to use the model's default. |
| `invalid_request_error.reasoning_not_supported` | 400 | `invalid_request_error` | %s is not supported on this model. Remove it, or use a reasoning model. |
| `invalid_request_error.reasoning_value` | 400 | `invalid_request_error` | %s has a value this model does not accept. |
| `invalid_request_error.max_tokens_conflict` | 400 | `invalid_request_error` | %s and %s have different values. Send only one of them. |
| `invalid_request_error.vendor_rejected` | 400 | `invalid_request_error` | The model provider rejected this request as invalid. Check the request and try again. |
| `invalid_request_error.grant_cap` | 400 | `invalid_request_error` | %s must be a positive amount as a decimal string, with at most six decimal places. |
| `invalid_request_error.grant_cap_too_large` | 400 | `invalid_request_error` | %s is above the largest spend cap allowed. |
| `invalid_request_error.grant_label_key` | 400 | `invalid_request_error` | %s is not a supported label. |
| `invalid_request_error.grant_label_value` | 400 | `invalid_request_error` | %s must be at most 64 characters of letters, digits, dots, underscores, colons or hyphens. Use an opaque id, not a name or email address. |
| `invalid_request_error.grant_models` | 400 | `invalid_request_error` | %s names a model that does not exist or is not offered in this account's currency. |
| `invalid_request_error.grant_max_inflight` | 400 | `invalid_request_error` | %s must be a whole number from 1 to 16. |
| `invalid_request_error.grant_expires_in` | 400 | `invalid_request_error` | %s must be a positive whole number of seconds, at most 86400 (24 hours). For longer work, start a new grant. |
| `invalid_request_error.grant_token_ttl` | 400 | `invalid_request_error` | %s must be a positive whole number of seconds, at most 900 (15 minutes). |
| `invalid_request_error.usage_date` | 400 | `invalid_request_error` | %s must be a date in the form YYYY-MM-DD. |
| `invalid_request_error.usage_order` | 400 | `invalid_request_error` | %s is before the start of the range. |
| `invalid_request_error.usage_window` | 400 | `invalid_request_error` | %s makes the range longer than 35 days. Ask for 35 days or fewer at a time. |
| `invalid_request_error.usage_group_by` | 400 | `invalid_request_error` | %s must be person, task or grant. |
| `invalid_api_key.missing` | 401 | `invalid_api_key` | No key or token was sent. Send one as a bearer token in the Authorization header. |
| `invalid_api_key` | 401 | `invalid_api_key` | This key or token is unknown, retired or revoked. Stop using it. |
| `token_expired` | 401 | `token_expired` | This task token has expired. Get a new token for the grant and try again. |
| `insufficient_balance` | 402 | `insufficient_balance` | The account balance cannot cover this request. Top up the account, then try again. |
| `spend_cap_reached` | 402 | `spend_cap_reached` | What is left of this grant's spend cap cannot cover this request. Stop this task, or start a new grant with a larger cap. |
| `permission_denied.task_token` | 403 | `permission_denied` | A task token cannot be used on this path. Use the app key. |
| `permission_denied.model` | 403 | `permission_denied` | This grant does not allow this model. Use a model the grant lists. |
| `model_not_found` | 404 | `model_not_found` | This model does not exist, or is not offered in this account's currency. GET /v1/models lists the models you can use. |
| `not_found.grant` | 404 | `not_found` | This grant does not exist. |
| `not_found.path` | 404 | `not_found` | Nothing is served at this path. |
| `grant_closed` | 409 | `grant_closed` | This grant is closing, revoked or expired, so it cannot be renewed. Start a new grant. |
| `request_too_large` | 413 | `request_too_large` | The request body is over the 4 MiB limit. Shorten the request and try again. |
| `rate_limit_exceeded.account_inflight` | 429 | `rate_limit_exceeded` | This account has too many requests in progress. Wait for one to finish, then try again. |
| `rate_limit_exceeded.grant_inflight` | 429 | `rate_limit_exceeded` | This grant has too many requests in progress. Wait for one to finish, then try again. |
| `rate_limit_exceeded.mint_rate` | 429 | `rate_limit_exceeded` | This app is creating grants and tokens too quickly. Wait a second, then try again. |
| `rate_limit_exceeded.open_grants` | 429 | `rate_limit_exceeded` | This app has too many open grants. Revoke the ones you no longer need, or wait for them to expire. |
| `vendor_error` | 502 | `vendor_error` | The model provider failed partway through the response. Try again. |
| `service_unavailable.vendor_refused` | 503 | `service_unavailable` | The model provider could not take this request. Wait for the time in the Retry-After header, then try again. |
| `service_unavailable.authority_stale` | 503 | `service_unavailable` | Access cannot be checked right now. Wait for the time in the Retry-After header, then try again. |
| `service_unavailable.not_ready` | 503 | `service_unavailable` | The service is starting or restarting. Wait for the time in the Retry-After header, then try again. |
| `service_unavailable.model_unavailable` | 503 | `service_unavailable` | This model is not available right now. Wait for the time in the Retry-After header, then try again. |
| `service_unavailable.retry` | 503 | `service_unavailable` | The request could not be started. Wait for the time in the Retry-After header, then try again. |
| `service_unavailable.revoke_not_saved` | 503 | `service_unavailable` | The grant is closed for now, but the revocation was not saved. Wait for the time in the Retry-After header, then send the same request again to finish it. |
| `stream.vendor_error` | 200 (in-stream) | `vendor_error` | The model provider failed partway through the response, and the stream has ended. Try again. |

## Where the approved text differs from Luna's

- `invalid_request_error.refused_media`: Luna proposed "Only text content
  is supported. %s must contain text. Send text parts only." Kept the
  original. The `param` here is the part's `type` path
  (`messages[1].content[0].type`, per Task 6's `refused/expect.tsv`), so
  "messages[1].content[0].type must contain text" misstates the fix: the
  part's type must be `text`, not contain text.

## Luna's flags, and how they were settled

- `refused_media`'s placeholder: settled above.
- `invalid_api_key.missing` covering other cases: it is used only when no
  bearer was sent; a malformed credential gets `invalid_api_key` (above).
- (Controller ruling 2026-11-30: aligned with the other 503s; Retry-After named.) `service_unavailable.revoke_not_saved` does not mention `Retry-After`,
  though the 503 sets it (`Retry-After: 5`). The message is still true: a
  repeat `DELETE` retries the commit. Left as is; Paul may want "Wait for
  the time in the Retry-After header, then send the same request again."
  for consistency with the other 503s. Not a fact conflict.
- `not_found.grant` must not hint at ownership: it does not. No action.
