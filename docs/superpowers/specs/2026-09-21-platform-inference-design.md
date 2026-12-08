# A platform inference gateway

**Date:** 2026-09-21; revision 8, 2026-11-30 (approved).

**Status: approved by Paul on 2026-11-30 (revision 8).** Astra's third and
last round left four P1s, and Paul's rulings closed them (§16, decisions
11 and 12). Every other §16 question was ruled as recommended. Round 3
had marked G1 to G5, signing, the gate, settlement, the unit and currency
resolved. The next step is the build plans of §18.2.

**History:** the five decisions Paul took in the September brainstorm are recorded in §15 as **(ruling)** and are not
reopened. Revision 6 was reviewed seven times by Fable (§19). Revision 7
is reviewed by Astra, three rounds at most, under the AGENTS.md stopping
rules. Revisions 7.1 and 7.2 take Astra's rounds 1 and 2, marked
**(astra R1-N)** and **(astra R2-N)**. Revision 8.4 (2026-12-08): an exit
before the first byte releases the hold (§8.5, plan 1 F25, Paul), and §5.4
says the drain settles before it returns.

**What revision 7 changes.** Revision 6 was written against September
main. Revision 7 carries it onto main at f50cb04c3 and adds the five needs
filed in carlos/platform discussion 1279 (G1 to G5), for apps that give
model access to short-lived, untrusted sandboxes:

- **Task tokens (G1, G2), §4.** An app mints short-lived, capped,
  labelled tokens at the gateway with its own key. It renews them, and it
  revokes them synchronously behind an admission gate. The revoke
  response is the acknowledgement.
- **A fixed hostname and protocol (G3), §3.** Written as a contract an
  egress proxy can pin.
- **Accepted fields (G4), §2.** Checked against the request bodies of an
  OpenAI-compatible agent harness, Pi, with a recorded-fixture test.
- **Cut streams (G5), §8.5.** A cut ends the client's stream at once. The
  gateway then reads the vendor's stream to its end and charges the
  vendor's own usage figures. A client therefore cannot buy a discount by
  disconnecting.
- **What landed since September:**
  - All authority, aliases, prices and credits travel as **one signed
    object** projected only from console tables (§7). Every platform box
    can write the deployment bucket.
  - Its freshness is authenticated: a signed expiry plus a read every
    minute. Revision 7's unsigned change-index lease is gone (§5.3, §10).
  - Balances are held in the **account's currency** (§8.1).
  - The gateway is a unit with **its own user, database directory and
    replicator** (§5.1).
  - There is a **provider boundary** (§11).
  - **Owned environments** get no inference identity in v1 (§6).

Every code citation was re-checked against f50cb04c3.

**Why now.** Every app that wants an LLM today carries its own vendor
key, in its own config, on its own account, with its own egress. The
platform already owns the three things that make that redundant: a place
to put a credential an app cannot forge (sealed config), a meter
vocabulary, and an operator who can hold one vendor contract on behalf
of every tenant. Carloku is the flagship deployment, so the economics have
to be real: its gateway spends the operator's vendor contract on tenant
traffic.

**Why task tokens now.** Apps increasingly run code they do not trust:
agent tool calls, `carlos run` jobs, per-task microVMs. Code running as an
app's instance sees the app's whole config, so a provider key in that
config is a key handed to that code. Task tokens let an app keep its
gateway key in a trusted component and hand each sandbox a credential
bounded in time, money and models.

## 1. What is built

**The gateway** is one platform unit, `carlos-inference.service`, on one
operator-chosen platform box. It runs `carlos inference serve` from the
platform binary and answers two planes on one hostname:

- **The model plane** (§2) is an OpenAI-compatible subset, for holders of
  an app key or a task token.
- **The management plane** is under `/carlos/v1/`, for an app's own key
  only. It mints, renews, inspects and revokes task tokens and reports
  usage by label (§4).

For each request the gateway:

1. resolves the model alias to a vendor model;
2. reserves against the account balance and the grant's cap before it
   dials the vendor;
3. settles on the vendor's usage figures;
4. writes what it counted to the deployment bucket.

**Its database** is `/var/lib/carlos-inference/inference.db`,
single-writer SQLite, private to the unit's user. Its own litestream
replicator runs as that user (§5.1). It holds balances, holds,
settlements, grants and task-token hashes. App-key hashes are not in it;
those arrive in the signed authority object (§7). **The console's
database is not on the request path** (fable R2-3).

**The console side:**

- A door and a CLI verb per operation (§12).
- Console tables for enabled apps, aliases, prices and credits. They are
  the only source of authority (§6, §7, §8.8).
- One signed object, `control/inference/authority.json`, projected from
  those tables and re-signed every 15 minutes (§7).

**Elsewhere:**

- A DNS name `inference.<platform domain>` with a direct A record to the
  gateway box (§3).
- Day objects under `usage/inference/` and the economics fold that reads
  them (§9).

**Not built, by ruling:**

- internet-facing customer access (ruling 1);
- bring-your-own-key (ruling 2);
- per-box or per-region gateways (ruling 3);
- raw vendor passthrough (ruling 5).

**Not built, by scope:** self-serve top-up, a plan allowance, AWS Bedrock,
locally hosted models, per-instance key delivery, multimodal input, and
inference for owned environments. §13 gives the reasons.

## 2. The app-facing contract

### 2.1 What an enabled app receives

An enabled app receives one variable in its sealed config:

    CARLOS_INFERENCE = base64({"url": "https://inference.<domain>/v1",
                               "key": "cik1.<account>.<app>.<generation>.<secret>",
                               "identity": "<account>:<app>:<incarnation>:<generation>"})

This matches `CARLOS_RELAY` (`internal/appconfig/configack.go:322-360`),
for the same reason: the config renderer refuses backslash, quote,
newline and NUL (`internal/appconfig/materialize.go:23-28`), so a
structured value has to be base64 JSON. `identity` gives the adoption
acknowledgement something to name (§6).

The app points any OpenAI SDK at `url`, with `key` as the bearer, and
needs nothing else. That is why the app key is a static bearer and not
something the app derives per call (fable R2-1). Task tokens (§4) are
optional; they are for apps that pass model access to code they do not
trust.

**The key is app-wide.** Every instance of the app renders the default
bundle, and so does every `carlos run` job, so all of them hold the same
key. Per-instance delivery is the unbuilt second half of #155 (§13). An
app that runs untrusted code keeps the key out of that code's reach and
hands it task tokens instead.

### 2.2 The model plane

**Supported:** `POST /v1/chat/completions`, streaming and non-streaming,
and `GET /v1/models`. The models list shows only the deployment's aliases
that are priced in the caller's account currency (§8.1).

**Accepted fields (G4).** The parse is strict: an unlisted field is a 400
that names it. Revision 6's list came from `openai-python`'s defaults
(fable R3-15). Revision 7 checks it against the Pi agent harness's
`openai-completions` provider, read on the `earendil-works/pi` main
branch on 2026-11-30 (`packages/ai/src/api/openai-completions.ts`).
Fields fall into three groups.

*Forwarded to the vendor:*

- `model`, rewritten to the vendor model;
- `messages`;
- `max_completion_tokens`, with `max_tokens` accepted as its deprecated
  spelling (the vendor adapter emits whichever its vendor takes);
- `temperature`, `top_p`, `stop`, `seed`, `presence_penalty`,
  `frequency_penalty`;
- `stream`, and `stream_options` with `include_usage` always forced on
  upstream (§8.4);
- `response_format`;
- `tools`, function tools only, `strict` included, plus `tool_choice` and
  `parallel_tool_calls`;
- `reasoning_effort`, only on an alias the operator marked as a reasoning
  alias (§7) and only with a value that alias lists, otherwise a 400. Pi
  sends it only for models its configuration marks as reasoning models.
- `prompt_cache_key`, if the alias's vendor supports it; otherwise
  dropped.

*Accepted and dropped:*

- `metadata` and `user`. Attribution is the task token's labels (§4), not
  a free-text field the gateway would have to treat as personal data.
- `store: false`, which Pi sends by default to a generic host. **`store:
  true` is refused**, because §16's retention claim depends on the gateway
  never asking a vendor to keep a completion.
- `prompt_cache_retention`, unless the alias's vendor supports it.

*Refused with a 400 naming the field:*

- `n > 1`, because it multiplies the hold by a factor the pre-check
  cannot bound;
- `logprobs` and `top_logprobs`;
- image and audio content parts, which are priced on axes the price table
  does not carry;
- `type: "custom"` grammar tools, and the legacy `functions` and
  `function_call`;
- the vendor extras Pi emits only under non-default `thinkingFormat`
  settings: `thinking`, `enable_thinking`, `chat_template_kwargs`,
  `chat_template_args`, `reasoning` objects, thinking-budget fields,
  `provider`, `providerOptions`, `tool_stream` and `priority`;
- `modalities`, `audio`, `prediction`, `service_tier` and
  `web_search_options`.

**Messages.**

- **Roles** are `system`, `developer`, `user`, `assistant` and `tool`. A
  `developer` message goes to a vendor without that role as `system`.
- **Content** is a string or an array of `text` parts.
- **An assistant message** may carry `tool_calls` and one of
  `reasoning_content`, `reasoning` or `reasoning_text`. Pi echoes
  reasoning back in whichever field it arrived in. The adapter forwards
  it if its vendor accepts it, and drops it if not.
- **An assistant message's `content` may be `null`, `""` or absent** when
  it carries `tool_calls` or a reasoning field. Pi's default is `null`
  for a tool-only turn, so refusing it would 400 every request after the
  first tool call (astra R1-10). An assistant message with no content,
  no tool calls and no reasoning is a 400.
- **A tool message** carries `tool_call_id` and optionally `name`.
- **Any other key** on a message is a 400. That includes
  `reasoning_details` and `reasoning_opaque`, which Pi sends only for two
  other hosted routers.

**Headers.** Only `Authorization`, `Content-Type` and `Accept` are read.
No client header is forwarded to the vendor, so Pi's session-affinity
headers (`session_id`, `x-client-request-id`) are ignored rather than
refused.

**The harness configuration is published.** The `carlos inference` docs
page publishes the Pi `models.json` block that matches this list:

- `api: "openai-completions"`;
- `supportsDeveloperRole: false`;
- `maxTokensField: "max_completion_tokens"`;
- `supportsReasoningEffort` per alias, with `thinkingFormat: "openai"`;
- `input: ["text"]`;
- `maxTokens` per alias, at or below that alias's `max_tokens_cap`.
  Without it Pi sends its default of 16384, which an alias capped lower
  refuses (finding from the recorded Pi 1.7.0 bodies, 2026-12-01);
- `supportsStore: true`, so Pi sends `store: false` without depending on
  its base-URL guess;
- no `samplingParams`, which Pi merges last and which can overwrite any
  field.

A harness configured that way sends nothing this list refuses, and §17
pins that with request bodies recorded from Pi
(`@earendil-works/pi-coding-agent` 1.7.0).

**The cap field is `max_completion_tokens`.** It is never unbounded.
Absent, it takes the alias's default. Above the alias's cap, the request
is refused rather than silently clamped, because a silently clamped
completion is a truncation the app cannot tell from a refusal.

On a reasoning alias, the operator certifies that the vendor counts
reasoning tokens inside this cap (§7). Otherwise the hold would not bound
the charge.

**Every refusal uses the OpenAI error envelope**,
`{"error":{"message","type","code","param"}}` (fable R3-16).

### 2.3 Statuses

These are the only statuses the gateway returns. Each means one thing.

