# Request references: one ID a customer can read out, and we can find

**Date:** 2026-09-24
**Status:** draft for review (Bill). Nothing here is built. Every choice is
marked **(decision)** and can be overturned cheaply; §8 lists the questions
that want a ruling before a plan is written. Builds on
`2026-09-07-errors-and-analytics-design.md` (§3.2 and §11, Availability).
Line numbers cite `main` at `38639c1e`.

## 1. The idea

When something goes wrong for a customer, the support call today starts
with "what time was it, roughly, and what were you doing?" The Errors and
Availability tabs group failures well, but nothing links one customer's
failed request to one row.

The fix most services converge on is a request reference: a short ID
minted where the request enters, handed to the app, shown on every error
page, and stored with the error. The customer reads it out, support types
`carlos errors --app titogo --ref R-0K7M-3QXA-9F2C`, and the answer is the
group, the occurrence, and the log lines around it.

CARLOS is well placed to do this, because the edge is where every request
enters. The app does not need to mint anything. It only reads a header and
prints it on its own error page.

## 2. What is already right, and must stay right

- **The edge's wrapper order is load-bearing** (AGENTS.md). Minting a
  reference is a header write near the top of `ServeHTTP`. It moves no
  wrapper.
- **Nothing the platform does for itself may keep an instance awake.**
  Minting is CPU only, on a path every request already takes.
- **Hop trust is proven, never assumed.** `acceptHop`
  (`internal/edge/homemap.go:767`) verifies a backhaul hop before the
  receiving edge believes anything it carries, and `stripForwardedHeaders`
  discards the claims of an unproven one. A reference arriving from outside
  is a claim like any other.
- **Coalescing keeps one sample per group.** The errors sink folds every
  occurrence of `(fp, host, release)` in a five-minute flush into one
  record carrying the *first* occurrence's details (§3.2 of the errors
  spec). That is what keeps an error storm cheap. It also means a
  reference cannot simply be "the occurrence's": most occurrences have no
  record of their own. §3.4 is the answer.
- **Cached responses replay stored headers.** `writeCached`
  (`internal/edge/edge.go:1897`) copies the stored header map onto the
  response wholesale. A reference captured into the cache would be
  replayed to every later visitor, so the reference must never be stored
  there (§3.2).

## 3. The change

### 3.1 The reference

**Format (decision).** `R-` followed by twelve Crockford base32 characters,
shown in three groups of four: `R-0K7M-3QXA-9F2C`. The 60 bits are:

- 32 bits: seconds since 2026-01-01T00:00:00Z, which lasts until 2162;
- 28 bits: random.

Crockford base32 has no I, L, O or U, and decoding is case-insensitive
and maps those look-alikes to 1 and 0. That makes the reference safe to
read aloud, type from a screenshot, or copy with the wrong case.
Uniqueness only has to hold within one second: 2^28 is 268 million per
second, far beyond any app's request rate. The random half comes from
`math/rand/v2`. The reference is an identifier, not a secret, and nothing
authorises on it.

**Why the time is inside it (decision).** Lookup must not need an index.
The reference decodes to the second it was minted, so the console reads
one narrow window of chunks and never scans the day (§3.5). The reference
does not encode the box or the app. The window across every box of one
app is small, and a box label in a customer-facing string would be
infrastructure detail leaking into support conversations.

### 3.2 Where it is minted, and who may carry one in

**Minted once, at the first CARLOS edge the request reaches (decision).**
In `ServeHTTP`, immediately after `acceptHop` and before the route
lookup, so the backhaul and tunnel branches below carry it on:

- a request on a **verified hop** (`hopVerified`) keeps the reference the
  sending edge minted;
- a request that arrived **over this box's own tunnel client** keeps the
  front box's reference. Today nothing marks such a request: the tunnel
  client serves the edge as a plain handler
  (`internal/host/tunnel_client.go:53`). The tunnel client wraps its
  handler to set a context flag. The channel is one this box dialled and
  authenticated to the hub, so the hub is the only possible sender;
- **every other request gets a new reference**, and any `X-Request-Id` the
  client sent is deleted first. A client-supplied value would let anyone
  plant a reference that collides with a real one or points support at the
  wrong occurrence.

**Carried as `X-Request-Id` (decision).** The same header carries the
reference between edges and to the app. It is the name Rails'
`ActionDispatch::RequestId`, most Go middleware, and most log shippers
already read, so a Rails app gets it into its tagged logs and into
`request.request_id` with no change. `setForwarded` is where the outbound
header is set, beside the X-Forwarded chain it already manages.

**Returned on every response (decision; §8 asks).** The edge sets
`X-Request-Id` on the response too, so it shows in browser dev tools and
in any `curl -I`. The value is the edge's reference, replacing anything
the upstream set. An app echoing its own ID back does not get to change
the one support will search for.

**Never cached.** The recording writer drops `X-Request-Id` from the
stored header map. `writeCached` sets the current request's reference
after it copies the stored headers. A test pins that two requests served
from one cache entry carry different references.

### 3.3 Shown on every error page the edge writes

Every status the edge produces itself says the reference:

- the 502s written by the proxy error handlers;
- the activator's wake-path 503s;
- the fleet-dark and no-healthy-upstream 503s;
- the static-site 502;
- the pending-host retry page (`internal/edge/pending.go`).

The plain-text bodies gain one line, `Reference: R-0K7M-3QXA-9F2C`. The
HTML retry page shows it in small type under its message. The format is
fixed so a support person can recognise it on a screenshot.

The app's own error pages are the app's. The platform's part is the
header. The getting-started skill and `docs/site` get a paragraph on
showing `X-Request-Id` on a 500 page, with Rails and Go examples.

### 3.4 Stored with the error

