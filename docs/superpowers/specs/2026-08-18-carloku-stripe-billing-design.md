# Carloku Stripe Billing — Design

**Date:** 2026-08-18 (brainstormed 2026-08-16/17)
**Status:** Approved design, awaiting implementation plan
**Related:** `2026-08-13-carloku-business-model-design.md` (the pricing
ladder this bills), `2026-08-11-unit-economics-design.md` (the statements
this reads).

## Goal

Take real money for the **Hosted** rung of the Carloku ladder through
Stripe, with the smallest surface that is honest about usage: Stripe
Checkout to subscribe, Stripe's hosted customer portal for everything
after, and the console's existing tier machinery converged from Stripe
subscription state.

## Standing rulings (Paul, 2026-08-16)

- **Merchant of record is the org — Team Tito Limited**, selling directly
  through Stripe (not a Paddle/Lemon Squeezy-style reseller). It could be
  a separate org later; nothing in this design cares which legal entity
  owns the Stripe account.
- **Stripe Checkout + Stripe-hosted admin.** We build no card forms, no
  invoice UI, no dunning emails. Stripe's hosted pages do all of it.
- **Stripe metering is the end state, not the launch.** Launch bills the
  flat per-app price; metered charging (instance-hours, durability
  writes) is a later phase.
- **Anything cap- or limit-shaped is SOFT**: generous grace, plenty of
  time to reduce usage or fix a card, never a surprise cutoff. The one
  carve-out is a massive spike that would leave us an unmanageable bill
  (that lives in the separate caps spec, not here — but this spec's
  payment-failure handling follows the same posture).

## Launch scope

- **Hosted only** is purchasable self-serve: $1/app-month, billed monthly
  in advance as a subscription of quantity = app count. Fleet and
  Dedicated remain "talk to us" — an operator tiers those accounts by
  hand through the existing door.
- **Apps true-up, hourly waived**: the subscription quantity tracks the
  account's live app count; the $0.004/instance-hour component is shown
  on the billing page as part of the price but explicitly waived
  ("not yet charged") until the metering phase. Slightly generous,
  deliberately.
- **Console-only entry**: the upgrade journey starts on the account's
  console page. carloku.com keeps linking to the console; the public
  pricing page stays deferred until the prices have a month of contact.

### Out of scope (named, owed elsewhere)