| Status | Meaning | `code` |
|---|---|---|
| 400 | unknown or refused field; `param` names it | `invalid_request_error` |
| 401 | key or token unknown, retired or revoked | `invalid_api_key` |
| 401 | task token past its expiry; the holder should renew | `token_expired` |
| 402 | account `available < hold`; body carries the remaining balance | `insufficient_balance` |
| 402 | the grant cannot cover the hold; body carries what remains | `spend_cap_reached` |
| 403 | a task token on a management path, or an alias the grant does not allow | `permission_denied` |
| 404 | unknown alias, or one not priced in the account's currency | `model_not_found` |
| 404 | management plane: grant unknown, or another app's | `not_found` |
| 409 | management plane: renew on a closing, revoked or expired grant | `grant_closed` |
| 413 | request body over the 4 MiB cap | `request_too_large` |
| 429 | an in-flight cap (account or grant) is full, or the app's mint rate | `rate_limit_exceeded` |
| 502 | vendor failed after the first byte, **non-streaming only** | `vendor_error` |
| 503 | vendor refused before any token; the gateway's authority is stale; or a revoke could not be made durable. `Retry-After` set | `service_unavailable` |

401 and 402 are never conflated: one is a security event, the other a
billing state the tenant fixes with a top-up (fable R3-6). `token_expired`
is split out so a runner can tell "renew" from "stop".

**A streaming response that fails after the first byte cannot return a
status.** The 200 and its headers are already on the wire (fable R4-N4).
The gateway emits OpenAI's in-stream shape, a `data: {"error":{...}}`
event, and then closes. The statuses above apply before the first byte and
to non-streaming responses, which are buffered.

**The response `model` field** is rewritten to the alias the caller asked
for, in every SSE chunk and in a buffered reply (fable R4-S11). The
vendor's model id is never returned.

## 3. The hostname and protocol (G3)

An egress proxy that pins a destination needs these facts to hold for the
life of a deployment, so they are stated as a contract.

- **One fixed name.** It is `inference.<platform domain>`, for example
  `inference.example.com`. It is printed by `carlos inference status` and
  carried in `CARLOS_INFERENCE.url`. Moving the gateway changes the A
  record's address, not the name, so pin the name, never the address.
  The record's TTL is 60 seconds.
- **A direct A record to the gateway box**, as `relay.<region>.<domain>`
  has. It is not DNS-steered. A steered name would carry foreign-region
  traffic over the backhaul hop, where 64 concurrent streams fill a home
  box's in-flight allowance (`internal/edge/edge.go:4707`) and every byte
  books as absorbed backhaul egress (`internal/edge/usagemeter.go:95-98`)
  (fable R1-1, R2-4). There is no wildcard and no second name.
- **HTTPS on port 443 only**, with a publicly trusted certificate for that
  exact name, issued and renewed by the edge's ACME. SNI is required. The
  certificate and its issuer can change at renewal, so pin the name and a
  public trust store, not the key.
- **HTTP/1.1.** HTTP/2 is offered where the edge negotiates it through
  ALPN, and a proxy may pin HTTP/1.1. Streaming is Server-Sent Events
  (`text/event-stream`). There are no WebSockets.
- **No redirects, ever.** No path on this host answers 3xx. A request
  carrying any other `Host` does not reach the gateway.
- **Fixed path classes.** The model plane is `POST /v1/chat/completions`
  and `GET /v1/models`. The management plane is everything under
  `/carlos/v1/`. A proxy in front of a sandbox can allow the model plane
  only, and a task token is refused on the management plane anyway.
