| key | new | why |
|---|---|---|
| `invalid_request_error.not_json` | The request body must be one JSON object. | “One” is shorter and keeps the single-object requirement. |
| `invalid_request_error.unknown_field` | Unknown field %s. Remove it and try again. | Clear and actionable. |
| `invalid_request_error.required` | %s is required. | Clear and concise. |
| `invalid_request_error.invalid_value` | %s has an invalid value. | Clear and concise. |
| `invalid_request_error.refused_n` | %s must be 1 or left out. Send one request for each completion you need. | Clear, and tells the caller how to request multiple completions. |
| `invalid_request_error.refused_logprobs` | Log probabilities are not available. Remove %s and try again. | Clear and actionable. |
| `invalid_request_error.refused_media` | Only text content is supported. %s must contain text. Send text parts only. | Avoids saying a field path “is not text”; names the required content. |
| `invalid_request_error.refused_tool_kind` | %s is not supported. Use function tools instead. | Clear and actionable. |
| `invalid_request_error.refused_vendor_extra` | %s is a setting for the model provider and is not supported. Remove it and try again. | Replaces the vague “provider-specific” with plain wording. |
| `invalid_request_error.refused_feature` | %s is not supported. Remove it and try again. | Clear and actionable. |
| `invalid_request_error.refused_store` | Completions are never stored. %s must be false or left out. | Keeps the storage rule and accepted values in short sentences. |
| `invalid_request_error.unknown_role` | %s is not a supported role. Use system, developer, user, assistant or tool. | Clear and gives the allowed roles. |
| `invalid_request_error.empty_assistant` | %s is empty. An assistant message needs content, tool calls or reasoning. | Clear and explains what the message needs. |
| `invalid_request_error.two_reasoning_fields` | %s is a second reasoning field. An assistant message can have only one. | “Have” is plainer than “carry.” |
| `invalid_request_error.input_cap` | The request is too long for this model. Shorten %s or the tool definitions and try again. | Clear and gives the caller two ways to shorten the request. |
| `invalid_request_error.token_cap` | %s is above this model's limit. Lower it, or leave it out to use the model's default. | Clear and preserves the default behavior. |
| `invalid_request_error.reasoning_not_supported` | %s is not supported on this model. Remove it, or use a reasoning model. | Clear and actionable. |
| `invalid_request_error.reasoning_value` | %s has a value this model does not accept. | Clear and concise. |
| `invalid_request_error.max_tokens_conflict` | %s and %s have different values. Send only one of them. | Clear and retains placeholder order. |
| `invalid_request_error.vendor_rejected` | The model provider rejected this request as invalid. Check the request and try again. | Clear and actionable. |
| `invalid_request_error.grant_cap` | %s must be a positive amount as a decimal string, with at most six decimal places. | Clear and preserves the format constraint. |
| `invalid_request_error.grant_cap_too_large` | %s is above the largest spend cap allowed. | Clear and concise. |
| `invalid_request_error.grant_label_key` | %s is not a supported label. | Clear and concise. |
| `invalid_request_error.grant_label_value` | %s must be at most 64 characters of letters, digits, dots, underscores, colons or hyphens. Use an opaque id, not a name or email address. | Keeps the character rules and explains the privacy-safe label choice. |
| `invalid_request_error.grant_models` | %s names a model that does not exist or is not offered in this account's currency. | Clear and preserves both reasons. |
| `invalid_request_error.grant_max_inflight` | %s must be a whole number from 1 to 16. | Clear and concise. |
| `invalid_request_error.grant_expires_in` | %s must be a positive whole number of seconds, at most 86400 (24 hours). For longer work, start a new grant. | Keeps the limit and gives a next step. |
| `invalid_request_error.grant_token_ttl` | %s must be a positive whole number of seconds, at most 900 (15 minutes). | Keeps the limit and is concise. |
| `invalid_request_error.usage_date` | %s must be a date in the form YYYY-MM-DD. | Clear and gives the expected format. |
| `invalid_request_error.usage_order` | %s is before the start of the range. | Clear and concise. |
| `invalid_request_error.usage_window` | %s makes the range longer than 35 days. Ask for 35 days or fewer at a time. | Keeps the inclusive window limit and gives a next step. |
| `invalid_request_error.usage_group_by` | %s must be person, task or grant. | Clear and gives the allowed values. |
| `invalid_api_key.missing` | No key or token was sent. Send one as a bearer token in the Authorization header. | Clear and tells the caller how to authenticate. |
| `invalid_api_key` | This key or token is unknown, retired or revoked. Stop using it. | Clear and directs the caller to stop. |
| `token_expired` | This task token has expired. Get a new token for the grant and try again. | Clearly directs the holder to renew. |
| `insufficient_balance` | The account balance cannot cover this request. Top up the account, then try again. | Clearly directs the caller to top up. |
| `spend_cap_reached` | What is left of this grant's spend cap cannot cover this request. Stop this task, or start a new grant with a larger cap. | Preserves the stop or new-grant options. |
| `permission_denied.task_token` | A task token cannot be used on this path. Use the app key. | Clear and gives the required credential. |
| `permission_denied.model` | This grant does not allow this model. Use a model the grant lists. | Clear and actionable. |
| `model_not_found` | This model does not exist, or is not offered in this account's currency. GET /v1/models lists the models you can use. | Preserves both causes and points to the model list. |
| `not_found.grant` | This grant does not exist. | This must read the same for unknown and another app’s grant. |
| `not_found.path` | Nothing is served at this path. | Clear without revealing grant ownership. |
| `grant_closed` | This grant is closing, revoked or expired, so it cannot be renewed. Start a new grant. | States why renewal failed and gives the next step. |
| `request_too_large` | The request body is over the 4 MiB limit. Shorten the request and try again. | Clear and actionable. |
| `rate_limit_exceeded.account_inflight` | This account has too many requests in progress. Wait for one to finish, then try again. | Clearly tells the caller to wait. |
| `rate_limit_exceeded.grant_inflight` | This grant has too many requests in progress. Wait for one to finish, then try again. | Clearly tells the caller to wait. |
| `rate_limit_exceeded.mint_rate` | This app is creating grants and tokens too quickly. Wait a second, then try again. | Clearly tells the caller to wait. |
| `rate_limit_exceeded.open_grants` | This app has too many open grants. Revoke the ones you no longer need, or wait for them to expire. | Gives both ways to free capacity. |
| `vendor_error` | The model provider failed partway through the response. Try again. | Clear and concise. |
| `service_unavailable.vendor_refused` | The model provider could not take this request. Wait for the time in the Retry-After header, then try again. | Clear and includes the required retry guidance. |
| `service_unavailable.authority_stale` | Access cannot be checked right now. Wait for the time in the Retry-After header, then try again. | Clear and includes the required retry guidance. |
| `service_unavailable.not_ready` | The service is starting or restarting. Wait for the time in the Retry-After header, then try again. | Clear and includes the required retry guidance. |
| `service_unavailable.model_unavailable` | This model is not available right now. Wait for the time in the Retry-After header, then try again. | Clear and includes the required retry guidance. |
| `service_unavailable.retry` | The request could not be started. Wait for the time in the Retry-After header, then try again. | Clear and includes the required retry guidance. |
| `service_unavailable.revoke_not_saved` | The grant is closed for now, but the revocation was not saved. Send the same request again to finish it. | Explains the save failure and says repeating the request retries it. |
| `stream.vendor_error` | The model provider failed partway through the response, and the stream has ended. Try again. | Clearly states that the stream ended and gives the next step. |

## Flags

- `invalid_request_error.refused_media`: The brief says only text content is supported, but does not specify whether `%s` points to a content field or another field; “must contain text” assumes it identifies the content.
- `invalid_api_key.missing`: “No key or token was sent” may imply only a missing bearer is handled. The brief says a missing bearer, but does not say whether other authentication schemes receive this same message.
- `service_unavailable.revoke_not_saved`: This is a 503 and says to repeat the request, but does not mention the `Retry-After` header. The brief says a `Retry-After` header is always set; clarify whether this message should explicitly tell the caller to wait for its value first.
- `not_found.grant`: The same message must cover another app’s grant and an unknown grant. The wording does not hint at ownership, as required.