- Instance-hour and durability-write charging (metering phase; will use
  Stripe's usage/meter APIs against our statements).
- Soft-cap enforcement and the spike circuit-breaker (next brainstorm;
  ruling recorded above).
- Fleet and Dedicated Checkout shapes.
- The carloku.com pricing page.
- Refunds and billing disputes — the Stripe dashboard is the tool.
- Tito and self-hosted consoles: billing does not exist there (gating
  below), and this spec adds nothing they must configure.

## Architecture

### Env-gated, flagship-only

Billing exists iff both env vars are set on the console:

- `STRIPE_SECRET_KEY` — a **restricted** API key.
- `STRIPE_PRICE_HOSTED` — the Stripe price id of the Hosted per-app
  monthly price.

Absent either: no billing section renders, the billing doors are not
registered (indistinguishable from any unknown path — the console's
byte-identical-404 posture), and no billing passes run. Dollar amounts
live in the Stripe price object, never in code; a price change in the
Stripe dashboard needs no deploy. The economics scenario rate card
remains a modelling instrument and is not consulted for charging.

### Truth model

**Stripe is the source of truth for the hosted tier and for the
account↔customer mapping.** Every subscription we create carries
`metadata.account_sqid` (and `client_reference_id` on the Checkout
session), so a console database rebuilt from nothing re-converges paid
tiers and mappings from Stripe alone on the next resync pass. The
console's `accounts` columns are a cache of that truth.

Hand-set tiers stay console-local truth. The resync pass:

- **promotes** an account to `hosted` only from `""`/`pool`/`try`;
- **demotes** on a lapsed subscription only when the account's current
  tier is `hosted`;
- **never touches** `fleet`/`dedicated` — if a subscription's account
  carries one of those, the pass leaves the tier alone and records the
  mismatch in its pass log for an operator.

So a manual fleet upgrade can never be stomped by a stale subscription,
and a subscription can never be silently shadowed: the mismatch is
visible.

### No webhook — converge instead

There is **no public Stripe webhook endpoint**. The console learns of
changes two ways, both shapes it already has:

1. **Sync-on-return**: instant tier on upgrade (flow below).
2. **Resync pass**: periodic listing of our subscriptions from the
   Stripe API, converging tiers. This is the only downgrade path and the
   self-healing mechanism. Cancellation latency of minutes is irrelevant
   under the grace posture, and the console keeps zero unauthenticated
   POST surfaces.

### Thin client, no SDK

No `stripe-go` dependency. A thin form-encoded HTTP client covering the
~6 calls we make, with an injectable base URL and `http.Client` so tests
run against an `httptest` fake:

- `POST /v1/checkout/sessions` (create Checkout session)
- `GET /v1/checkout/sessions/:id?expand[]=subscription` (sync-on-return
  fetch; the expand is what carries the subscription's live status)
- `POST /v1/billing_portal/sessions` (portal redirect)
- `GET /v1/subscriptions?status=all` (resync listing, paginated)
- `POST /v1/subscription_items/:id` (quantity true-up)
- `DELETE /v1/subscriptions/:id` (cancel: account deletion, ghost subs)

## Data model

Additive migration on the console's `accounts` table:

- `stripe_customer_id TEXT NOT NULL DEFAULT ''`
- `stripe_subscription_id TEXT NOT NULL DEFAULT ''`

No local storage of invoices, prices, or payment state — Stripe holds
those; the portal shows them to the customer; the pass log and dashboard
show operators what converged.

## Flows

### Billing section (member console, owner-only)

A billing section on the account's console page, visible to account
owners, actions behind `requireFreshAuth` (gate order unchanged:
session → CSRF → owner 404 → fresh-auth last). It shows:

- current tier (chip, same vocabulary as the economics pages);
- live app count and next month's price: `apps × $1`, with the
  instance-hour component named and marked waived;
- **Upgrade to Hosted** (POST door) when there is no active
  subscription; **Manage billing** (POST door → Stripe customer portal)
  when there is. The active-subscription guard is the defence against
  double-subscribing from a stale tab.

### Upgrade (Checkout)

The upgrade door creates a Checkout session:

- `mode=subscription`, price `STRIPE_PRICE_HOSTED`,
  `quantity = max(1, live app count)`;
- `client_reference_id = account sqid`,
  `subscription_data.metadata[account_sqid] = sqid`;
- automatic tax enabled;
- `success_url = <billing page>?session_id={CHECKOUT_SESSION_ID}`,
  `cancel_url = <billing page>`;

and 303-redirects the member to Stripe.

### Sync-on-return

Landing back on the billing page with `session_id`, the console fetches
the session server-side (with `expand[]=subscription`, so the
subscription's live status arrives with it), **verifies
`client_reference_id` matches the signed-in account's sqid** (mismatch:
ignore, render normally), **verifies the session's subscription is LIVE
right now** (`active`/`trialing`/`past_due`), then records
`stripe_customer_id` + `stripe_subscription_id` and sets tier `hosted`
through the same validated setter the tier door uses.

Not idempotent-by-rewrite — **converge once, then refuse**. The first
return for a session converges. A replay is refused two ways: the stored
subscription id already matching the session's, and (the case identity
alone cannot catch, since Checkout sessions stay `complete` forever and
demotion leaves ids on file) the session's subscription no longer being
live — which is what stops an owner alternating two historical
`success_url`s to re-promote themselves between resync demotions. A
refusal is a log line: no state change, no flash, still a clean redirect
to the bare billing URL. If a mid-flow failure leaves partial state, the
resync pass heals it within a tick — it, not this path, is the
authority.

### Manage (portal)

The manage door creates a billing-portal session for the account's
`stripe_customer_id` and redirects. Portal configuration (dashboard-side)
allows card update, invoice history, and cancellation (at period end);
it does not allow quantity edits — quantity belongs to the resync pass's
true-up step.

## Passes

The resync pass follows the established console-pass shape (like the CE
bill pull): runs on its cadence, skips cleanly when billing is not
configured, logs what it converged, and degrades by skipping — never by
blocking anything else.

### Resync pass (~15 min)

Lists all subscriptions (paginated, `status=all`), maps each to an
account via `metadata.account_sqid`, then converges:

| Subscription status | Current tier | Action |
|---|---|---|
| `active`, `trialing`, `past_due` | `""`/`pool`/`try` | set `hosted`, store ids |
| `active`, `trialing`, `past_due` | `hosted` | store ids if missing (rebuild case) |
| `active`, `trialing`, `past_due` | `fleet`/`dedicated` | leave; log mismatch |
| `canceled`, `unpaid`, `incomplete_expired` | `hosted` | set `""` (pool) |
| `canceled`, `unpaid`, `incomplete_expired` | anything else | leave |
| `incomplete` | any | ignore (abandoned checkout; expires on its own) |

Additional duties:

- **Ghost subscriptions**: a live subscription whose `account_sqid`
  metadata resolves to no live account (deleted account, or an
  account_sqid that never existed) is cancelled — we never charge a
  ghost. The cancellation is logged. This is unambiguous because only
  Checkout-created subscriptions carry `account_sqid` metadata
  automatically, so a present-but-dangling value can only mean the
  account it named is gone.
- **Metadata-less strays**: a live subscription with NO `account_sqid`
  metadata at all is a different case — it may be an operator's
  hand-created comp subscription in the Stripe dashboard, which is not
  ours to cancel on a guess. It is never auto-cancelled, only logged
  for operator attention.
- **Duplicates**: two active subscriptions mapping to one account —
  keep the oldest, log the duplicate for an operator. Never
  auto-cancel a paid subscription that might be the customer's intent.

### True-up (rides the resync pass)

There is no separate true-up schedule: for each account with a live
subscription, the resync pass sets the subscription item's quantity to
`max(1, live app count)` with `proration_behavior=none`, only when it
differs — and only then, no extra API call. The resync listing already
carries each subscription's item id and current quantity, so this is
strictly tighter than a daily job: quantity converges every resync
tick (≤15 min), not once a day. The app count comes from the console's
own app index for the account — the same source the dashboard renders.
Because Hosted bills in advance, the quantity standing at renewal
prices the next month; apps added mid-cycle ride free until the next
cycle. Generous, consistent with launch scope.

## Grace semantics (payment failure)

- Failed renewal → Stripe marks the subscription `past_due` and runs
  smart retries + dunning emails (dashboard-configured, ~3–4 weeks).
  **`past_due` keeps the hosted tier** — nobody loses service while the
  card is being chased.
- Retries exhausted → Stripe cancels (dashboard setting:
  cancel-after-exhausted-retries) → resync demotes to pool on its next
  pass. **Demotion deletes nothing**: apps keep running under pool
  rules; re-subscribing restores hosted.
- Self-serve cancellation via the portal takes effect at period end;
  resync demotes after.
- The console sends no payment email at launch; Stripe's dunning is the
  only sender.

## Edge cases

- **Account deletion with a live subscription**: the deletion flow
  cancels the subscription best-effort; the resync pass's ghost rule is
  the backstop.
- **Stripe API unreachable**: passes skip and retry next tick; the
  billing section renders degraded (tier and stored state shown, doors
  disabled with a note); no non-billing page ever waits on Stripe.
- **Wrong-account return URL** (pasted/leaked `session_id`): the
  client_reference_id check makes it a no-op for any other account.
- **Console DB rebuild**: `stripe_*` columns and tiers restore from
  Stripe metadata on the next resync — this is the answer to the
  tier-durability question billing would otherwise sharpen.
- **Abandoned success-redirect**: the console learns of the
  subscription only at the next resync tick (≤15 min); an upgrade
  clicked inside that window can create a duplicate, which resync
  flags for an operator (kept-oldest, never auto-cancelled).

## Security posture

- No unauthenticated endpoints added; no webhook secret to manage.
- Billing doors: POST-only via the method-first-NotFound registration
  pattern, session → CSRF → owner (byte-identical 404) →
  `requireFreshAuth` last, matching the console's gate order rule.
- The restricted API key never appears in a terminal, a log line, or a
  pass log — env delivery only, following the established console env
  mechanism.
- With billing unconfigured, door paths 404 byte-identically to any
  unknown path.

## Testing

- Thin client vs `httptest` fake Stripe: exact form-encoded params
  asserted per call; pagination; error surfaces.
- Resync convergence: table tests over (subscription status × current
  tier) matching the table above, including never-stomp-fleet, ghost
  cancellation, duplicate retention.
- True-up: quantity set only on change; `max(1, …)` floor; proration
  flag present.
- Sync-on-return: converge once; replay refused (stored id) and dead
  session refused (cancelled subscription, including the two-historical-
  sessions flip-flop) with no flash either way; wrong-account rejection;
  missing/incomplete session tolerated.
- Gating: unset env → no billing section, doors 404 byte-identically;
  set env → owner-only rendering, fresh-auth enforced, and the doors
  still 404 byte-identically for a non-owner member and a non-member,
  by either verb.
- Ghost-404 and gate-order posture covered by existing console tests —
  both doors are enumerated in the step-up suites (`stepup_test.go`:
  not-an-oracle, CSRF-outranks-step-up, unskippable), not exempted.
- Before live keys: a full manual pass in **Stripe test mode** against
  the flagship console (subscribe with a test card, fail a renewal with
  a decline card, cancel via portal, watch resync converge each state).

## Rollout checklist (Paul, dashboard-side)

1. Create a **new Stripe account "Carloku"** under the Team Tito
   Limited Stripe org (keeps Tito's ledger clean; movable to a separate
   org later).
2. Enable **Stripe Tax** (Team Tito Limited is the merchant of record;
   EU VAT handled here).
3. Configure **smart retries + dunning** with
   cancel-after-exhausted-retries.
4. Create product **"Carloku Hosted"**, recurring price **$1 per unit
   per month** → its price id becomes `STRIPE_PRICE_HOSTED`.
5. Configure the **customer portal**: card update + invoice history +
   cancel-at-period-end allowed; quantity edits disallowed.
6. Mint a **restricted API key** scoped to Checkout Sessions, Billing
   Portal, Subscriptions (read/write) → `STRIPE_SECRET_KEY`.
7. Land both env vars on the **flagship console only**, via the
   established env mechanism; verify in test mode first, then swap to
   live keys.

## Follow-ups this design assumes

- **Metering phase**: statements → Stripe meter events for
  instance-hours (and later durability writes); lifts the "hourly
  waived" note.
- **Caps & grace spec**: soft-cap ladder + massive-spike breaker for
  pool/try; shares this spec's grace posture.
- **Fleet/Dedicated checkout** when there's a customer who wants it.
- **Pricing page** on carloku.com after a month of price contact.