- **No per-IP limit at the edge.** The gateway's route row is `Kind:
  "service"`, as the console's is.
  - The #358 limiter judges only instance and forward routes
    (`internal/edge/ratelimit.go:126-129`), and it keys on client IP
    (`:133`). Many sandboxes behind one proxy share one source address,
    so an IP limit would throttle them as one client. The gateway applies
    its own per-account and per-grant limits instead (§8.3).
  - The hard and probe tiers match catalogue paths only
    (`internal/edge/edge.go:2763-2830`).
- **No idle cut at the edge.** The edge server sets no read or write
  timeout (`edge.go:5293-5296`). A long stream is cut only by the
  gateway's own limits (§8.6) or by a roll (§5.4).

**What this does not give.** CARLOS has no "deny all egress except this
host" mode for its own instances. Ordinary instances deny only private
ranges (`internal/host/units/carlos-instance@.service:162`), and the
egress allow (#1357) only opens private ranges. An app that wants its
sandbox to reach nothing but the gateway must build that boundary itself,
as the hosted-runner design does with its authenticated proxy. A task
token confines spend, models and time. It does not confine network reach.

## 4. Credentials: the app key and task tokens (G1, G2)

### 4.1 The app key

The app key is a random 32-byte secret per `(account, app, incarnation,
generation)`. The console mints it at `enable`, delivers it once in sealed
config, and keeps only its SHA-256, in a console table (§6).

**Format.** It follows the door-key precedent
(`internal/doorkey/doorkey.go:52-85`):
`cik1.<account>.<app>.<generation>.<secret>`. The gateway finds the
credential by id instead of scanning hashes, and a secret scanner can
recognise a leaked key.

**No master key and no HKDF derivation.** A relay credential buys a TURN
allocation; an inference credential buys money. Deriving credentials from
a master would let one compromised box, or one copy of the console's
secrets, drain every account. Random per-app secrets limit the loss to the
credentials actually rendered onto that box (fable R2-2).

### 4.2 Task tokens

**What an app gets.** With its app key, an app can mint a **grant** for
one unit of work and get a **task token** for it.

- A grant carries a spend cap, optional labels, an optional model list,
  an in-flight cap and a deadline.
- A task token lives at most 15 minutes, and never past its grant's
  deadline.
- The app renews by minting another token on the same grant.
- The app revokes by closing the grant.

Everything lives in the gateway's database, and no console door is
involved.

**The management plane.** Every endpoint takes the app key as bearer; a
task token presented here is a 403.

    POST   /carlos/v1/grants
           {"cap": "<amount>", "labels": {"person": "...", "task": "..."},
            "models": ["fast"], "max_inflight": 2,
            "expires_in": 86400, "token_ttl": 900}
        -> 201 {"grant": "<16 hex>", "token": "cit1.<grant>.<secret>",
                "token_expires_at": "...", "grant_expires_at": "...",
                "currency": "eur"}

    POST   /carlos/v1/grants/{grant}/tokens   {"token_ttl": 900}
        -> 201 {"token": "...", "token_expires_at": "..."}

    GET    /carlos/v1/grants/{grant}
        -> 200 {"state": "open|closing|revoked|expired", "cap", "spent",
                "held", "in_flight", "settling", "labels", "models",
                "tokens": [{"expires_at"}], ...}

    DELETE /carlos/v1/grants/{grant}
        -> 200 {"revoked_at": "...", "cut": <n>, "settling": <m>}

    GET    /carlos/v1/usage?from=<date>&to=<date>&group_by=person|task|grant
        -> 200 {"currency": "...", "rows": [{"key", "requests", "input_tokens",
                "cached_input_tokens", "output_tokens", "charge"}]}

**The grant's fields:**

- **`cap`** (required). An amount in the account's currency, as a
  decimal string, stored in micro-units (§8.1). It is a ceiling, not a
  reservation. The account balance still applies (§8.3).
- **`labels`** (optional). Each at most 64 bytes of `[A-Za-z0-9._:-]`.
  They are opaque to the gateway and appear only in usage reports. The
  docs tell apps to use their own pseudonymous ids. The charset rules out
  email addresses.
- **`models`**. Defaults to every alias.
- **`max_inflight`**. Defaults to 2, at most 16.
- **`expires_in`**. At most 24 hours, which is also the default. Longer
  work mints a new grant. Usage groups by label, so a person's or a
  task's total survives the change.
- **`token_ttl`**. At most 900 seconds, which is also the default (G1).

**Renewal mints a new secret; it never extends an old one.** A grant has
at most two live tokens, and a third mint retires the oldest, so the
holder can install the new token atomically while the old one still
works. Only the app key renews. A task token cannot renew itself, so
expiry bounds a stolen token even when nobody revokes it.

**A request lives no longer than the token that admitted it** (astra
R1-3, R2-3). This is one invariant, enforced in one place: the downstream
writer checks it before every write.

- Each request records the token that admitted it.
- Its deadline is the earliest of four times: that token's expiry, its
  retirement, the grant's revocation or deadline, and the maximum stream
  duration (§8.6).
- At the deadline, the client stream is cut (§8.5). Renewing the grant
  authorises later requests; it never extends one already running.
- Retiring the oldest of three tokens cuts that token's streams too.

A leaked token therefore receives nothing after its own expiry, at most 15
minutes after it was minted, however the rightful holder renews. An app
that stops renewing has ended everything on the grant within 15 minutes of
the last token it minted. That is the expiry fallback G1's consumer relies
on.

**What this costs a long stream.** A runner that renews at half life
starts every request with at least 7.5 minutes of token life left. That
is a minimum under that schedule, not a maximum: a request started just
after a renewal has nearly 15. The `carlos inference` docs say so.
A harness whose completions run longer uses a shorter
`max_completion_tokens`, or coordinates renewal with its active streams:
it does not mint a third token while the oldest live token still has a
stream running. Renewing more often does not help. Only two tokens can be
live, so faster renewal retires tokens sooner and cuts their streams
(revision 8.2, 2026-12-01: this replaces "renews more often", which the
plan 3 Tasks 7 to 9 review found wrong).

**One gate per grant (astra R1-4).** Each open grant has one in-memory
record, guarded by a mutex: state (`open`, `closing`, `closed`), live
token hashes, and the set of admitted requests with their cut functions.
Admission, mint, renew and revoke all take that mutex.

- **Admission**, under the mutex, checks that the token is live, the
  grant is `open` and the parent is in the authority map (§7). It then
  registers the request and takes the grant's in-flight slot. The hold
  transaction (§8.3) checks `grants.revoked_at IS NULL` again. A request
  that passed admission is therefore always in the set revoke walks.
- **Renewal** succeeds only from `open`.

**Revocation is synchronous (G1).** `DELETE`:

1. sets the grant `closing` under the mutex. From this moment nothing is
   admitted or renewed. The state is a tombstone, kept even if step 2
   fails.
2. commits `revoked_at` to `inference.db`.
3. cuts every registered request's client stream (§8.5).
4. returns 200.

**What the 200 promises.** From that response on, no request on the grant
receives another byte and none is admitted, across a gateway restart too.
Money in flight still settles: each cut request's upstream is read to the
end and charged on the vendor's figures (§8.5). That is reported as
`settling`, and `GET` shows the final `spent` once `settling` is zero.

**Failure paths:**

- If step 2 fails, the response is 503. The tombstone keeps the grant
  refused in memory, but a restart could bring its tokens back until they
  expire, which is why this is not a 200. `DELETE` is idempotent, and a
  retry re-attempts the commit.
- Settlement failures never block the acknowledgement; they are handled
  in §8.5.

**If no 200 arrives** because the gateway is unreachable, the app waits
for the last token it minted on the grant to expire. That is at most 15
minutes, and it ends in-flight requests too (above). The hosted-runner design already
plans for it: "acknowledged or the token has expired".

**One gateway is what makes this simple.** Revocation is a local write,
not a broadcast. Per-region gateways (§13) would need a propagated
revocation and a real acknowledgement protocol. Grant rows carry the
gateway's box label so that later design can tell where a grant lives.

**The parent still governs.** A grant records its parent identity,
`(account, app, incarnation)`, at mint. Every task-token request checks
the parent is in the current authority map, so `carlos inference disable`
ends every grant the app minted within the disable bound (§5.3).

**Usage by person and task (G2).** Settlement rows carry the grant id, and
grants carry the labels. `GET /carlos/v1/usage` sums settlements for the
calling app only, over at most 35 days, grouped by the label asked for.
Labels never leave the gateway. The account and app totals in the bucket
(§9) carry none.

**Labels are kept for 90 days, then nulled; totals survive.** Purging an
account deletes its grants. Labels are app-chosen pseudonyms, so deleting
a person (DPA spec §6) is the app's mapping to forget, not the gateway's.
Joining the customer-set retention sweep (DPA spec §5.4), which covers
bucket families rather than the gateway's database, is a later step.

**Management-plane limits** (starting values):

- 20 mints per second per app;
- 2,000 open grants per app;
- a 429 above either.

The sweeper closes grants past their deadline and deletes expired token
rows. Grant rows stay for the label window.

**Why at the gateway and not the console.** The console's database is
not on the request path (fable R2-3). A grant minted at the console would
reach the gateway through the bucket, taking a minute to start working
and a minute to stop, with no way to acknowledge a revocation.

### 4.3 "A credential never mints a credential"

AGENTS.md ("Rules this repo has paid for") closes every console mint door
to every service role (`closedDoors` and `mintDoors` in
`internal/console/svcroutes_test.go`), with one exception for platform
accounts. Widening that rule needs Paul. Task tokens are minted by a
credential, so they meet it head-on.

This spec argues that they are outside what the rule protects, and asks
Paul to confirm (§16, question 1):

- **They are not console credentials.** They are never `cli_tokens` rows,
  never resolve to a `svcrole`, and reach no console door, not even a
  read-only one. They reach two gateway paths.
- **They are strict attenuations of their parent.** Same account, same
  app, same balance. Their models are a subset, their spend is capped and
  their life is shorter.
- **They cannot act on credentials.** A task token can mint nothing,
  renew nothing, and cannot read its own grant.
- **The parent governs them.** Disabling the app, or ending its
  incarnation, ends them all.

If Paul confirms, AGENTS.md gains a second exception paragraph, worded
like the first, listing exactly these limits.

## 5. The gateway

### 5.1 The unit

The unit borrows the mailer's key isolation
(`internal/host/units/carlos-mailer.service:1-40`) but not its whole
shape, because its bucket access differs (astra R1-7, R1-8).

**Its own user.** It runs as `carlos-inference`.

**The vendor key** is at `/etc/carlos-inference/vendor-key`, mode 0640
`root:carlos-inference`, under a 0750 directory the `carlos` user cannot
traverse. Revision 6's `root:carlos 0640` let every `carlos`-group unit
read it.

**The database** lives in `/var/lib/carlos-inference/`, mode 0700,
owned by `carlos-inference`. It is not in `/data`, which bootstrap
creates 0750 and owns recursively as `carlos:carlos`
(`internal/host/bootstrap.go:501`, `:798`).

The database is worth as much as the key. A process that can write
balances can spend the operator's vendor money through the gateway
without ever reading the key, so no `carlos`-group process may write it.
Bootstrap creates the directory and the unit's tmpfiles entry keeps its
ownership. `/var/lib/carlos-inference` and `/etc/carlos-inference` join
the instance unit's `InaccessiblePaths` (`carlos-instance@.service:108`).

**Its own replicator.** `carlos-inference-litestream.service` runs as
`carlos-inference`, with a fixed one-database config the unit writes at
start. The box-wide `carlos-litestream.service` runs as `carlos` and
needs write access to checkpoint (`carlos-litestream.service:24`), so it
never sees this database. Revision 7's claim at the shared litestream
sites is withdrawn. The replica goes under the deployment bucket's
existing replica prefix, at a fixed `inference/` path.

**The replica is only as safe as the bucket (astra R2-2).** Every
platform box can write the deployment bucket, so a compromised box could
replace the replica with a database showing inflated balances. Nothing
would notice until the next restore. That is exactly the trust the
platform already places in `console.db`'s replica, which holds more than
balances.

This spec does not solve it for inference alone. The restore step of §7.1
is gated instead:

- A restored database does not serve until an operator runs
  `carlos inference restore confirm`.
- That command prints the restored database's last settlement time, its
  balances and its applied credit ids beside the last heartbeat and the
  signed object's credit entries.
- The operator decides with both on screen.

Protecting replicas from ordinary platform-box roles, for every database
alike, is a platform gap filed in §13. §16, question 10.

**Bucket access.**

- The mailer can deny IMDS because its private key supplies both its SES
  and its S3 clients (`internal/mailer/ses.go:47`).
- The gateway has no such key. It reaches the deployment bucket through
  the box's ordinary store credentials, the default credential chain
  (`internal/release/store.go:955`): on EC2 that is the instance role
  through IMDS, and for a self-hoster it is the host's store environment.
- An off-cloud host points `AWS_SHARED_CREDENTIALS_FILE` at
  `/etc/carlos/credentials` (`internal/host/bootstrap.go:420`), which is
  repaired to `root:carlos 0640`
  (`internal/host/offcloudcredentials_linux.go:83`, `:115`). So the unit
  and its replicator run with `SupplementaryGroups=carlos`, which lets
  them read that file (astra R2-6). Group membership lets the gateway read
  `carlos`-group files. It does not let any `carlos` process read the
  gateway's key or database, and that direction is the one that matters.
- So the unit does **not** deny IMDS, and keeps the store's credential
  environment. Its `UnsetEnvironment=` strips the other host.env secrets:
  `CARLOS_SECRETS_KEY`, `CARLOS_RELEASE_KEY`, `CARLOS_TUNNEL_TOKEN`,
  `CARLOS_SERVICE_TOKEN`, `CARLOS_SIDECAR_TOKEN`, `CARLOS_ADMIN_TOKEN`,
  `CARLOS_INSTANCE_KEY` and the DNS and alert tokens.
- A unit-level check starts the gateway under its real unit environment
  and asserts that it can read and write its objects.

What the separate user buys is narrow and real: a compromise of the edge,
the agent or another `carlos`-group unit cannot read the vendor key or
write balances.

**Harmless when unconfigured.** `ConditionPathExists=/etc/carlos-inference/vendor-key`
makes the unit a no-op on every box without a key, as
`carlos-relay.service:10` does for the relay (fable R3-11). The key file
joins the credential-inputs table at
`internal/host/units_isolation_test.go:426-431` (fable R3-14).

**The vendor key is a file, not an environment variable.** Rotating an
environment variable means restarting the unit, which kills every stream
(fable R1-7). The gateway watches the file, as the relay watches its
masters (`internal/relay/serve.go:283-297`) (fable R4-S8). Rotation is a
hand operation with no verb today (§13).

**Its own resource numbers.** `carlos-relay.service:42-44` sets
`MemoryMax=256M` and `OOMScoreAdjust=1000`, so the relay loses first. The
gateway holds the money: an OOM kill is a restart, which settles every
open hold at once (fable R4-S10). It runs at `MemoryHigh=384M`,
`MemoryMax=512M` and `OOMScoreAdjust=0`.

**A platform box, not a fleet box.** A fleet box's only store is the
door, whose `aclWrite` refuses `control/` and `usage/`
(`internal/edge/storedoor.go:822-833`), and it rebases usage writes under
`CARLOS_STATUS_PREFIX` (`internal/host/usage_loop.go:93`).

**Fronting.** `carlos inference serve` binds localhost. The edge on its
own box fronts it through an ordinary registry route row:

- `Kind: "service"`;
- stamped `-unit carlos-inference.service`;
- hibernation off. A unit-backed route the activator idles would stop the
  unit after 15 quiet minutes (`internal/activator/activator.go:146`)
  (fable R4-S9).

The route carries no account, so its egress books to `OpsAccount`
(`internal/console/economicspass.go:534-537`). Inference response bytes
are absorbed platform cost, by intent (fable R3-P4).

### 5.2 Readiness

A deployment that runs no gateway refuses `enable` and says so.

- **`CONSOLE_INFERENCE_URL`** is the readiness fact. Unset means "this
  deployment runs no inference gateway", which is all a self-hoster
  without a vendor contract ever sees. `relayReady`
  (`relayops.go:545-559`) is the twin.
- **`CONSOLE_INFERENCE_BOX`** names the gateway box (§7).

### 5.3 Authority, the lease and revocation of app keys

**How the gateway reads authority.** Once a minute, the gateway reads the
signed authority object (§7) with a conditional GET on its ETag. An
unchanged object costs a 304. A changed one is verified in full before
anything in it is used.

Revision 7 renewed the lease from an unchanged change index. The index is
unsigned, its bumps can fail without failing the write
(`internal/release/changeindex.go:1-7`, `:185`), and a bucket writer can
hold it still. So it cannot carry a revocation bound (astra R1-2). The
gateway does not use the change index at all; §10 explains the cost.

**The gateway serves while both hold:**

1. it holds a verified authority object whose signed expiry has not
   passed (one hour after signing, §7);
2. its last successful read, 200 or 304, is younger than 15 minutes,
   matching `relay.LeaseMaxAge` (`internal/relay/authority.go:15`, rule
   at `:85-97`).

An unchanged object on a quiet bucket keeps the lease live (fable R4-S3),
because the console re-signs it every 15 minutes.

**The disable bound has three tiers.** `disable` prints all three
(fable R5):

| Condition | Cut-off |
|---|---|
| Bucket reachable | about 60 seconds: the next read sees the new object |
| Bucket reads failing | at most 15 minutes, when the lease lapses. A failed read keeps the previous map, as the relay does (`internal/relay/serve.go:308-311`). |
| A platform box replaying the older signed object over the newer one | at most one hour, the old object's signed expiry. It cannot do more: a revision lower than the gateway has seen is refused. |

If the console stops re-signing for more than an hour, the gateway stops
serving. That is the door keys' trade (`doorkey.go`, `Lifetime`), on a
shorter clock because this object authorises spending.

**Revocation and lease lapse cut in-flight streams**, as the relay ends
allocations on both (`internal/relay/serve.go:333-345`) (fable R4-S4). A
disabled app's streams, and its grants', are cut through §8.5.

**The app-key map lives in memory** and is swapped whole on each verified
read, never written into the database (fable R4-S5, R5-R2). Task-token
hashes are different: one row per mint, written at the rate apps start
work, and cached in memory with write-through on mint, renew and revoke.

### 5.4 Rolls, restarts and drains

**A platform roll cuts in-flight streams at the edge.**
`systemapply.go:831-839` restarts instance-control, then the edge, then
the relay and the remaining units.

- The edge's stop closes tenant admission (`internal/edge/shutdown.go:9`)
  and runs the W6 ingress drain (`carlos-edge-drain.service`). That drain
  moves load-balancer traffic, and the gateway's name is a direct A
  record, so neither protects a stream.
- The edge then makes its hard 10-second `Shutdown`
  (`edge.go:5547-5550`).
- Every inference request crosses the edge, so the client stream is cut
  there (fable R3-2).

The gateway sees a client disconnect and handles it as any cut (§8.5): it
reads upstream to the end and charges the vendor's figures.

**The gateway's own SIGTERM.** It stops admitting and keeps reading
upstreams for up to 30 seconds. Then it cancels every upstream still open
and tries to settle each one before it returns, in a bounded flush; §8.5
gives the charge. Only a hold whose settlement did not commit is left for
the restart recovery of §8.5 at the next start. (Revision 8.4, 2026-12-08:
this replaces "anything still unsettled after that is settled at the next
start".)

**`TimeoutStopSec` is 35 seconds.** Restarts run without `--no-block`
(`systemapply.go:1867`), so a long stop would stall the apply and its
rollback on the one box the feature depends on. The edge's own stop can
already take minutes (`carlos-edge.service:37`), and that is a reason not
to add to it.

## 6. Enablement, identity and console state

**Enablement is per app.** The console holds a row per enabled app in a
console table, `inference_apps`, and puts one variable into the app's
default bundle with `appconfig.Apply`. There is no account-scoped config
layer. Account-wide enablement would also give every app in an account
the power to spend its balance by default (fable R2-5).

The PDF service is on for every app (`2026-11-02-pdf-service-design.md`).
That fits a render that costs cents and sits under a plan cap. It does not
fit a credential that spends a prepaid balance.

**The console tables are the only source of authority (astra R1-1).**
Revision 7 copied the relay and kept per-app records at
`apps/<acct>/<app>/inference.json`, projecting the authority object from
them. Any platform box can overwrite those records
(`infra/modules/region-host/main.tf:188-195`), and the relay's reader only
unmarshals JSON (`internal/relay/record.go:88`). The console would then
have signed a hash a compromised box chose.

The rule now is that **nothing the console signs is read from the bucket
first, except an object the console itself signed** (§6.3).

- Enablement, incarnation, generation, credential hash, the `op`/`phase`
  lifecycle, `issued_digest` and `drifted_at` are columns of
  `inference_apps`. The tables are listed in §6.1.
- Bucket objects are outputs only.
- A test pins the rule.

**The lifecycle** keeps the relay's three phases, in rows instead of
bucket records (`relayDisable`, `relayops.go:1314-1392`):

1. `config`: the row is written and the bundle is applied.
2. `publish`: the signed object is projected and written (§6.3).
3. `done`.

`disable` walks the same three. A console-side reconcile resumes any row
that is not `done`, reading only the console's own database.

**Digests are compared on demand.** The bundle digest is compared:

- when the app's change-index scope moves, which a bundle write bumps
  (`internal/release/changeindex.go:56`);
- when `status` asks.

Nothing compares it on a timer, so drift detection costs no steady-state
reads (astra R2-8).

**Inference identity dies with its app (astra R2-7, R3-4; ruling §16
Q12).** `inference_apps` is keyed by the app's lifetime id
(`apps.lifetime`, `internal/console/lifetimes_store.go:476`), not its
name. Three rules enforce that:

- **The projection signs only live identities.** It joins on a surviving
  app row with the same lifetime, in a live account. An orphaned row is
  never signed, whichever deletion path orphaned it. That is the one
  place the invariant is enforced.
- **`forgetAppTx` deletes the row.** `forgetAppTx`
  (`internal/console/store.go:2343`) already removes the credentials that
  must not survive name reuse. It deletes the `inference_apps` row in the
  same transaction and marks a publish pending.
- **`ReapAccount` deletes the account's rows.** `ReapAccount`
  (`store.go:1943-1974`) deletes app rows directly, without `forgetAppTx`.
  It deletes the account's `inference_apps` rows in its own transaction
  and marks a publish pending.

An app purged by reconciliation (`internal/console/materialize.go:477`),
or reaped with its account, therefore leaves the signed object at the
next publish. Its grants die with the parent check (§4.2).
- A same-name app created later is a new row, with no inference identity
  until it is enabled.
- Plan 4 lists every operation that would change an app's `(account,
  app)` identity in place, such as a rename or a move between accounts.
  Each one is refused while inference is enabled.

**Incarnation** changes only on `disable` followed by `enable`, as in relay
spec §2 (lines 108-110). A repeated enable, a region change, a deploy, a
restart and a vendor-key rotation all keep it.

**Generation** is the relay's `kid` under another name, the axis `rotate`
would move (relay spec §5, lines 466-475) (fable R3-3).
`internal/appconfig/configack.go:65-117` parses relay suffixes only, and
gains an `InferenceIdentity` field.

**`rotate` is not in increment 1** (fable R3-3). A hibernating route acks
`Hibernating: true` and never adopts until it wakes (`configack.go:89-94`).
"Valid until the ack names the new generation" would therefore mean
indefinitely for an app with a sleeping instance.

- The signed object carries a credential list from day one, so `rotate`
  is additive.
- When it lands, the old generation retires once every non-hibernating
  deliverable route has acked, or after one hour, whichever comes first.
- Until then, `disable` followed by `enable` rotates, with a gap the
  operator can see.

Task tokens make rotation less pressing, because an app can keep its key
out of untrusted code entirely.

**Route shapes.** `enable` refuses every route shape `relay enable`
refuses: `relayNoDelivery` and `relayDeliverable` (`relayops.go:1152-1210`,
called at `:1248`). Instance routes converge through the config sync like
any other (`execRouteBase`, `internal/appconfig/syncexec.go:890-895`),
which now covers sidecars too (fable R3-9).

**Owned environments get no inference identity in v1.** An owned
environment renders standalone and never receives the default bundle, so
it never sees `CARLOS_INFERENCE`. The relay gives each owned environment
its own identity (`internal/console/relayenv.go:1-9`). For inference, that
would let a team member's environment spend the whole account's balance,
which is a grant the account should make on purpose.

- Authority entries carry an `environment` field, empty in v1, so adding
  owned-environment identities later is additive.
- Meanwhile, an owned environment gets task tokens from code holding the
  app key.
- §16, question 3.

### 6.1 Console tables

All of these live in `console.db`, are written at human rates, and are
read by the projection.

| Table | Columns |
|---|---|
| `inference_apps` | app lifetime id (`apps.lifetime`), account, app, enabled, incarnation, credentials (generation, hash, issued_at, retire_after), op, phase, issued_digest, enabled_at, disabled_at, drifted_at |
| `inference_aliases` | name, vendor adapter, vendor model, input cap, default and cap for max tokens, reasoning flag, allowed efforts, `reasoning_in_cap` |
| `inference_prices` | alias, currency (or `vendor`), input, cached input, output, in micro-units per million tokens, price version |
| `inference_credits` | id (128-bit random), account, amount (signed), currency, operator, note, created_at |
| `inference_accounts` | account, currency |
| `inference_publish` | last published revision, its content hash, the lease holding that wrote it, `behind_since`, `recovered_at` |

### 6.3 Publishing

**One signer, fenced (astra R2-1).** Publishing takes the **policy writer
lease** (`internal/console/policylease.go:1-40`). That is the one console
lease that already fences signed writes. Every signing and publication
attempt is bound to a live holding (`policyAttempt`). This adds no second
election, and no lease traffic beyond what the policy writer already pays.

**Each publication runs these steps:**

1. Read the bucket's object and its ETag, and verify it. An unverifiable
   object counts as revision 0 and is overwritten, never trusted, as door
   keys do (`internal/console/apidoorkeys.go:63-80`).
2. Compare its revision with `inference_publish.revision`. **If the
   bucket is ahead**, this database is behind: it is a restored database,
   or a writer that lost a race. The console then stops. It sets
   `behind_since`, publishes nothing, re-signs nothing, and
   `carlos inference status` says so.
3. Otherwise, project the object from the tables and sign it at revision
   + 1. Put it against the ETag read in step 1. Record the revision, the
   hash and the holding in the same transaction that observed the
   tables.
4. On a lost compare-and-swap, start again at step 1, rebuilding from the
   tables and never reusing signed bytes.

**Why stop instead of advancing.** Door keys advance a restored counter
past the bucket and publish (`apidoorkeys.go:118-130`). For identity that
is safe. Here it would re-sign a restored database's stale view, and that
view could re-enable an app that was disabled after the backup. So
**refusing up front is the gate**.

The gateway keeps serving the last object until its signed expiry, then
stops. A console restore is therefore an inference outage of at most an
hour beyond the time the operator takes to act.

**Recovery is `carlos inference authority recover` (ruling, §16 Q11).**
It is refusal up front. The verb is mandatory after any `console.db`
restore or console move, and it is the only way out of "behind". A
console in either state publishes nothing until it has run.

Under round 3's analysis, nothing in the bucket can prove a restored
database is current, because a box can replay an older signed object
(astra R3-1). So recovery trusts no credential it cannot re-issue.
`recover`, as an operator verb under the policy writer lease:

1. **Retires every app credential.** Every `inference_apps` row is
   walked through the ordinary `disable` lifecycle. Apps are re-enabled
   explicitly, with `carlos inference enable`, which mints a fresh
   incarnation and secret. `recover` prints the list of apps that were
   enabled in the tables, so the operator can tell their owners. A key
   that existed before the restore never works again, whatever any
   object says. That closes R3-1 and R3-2: the old "minted after its last
   publish" exception went with the old `adopt` verb, which is cut.
2. **Takes account currencies from the newest verified object.** The
   signed object carries `accounts: {sqid: {currency}}` for every account
   ever credited, as durable signed state, not only inside the 90-day
   credit entries (astra R3-3). Where both sides have a currency and they
   differ, `recover` refuses for that account and prints both. Without
   tampering this cannot happen, because currencies are immutable and new
   credits are frozen while the console is behind. (Revision 8.3,
   2026-12-01: such a conflict refuses the whole `recover`, not only that
   account, and writes nothing. A partial recover would sign an `accounts`
   map that disagrees with the gateway's for that account. A credit id whose
   content differs between the tables and the object refuses the same way.
   Plan 4 preflight F23.)
3. **Imports credit entries from the newest verified object**, the union
   by id (§8.8). They are authentic, because only this console's key signs
   them. New credits are refused while the console is behind or has not
   recovered, so no entry is created against an unreconciled currency.
4. **Takes aliases and prices from the tables.** They are re-signed as
   they stand. These are operator settings, re-checked by the operator in
   `recover`'s printout. They grant no spend to anyone.
5. **Sets the revision past the bucket's**, publishes, and clears
   `behind_since`.

**The residual risk.** An operator could restore `console.db` without
running `recover`, at the same time as a compromised box replays an older
object. The behind check cannot see that, because the replay makes the
bucket look current. The `console.db` restore runbook therefore names
`recover` as a mandatory step, and `status` prints the time of the last
`recover` beside the time of the last restore it can detect. Closing the
gap fully needs storage that boxes cannot write. That belongs to the
platform-wide replica-integrity spec (§16 Q10, option (b) of Q11).

### 6.2 A random secret cannot be re-applied, and the reconcile knows it

**Why there is drift to detect.** §6 keeps the relay's digest check. The
console records a hash of the sealed envelope it last wrote, and the
reconcile compares it against the bundle. The check exists because a
member can run `carlos secrets set` themselves, or a superseded console
can land a straggler write (`internal/relay/record.go:46-58`).

**Why it cannot be repaired.** The relay repairs drift by re-deriving the
same key from its region master (`internal/relay/config.go:57`). An
inference secret is random, delivered once and kept only as a hash, so on
a mismatch there is nothing to re-seal (fable R4-S1).

**v1 detects and reports:**

- On a mismatch, the reconcile sets `drifted_at` once (fable R5-R5).
- It advances no `op` or `phase` and republishes nothing.
- Later passes leave the timestamp alone, so it records when drift began.
- `status` prints `bundle drifted: run disable then enable`.
- A successful re-enable clears it.

This is written down so that nobody "fixes" the reconcile into a loop that
cannot converge.

## 7. The signed authority object

**Every platform box can write the deployment bucket**
(`infra/modules/region-host/main.tf:188-195`). An unsigned authority
object would let one compromised box add a credential hash for any app
with a balance. An unsigned credit would let it mint balance. Revision 6's
`Entry.Writer` check was an unsigned field inside an object any box could
write, so it stopped nothing.

**The tree already has an answer**, in door keys (`internal/doorkey`) and
app policy (`internal/apppolicy/signed.go:1-18`):

- the console's database is the authority;
- the bucket holds a signed, revisioned, expiring projection of it;
- every reader verifies before acting.

The console signs with its unscoped release key, `s.cfg.Key`, as
`apidoorkeys.go:142` does, over a domain line of its own plus the
payload. The gateway verifies against the deployment's root release
public key only. A record signed by a scoped key grant does not verify.

**One object, not three (astra R1-12).** Revision 7 had separate aliases
and credit objects, and needed a LIST to find the credit records. Now
that everything is projected from console tables, nothing is rebuilt from
records that lack aliases (fable R4-N2), and one object carries it all.

`control/inference/authority.json`, domain line
`carlos inference authority v1\n`:

    {"v":1, "revision":<uint64>, "signed_at":"<rfc3339>",
     "expires_at":"<signed_at + 1h>",
     "gateway_box":"<box label>",
     "apps":[{"account","app","environment":"","incarnation",
              "credentials":[{"generation","hash"}], "regions":[]}],
     "aliases":{"fast":{"vendor","model","input_cap","max_tokens_default",
                        "max_tokens_cap","reasoning","reasoning_efforts",
                        "reasoning_in_cap"}},
     "prices":{"version":"<n>",
               "fast":{"vendor_usd":{"input","cached_input","output"},
                       "sell":{"eur":{"input","cached_input","output"}, ...}}},
     "accounts":{"<sqid>":{"currency":"eur"}},
     "credits":[{"id":"<32 hex>","account":"<sqid>","currency":"eur",
                 "amount":"<signed micro>","at":"<rfc3339>"}]}

`accounts` holds every account ever credited, permanently: currency is
durable signed state (§6.3, recovery step 2).

`credits` lists every entry from the last 90 days (§8.8).

**When it is written.**

- On every change to the console tables.
- Every 15 minutes regardless, while `CONSOLE_INFERENCE_URL` is set.
- Each write follows §6.3. The revision increases on every write.

There is **no serial field** (fable R4-N3).

**What the gateway refuses.**

- An object with a revision lower than one it has already seen. It
  persists the highest revision it has seen in `inference.db`, so a
  restart cannot be rolled back.
- An object past `expires_at`.

**After an `inference.db` restore**, the persisted revision is older too.
The signed expiry then bounds any replay to one hour.

**Prices** are per million tokens, in micro-units of each currency. Nothing
is converted, which is the price book's rule
(`internal/plans/pricebook.go:14-34`).

- An alias with no sell price in an account's currency is invisible to
  that account.
- `cached_input` defaults to `input`. Vendors bill cached input lower,
  and Pi reads `prompt_tokens_details.cached_tokens`, so without the field
  the cost would be overstated.
- `reasoning_in_cap` is the operator's certificate that the vendor counts
  reasoning tokens inside `max_completion_tokens`. `alias set` refuses
  `reasoning: true` without it.

**`gateway_box` is what makes the gateway single.** A gateway whose box
label does not match it:

- refuses to serve;
- folds no credits;
- writes no day objects;
- cuts its in-flight streams;
- heartbeats an error.

All of these, not only the first (fable R4-S2, R5-R3). The field is
signed, so a forged object cannot repoint it.

**Finding the box label.** It is `host.BoxLabel()`
(`internal/host/metrics_loop.go:899`). On a box its region's group
launched, that is a group reference (`:881-892`). Otherwise it is a
hashed pseudonym derived from `status.Label`
(`internal/status/snapshot.go:1177`).

1. Start the unit with `CONSOLE_INFERENCE_BOX` unset. The gateway
   heartbeats on every tick whatever its read outcome, so its label
   appears before it is the configured box.
2. Read the label from the heartbeat.
3. Set the variable. The console republishes.

**Choose a box the region's group did not launch.** A group box that is
replaced comes back under a new reference, and the gateway stops until
it is repointed. `status` prints the label it sees and the one it
expects.

### 7.1 Moving the gateway

Moving the gateway is platform work with box commands. There is no verb
(§13). Revision 4's procedure lost the database and would have forgiven
every tenant's spend (fable R6-1). The database now has its own
replicator, so the shared litestream config is never involved, and the
shrink guard and `carlos ops litestream` no longer appear.

1. Stop the gateway on the old box. Wait for
   `carlos-inference-litestream` to ship the final WAL segment, then stop
   it.
2. Restore `inference.db` onto the new box from the replica.
3. Delete the database **and** the key file from the old box. The database
   is what matters; the key file alone does not stop a second gateway
   from replicating (fable R6-2, R7-A).
4. Stage the key file on the new box, then start the replicator and the
   unit. The gateway refuses to serve a restored database until
   `carlos inference restore confirm` has run on that box (§5.1).
5. Set `CONSOLE_INFERENCE_BOX` to the new label. The console republishes.
   Move the A record (§3).

Open grants move with the database. Task tokens keep working once the A
record has moved.

### 7.2 The heartbeat and the day objects (unsigned)

**`control/inference-ack/<box>.json`** is shaped like the relay's
heartbeat (`internal/relay/authority.go:99-156`):

    {"v":1, "box":"...", "read_at":"<rfc3339>", "authority_revision":N,
     "credits_applied":{"<sqid>":["<entry id>", ...]},
     "balances":{"<sqid>":{"currency":"eur","available":"<micro>"}},
     "open_grants":{"<sqid>":N}, "at_hold_settlements_24h":N,
     "authority_error":"", "written_at":"<rfc3339>"}

The `credits_applied` map lists ids from the last 90 days only.

**What it is for.** The console needs it to print balances, applied credits
and lease freshness, because those facts exist only inside the gateway
(fable R3-12). The `status` door filters per-account fields to the
caller's own account (fable R4).

**It is unsigned.** A forged heartbeat can mislead the display, and
nothing else. It is never an
input to the gateway's money.

The day objects (§9) are unsigned too. They are economics data, and no
bill is computed from them.

## 8. Money

### 8.1 Currency

**Balances are held in the account's currency.** The price book sells in
usd, eur and gbp and never converts (`internal/plans/pricebook.go:14-34`).
An account's billing currency is fixed at its first purchase
(`billing_accounts.currency`, `internal/console/billingstore.go:401-435`).

A micro-USD balance for an account that pays in euros would either
convert, which the price book forbids, or make tenants reason in a
currency they do not pay in. So the gateway holds, per account, a
currency and an integer balance in micro-units of it. Vendor cost stays
in USD, because it is the operator's cost.

**Fixing the currency (astra R1-11, R2-5).** The inference currency is
its own fact, `inference_accounts.currency`. The first credit sets it, in
the same console transaction as that credit, and nothing changes it
afterwards.

- **If the account's billing currency is already fixed**, the first
  credit defaults to it. A credit in another currency needs
  `-currency`, so the operator sees the mismatch.
- **It never writes `billing_accounts`.** Revision 7.1 had the first
  credit fix the billing currency too. That raced checkout, which runs
  across provider calls under the billing lock
  (`internal/console/billinghold.go:15`,
  `internal/console/billingcheckout.go:307`), and later billing writes
  could overwrite it (`billingstore.go:465`,
  `internal/console/billingsync.go:92`). Decoupling removes the race: the
  billing currency and the inference currency are each fixed once, by
  their own first write, and neither path can touch the other.
- **The cost.** An account could pay for its plan in one currency and for
  inference in another. Nothing is converted either way. Self-serve top-up
  (plan 6) charges in the inference currency.

### 8.2 Gateway tables

| Table | Columns |
|---|---|
| `accounts` | currency, balance |
| `credits_applied` | entry id, account, amount, applied_at, refused reason |
| `holds` | request id, account, grant, amount, `first_byte`, `opened_at`, `expires_at`; indexed on `expires_at` |
| `settlements` | request id, account, app, grant, vendor request id, input, cached input, output and reasoning tokens, price version, unit prices, charge, vendor cost, reason |
| `grants` | id, parent identity, labels, models, cap, spent, `max_inflight`, deadline, revoked_at, box |
| `grant_tokens` | grant, hash, expiry |
| `seen` | highest authority revision |

Money is integer micro-units, never float.

### 8.3 Admission

Each request passes these checks in order, and the first failure answers:

1. **Authentication**, under the grant gate for a task token (§4.2): the
   parent is in the authority map, the alias is allowed, the request is
   registered.
2. **Body cap**, 413; then **parse**, 400.
3. **In-flight caps**: the account's, then the grant's. Each is a 429.
4. **One hold transaction.** The grant must still be unrevoked. The
   account's `available` must cover the hold, or 402
   `insufficient_balance`. The grant's `cap - spent - held` must cover it,
   or 402 `spend_cap_reached`.
5. **Dial the vendor.**

Output length is unknown until the response completes, so the hold is a
worst case:

    hold = estimated_prompt_tokens x input_price
         + effective_max_tokens    x output_price

**In-flight caps.** These are in-memory counters, checked before the hold
transaction and decremented in a `defer` (fable R3-P1, R4-S6).

- The account cap starts at 32. Draining requests (§8.5) count against
  it, because they still use vendor capacity.
- The grant cap is its `max_inflight`. A request leaves it when its
  client stream ends, so a runner that reconnects after a proxy blip is
  not refused while its old request drains.
- One app, or one leaked token, cannot starve every other tenant or burn
  the operator's vendor rate limit.

**The invariant.** A hold is refused when `available < hold`, where
`available = balance - sum(open holds)`. The grant has the same rule
against its cap. Settlement may overdraw by at most the prompt-estimate
error: prompt tokens are known only when the vendor answers, and a charge
the vendor has already levied must be recorded.

- **The estimate.** Prompt tokens are estimated at request-body bytes / 4,
  so `tools` schemas count. A request whose estimate exceeds the alias's
  `input_cap` is refused (fable R2-9).
- **The per-request bound** is `input_cap x (true_ratio / 0.25 - 1) x
  input_price`. Bytes/4 under-estimates CJK and dense code by twofold or
  more (fable R3-P2).
- **Concurrent requests.** Per account, multiply the per-request bound by
  the account cap. Per grant, multiply by `max_inflight` plus its
  draining requests (fable R4-S7).
- **It is not a discount.** The estimate decides admission only. Every
  charge uses the vendor's figures, or the full hold (§8.5).
- **No zero floor is claimed.** An earlier draft claimed `available >= 0`
  at every commit. That is not satisfiable, and the spec does not claim
  it.

A grant's 402 says what remains, so an agent can lower
`max_completion_tokens` and fit. The gateway never clamps silently.

**Concurrency.** The balance check and the hold insert are one
transaction, and settle is a second (fable R3-8). Requests racing for one
balance serialise only at the hold.

### 8.4 Settlement

Settlement charges on the vendor's usage object: prompt tokens, cached
tokens, and completion tokens with reasoning included. It never counts
rendered output.

For streaming, the gateway forces `stream_options.include_usage` upstream
and strips the usage chunk if the client did not ask for it. Pi asks, and
reads `cached_tokens` and `reasoning_tokens` from it.

**A response that completes without a usage object settles at the hold**,
with reason `no_usage`. The heartbeat counts these, so a vendor that drops
usage objects shows up in `status`.

Settle is first-wins by request id, so a sweep and a late handler cannot
both charge.

### 8.5 Cut streams (G5)

A stream is **cut** when any of these happens:

- the client disconnects (a proxy restart, a killed runner, a roll at the
  edge);
- the grant is revoked, or the token that admitted the request expires
  or is retired, even while another token on the grant is live (§4.2);
- the app is disabled;
- the lease lapses or the box label stops matching;
- the stream hits the maximum duration or the idle timeout.

**On every cut, the gateway does three things:**

1. **Ends the client stream at once.** For a revocation, this is what the
   200 promises.
2. **Keeps reading the vendor's stream to its end**, in the background,
   and settles on the vendor's usage object. The client gets nothing more.
   If the stream ends without a usage object, it settles at the hold.
3. **Frees the grant's in-flight slot at once.** The account slot and the
   money stay held until the settlement commits, and the hold's remainder
   returns to `available` at that moment.

**Why read to the end (astra R1-6).** Revision 7 cancelled the vendor
request and charged an estimate from the bytes it had relayed. A client
could then disconnect just before the usage chunk on every request,
paying bytes/4 and skipping all unstreamed reasoning. That is a repeatable
discount, and the in-flight cap does not bound it, because requests can
be sequential. Reading to the end makes the charge independent of the
client's connection: the client cannot change what it pays by leaving.

**What it costs.** A cut request completes at the vendor and is paid for,
including the part nobody read. The hold already bounds that amount, and
it is the honest price of a request the vendor accepted. §16, question 4.

**Before the first vendor byte:**

- A vendor refusal (a 429, a 5xx, or a dial failure with nothing written)
  releases the hold in full and returns 503 with `Retry-After`
  (fable R3-5). SDKs retry by default, so charging here would drain every
  tenant during a vendor brownout.
- A client cut while the vendor is still preparing is treated like any
  other cut: the gateway waits for the response, reads it to the end and
  charges actual. A client cannot cancel its way out of a prefill the
  vendor has started.

**When the gateway itself must stop reading,** it cancels upstream:

- At the maximum duration, it charges at the hold.
- On exit (the SIGTERM drain of §5.4), past the first byte it charges at
  the hold. Before the first byte it releases the hold in full: the
  operator absorbs the vendor's prefill, because a client cannot trigger
  a drain. (Revision 8.4, 2026-12-08: this replaces "on exit, it cancels
  upstream and charges at the hold", which charged before the first byte
  too; plan 1 F25, ruled by Paul.)

**Settlement that fails to commit (astra R1-5).**

- The usage figures are kept in an in-memory queue and retried until the
  commit succeeds.
- The hold stays counted in `available` until then. The spec does not
  report money as released before it has been.
- The sweeper skips a hold whose settlement is queued in this process,
  just as it skips a live handler.
- If the process dies with work queued, the hold takes the startup rule
  below.

**A crash or SIGKILL is not a cut.** No handler survives to read anything.
On startup, the gateway charges every unsettled hold that reached its
first byte at the hold, with reason `restart`, and releases every one
that did not (fable R6-3). That over-charges the streams that were live.
Over-charging is visible and refundable by an operator credit; a leak is
neither. SIGTERM takes the drain of §5.4 first.

### 8.6 Timeouts, the sweeper and retries

The gateway owns its timeouts, because the edge's proxies set no
`ResponseHeaderTimeout` (`edge.go:3946-4010`). Starting values, which an
implementer may move with a reason:

| Limit | Value |
|---|---|
| Time to first byte | 60 s |
| Idle gap between bytes | 120 s |
| Maximum stream duration | 20 min. Cut, then cancel upstream and settle at the hold |
| Hold TTL | 30 min |
| Request body | 4 MiB, which also bounds the prompt estimate |

**One settlement path** (fable R3-7). The startup pass and the TTL sweeper
call one `settle(request_id, ..., reason)`.

- Past the first byte, the sweeper charges at the hold. Before it, the
  sweeper releases.
- It never drops a row silently.
- It skips live handlers, draining reads and queued settlements
  (fable R7-C).
- The same sweeper closes grants past their deadline and deletes expired
  token rows.

**Retries.** Every SDK retry is a new hold and a new charge. Idempotency
keys are not part of the OpenAI subset, so the spec documents this rather
than solving it.

### 8.7 Ops accounts and plan caps

Inference is not a plan limit in v1, and ops accounts get no exemption
from it. Ops exemption (`internal/console/planexempt.go`) lifts the
operator's own accounts above plan caps. An ops account's inference spends
real vendor money, so it needs a balance credited by the operator like any
other. A plan allowance or a pack is listed in §13.

### 8.8 Operator credits

**The door.** Credits are rows in `inference_credits` (§6.1), written by
an operator-only door in the style of `apiSystemOperator`
(`internal/console/apisystem.go`):

- it has no `{account}` segment;
- it is registered with an empty role set, so no service credential
  reaches it, and that is pinned by `closedDoors`;
- authority is an operator address, not an account role.

**Each entry has an id.** Every credit is one entry with a 128-bit random
id. A correction or a refund is a negative entry. The signed object
carries every entry from the last 90 days. The console's tables keep all
of them.

**The gateway applies each entry exactly once, by id (astra R1-9,
R2-4).** This is one invariant, enforced in one place. `inference.db`
keeps a `credits_applied` table of ids. Folding an entry is one
transaction: insert its id, then add its amount to the balance. An entry
whose id is already present is skipped. Nothing is ever computed from
totals.

- **A console restore** can only lose entries from the object, never
  change one, so the gateway never un-applies anything. A restored console
  stops publishing until an operator runs `recover` (§6.3), which imports
  the entries in the newest verified object. They are authentic because
  only this console's key signs them. That recovers the last 90 days of
  history, not all of it (astra R3-5).
- **New credits after a restore** get fresh random ids. They cannot
  collide with lost ones, and cannot be swallowed by a total.
- **A gateway restore** rolls back the balance and `credits_applied`
  together. Entries still in the object are re-applied, which is correct,
  because the restored balance lacks them too. The 90-day window is far
  longer than the restore window of §8.9, which is seconds.
- **An entry whose currency differs** from the account's is refused and
  recorded as refused, so it is never retried. The heartbeat says so.
- **An entry older than 90 days that was never applied** can only happen
  if the gateway was down for 90 days. It is lost from the object.
  - The heartbeat reports only 90 days of applied ids, so outside that
    window "unapplied" and "unknown" look the same (astra R3-5).
  - `status` lists the console's entries that the gateway has not applied
    within the window. Older entries are shown as unknown.
  - An operator re-enters a credit only after checking the gateway's own
    `credits_applied` table with `restore confirm`, never from the
    heartbeat alone.

**Why this replaces revision 6's credit chain.** Revision 6 needed an
`internal/ledger` prefix parameter, a per-account cursor (fable R4-S5) and
an `Entry.Writer` check (fable R4-S12). Entries applied once by id need
none of them.

A member still cannot credit, for a structural reason. A credit exists
only inside an object signed by the console's release key. A member's
ledger door (`routedecls.go:658`, still `svcrole.Allow(svcrole.Admin)`)
writes under `ledgers/` and never reaches `control/`. §17's test is
strengthened to match: nothing written by anything other than the
console is ever folded.

**Waiting for the fold.** `carlos inference credit` waits for the
heartbeat to echo the new revision and prints the balance, or prints
`pending` and says so (fable R3-P7).

### 8.9 Restore

`inference.db` is replicated continuously, so the under-charge window on
restore is the WAL sync interval, which is seconds (fable R3-19). The
restore bound:

- Grants restore with the database.
- A grant revoked inside the lost window comes back open. Its tokens
  expire within 15 minutes.
- Settlements inside the window are lost, so that spend is never charged.

The spec states this bound and claims no exactness across a restore.

## 9. Meters and the economics fold

**Meters.** These are frozen on merge, `float64` and unit-suffixed:

- `inference_input_tokens_1k`;
- `inference_cached_input_tokens_1k`;
- `inference_output_tokens_1k`, documented as **including** reasoning
  tokens;
- `inference_requests_1k`;
- `inference_charge_usd`, `inference_charge_eur` and
  `inference_charge_gbp`, of which an account populates only its own
  currency's;
- `inference_vendor_usd`.

**No charge meter is ever billed by the statement path.** Inference is
prepaid: the balance is debited at settle. Plans are flat subscriptions,
and nothing on main prices meters into an invoice. The charge meters still
join the backhaul meters in the "carried, not priced" lists
(`internal/usage/usage.go:26-38`, `internal/economics/compute.go:147-153`)
(fable R2-6), so a later invoice engine could only bill them twice by
deleting a line someone wrote on purpose.

**Day objects are projections.** `usage/inference/<date>.json` is rewritten
in full from settled rows, per (account, app) and without labels. That
makes it idempotent and restore-safe (fable R2-7). It is written on
change, at most every five minutes, and once at the close of the day.

It carries its own completeness field, which measures liveness rather than
traffic (fable R6-5, R7-B):

    "coverage": {"hours_present": N, "gateway_restarts": N}

- `hours_present` counts the UTC hours in which the gateway held a live
  lease at least once.
- A day with fewer than 24 is reduced coverage, never zero usage.
- No per-source witness exists on main
  (`internal/usage/statement.go:17-25`), so revision 6's hedge "if the
  Carloku branch lands first" is dropped.

**The fold** has four parts:

- the meter constants;
- a `usage/inference/` family in `sweepUsage`, mirroring the edge branch
  (`internal/console/economicspass.go:513-550`);
- `PriceAccount` (`internal/economics/compute.go:98`), gaining inference
  revenue as already collected and cost from `inference_vendor_usd`;
- the dashboard's inline JS twin, changed in the same plan.

**What the economics page shows.** `economics.RateCard` stays in USD. The
page shows inference revenue in each currency next to vendor cost in USD,
and does not add them together. The vendor's own bill has no home in
`economics.Bill`, which lists AWS by service, so the page shows vendor
cost from the meter and does not present it as a reconciled bill.

**Top-ups.** In v1 these are operator credits, not Stripe payments, so
they do not appear in the billing dashboard's money movements. Self-serve
top-up through a once-off Checkout would (§13).

## 10. Request budget

Paul's rule of 2026-10-25 is that a new feature adds no per-box polling,
and that every spec states its request budget.

**This feature polls exactly one object**, from one unit on one box per
deployment: the signed authority object, by conditional GET once a
minute. The number is constant in apps, accounts and boxes.

**Why not the change index.** The rule's usual answer is to follow the
change index (`internal/release/changeindex.go:24`), but the index is
unsigned and cannot carry a revocation bound (§5.3, astra R1-2). It would
also cost the same: polling the index is itself one conditional GET a
minute. So the gateway reads its signed object directly, and adds no
change-index scope.

**Steady state with nothing changing, per deployment:**

| Request | Per day |
|---|---|
| Gateway: authority conditional GET (a 304, or a 200 with the body after a change; one request either way) | 1,440 |
| Console: re-sign, each a GET of the current object plus a conditional PUT (§6.3) | 96 x 2 = 192 |
| Console: policy writer lease renewals | 288 while held. Shared with policy signing when that already holds the lease; otherwise new with inference (`policylease.go:15`) (astra R3-7) |
| Console: bundle digest comparisons | 0; on scope change and on demand only (§6) |
| Gateway: heartbeat PUTs, on change at most once a minute, at least every 10 minutes | 144 to 1,440 |
| Gateway: day-object PUTs, on change at most every 5 minutes | 0 to 288 |
| **Total, excluding replication** | **about 1,780 to 3,650** |

This is constant in apps, accounts and boxes. There is no LIST anywhere
in steady state.

**Replication is budgeted separately (astra R3-7).** The gateway's own
replicator follows the box-wide litestream settings.

- On a quiet day it writes the daily snapshot and the retention clean-up.
- Under traffic, it writes one WAL segment per sync interval that saw a
  write.
- Its cost scales with settlement activity, not with apps or boxes.
- The request-count test covers `release.Store` calls. Replication is
  measured separately, over a quiet day and over a day at a stated
  request rate.

Each credit, enable or alias change adds one GET and one PUT at the
console. The gateway pays nothing extra, because its next conditional GET
returns the body. Each bundle write to an enabled app adds one bundle GET
at the console. That is roughly a cent a day at S3 request prices
(astra R2-8).

A test simulates a quiet day with several enabled apps and the console's
passes running, then a credit and an enable. It counts the gateway's and
the console's store calls against this table.

## 11. Provider boundary

Core packages never import a cloud SDK, and AWS features are adapters
(`internal/registrar/boundary_test.go`, `internal/rootaws/guard_test.go`).

- **`internal/inference` is core.** It holds the vendor interface, the
  parser, the store, the grants and the proxy.
- **The first vendor adapter is plain HTTP** to an OpenAI-compatible
  endpoint. It carries no SDK, so it lives in core.
- **A Bedrock adapter would be an AWS adapter**, loaded only by `rootaws`.
  It is not built.
- **Core needs a stable public address and an A record.** An EIP or an
  `inference-host` module is AWS infrastructure for the flagship. A
  self-hoster stages the key file on any box with a public address.
  Bucket access comes from the store's ordinary credential chain (§5.1).
- **A boundary test** asserts that `internal/inference` imports no cloud
  SDK. The §17 end-to-end test runs with no AWS in reach.

## 12. The CLI

Per AGENTS.md, every verb completes its job with no box command, no SSM
session and no AWS console:

    carlos inference enable  -app <a>
    carlos inference disable -app <a>
    carlos inference status  [-app <a>]
    carlos inference usage   [-account <x>] [-app <a>] [-month <m>]
    carlos inference models
    carlos inference credit  -account <x> -amount <n> [-currency <c>] [-note <t>]   # operator
    carlos inference authority recover [-confirm]                                   # operator
    carlos inference restore confirm                                                # operator, box-local
    carlos inference alias   set <name> -vendor <v> -model <m> -input-cap <n> \
                             -max-tokens <n> -max-tokens-cap <n> \
                             [-reasoning -efforts low,medium,high -reasoning-in-cap]  # operator
    carlos inference price   set -alias <a> -currency <c> -input <per 1M> \
                             -output <per 1M> [-cached-input <per 1M>]               # operator
    carlos inference price   set -alias <a> -vendor -input <usd per 1M> \
                             -output <usd per 1M> [-cached-input <usd per 1M>]       # operator

**What `status` prints:**

- enabled, adopted, incarnation and generation, from the console tables;
- the box label it sees against the one `gateway_box` expects;
- the three disable cut-off numbers (§5.3);
- `bundle drifted: run disable then enable` when the digest no longer
  matches (§6.2);
- from the heartbeat, for the caller's own account only: balance,
  currency, open grants, at-hold settlements, credit entries not yet
  applied, and lease freshness (revision 8.3, 2026-12-01: the built
  heartbeat's `at_hold_settlements_24h` is deployment-wide, so account
  status does not show it; plan 4 preflight F31);
- `console behind the bucket: run carlos inference authority recover`
  when publishing has stopped (§6.3), and the time of the last `recover`.

**`usage`** prints account and app totals from the day objects. Usage by
person and by task belongs to the app, through `GET /carlos/v1/usage`
(§4.2). The console holds no labels and cannot query the gateway's
database.

**Not in increment 1:** `rotate` (§6) and `enable -account` sugar
(fable R3-P6).

**Doors.** Each verb has its own console door. Customer verbs follow the
relay's five (`routedecls.go:1220-1229`). Operator verbs follow
`apiSystemOperator`.

**The docs gate is the command registry.** Each verb is a clireg node with
an audience:

| Audience | Verbs |
|---|---|
| customer | `enable`, `disable`, `status`, `usage`, `models` |
| operator | `credit`, `alias`, `price`, `authority` |
| box-local | `serve`, `restore` |

Each console route and verb gets a `parity/cli.tsv` row
(`parity/README.md`). `internal/docsite/clinames.go:20-60` checks top-level
verbs, so `docs/site/cli.md` gains `### carlos inference` in the same plan
as the node (fable R4-N5). The page also documents the management plane
and §2.2's Pi configuration.