**`refs` on the errors record (decision).** `apperr.Record` gains
`Refs []string` (`omitempty`, additive). The sink appends the reference of
each occurrence it folds into a record, up to `MaxRefs = 20` per record
per flush. `Refs` holds the first twenty, in order. `Count` already says
how many there were.

Twenty is enough for the support case, a person who hit an error and
called. It keeps the record's size bounded in an error storm: 20 × 16
bytes, against a stack that is already capped at 8 KB. A storm is not
the case where one reference matters: a thousand customers hit the same
thing, and the group itself is the answer.

**A reference past the cap is still findable, less precisely.** Lookup
(§3.5) falls back to what the reference's time says: the groups on that
app with an occurrence overlapping that second, labelled as such.

**Every source carries it.**

- `edge`: the observing defer already has the request, so it reads the
  reference from the request.
- `log`: an app that logs its `X-Request-Id` has the reference in the line
  itself. Lookup greps the window for it.
- `server` (rollout step 4 of the errors spec, not built): the verb gains a
  `ref` field; the app passes the header's value.
- `browser` (step 3, not built): out of scope here. A page cannot read its
  own response headers. The snippet would need the reference rendered
  into the page, which is the app's to do.

### 3.5 Looking one up

**`carlos errors --app <a> --ref <R-…>` (decision)**, and a Reference box
on both the Errors and Availability tabs, answered by one function
through the API as `?ref=` on both paths:

1. Decode the reference to its second `t`. A malformed reference is a 400
   naming the expected shape. A reference from the future, or from before
   the app existed, says so rather than searching nothing.
2. Read both families over `[t − 1 min, t + 6 min]`. The upper bound
   covers the five-minute flush plus slack.
3. **Exact:** records whose `Refs` contains the reference. The answer is
   the group, with that occurrence's host, release, path and status. It
   says which tab the group lives on.
4. **Near:** when nothing matched exactly, the groups with an occurrence
   overlapping `t` on that app, plainly labelled "this reference was not
   stored individually; these failed around the same second".
5. **Logs:** lines in `[t − 5 s, t + 60 s]` whose message or fields
   contain the reference. For an app that logs its `X-Request-Id`, this is
   the whole request.
6. **Nothing:** "no error or log line carries this reference". This is
   also the honest answer for a request that succeeded but that the
   customer thought was slow, and support should hear it plainly.

App-scoped in v1: support knows which app the customer was using. A
cross-app lookup needs an account-level door with its own gate (§6).

## 4. Nothing here wakes an instance

Minting and header writes happen on paths every request already takes.
Lookup is a console read over chunks the agent already ships. The tunnel
flag is one context value.

## 5. Wire shapes

- `X-Request-Id` on requests to apps is new traffic, not a changed shape.
  An app that already sets its own ID from a missing header keeps doing
  so; an app that trusted a client-supplied `X-Request-Id` now sees the
  edge's instead.
- `refs` on the errors record is `omitempty` and additive.
- A box on an older build mints nothing and stores no refs. Lookup falls
  back to "near" for its occurrences, and the answer says so.

## 6. What is not built

- **A cross-app lookup.** An account-level `carlos errors --ref` with no
  `--app` means reading every app's window, and needs its own gate.
- **Honouring a customer's own proxy's ID** (for example a CDN's ray ID).
  §8 asks.
- **An edge access log.** `applog.StreamEdge` is reserved and unbuilt. With
  it, every request, successful or not, would be findable by reference.
  That is the natural next step, and it is a different cost decision
  (storage per request, not per failure).

## 7. Rollout

1. **Mint and carry.** The edge mints, strips, carries across hops and the
   tunnel, sets the request and response headers, and keeps the reference
   out of the cache. Its own error pages show it. Useful on its own:
   support can already ask for the reference and grep logs for it.
2. **Store and look up.** `Refs` on the record, `?ref=` on both APIs,
   `--ref` on `carlos errors` and `carlos availability`, the Reference box
   on both tabs. Docs.
3. **Apps show it.** titogo prints `X-Request-Id` on its 500 page. That
   change is in titogo, not here; the docs paragraph in step 2 is the
   recipe.

Each step is its own branch. Step 1 touches the edge serving path and gets
the Opus-then-Fable review AGENTS.md asks for.

## 8. Questions for a ruling

1. **Return the reference on every response, or only on errors?** The
   recommendation is every response. It costs one header and it answers
   "which request was the slow one" from dev tools. Against it: one more
   header on every static asset.
2. **Ignore a client-supplied `X-Request-Id`, or keep it as a field?** The
   recommendation is to ignore it in v1. Keeping it as a `client_id` field
   on the record would let a customer behind their own CDN correlate the
   two IDs. It is an additive later step.
3. **`MaxRefs = 20`.** Enough for the support case. It could be larger for
   apps with low traffic and bursty failures, at a bounded cost per record.
4. **The `R-` prefix and grouping.** Chosen for readability on a phone
   call. Any fixed prefix works; it is what makes the reference
   recognisable in a screenshot.

## 9. Testing

- **Format:** round-trip encode and decode; case-insensitive decode;
  look-alike characters (I→1, L→1, O→0); rejection of wrong lengths and
  prefixes; the time half survives the round trip to the second.
- **Minting:** a client-supplied `X-Request-Id` never reaches the app; a
  verified hop's reference survives to the home box; an unverified hop's
  does not; a tunnel-arrived request keeps the front box's; every other
  request gets a fresh one.
- **Cache:** two hits on one entry carry different references, and the
  stored entry holds none.
- **Error pages:** every edge-written 502/503/504 body names the reference
  the response header carries.
- **Storage:** twenty-one occurrences in one flush store twenty refs and
  a count of twenty-one; the overflow row carries none.
- **Lookup:** exact, near, logs and nothing, each against seeded chunks;
  the malformed and future cases.
