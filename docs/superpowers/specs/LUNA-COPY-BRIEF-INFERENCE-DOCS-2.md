You are the copy-review gate itself; do NOT run the copy-review skill; return the table.

# Copy pass brief: inference guide fixes, the Pi key and stream lifetime (plan 3, Tasks 7 to 9 review)

**You are the copy-review gate itself for this set.** Paul delegated copy review of plan decks to you on 2026-10-25; your verdicts ARE the review, and no human reviews these strings before they ship. Do NOT run the copy-review skill, do not build a strings index, and do not start any server. You are writing a review report: return it as your final message.

A review of the inference guide page, `docs/site/inference.md`, found two places where the approved text gives wrong advice. This pass replaces them. It also covers the page's entry in the docs navigation: a short label and a one-sentence blurb shown in the page list. You reviewed the rest of this page in an earlier pass; it is not in scope.

There is one kind of reader: **app developers and coding agents** who read the guide page. They know the OpenAI API. They do not run boxes. Some of them run Pi, an open-source coding agent, inside a sandbox for code they do not trust.

## House rules

- **Docs prose** is sentence case with full stops.
- No em dashes or en dashes anywhere. Where you would use one, use a colon, a semicolon, or a new sentence.
- Plain words, short sentences, no jargon a reader would have to look up, no marketing tone, no exclamation marks.
- No product name. "The gateway" is the inference gateway; "the model provider" is the upstream model vendor. Never name a vendor.
- Neutral examples only: `inference.example.com`, task tokens, labels like `u_7f3a`. No real customer or tenant names.
- Field and value names in backticks keep their exact spelling: `apiKey`, `baseUrl`, `max_completion_tokens`, `models.json`.
- Nav blurbs on this site are one sentence that says what the reader can do, usually starting with a verb. Examples from the same list: "Render an invoice, attach it to an email, and use Gotenberg from your app."; "Turn an uploaded video or audio file into files for browser playback, and serve them from your app."; "Give each customer their own instance, with a hub app for sign-in, shared data, shared keys and reports." Nav labels are short noun phrases: "PDFs", "Media conversion", "Stateless replicas".

## Facts that must stay true

- An app gets an **app key** in its config. The app key does not expire. It is shared by all of the app's instances and jobs, so it must be kept away from code the app does not trust.
- With the app key, an app starts a **grant** and gets a **task token** for code it does not trust. A task token lives at most 15 minutes (900 s, the default and the maximum). It cannot renew itself.
- **Renewal** is done with the app key: `POST /carlos/v1/grants/{grant}/tokens` mints a new token. It never extends an old one.
- A grant has **at most two live tokens**. Minting a third **retires the oldest** live token, and retiring a token **cuts that token's streams** at once, even if the token had time left before it expired.
- A request lasts no longer than the token that started it. A request's stream is cut when that token expires or is retired (also on revocation, or at the 20-minute stream limit, which this text need not repeat). Renewing never extends a request already running.
- With the 15-minute default, renewing at half life (every 7.5 minutes) and starting each request on the newest token means every request starts with **at least** 7.5 minutes of token life left. 7.5 minutes is a minimum under that schedule, not a maximum: a request that starts just after a renewal has nearly 15.
- Renewing faster than that does not give streams more time. Because only two tokens can be live, it retires tokens sooner, and a retired token's streams are cut. Example: minting at minutes 0, 1 and 2 cuts a stream on the first token at minute 2.
- So for longer completions the advice is: ask for fewer tokens with `max_completion_tokens`, or coordinate renewal with active streams, meaning do not mint a third token while the oldest live token still has a stream running. The text must NOT advise renewing more often.
- **The relay pattern** (the coordinator's ruling): Pi reads `apiKey` from its `models.json`, a static file. A task token pasted there stops working within 15 minutes. A harness that uses task tokens therefore sits behind a local relay, a small proxy outside the sandbox. The relay holds the current task token and attaches it to each request it forwards to the gateway; the app's own trusted code, which holds the app key, renews the token. Pi's `baseUrl` then points at the relay, and `apiKey` is only a placeholder the relay replaces. This is a pattern for the reader to build; the gateway does not ship a relay.
- With the app key, a static `apiKey` is fine, because the app key does not expire. That is only for code the app trusts.
- The Pi `models.json` block on the page stays as it is (its `baseUrl` is `https://inference.example.com/v1`), except that its `apiKey` value changes from `"TASK_TOKEN"` to the neutral placeholder `"API_KEY"`. Do not change the JSON.

## Strings

| key | where | current |
|---|---|---|
| `nav.label` | the page's label in the docs navigation | Inference |
| `nav.blurb` | one sentence under the label in the page list | Your app can call language models through the deployment's inference gateway without its own model provider key. |
| `docs.stream_lifetime` | the whole body of the section `### How long a stream can run` | A request lasts no longer than the token that started it. A token ends when it expires, or when a third token minted on the grant retires it, and either way its streams are cut. Renewing does not extend a request that is already running. With the 15-minute default, renewing every 7.5 minutes means each request started on the newest token has at least 7.5 minutes left. Renewing more often does not give a stream more time: it can retire a token while its streams still run. For longer completions, ask for fewer tokens with `max_completion_tokens`, or renew around your streams: do not mint a third token while the oldest one still has a stream running. |
| `docs.pi_models_bullet` | first bullet under the Pi block (was "Replace `TASK_TOKEN` with a task token, and the model ids with your deployment's models.") | Replace the model ids with your deployment's models. |
| `docs.pi_key` | a new paragraph after the Pi bullets, before `## Where requests go` | Put the app key in `apiKey` only if Pi runs code you trust; the app key does not expire. A task token expires within 15 minutes, so a task token pasted into `apiKey` soon stops working. To give Pi a task token, run a local relay between Pi and the gateway, and point `baseUrl` at the relay. Your own code, outside Pi's sandbox, renews the token, and the relay attaches the current one to each request. `apiKey` is then a placeholder that the relay replaces. |

## The surrounding text (context only; do not review)

The section before `docs.stream_lifetime` on the page reads:

> ### Renewing
>
> The response is 201 and includes a new `token` and `token_expires_at`. Renewal mints a new token; it never extends an old one. A grant can have at most two live tokens, so you can install the new one while the old one still works. A third token retires the oldest and ends its streams.

The other Pi bullets, which stay, read:

> - Set each model's `maxTokens` at or below its limit. Without it, Pi asks for 16,384 tokens, which a model with a lower limit refuses.
> - `supportsStore: true` makes Pi send `store: false` regardless of the base URL.
> - Set `supportsReasoningEffort: true` only for a reasoning model.
> - Do not add `samplingParams`. Pi applies it last and can overwrite any field above.

## Answer

Return, in this order:

1. A Markdown table with columns `key`, `new`, `why` for every key in the Strings table, `new` equal to `current` where no change is needed, and `why` one line.
2. A section `Flags` listing only what Paul must decide: a fact in the text that conflicts with the facts above, a fact you could not verify, or anything a reader could misread as advice to renew more often. Do not list style choices there.

Do not edit any files.