## 13. Not built, and why

- **Internet-facing customer access.** This is a different product. It
  needs self-serve keys, abuse handling, latency SLOs and a retention
  claim that survives audit. Ruling 1.
- **Self-serve top-up.** It is no longer blocked on payment plumbing.
  Domain purchases already price per currency and use a once-off Checkout
  (`internal/billingstripe/payment.go:13-40`). It is plan 6, after
  increment 1. §16, question 5.
- **A plan allowance or pack.** The plans catalog could carry an inference
  allowance (`internal/plans/catalog.go:32-68`) consumed before the
  balance. Ruling 4 does not need one, and it would add a second money
  source to every hold. §16, question 5.
- **Per-region gateways.** The DNS name makes this additive, and the
  signed object carries `regions` from day one. Task-token revocation
  would then need propagation (§4.2). v1 accepts a cross-region hop and a
  single point of failure. Nearest-region placement is now on for dev and
  the flagship, so more apps sit away from the gateway (§16, question 6).
- **A stateless or replicated gateway.** Stateless replicas need a release
  with no local database, and the single-writer store is the point.
- **A platform-run app instead of a unit.** Instances cannot read
  `control/`. They would hit the edge's per-IP limiter. They run inside
  tenant sandboxing, and they would need the vendor key in an app bundle.
- **Bedrock and local models.** The vendor interface takes a second
  adapter (§11).
- **Raw vendor passthrough.** Ruling 5.
- **Per-instance key delivery.** The per-instance config layer exists
  (`internal/appconfig/instances.go:1-15`). Delivering a credential
  through it is #155's unbuilt second half. Until then, task tokens are
  how an app narrows what one instance's code can spend.
- **Inference for owned environments.** See §6.
- **Multimodal input.** It is priced on axes the price table does not
  carry.
- **`rotate` and `enable -account` sugar.** See §6 and §12.
- **A vendor-key rotation verb and a gateway-move verb.** Both are hand
  operations on a box today, a product gap by AGENTS.md (fable R4-S14).
  The first should take the shape of the relay's `carlos relay rotate`
  with console-held masters.
- **Self-healing bundle drift.** See §6.2.
- **Vendor usage reconciliation.** This would turn `no_usage` and
  `restart` settlements into actuals. The vendor request id is stored
  for it.
- **A network boundary for sandboxes.** See §3. A task token confines
  spend, not reach.
- **Replica integrity against platform-box roles.** Litestream replicas,
  `console.db`'s included, sit in a bucket that every platform box can
  write. Inference gates its own restore behind an operator confirmation
  (§5.1). A fix that covers every replica, by dedicated credentials or
  authenticated replicas, is platform work for its own spec.

## 14. What the first consumer needs, mapped

The first consumer is the hosted-runner design for agent tasks in
per-task microVMs (oficina/equipo
`docs/superpowers/specs/2026-11-18-hosted-runners-microvms.md`, §5, §6 and
§12). Nothing here is specific to it.

| Need | Where | How |
|---|---|---|
| G1: per-task tokens, at most 15 min, renewable, revoked within 60 s with an acknowledgement | §4.2 | Grants and task tokens at the gateway. Renewal by the app key mints a new secret. `DELETE` closes the grant's gate, commits, and cuts every stream before it answers; its 200 is the acknowledgement. A stream ends when the token that admitted it ends. |
| G2: a spend cap per token, usage by person and task | §4.2, §8.3 | `cap` per grant, enforced in the hold transaction. Opaque `person` and `task` labels, reported by `GET /carlos/v1/usage`. |
| G3: an exact, stable hostname and protocol | §3 | One fixed name on port 443, HTTP/1.1 and SSE, no redirects, fixed path classes, no per-IP edge limit. |
| G4: fields covering an OpenAI-compatible agent harness | §2.2, §17 | A field list checked against Pi's provider, including null assistant content. A published Pi configuration. A recorded-fixture test. |
| G5: a cut stream releases its hold correctly | §8.5 | Before the first byte, a vendor refusal releases in full. After a cut, the gateway reads upstream to the end and charges the vendor's figures, so the remainder returns when the settlement commits. The grant's slot frees at once. |

The consumer's runner holds task tokens outside the sandbox and renews
them through the consumer's own app, which holds the app key. That is the
intended shape for any app.

## 15. Decisions taken

1. **(ruling)** The first caller is apps deployed on CARLOS, not external
   customers.
2. **(ruling)** The deployment operator's own vendor account, resold to
   tenant accounts. Not bring-your-own-key.
3. **(ruling)** One deployment-scoped gateway holds the vendor credential
   and is the sole counter of tokens. Self-hosters run their own.
4. **(ruling)** Per-account balance, synchronous pre-check, hard stop at
   zero.
5. **(ruling)** An OpenAI-compatible subset with a deployment-level alias
   map, so the operator can re-point models without app redeploys.

Revision 7 keeps all five. A grant's cap is a second ceiling under the
account balance, never a separate source of money (ruling 4). The single
gateway is what makes revocation synchronous (ruling 3).

## 16. Decisions taken on 2026-11-30

Paul ruled on every open question on 2026-11-30, taking each
recommendation. Numbering follows the report he ruled on.

1. **Task tokens are outside "a credential never mints a credential"
   (§4.3).** They are gateway-local attenuations that reach no console
   door. AGENTS.md gains a second exception paragraph, listing their
   limits, in the plan that builds them (plan 1).
2. **Balances are held in an inference currency (§8.1).** It is fixed by
   the first credit, defaults to the billing currency, and is kept
   separate from it. Prices are set per currency, and nothing is
   converted.
3. **Owned environments get no inference identity in v1 (§6).** They use
   task tokens minted by code holding the app key.
4. **A cut request is read to the end and charged in full (§8.5)**, up to
   its hold.
5. **Increment 1 offers operator credit only (§13).** Self-serve top-up is
   plan 6. There is no plan allowance.
6. **One gateway, residency accepted for v1.** Cross-region prompts are
   stated on the docs page.
7. **The box is the flagship's home-region platform box**, not one its
   region's group launched (§7). Its label and the production change are
   approved under §18.1 when the time comes.
8. **The retention claim is exactly "the CARLOS gateway retains no prompt
   or completion".**
9. **The signed object lives one hour (§5.3, §6.3).**
10. **Replica trust (§5.1, §13).** Inference ships with the
    operator-confirmed restore gate. Replica integrity is left to a
    platform-wide spec.
11. **Console recovery is option (a), refusing up front (§6.3).**
    `carlos inference authority recover` is mandatory after any
    `console.db` restore or console move. It retires every app credential,
    takes account currencies from the signed object (which carries them
    as durable state), imports credit entries by id, and freezes new
    credits until it has run. `adopt` is cut. Option (b), an independent
    freshness anchor, belongs to the platform replica-integrity spec.
    Round 3's P1s R3-1, R3-2 and R3-3 are closed by this ruling.
12. **Account reaping takes Astra's mechanical fix (§6).** Identities are
    keyed by the app lifetime, the projection signs only live identities,
    and `ReapAccount` deletes in its own transaction. This closes R3-4.
13. **Streams are bounded by their token (§4.2).** A runner renewing at
    half life gets at least 7.5 minutes per request. This is accepted, to
    be revisited if real completions run longer.

## 17. Testing

**The vendor fake.** The vendor is an interface with an `httptest` fake in
CI, and no test calls a real vendor. The fake covers:

- usage objects present and absent;
- streaming with and without a usage chunk;
- a client disconnect mid-stream, which must still read upstream to the
  end and charge actual;
- a client disconnect before the first byte, which must charge actual
  once the vendor answers;
- a vendor 5xx after partial output;
- a vendor 429 before the first byte: hold released, 503 out;
- a drain before the first byte: hold released; past it: at the hold;
- cached-token and reasoning-token accounting.

**Harness conformance (G4).** `testdata/` holds request bodies recorded
from a pinned Pi version, configured as §2.2 publishes:

- a plain turn;
- a streamed tool call and its tool result, including the assistant turn
  with `content: null`;
- a reasoning alias with `reasoning_effort` and an echoed
  `reasoning_content`;
- `store: false` and `stream_options`.

Every body must parse and round-trip through the fake. A body with each
refused field must 400 with that field in `param`. A Pi version bump
re-records the fixtures.

**Task tokens (G1, G2).**

- A token past expiry gets 401 `token_expired`.
- A third mint retires the oldest token and cuts that token's streams,
  while the grant's other tokens keep working (astra R3-6).
- **A stream ends when the token that admitted it ends.** Neither
  expiry nor retirement is extended by another token on the same grant
  staying live.
- A task token on any `/carlos/v1/` path gets a 403.
- **Revocation races.** A request held between authentication and the
  hold, and a renewal racing a `DELETE`, are each driven through every
  interleaving by a test hook. After the 200, no byte reaches any client
  and nothing is admitted.
- A revocation whose commit fails answers 503, still refuses in memory,
  and refuses renewal.
- Disabling the parent ends its grants within the lease bound.
- Concurrent requests on one grant never spend more than its cap plus the
  stated bound.
- `GET /carlos/v1/usage` returns only the calling app's rows.

**Cut streams (G5).**

- A cut frees the grant's slot at once.
- Its money is released only when the settlement commits.
- A failed settlement commit is retried, the sweeper skips it, and it
  charges the vendor's figures rather than the hold.

**Signed object.**

- An object not signed by the console's release key, or signed under
  another domain line or a scoped key, is ignored and heartbeats an
  error.
- A lower revision is refused across a restart.
- An expired object stops service.
- **Nothing is folded that the console did not sign.** This strengthens
  revision 6's member-cannot-credit test, and it is not optional.
- **Nothing the console signs is read from the bucket first**: the
  projection's inputs are console tables only. This is the test for
  astra R1-1.
- **Credits.**
  - Each entry is applied once by id, across replays, restarts and an
    `inference.db` restore.
  - Restore the console, add a credit, and the gateway applies exactly
    the new entry, both before and after its next read.
  - A wrong-currency entry is refused once and never retried.
- **Publishing.**
  - A console whose database is behind the bucket publishes and re-signs
    nothing.
  - `recover` retires every credential that existed before it ran. No
    pre-restore key works afterwards, even with an older object replayed
    into the bucket.
  - New credits are refused while the console is behind or has not
    recovered.
  - `recover` refuses an account whose currency differs between the
    tables and the object.
  - Two consoles racing a disable against a re-sign converge to the
    disable.
- **App purge.** Purging an enabled app removes its identity in the same
  transaction. A same-name app recreated later has none.

**Gateway box and lease.**

- A box that is not `gateway_box` serves nothing, folds nothing and
  writes no day object (fable R6-12).
- An unchanged object, re-signed on schedule, keeps the lease live past
  sixteen minutes.
- A failed read keeps the previous map.

**Request budget.** A simulated day counts store calls against §10's
table.

**Unit, isolation and storage.**

- `carlos-inference.service` carries its `ConditionPathExists`, its user
  and its `UnsetEnvironment`, and appears in `enabledUnits`
  (`internal/host/bootstrap.go:196`).
- The credential-inputs table gains the key file, and the instance unit's
  `InaccessiblePaths` gains both directories.
- An integration check runs the unit and its replicator under their real
  users and environment, both on EC2 with IMDS and off-cloud with
  `/etc/carlos/credentials` and IMDS unreachable. It creates the database, replicates it, restores
  it onto a fresh directory, and reads and writes the bucket.

**Boundary and cross-compile.** There is no cloud SDK import in
`internal/inference`. `modernc.org/sqlite` is pure Go. Any owner or mode
check goes through `fileOwner`, never `syscall.Stat_t`.

**Properties.**

- Concurrent holds never spend more than the balance plus the bounded
  error.
- A kill between hold and settle charges the hold at restart once the
  first byte had arrived, and never leaks.
- A day object rewritten twice from the same rows is byte-identical.
- No log line contains a body byte or a label.

**End to end**, driving the real loop as `internal/edge/tunnel_e2e_test.go`
does:

1. Enable an app and read the key from its rendered config.
2. Mint a grant, call through a task token, and assert the charge.
3. Revoke, and assert the 401.
4. Disable, and assert the app key's 401 within the lease bound.

## 18. Production approval and plan boundaries

### 18.1 Production approval

A real vendor contract, a real key on the flagship box and real spend are
production changes under AGENTS.md's 2026-09-15 rule. Before any live
call, the approval names:

- the vendor account and region;
- the key's own spend cap and expiry, if the vendor offers them;
- the expected cost and duration of the first test;
- the cleanup.

It also covers the A record, the registry route row and the choice of
box. Nothing in this spec authorises any of it. CI uses the fake.

**Review tiers.** Under the delegation policy, the console doors and the
CLI are reviewed by Opus. The gateway's store, grants and authority
reader are **Fable-tier**: hold, settle, cut and drain, sweep, restart
recovery, revocation, the lease and the fold all rest on several
interacting invariants at once (fable R3-P5).

### 18.2 Plan boundaries

Increment 1 is five plans, each independently testable.

1. **Gateway core, without the platform.** In `internal/inference`:
   - the vendor interface, the HTTP adapter and the fake;
   - the parser, with §2's groups and the Pi fixtures;
   - the store: hold, settle, cut and drain, the settlement queue, sweep,
     restart recovery, and currencies;
   - grants, task tokens and the per-grant gate, with the management plane
     working against an injected parent map;
   - the in-flight counters;
   - the SSE proxy: usage forcing and stripping, the in-stream error, and
     `model` rewriting.

   It ends when §17's fake matrix, conformance, task-token, race, cut and
   property tests pass. **Fable-tier.**
2. **The authority reader.**
   - Verifying the signed object, with rollback refusal and expiry.
   - The conditional-GET loop and the lease.
   - The in-memory key map, kept as before when a read fails.
   - Credits applied once by id.
   - The `restore confirm` gate.
   - The heartbeat and the `gateway_box` refusal across serving, folding
     and day objects.
   - The key-file watch, and cutting on revocation or lapse.

   This runs against a fake store. It ends when a key removed from a
   signed object stops working within the lease bound, and the
   request-budget test passes.
3. **The unit and box plumbing.**
   - The `carlos inference serve` clireg node, its parity rows and the
     `docs/site/cli.md` heading, all in this plan.
   - The unit and its user, and the replicator unit.
   - `enabledUnits` and the start set, and a `restartInference` beside
     `restartRelay`.
   - Both directories, in bootstrap, tmpfiles and `ReadWritePaths`.
   - The isolation tables and the instance unit's `InaccessiblePaths`.
   - The storage integration check.

   It ends green on the cross-compile shards.
4. **Console tables, signing, doors and the CLI.**
   - The tables of §6.1 and the three-phase lifecycle.
   - Identity removal in `forgetAppTx`, and the identity-changing
     operations refused while inference is enabled.
   - The fenced publication of §6.3, its 15-minute re-sign, the behind
     gate and `authority recover`.
   - `appconfig.Apply` of `CARLOS_INFERENCE`, and `InferenceIdentity` in
     the acknowledgement.
   - The alias, price and credit verbs, and the inference currency.
   - Drift detection, `status` and `models`.

   It ends when the two signing tests and §17's end-to-end test pass.
   Reviewed by Opus.
5. **Meters and the fold.**
   - Day objects; the writer is in plan 1's package.
   - The meter constants and their skip-list entries.
   - The `sweepUsage` family.
   - `PriceAccount` and its JS twin.
   - The `usage` verb.

**After increment 1:**

6. Self-serve top-up through a once-off Checkout, if §16 question 5 says
   so.

**Order and switch-on.** The plans run 1, 2, 3, then 4, with 5 alongside
4. Under the stopping rules, a plan's first merge should be something
Paul can see (rule 6), and nothing should sit dormant without a switch-on
date (rule 5). Plans 1 to 3 are invisible on their own, so they should
land on one branch and merge with plan 4, once the end-to-end test passes
on dev against the fake vendor.

Switch-on is on dev first: `CONSOLE_INFERENCE_URL` set, the key staged
under §18.1, and one app enabled. The flagship follows once §18.1's
approval names the vendor contract. The first consumer is the
hosted-runner design's slice 4, which waits on G1 to G5.

## 19. Review history

**Revision 6 had seven Fable rounds** against September main:

| Round | What it did |
|---|---|
| R1 | Demolished three cited precedents. |
| R2 | Demolished three parts of the repair. |
| R3 | Returned 20 findings, including a credit path a tenant could write. |
| R4 | Found four defects that revision 2 had introduced. |
| R5 | Found ten more of the same kind. |
| R6 | Found that the gateway-move procedure written for R5 would have forgiven every tenant's spend. |
| R7 | Judged the chain converging. |

Findings marked **(fable RN-N)** are kept where they still explain a rule.
The lesson carries forward: prose written to close a finding is itself
unreviewed.

**Revision 7 is reviewed by Astra, three rounds at most.** Each round's
brief and findings sit beside this spec as
`CODEX-REVIEW-BRIEF-INFERENCE-R7-<n>.md` and
`CODEX-FINDINGS-INFERENCE-R7-<n>.md`.

**Round 1 returned ten P1s and two P2s, and revision 7.1 takes them all.**
They group into four fault families:

1. **Untrusted bucket data becoming authority** (R1-1, R1-2, R1-9).
   - The authority now comes from console tables only.
   - Freshness comes from a signed expiry, not the unsigned index.
   - Credits are forward-only totals (replaced in 7.2 by ids applied once).
2. **Truthful revocation and credential lifetime** (R1-3, R1-4).
   - A per-grant gate.
   - Streams bounded by the grant's live tokens.
3. **Settlement integrity** (R1-5, R1-6).
   - Upstream is read to the end after a cut.
   - Settlements are queued until they commit.
4. **Unit storage and credentials** (R1-7, R1-8).
   - The unit has its own directory and replicator.
   - It keeps the store credential chain.

R1-10, R1-11 and R1-12 are a field rule, a store operation and a budget
row.

**Round 2 found R1-4, R1-5, R1-6, R1-8 and R1-10 resolved, and returned
seven P1s and one P2.** Three of the P1s repeated a round-1 fault family,
which triggers stopping rule 2. Revision 7.2 therefore stops patching those
families. For each one it either states one invariant, enforces it in one
place and pins it with a guard test, or refuses the case up front:

- **Credential lifetime** (R2-3). A stream ends when the token that
  admitted it ends, checked by the downstream writer.
- **Financial history across restore** (R2-4). Credits are applied once
  by id, never computed from totals.
- **Unit credentials** (R2-6). The units join the `carlos` group, so they
  can read the off-cloud credential file.

The other four new findings:

- **R2-1.** A fenced publisher under the policy writer lease. A console
  that is behind the bucket stops and waits for an operator to adopt.
- **R2-2.** An operator-confirmed restore gate, with the platform-wide
  replica gap filed for Paul (§16, question 10).
- **R2-5.** The inference currency is decoupled from the billing currency.
- **R2-7.** Identity removal in `forgetAppTx`.

R2-8 is a budget fix. Round 3 is the last. A P1 there goes to Paul with
options, not into another revision.

**Round 3 returned four P1s and three P2s. It is the last round.** It
marked the following resolved:

- R1-3, R1-7 and R1-11;
- R2-3, R2-5 and R2-6;
- R2-2, resolved by refusing the case up front.

Its P1s, which go to Paul:

- **R3-1 to R3-3**, one cause: console recovery without state a box
  cannot fake. Ruled by §16 decision 11.
- **R3-4**, a deletion path that skips cleanup. Ruled by §16 decision 12.

Its P2s were applied without reopening the review, as rule 1 allows:

- **R3-5.** The claims about credit history are narrowed.
- **R3-6.** The cut list and the retirement test now agree with §4.2.
- **R3-7.** The budget now includes the lease and budgets replication
  separately.

**Paul ruled on every §16 question on 2026-11-30, as recommended.**
Revision 8 records those rulings. Decision 11 replaces `adopt` with
`authority recover`, and decision 12 keys identities by the app's
lifetime. Those edits were not reviewed separately. The plan reviews
check them against the code, because each plan's Astra brief names §6
and §6.3 as revision-8 text.
