# Plans 6b: Checkout Flow, Team Plans and the Billing Page Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

> **Status: ACCEPTED** by Astra after review rounds 1 to 9 (round 9 at `d0c138dc`: accept with fixes; its one Minor finding is fixed in revision 10). Paul ruled Calls 1 to 18. Ready to build.

**Goal:** On a console with billing configured, an account owner can:
- buy Personal, Community or Business (with packs) through Stripe Checkout;
- add and reduce packs;
- add and lose team members, with the seat count following;
- upgrade between paid plans;
- stop or resume renewal;
- reach a locked Stripe portal for cards and invoices.

A static pricing page links to one stable console URL, which takes a signed-out visitor through sign-in or sign-up first.

**Revision 9 (2026-10-26)** answers Astra's round 8 (`plans6b-plan-review-r8.md`, at `0d2b5e05`), which confirmed the provider-time model.
- The 7-day restore-check stall deadline moves to provider time (`PeriodEnd + 7 d` against `providerNow`).
- The lock test is scoped to billing code, with both migrated 6a helpers named.
- Every budget branch carries its conditional probe cost.

Revision 8 took the console's wall clock out of every billing safety decision: provider time is a response `Date` at most 60 s old plus monotonic elapsed, with one price-GET clock probe where a path has no read. Revision 7 made flagging transactional and corrected 6a's names against main `7f79385e`. Revision 6 added durable restore obligations and crash recovery of `sending` rows. Revision 5 made every write an opaque prepared request. This file is **self-contained**: no task points to an earlier revision.

"Review record" maps every finding. Paul's seventeen calls stand as ruled.

## Provider facts this plan relies on

Read with `stripe docs` on 2026-10-25. API v1, which is what the 6a client calls.

1. **Idempotent retries.**
   - "Stripe saves the status code and body of the first request made with a given idempotency key after endpoint execution begins. Retries with the same key return the saved response, including 500 errors." (`/api/idempotent_requests`)
   - "The idempotency layer compares incoming parameters to those of the original request and errors if they're not the same." (same page)
2. **Not executed.** "If incoming parameters fail validation, or the request conflicts with another request that's executing concurrently, we don't save the idempotent result because no API endpoint initiates the execution. You can retry these requests." (same page)
3. **In flight.** "If a 409 indicates that another request with the same key is still executing, wait and retry with that key and the same parameters. A new key can start a second operation." (`/error-low-level`)
4. **No response.** "Retry with the same idempotency key and parameters within the first 24 hours after the original request." (`/error-low-level`, Network errors)
5. **Server errors.** "Treat the outcome of a request that returns 500 as indeterminate … Retrieve the relevant object, inspect the request in the Dashboard, and use webhook events to reconcile what happened." And "Stripe caches 500 responses from POST requests that use an idempotency key. Retrying with the same key returns the cached response." (`/error-low-level`)
6. **Key lifetime.** "Stripe retains keys for at least 24 hours and can remove them after that. Reusing a key after it's removed can execute a new request." After that window, "don't retry with either the old key or a new one." (`/error-low-level`)
7. **Replay marker:** the `Idempotent-Replayed: true` response header. (`/error-low-level`)
8. **Pending updates** expire at the earliest current period end when that is within 23 hours of the update request, otherwise 23 hours after it. Supported attributes include `proration_date` and items with `quantity`. (`/billing/subscriptions/pending-updates`)
9. **Schedules:** direct changes to a scheduled subscription "might be overwritten" at the next phase (`/billing/subscriptions/subscription-schedules`), and "A schedule phase change discards a pending update and voids the associated invoice" (pending-updates page). **Schedules are not adopted.** They would move every change onto the Schedule API and break "charged now, granted once paid".
10. **`proration_date` is not a precondition.** Prorations are calculated "as though" the update happened at that time (`/api/subscriptions/update`). No documented guarantee refuses an update outside the current period.

**Not guaranteed by any of these:** a bound on server processing time. A request sent in one period could, in principle, first apply in the next. See "Risks".

## Invariants

1. **Finality comes from the provider.** It comes from an idempotent result or a positive read, never from elapsed time or a negative read.
   - Every write is a **prepared request**: the adapter's exact encoded body, path, method and idempotency key, with every parameter resolved (price ids, item ids, coupon id, URLs, metadata, proration timestamp, constants). It is persisted before its first send and never edited afterwards.
   - The only resend is those stored bytes with the same key, preceded by a read wherever one exists (every subscription and session write; a customer create has no id to read, so its same-key resend is its own check). If the read shows the target or a pending update, the outcome is recorded and nothing is sent.
   - The resend window is set by Invariant 8. Facts 1 to 6 give it.
   - Never send different bytes under a key. Never send a prepared request whose context has gone stale (a new period, book, consent or intent, or an invite no longer pending) for the first time.
   - New work is computed fresh.
   - **One exception, stated:** a Checkout create that ends indeterminate or out of its window is abandoned when the customer's exhaustive session list does not contain its intent id. That is safe because a late session is unusable (Risks, R2), not because it is final.
2. **Paid capacity is decided at admission, every time.**
   - Available paid capacity (`cur` and `paid`) is used first. Joins never reduce quantities.
   - An applied invite charge is a credit for the next admission.
   - A seat authorisation is single use, consumed in the same transaction as its operation's transition to `applied` (`Store.MarkOpApplied`).
3. **Provider enumeration is exhaustive or it refuses.** Lists page to completion, up to 10 pages of 100, else `ErrIncomplete`. This includes discovery, which is migrated.
4. **Refresh and allowance are separate; restores keep away from the period end.**
   - `refreshLocked` is the plain sync. `allowanceLocked` also requires the paid period to match the read, and is used only for quantity changes and joins on a live, paid subscription.
   - A restore (a `ProrateNone` raise up to the period's paid quantity) is first sent, or resent, only when `periodEnd − providerNow > 25 h`. Here `providerNow` comes from the subscription read that precedes that send in the same request (Invariant 9). With no provider time available, it refuses (`change.clock`).
   - Inside the margin, buying back is refused, and after renewal it is an ordinary charged add.
5. **Background passes never write to the provider.** They read, record what reads show, and open billing problems. Every write happens inside an owner's or invitee's request.
6. **A terminal intent is history.** Checkout and retirement judge the account's subscriptions from an exhaustive list.
7. **One predicate decides "outstanding".**
   - `opOutstanding(state)` is true for `sending`, `unresolved` and `pending`.
   - The partial unique index, revocation, admission, change refusal and the retirement gate all call it.
   - A test asserts the index's state list equals the predicate's.
8. **One function decides "recoverable".**
   - `recoveryEligible(r resendState, providerNow time.Time) (bool, reason string)` owns every decision to resend, for operations, customer creates, Checkout creates and expiries. A resend is allowed only when all of these hold:
     - the state is `sending` or `unresolved` (delivery unknown);
     - it is not `Indeterminate`;
     - `providerNow < r.FirstSent + 22 h`, and for subscription operations also `providerNow < PeriodEnd − 1 h`;
     - for a restore, Invariant 4's margin on the same `providerNow`;
     - its context is still current: the invite is still pending, and the intent's provider-time `ExpiresAt` has not passed.

     `providerNow` comes from Invariant 9. With none available, nothing is sent.
   - The observation pass escalates exactly the rows that are outstanding, not `pending`, and **permanently ineligible**: indeterminate, or past their window by the pass's own provider time. The pass makes reads anyway, so it has provider time; if it has none, it escalates nothing that round.
9. **Provider time, never the console's wall clock, in every billing safety decision.**
   - **Where it comes from.** A request-scoped recorder (`billing.WithClock(ctx, rec)`) receives the `Date` header of every provider response the adapter gets in that request (`Client.do` calls `billing.ObserveDate(ctx, date)`), together with a **monotonic** local reading taken on receipt.
   - `rec.Now()` returns `date + monotonic elapsed since`, valid only while that observation is at most 60 s old by the monotonic clock. Otherwise `errNoProviderTime`.
   - The monotonic reading never leaves the process. After a restart the recorder starts empty.
   - **The probe.** When a decision needs provider time and the recorder has none (customer creation on a first purchase; a quiet recovery with no customer id; a pass round before any read), the path makes **one clock probe**: `Provider.ClockProbe`, a GET of the first configured price (Prices read is already granted, and it needs no customer). A headerless or failed probe means no provider time, and nothing is sent.
   - **What uses it:**
     - every `FirstSentAt` (operations, customer creates, Checkout creates, expiries), stamped from `rec.Now()` immediately before the first send;
     - every recovery deadline (`providerNow < FirstSentAt + 22 h`);
     - the operation period margin (`providerNow < PeriodEnd − 1 h`);
     - the restore margin;
     - a Checkout's `expires_at` (`providerNow + 1 h`) and the continue check (`ExpiresAt > providerNow + 5 min`);
     - every `proration_date` frozen into a `Prepared`.
   - **Why 22 hours is safe.**
     - Stripe keeps a key "for at least 24 hours" from the original request (fact 6), on Stripe's clock.
     - `FirstSentAt` is a provider timestamp taken before the send. It can only be **earlier** than Stripe's receipt (by network latency and the `Date` header's one-second resolution), which shortens our window and never lengthens it.
     - A recovery's `providerNow` underestimates true provider time by at most the observation's one-way latency (seconds). That is the only direction that lengthens our window.
     - The total error is a few seconds against a 2-hour margin. A wrong console wall clock, a corrected clock or a restart cannot move either endpoint.
   - **No wall clock** appears in these decisions. The skew record, `clockTrusted`, the skew refusal and the `clock_skew` problem are deleted. The adapter may log the observed skew at debug level as a diagnostic only.
   - **Also provider time:** the restore-check stall deadline, `obligation.PeriodEnd + 7 d` (a provider timestamp), compared with `providerNow` from the recorder or a probe.
   - **Console-local timers stay on console time**, because they are measured from console-recorded starts and never compared with a Stripe time: the retirement row's 1 h staleness (from `started_at`, written by the console), the daily `seats_unpaid` re-check (from `seats_checked_at`) and the in-handler backoff.
   - The observation pass escalates exactly the rows that are outstanding, not `pending`, and **permanently ineligible**: indeterminate, or past their window.
   - **A `sending` row seen by anyone holding the billing hold is orphaned.** The handler that wrote it holds the hold until it records an outcome, so a crash is the only way such a row survives. It is treated exactly as `unresolved`, and converted in the same transaction as the read that finds it.

## Risks

- **R1. A restore first applying after renewal** (inherited finding 2, residual).
  - The 25 h margin and the `period end − 1 h` resend cut-off, both in provider time, bound when restores are **sent**. Nothing documented bounds when Stripe **executes** them.
  - Failure direction: a late restore gives the account free packs or seats for the new period, until an operator acts. **It never overcharges.**
  - **Detection: a durable verification obligation.**
    - Every `opRestore` inserts a `billing_restore_checks` row in the same transaction as the operation. The row records the subscription, the restore's period end, the price, the restore target, the operation id and the state `open`.
    - It closes `clear` when either:
      - the restore is proven to have applied **in its own period**: a definite response or a read showing the target with `PeriodEnd` equal to the restore's period end, so the renewal billed it;
      - or it is proven never to have executed: `failed`, or an operator close of `operation_unresolved` with `not-executed`.
    - Otherwise, once the period has moved, **every later observation** of that subscription runs `restoreCheckLocked`, as do the webhook, Confirm now, any user request and the hourly pass (which selects open obligations directly, so it is not triggered only by a period change). It:
      - reads the renewal invoice for the period starting at the restore's period end, **once**, and stores its quantities as the obligation's baseline, because a later proration invoice can replace `latest_invoice`;
      - compares the item's current quantity with the baseline. Above it, `Store.FlagRestoreCheck` sets the obligation `flagged` **and** opens `restore_after_renewal` ("item %s is at %d, the renewal billed %d") **in one transaction**. If either write fails, neither commits, and the obligation stays `open` for the next observation. At or below it, while the operation is still outstanding, the obligation stays `open`. Once the operation is terminal, it is `clear`.
    - **The obligation survives failures.** An invoice-read failure or `ErrIncomplete` leaves it `open`, with `attempts` and `last_error` updated. A crash between saving the renewal and checking it leaves it `open`, and the pass finds it, because the trigger is the open row, not the period change.
    - An obligation still `open` when provider time passes `PeriodEnd + 7 d` (the renewal plus seven days, both on Stripe's clock) opens `restore_check_stalled` for an operator. The obligation stays `open` (still retried), so a lost problem write is retried too.
  - Detection writes nothing to the provider. The operator reduces the quantity or bills it in the Dashboard, then closes the problem.
  - It needs Invoices read on the restricted key: granted by Paul (Call 18, 2026-10-25).
- **R2. A late Checkout session** after its create was abandoned (Invariant 1's exception).
  - The session's URL was never shown, so nobody can pay it. Its `expires_at` is at most an hour after the create, so it is already past or close.
  - If one were ever completed anyway, the live-subscription check (Checkout) and discovery would adopt the subscription, and a second purchase is refused.
- **R3. An orphan Stripe customer** from a customer create retried under a new attempt key after an indeterminate result. It has no payment method or subscription and is never bound. Harmless.

## Architecture

- **Team plans** (`internal/plans`): a `team` block on a plan; `Effective` takes a member count; `max_members` on non-team plans; public export schema 3.
- **Seats and membership** (`internal/console`):
  - `account_plans.seats` is the paid seat count billing wrote; 0 means "count members now".
  - `membershipTransition` wraps 6a's `transitionAccountPlan`.
  - Every join is admitted under a member lock, with in-lock re-checks.
- **Provider boundary** (`internal/billing`, `internal/billingstripe`):
  - The adapter turns a neutral request into a `billing.Prepared` (opaque bytes), and sends a `Prepared`. Each answer is classified as definite, not executed, in flight, no response or indeterminate (facts 1 to 5).
  - Reads report `ProviderTime`.
  - Stripe status words stay in the adapter.
- **Operations and prepared requests** (`internal/console`):
  - A subscription change is a `billing_operations` row holding one `Prepared`.
  - Customer creation, Checkout creation and session expiry store their `Prepared` on the billing row or the intent.
  - `finishOpLocked` (and its siblings for customers, sessions and expiry) is the only resend path, and it runs only inside a user's request.
- **The console flow:** the billing page, `/upgrade`, Checkout (start, continue, start over, return), pack, plan and seat changes, renewal, the portal, Confirm now, Match seats, and a retirement gate.

**Tech Stack:** Go, stdlib only (no stripe-go); SQLite console store; `html/template`; `internal/plans`, `internal/billing`, `internal/billingstripe`, `internal/console`, `cmd/console`, `cmd/pricebook-export`, the `carlos` CLI at the repo root.

**Spec:** `docs/superpowers/specs/2026-10-20-plans-caps-packs-design.md`:
- §9.1:
  - one annual subscription per account, in its currency: Personal ×1 plus one item per pack, with quantity;
  - adding a pack mid-year prorates, and is granted once paid; reducing takes effect at renewal;
  - upgrading from free is Checkout in subscription mode;
  - payment method and invoices go through the customer portal, locked to those functions;
  - the console changes plans and quantities, never the portal.
- §9.2 (paid limits while Stripe retries; Plan 4d owns what falls).
- §9.6 (the live setup: the 6c outline).
- §10 (provider boundary).
- §3: usd/eur/gbp, default by billing country with a visible override, an explicit unsold currency refused, nothing converted; a live console refuses a draft book; `rk_` keys in the EnvironmentFile.
- §8.1 (one free account per person).

Also binding:
- **Plan 6a** (`docs/superpowers/plans/2026-10-25-plans-6a-checkout.md`) and all its accepted Calls.
- **Paul's team-plan ruling** (2026-10-25), amended only by his acceptance of Call 7. Task 0 records it:
  - Community and Business are "just different multiples of the same gates".
  - Prices are per member per year, usd / eur / gbp: Community 6 / 5 / 4.50, Business 60 / 50 / 45. The account pays for at least 10 members.
  - Limits are Personal's × 0.2 per member (Community) or × 2 per member (Business), pooled across the account, for running things, awake hours, bandwidth, object storage and email.
  - **Disk is neither multiplied nor pooled** (Call 7, accepted). Team plans keep Personal's 10 GB per running thing, so total disk grows only through the running-things count.
  - Flags (custom domains, the 15-minute idle window) are as Personal. Business also gets 7-day history and priority support.
  - Every member who can access and ship counts. Adding a member charges the rest of the year at once, prorated to the day. A member who leaves comes off the bill at renewal.
- **Pricing-page ruling:** the carloku.com pricing page publishes only when checkout is live, and its buttons go straight to the console's upgrade entry (Task 8).

## Base branch, order and 6a's names

- Cut from `plans-6-checkout` (6a) at `f4ce6bda`. **6a is merged on main as `7f79385e`.** Merge `origin/main` into this branch before Task 1, and again before the final review. Merge, never rebase, so every push stays a fast-forward with no force-push. Only this plan file and its review notes differ from 6a's branch, so the first merge is mechanical.
- **6a's merged names, which this plan uses:**

  | Name | Notes |
  | --- | --- |
  | `applyAccountPlan` | |
  | `applyBillingPlan` | |
  | `transitionAccountPlan(ctx, acct, now, write func(old *AccountPlanRow) (bool, error))` | |
  | `Store.SaveBillingSync(next, accountID, plan, markLapse, resetCaps, now)` | |
  | `syncSubscription(ctx, subscriptionID, now)` | takes the billing lock itself (`s.billing.locks.lock` at `billingsync.go:192`); 6b splits it into lookup → `holdBilling` → `syncSubscriptionLocked` |
  | `applyBillingRead(ctx, acct, prev, sub, now)` | the caller holds the lock |
  | `subscriptionMissing(subscriptionID, now)` | |
  | `endMissingSubscriptionLocked(ctx, acct, subscriptionID, now)` | **its caller already holds the lock**; 6b adds a `billingHold` first parameter |
  | `closeBillingProblemLocked(ctx, p, addr, note, now)` (`apibilling.go`) | despite its name, it **takes** the billing lock itself (`apibilling.go:177`). **6b splits it**: a new wrapper `closeBillingProblem(ctx, p, addr, note, now)` takes `holdBilling` and calls `closeBillingProblemLocked(h, ctx, p, addr, note, now)`, which no longer locks. 6a's callers move to the wrapper. |
  | `Store.OpenBillingProblem(accountID, subscription, reason, detail, now)` | 6b factors its statement into `openBillingProblemTx(e sqlExecer, ...)` so other transactions can share it |
  | `billingDoor(w, r)` | operator door gate |
  | `Provider.CustomerSubscriptions` | capped, single page; deleted by Task 5 after discovery is migrated |
  | `billingDiscoveryPass`, `DiscoverableBillingAccounts` | |
  | `billingReadyCheck`, `StartBillingSyncPass` | |
  | `s.billing.locks` | `keyedLocks` by sqid |
- **These are checked against merged main `7f79385e`** (6a, "Checkout core"). Where a later main differs, use main's names and note the ruling in the ledger. 6b only adds hooks:
  - seats in `decideBilling`;
  - operation settlement and the late-restore check after `applyBillingRead`;
  - intent observation in discovery.

## Calls for Paul

**Calls 1 to 16 were ruled on 2026-10-25: Paul accepted every recommendation as written. Call 17 was ruled the same day: "auto first, then an operator."** Don't reopen them.

1. **The upgrade URL and which account it upgrades.** After sign-in, the console looks at the accounts the viewer owns:
   - one: straight to its billing page;
   - several: a short picker, the most recent first;
   - none: a page saying only an owner can upgrade an account, with a link to create one.

   A new sign-up owns the account minted on landing, so it goes straight through.
2. **Default currency.**
   - The page preselects by the visitor's country from the console's GeoIP database, falling back to the book's default.
   - The buyer can override it with three radio buttons.
   - Stripe Checkout collects the billing address (`billing_address_collection=required`) and computes tax from it.
   - An explicit currency we do not sell is refused with a banner, and nothing is preselected.
3. **An account's currency is fixed after its first purchase** (a Stripe customer can't hold two currencies). Changing it is an operator task.
4. **Paid-to-paid switches: upgrades only in 6b.**
   - An upgrade is a switch to a plan whose lowest yearly total in the configured book is higher. It swaps the plan item's price at once, charged now and granted once paid.
   - A downgrade between paid plans is not self-serve.
5. **The quote is a local estimate:** "about $X now for the rest of the year, plus any tax", from the book price × the days left / 365, rounded up.
6. **A fresh sign-in proof** (`requireFreshAuth`) before charging a saved card (pack raises beyond the paid count, plan upgrades), before opening the portal, and before recording a seat authorisation. Checkout itself and stopping renewal don't need one.
7. **Disk is not pooled.** Team plans keep Personal's 10 GB per running thing.
8. **Ceilings scale with the team.** On a team plan, each pooled ceiling is multiplied by `multiple × billed members` when that factor is above 1.
9. **Community's history:** the latest copy only. Business gets 7 days. Sidecars, memory tier, minimum schedule and fleets are as Personal for both.
10. **Packs on team plans:** the same five, flat per account, at the same prices.
11. **A join charges at accept, before the membership is created.**
    - The owner confirms the cost when inviting someone who will need a new paid seat, and the authorisation is stored on the invite.
    - On payment failure the person doesn't join, the invite stays valid, and the owners see the waiting payment.
    - Authorisations are single use.
    - Operator-added members are never charged; any excess opens `seats_unpaid`.
12. **A member who leaves** comes off at once with no proration. The account keeps the period's highest paid seats until renewal. A rejoin within the period is free, subject to Invariant 4's margin.
13. **Who counts:** owners and members. Not pending invites, not service credentials. The account is billed and limited at a minimum of 10.
14. **`max_members` is 3 on Free and Personal,** checked when an invite is sent and when it is accepted. Nobody is removed, and sponsored accounts are exempt.
15. **Deleting a renewing account is refused, and allowed once renewal is stopped.** It is checked by the retirement gate (Task 13) against provider truth.
16. **No create-as-paid path for a second account.** The free-account refusal says to upgrade the free account first.
17. **Unclear outcomes: auto first, then an operator.**
    - **Auto:**
      - in the handler, up to 3 retries over about 7 s for no-response, 409 and 429 answers, each a read then the same `Prepared`;
      - afterwards, **Confirm now** on the page, and any later owner or invitee request on the subscription, runs `finishOpLocked` inside the window;
      - a positive read settles at any time, from any path.
    - **Operator:** the pass opens `operation_unresolved` for a cached 5xx (fact 5) or a window that closed with no definite outcome (fact 6). Changes on the account stay refused. Closing it needs a fresh read showing the target, or the operator's note stating what the Dashboard request log shows. A negative read alone never closes it.
    - **A known pending payment never escalates.** It follows Stripe's pending-update lifecycle (fact 8).
18. **Ruled 2026-10-25: Paul granted Invoices read on the restricted key** for Risk R1's detection.
    - **Recommend: grant it.** Astra concurs (round 5): no complete permission-free substitute exists.
      - The subscription read doesn't expose the renewal invoice's lines.
      - `latest_invoice` can be replaced by a later proration invoice.
      - Signed invoice webhooks are not recoverable when a delivery is missed.
    - **If refused:** R1 stays an undetected residual risk. `billing_restore_checks` is still written and closed `clear` where provable, but the open ones raise `restore_check_stalled` instead of reading invoices, and an operator compares quantities in the Dashboard.

## Global Constraints

- **Dormant unless configured.** `cfg.Billing == nil` means:
  - every new web route answers `http.NotFound`;
  - no billing nav link;
  - no billing step in invites;
  - the house door answers 409 `billingCopyOff`;
  - no retirement gate.

  Team limits, `max_members`, the member lock and `membershipTransition` work under a catalog alone. Without a catalog, `membershipTransition` is just the membership write.
- **6a's rules hold:**
  - the event body is never trusted;
  - the plan follows only fresh reads applied under the billing lock;
  - billing writes only `default` or `billing` plan rows;
  - a live console refuses a draft book;
  - `rk_` keys from the EnvironmentFile only.
- **Locks: member → billing → lapse → store.**
  - `s.memberLocks` is keyed by sqid.
  - The billing lock is taken only through `holdBilling`.
  - **The billing lock test is scoped to billing code.** `TestBillingLockedHelpersNeverLock` parses `internal/console` and selects:
    - (a) every function declared in a billing file (`billing*.go`, `apibilling*.go`) whose name ends in `Locked`;
    - (b) every function anywhere in the package with a `billingHold` parameter.

    Each selected function must take `billingHold` as its first parameter, and must not call `holdBilling`, `syncSubscription`, `closeBillingProblem` or `s.billing.locks.lock`.
  - The test also asserts by explicit name that both migrated 6a helpers, `closeBillingProblemLocked` (in `apibilling.go`) and `endMissingSubscriptionLocked` (in `billingsync.go`), are selected and pass.
  - It **fails** if a function in a billing file ends in `Locked` without taking `billingHold`.
  - Other packages' `*Locked` helpers (`sesConsoleMailer.ensureLocked`, `planGraceAccountLocked`, the lifetimes helpers) are out of scope and untouched.
  - Timeout tests use 15 s.
- **Granted once paid.** Charges are `ProrateNow` (`always_invoice` + `pending_if_incomplete`). Reductions and restores are `ProrateNone`.
- **Idempotency keys**, each stored inside its `Prepared`:

  | Request | Key |
  | --- | --- |
  | operation | `op:<operation id>` |
  | customer | `customer:<sqid>:<attempt>` |
  | Checkout create | `checkout:<intent id>` |
  | expiry | `expire:<intent id>` |
  | portal | `portal:<customer>:<16 random hex>` (no state; a lost portal answer just means opening a new one) |
- **Changes use the subscription's own book and currency.** New purchases use `cfg.Book.Version`.
- **Currencies:** exactly `usd`, `eur` and `gbp`. Any other explicit value is refused, never defaulted. A fixed currency is re-checked under the Checkout hold.
- **Provider neutrality:** the console reads only `billing` facts and treats `Prepared` as opaque. A scan test keeps Stripe status words out of `internal/console/billing*.go`.
- **Money moves only** on an owner's POST with CSRF, or on an accept covered by an unconsumed, matching seat authorisation.
- **Redirect targets** come from `s.cfg.Origin` and the sqid only, and are frozen into the `Prepared`.
- **Request budget, by branch and cardinality.**
  - Notation:
    - `L(n)`: an exhaustive list over `n` objects examined in every status, `max(1, ceil(n/100))` requests, at most 10, else `ErrIncomplete`.
    - `S`: a subscription sync, 1 read plus 1 when another recorded subscription is live, so 1 to 2.
    - Retry costs differ by branch. `N` is the number of in-handler retries, 0 to 3:
      - **subscription operation:** each retry is 1 subscription read + 1 resend, so `1 + 2N`;
      - **Checkout create:** each retry is `L(c)`, the customer's sessions since the intent paged exhaustively, + 1 resend, so `1 + N × (L(c) + 1)`;
      - **customer create:** no read, so `1 + N`;
      - **expiry:** each retry is 1 session read + 1 resend, so `1 + 2N`.
    - `P`: one clock probe (a price GET).
    - `P?`: **0 or 1 probe at each decision that needs provider time**. It costs 1 when, at that moment, no observation at most 60 s old exists, because the branch's own read returned no `Date`, or its observation went stale (handler backoff, slow pages), or the branch made no read at all. A **failed** probe ends the branch with no send, so it adds nothing after it.
    - Decisions needing provider time: a first send's stamp, every resend, the restore margin, `expires_at`, the continue check, a pass escalation and the stall deadline.
    - `F`: one recovery inside a user's request:
      - an operation or expiry: 1 read + `P?` + at most 1 resend;
      - a Checkout create: `L(c)` + `P?` + at most 1;
      - a customer create: `P?` + at most 1, where `P?` is in practice `P`, unless another read in this request is under 60 s old.
    - Retry costs with probes: each in-handler retry adds its own `P?`. A subscription operation is then `1 + N × (2 + P?)`, a Checkout create `1 + N × (L(c) + 1 + P?)`, a customer create `1 + N × (1 + P?)`, and an expiry `1 + N × (2 + P?)`. The un-probed forms above are the common case.
    - `I(v, l)`: a renewal-invoice lookup, `L(v)` invoice pages (filtered to the subscription and `billing_reason=subscription_cycle`) + `L(l)` line pages. It is paid once per obligation on success; a failure repeats it at the next observation.

    | Operation | Branch | Stripe requests |
    | --- | --- | --- |
    | Readiness | per attempt | 34 (35 with a house coupon); stops at the first failure. Retries back off 1, 2, 4, 8, 16, then every 30 min. |
    | Billing page view | any | 0 |
    | Confirm now | unresolved op | `F` + `S` |
    | Confirm now | unresolved customer create (no customer id) | `P?` + at most 1 resend |
    | Checkout start | first purchase | `S` (recorded subscription, if any) + `L(all subs)` (only with a bound customer) + `P?` before the customer stamp + customer (1 + N) + `P?` before the create stamp and `expires_at` + create (1 + N × (L(c) + 1)) |
    | | open intent, same request | `S` + `L` + 1 session read + `P?` (continue check) |
    | | open intent, Start over | `S` + `L` + 1 session read + `P?` + expiry (1 + 2N; +1 read if refused) + `P?` + create (1 + N × (L(c) + 1)) |
    | | creating intent | `S` + `L` + `F` on the create, then the branch it resolves to |
    | | live subscription found | `S` + `L` + `S` per live id, then a refusal |
    | Continue (GET) | open intent | 1 session read + `P?` |
    | Checkout return | any | 1 session read + `S` |
    | Pack or plan change | prior op outstanding | `F`; still outstanding means a refusal |
    | | no step | `S` |
    | | one step | `S` + `P?` + (1 + 2N) + `S` |
    | | restore, then charge | `S` + `P?` (margin and stamp) + (1 + 2N) + `P?` + (1 + 2N) + `S` |
    | Renewal | any | `S` + `P?` + (1 + 2N) + `S` |
    | Portal | any | 1 |
    | Join, billing team | free seat | `S` |
    | | restore or charge | `S` + `P?` + (1 + 2N) + `S` |
    | | both | `S` + `P?` + (1 + 2N) + `P?` + (1 + 2N) + `S` |
    | Match seats | drift | `S` + `P?` + (1 + 2N) + `S` |
    | Deletion gate, per run | `u` outstanding ops, `j` non-terminal intents, `k` live of `n` examined | `u` × `F` + per intent (1 session read + `P?` + expiry 1 + 2N, or the create's `F`) + `L(n)` + `k` × `S` |
    | Restore check | per open obligation, per observation | `S` (shared with the observation) + `I(v, l)` until the baseline is stored, then 0; + `P?` for the stall deadline |
    | Hourly pass, per account | any | 6a's sync; discovery `L(n)` per recently bound customer; 1 session read per open intent (creating past `ExpiresAt`: `L(c)`); 1 read per outstanding op; per open obligation as above; + `P?` per escalation or stall decision: a fresh observation (at most 60 s old) is shared by every decision while it lasts, and a decision reached after it expires (for example after slow headerless pagination) probes again. There is no per-account ceiling; **0 writes** |

  - **Time costs a request only through `P` and `P?`.** Everywhere else, provider time rides on responses already counted.
  - S3: nothing polled. A limits publication is a GET plus a conditional PUT, with conflict retries. `transitionAccountPlan` adds 4d's inventory reads and convergence writes per change that moves limits.
  - **Call-count assertions:** recovery, Checkout-branch, deletion, restore-check and pass tests assert `Fake.CallsBy` (each list page counted), reads included, against a fake that **pages like Stripe**: `limit` up to 100, `has_more`, `starting_after`, for subscriptions, sessions, invoices and invoice lines. Pass tests assert zero writes.
- **No product name** in code, tests, copy or example data. **No `Record` in helper or type names.**
- **Copy:** it lives in `internal/console/billingpage_copy.go` (`billingCopy`), `plancaps_copy.go` and `billing_cli_copy.go`. Tests compare against the maps, never literal text. House rules: no em dashes (a full stop and a new sentence), plain words, CLI lower case. Error fragments, diagnostics and JSON keys stay out. The Luna pass replaces every draft.
- **Census:**
  - route lines, fixtures and probes go with each route-adding task;
  - new tables are `NonApp` in `claimSQLTables`;
  - units and envelopes are derived from the final diff (Task 15).
- **Tests:**
  - TDD, no network; inject `now`. Run touched packages with `-run`, niced; one `-run Claim` run per route-adding task.
  - The Fake models:
    - per-key idempotency, including parameter mismatch, `Replayed` and pruning after 24 h;
    - pending updates, later payment and expiry;
    - failure before delivery; lost responses after applying; completion after an uncertain return and after a later read;
    - cached 5xx before and after applying; 409 in flight; 429;
    - renewal across a period boundary, with a renewal invoice;
    - **a request that first applies after a renewal**;
    - provider time separate from the test's console wall clock, with an injectable monotonic clock; paging; Checkout races; call counts by method.

## Review Focus

1. **Deletion with an undelivered resume-renewal request and an already-fresh step-up proof.** The gate finishes the operation first, sees renewal on, and refuses. Pinned in Task 13 (`TestDeleteFinishesOpsBeforeChecksWithFreshProof`).
2. **B accepts within the renewal margin while an already-paid eleventh seat is present.** B joins with no provider write. Pinned in Task 11 (`TestJoinUsesPresentPaidSeatInsideMargin`).
3. **An unresolved seat request, then a revoke, then Confirm now.** The revoke is refused while the request is outstanding. A request whose invite is no longer pending is never resent. Pinned in Task 11 (`TestRevokeRefusedWhileUnresolved`, `TestConfirmNeverSendsForAGoneInvite`).
4. **A house Checkout whose response is lost, then a coupon configuration change.** The resend carries the original bytes. Pinned in Task 9 (`TestCheckoutResendBytesSurviveConfigChange`, against the adapter's captured HTTP body).
5. **A restore that first applies after renewal.** It is detected as `restore_after_renewal`, with no provider write. Pinned in Task 7 (`TestLateRestoreDetected`).

---

### Task 0: Record the rulings

**Files:** Modify `docs/superpowers/specs/2026-10-20-plans-caps-packs-design.md`:
- §3: Paul's team-plan ruling (2026-10-25), worded as in the Spec block, including "Disk is neither multiplied nor pooled: team plans keep Personal's 10 GB per running thing, so total disk grows only through the running-things count (Call 7, accepted)".
- §4.1: team plans (base plan, per-member multiple in thousandths, minimum, the five pooled fields, `max_members`).
- §4.2: Community and Business columns and prices; disk "10 GB per running thing (not pooled)".
- §9.1: the team plan is the plan item, with quantity `max(members, 10)`.
- A "Plan 6b rulings" list: Calls 1 to 17 as ruled. Call 17 has its mechanism, the provider facts above, and Risks R1 to R3.

- [ ] **Step 1:** Make the edits.
- [ ] **Step 2: Commit** `spec: team plans and the Plan 6b rulings (Paul, 2026-10-25) in the plans and packs design (plans 6b)`.

### Task 1: Team plans and member caps in the catalog

**Files:**
- Create: `internal/plans/team.go`, `internal/plans/team_test.go`.
- Modify:
  - `internal/plans/catalog.go`;
  - `internal/plans/testdata/example-catalog.json`: add `community` and `business`, and `max_members: 3` on `free` and `personal`;
  - `internal/plans/testdata/example-pricebook.json`: community 600 / 500 / 450, business 6000 / 5000 / 4500;
  - every `Effective` caller (`planlimits.go`, `apiaccountplan.go`, `planlapse.go`) passes `1` until Task 3.

**Interfaces:**
- Produces:
  ```go
  type Team struct {
      Base           string `json:"base"`             // a paid, non-team plan whose pooled limits multiply
      PerMemberMilli int    `json:"per_member_milli"` // 200 = 0.2, 2000 = 2
      MinMembers     int    `json:"min_members"`      // billed and limited at no fewer
  }
  // Plan gains Team *Team `json:"team,omitempty"` and MaxMembers int `json:"max_members,omitempty"` (non-team only; 0 = no cap).
  const MaxTeamMembers = 10000
  var ErrTeamMembers = errors.New("team member count out of range")
  var PooledLimits = []string{"running_things", "awake_hours_month", "storage_bytes", "email_per_day", "bandwidth_bytes_month"} // Call 7: no disk_bytes
  func (t *Team) Billed(members int) int // max(members, MinMembers)
  func (t *Team) PerMember() string      // 200 "0.2", 2000 "2", 1250 "1.25"
  func (c *Catalog) Effective(plan string, packs map[string]int, sponsored *Limits, members int) (Limits, error)
  ```
- Validation:
  - `team.base` names a paid plan with no `team`;
  - `per_member_milli` is 1 to 100000, and `min_members` is 1 to `MaxTeamMembers`;
  - a team plan's own `limits` sets none of the `PooledLimits` fields;
  - a team plan with `max_members` is refused;
  - `max_members` ≥ 0.
- Team `Effective`:
  1. Start from the team plan's own limits, its `disk_bytes` included.
  2. For each pooled field: `floor(base × PerMemberMilli × Billed(members) / 1000)`, overflow-checked with `math/bits` (an overflow is `ErrTeamMembers`).
  3. Add packs as today.
  4. Clamp to the ceilings. Only the pooled fields' non-zero ceilings scale by the same factor, when it is above 1 (Call 8). Idle and rate ceilings never scale.
  5. The sponsored merge.

  Members outside 0 to `MaxTeamMembers` is `ErrTeamMembers`. On non-team plans, members is ignored.
- Example team plans:
  - `limits`: `sidecars_per_app` 5, `idle_seconds` 900, `memory_tier` default, `disk_bytes` 10737418240, `storage_self_serve`, `custom_domains`, `fleets`, `min_schedule_seconds` 60;
  - `business` adds `history_days` 7;
  - all five packs;
  - `team`: community `{"base":"personal","per_member_milli":200,"min_members":10}`, business 2000.

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestEffectiveCommunityAtMinimum(t *testing.T)   // 4 -> 10: RunningThings 50, AwakeHoursMonth 3000, EmailPerDay 2000, StorageBytes 53687091200,
                                                        // BandwidthBytesMonth 107374182400, DiskBytes 10737418240, IdleSeconds 900, HistoryDays 0
  func TestEffectiveCommunityTwentyThree(t *testing.T) // 23: RunningThings 115, AwakeHoursMonth 6900, EmailPerDay 4600, StorageBytes 123480309760, DiskBytes 10737418240
  func TestEffectiveBusinessScalesCeilings(t *testing.T) // 12: RunningThings 600 (ceiling 200 x 24), EmailPerDay 24000, HistoryDays 7, DiskBytes 10737418240
  func TestEffectiveTeamWithPacks(t *testing.T)        // community 10 + apps 2: RunningThings 60; disk 1: DiskBytes 21474836480
  func TestEffectiveIgnoresMembersOffTeam(t *testing.T) // personal with members 0, 1 and 50: identical
  func TestEffectiveTeamMemberBounds(t *testing.T)     // -1 and 10001: ErrTeamMembers
  func TestCatalogRefusesBadTeams(t *testing.T)        // base missing; base free; base a team; milli 0; min 0; team limits with running_things; team with max_members; max_members -1
  func TestTeamBilledAndPerMember(t *testing.T)        // Billed(3)=10, Billed(12)=12; "0.2", "2", "1.25"
  ```
- [ ] **Step 2: Run** `go test ./internal/plans/ -run 'Effective|Team|Catalog'`. Expected: FAIL.
- [ ] **Step 3: Implement,** and fix the callers.
- [ ] **Step 4: Run** `go test ./internal/plans/ ./internal/console/ -run 'Effective|Team|Catalog|PriceBook|AccountPlan|PlanLimits'`. Expected: PASS.
- [ ] **Step 5: Commit** `plans: team plans multiply a base plan's pooled limits per member, with a minimum; disk stays per running thing; max_members on other plans (plans 6b)`.

### Task 2: Public export schema 3 and money formatting

**Files:**
- Modify: `internal/plans/export.go`, `export_test.go`, the regenerated golden `internal/plans/testdata/example-public-pricebook.json`, and the `cmd/pricebook-export` tests.
- Create: `docs/superpowers/specs/2026-10-25-public-price-export-schema-3.md` (schema 2 plus these changes, and a "what changed" list for the website).

**Interfaces:**
- Produces:
  ```go
  // publicExport.Schema = 3. publicPlan gains:
  Team       *publicTeam `json:"team,omitempty"`
  MaxMembers int         `json:"max_members,omitempty"`
  type publicTeam struct {
      Base       string   `json:"base"`
      PerMember  string   `json:"per_member"`
      MinMembers int      `json:"min_members"`
      Pooled     []string `json:"pooled"` // PooledLimits, in order; no disk
  }
  func FormatMinor(currency string, minor int64) string // "$28", "€24", "£4.50", "$0.07"
  ```
- A team plan's `annual_minor` is per member per year. Its export `limits` carry the pooled fields at `min_members`. Order: free first, then `annual_minor[default] × max(1, min_members)`, then key.

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestPublicExportSchema3Team(t *testing.T) // community team {personal, "0.2", 10, pooled 5}; annual usd 600; running_things 50; disk 10737418240; personal max_members 3;
                                                  // order free, personal, community, business
  func TestPublicExportGolden(t *testing.T)
  func TestFormatMinor(t *testing.T)
  ```
- [ ] **Step 2: Run** `go test ./internal/plans/ ./cmd/pricebook-export/ -run 'PublicExport|FormatMinor|Golden'`. Expected: FAIL.
- [ ] **Step 3: Implement,** then regenerate the golden.
- [ ] **Step 4: Run** again. Expected: PASS.
- [ ] **Step 5: Commit** `plans: public export schema 3 prices team plans per member, with minimum and multiple (plans 6b)`.

### Task 3: Seats, the member lock and membership transitions

**Files:**
- Create: `internal/console/planmembers.go`, `planmembers_test.go`.
- Modify:
  - `store.go`: `migratePlanSeats()` (`account_plans.seats INTEGER NOT NULL DEFAULT 0`, guarded), plus `acceptInviteTx`, `addMemberTx` and `removeMemberTx`, which the existing functions wrap;
  - `accountplans.go`: `Seats` in the row, the columns, `SetAccountPlan` and the upsert; `SaveBillingSync`'s guard compares seats;
  - `planlapse.go`: `applyAccountPlan` and `lapseStarted` carry seats;
  - `planlimits.go`: `EffectiveLimits` and `publishAccountLimits` use `planMembers`;
  - `apiaccountplan.go`: the operator door passes seats 0 and validates with the live count;
  - `server.go` (`handleInvite`, `handleAcceptInvite`, `handleRevokeInvite`) and `ownership.go` (`handleRemoveMember`): the member lock, re-checks inside it, `membershipTransition`;
  - `plancaps.go`, `plancaps_copy.go`;
  - `cmd/console/member.go`: through `Store.MembershipTransition`, with the catalog loaded when `CARLOS_PLAN_CATALOG` is set.

**Interfaces:**
- Produces:
  ```go
  func (s *Store) SetAccountPlan(accountID int64, plan string, packs map[string]int, seats int, source string,
      sponsored *plans.Limits, reason, by string, now time.Time) (int64, error)
  func (s *Server) applyAccountPlan(ctx context.Context, acct *Account, plan string, packs map[string]int, seats int,
      source string, sponsored *plans.Limits, reason, by string, now time.Time) error
  func (s *Store) MemberCount(accountID int64) (int, error)                      // owners + members; never invites or services
  func (s *Server) planMembers(row *AccountPlanRow, accountID int64) (int, error) // row.Seats when > 0, else MemberCount
  func (s *Server) lockMembers(sqid string) func()
  func membershipFell(cat *plans.Catalog, row *AccountPlanRow, before, after int) bool // live-counted team row, paid, not sponsored, LimitsFell
  // MembershipTransition: one transaction; counts before and after; on a live-counted team row whose Billed count changed,
  // bumps the revision; on a fall, marks the lapse and deletes the lapse caps' states. changed reports the bump.
  func (s *Store) MembershipTransition(accountID int64, cat *plans.Catalog, old *AccountPlanRow,
      write func(tx *sql.Tx) error, now time.Time) (changed bool, err error)
  func (s *Server) membershipTransition(ctx context.Context, acct *Account, now time.Time, write func(tx *sql.Tx) error) error // transitionAccountPlan around it
  func (s *Server) checkMemberCap(acct *Account, adding int) error // members+adding > MaxMembers; nil for team plans, sponsored rows, no catalog
  ```
- **Every invite, join, revoke and removal runs under `lockMembers(sqid)`.**
  - `handleInvite` counts pending invites, checks the cap (`adding = pending + 1`), and creates the invite inside the lock.
  - `handleAcceptInvite` finds the invite's account, takes the lock, and re-checks the invite (`PendingInviteFor`), existing membership and `checkMemberCap(acct, 1)` before writing.
  - The limits pass retries a failed publication (`published_revision < revision`).
- Draft copy:
  - `browser.cap.members` "This plan has room for %d members. Move to a team plan to add more.";
  - `browser.cap.members_join` "This account is full on its plan. Ask an owner to move it to a team plan.";
  - `browser.cap.free_account` "You already own a free account, and each person can own one. Upgrade that account to create another, or ask an operator.";
  - `cli.` twins in lower case.

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestTeamLimitsFollowMembers(t *testing.T)     // operator community (seats 0); 12 members: RunningThings 60; remove 2: 50 (min 10)
  func TestSeatsPinTeamLimits(t *testing.T)          // seats 14 with 3 members: RunningThings 70
  func TestMembershipRiseReconvergesAndPublishes(t *testing.T) // community seats 0, 10 -> 11: revision+1, record republished, grace pass ran
  func TestMembershipFallStartsLapse(t *testing.T)   // operator community, 14 -> 11: LapseSince set, lapse cap states reset
  func TestMembershipNoLimitChangeWritesNothing(t *testing.T) // 4 -> 5 (billed 10 both): no bump, no publish
  func TestMembershipPublishFailureRetried(t *testing.T) // publish fails: published_revision < revision; the limits pass publishes
  func TestCLIMembershipTransition(t *testing.T)     // cmd/console member -remove on a live-counted community: revision bumped, LapseSince set
  func TestConcurrentInvitesRespectCap(t *testing.T) // personal max 3, 2 members, two invites in parallel: one created, one refused
  func TestConcurrentAcceptsRespectCap(t *testing.T) // personal, 2 members, two pending: parallel accepts: members 3, one refused, its invite still pending
  func TestAcceptRechecksInsideLock(t *testing.T)    // revoke lands while accept waits: accept refused as gone
  func TestMemberCapAtInvite(t *testing.T)           // personal 2 members + 1 pending: refused; community: allowed; sponsored: allowed
  func TestMemberCountExcludesInvitesAndServices(t *testing.T) // 2 members, 1 pending invite, 1 service credential: 2
  ```
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'TeamLimits|SeatsPin|Membership|CLIMembership|Concurrent(Invites|Accepts)|AcceptRechecks|MemberCap|MemberCount'` and `go test ./cmd/console/ -run Member`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** again, plus `go test ./internal/console/ -run 'AccountPlan|PlanLimits|Lapse|Invite|ClaimSQL'`. Expected: PASS.
- [ ] **Step 5: Commit** `console: seats on the plan row; every membership change goes through the plan transition under a member lock; member caps checked inside it (plans 6b)`.

### Task 4: Provider boundary, prepared requests and a payment-faithful fake

**Files:** `internal/billing/billing.go`, `recognise.go`, `billingtest/fake.go`, and their tests.

**Interfaces:**
- Produces:
  ```go
  // Item gains ItemID. Subscription gains PendingUpdate bool, PendingExpires time.Time, Collecting bool,
  // ProviderTime time.Time (the read's Date header); Renewing() = Live && !CancelAtPeriodEnd. Purchase gains Seats.
  type Proration string // ProrateNone | ProrateNow
  type ItemChange struct { ItemID, PriceID string; Quantity int64; Delete bool }
  type ChangeRequest struct { Subscription string; Items []ItemChange; Proration Proration; ProrationDate time.Time; IdempotencyKey string }
  type CheckoutItem struct { PriceID string; Quantity int64 }
  type CheckoutRequest struct {
      Customer, AccountSqid, IntentID, Book, Currency string
      Items                 []CheckoutItem
      SuccessURL, CancelURL string
      Coupon                string // the resolved coupon id, "" for none; never a flag (finding 4)
      ExpiresAt             time.Time
      IdempotencyKey        string
  }
  type CheckoutState string // open | complete | expired
  type CheckoutInfo struct { ID, URL, Subscription, Customer, IntentID string; State CheckoutState; ExpiresAt time.Time }
  // Prepared is a write exactly as the adapter will send it: opaque to the console, persisted before the first send,
  // resent only verbatim.
  type Prepared struct { Kind string; Method, Path string; Body []byte; Key string }
  type Result struct {
      Subscription *Subscription
      Checkout     *CheckoutInfo
      Customer     string
      Replayed     bool
      ProviderTime time.Time
  }
  type InvoiceQuantities struct { Invoice string; PeriodStart time.Time; ByPrice map[string]int64 }
  const MaxListPages = 10
  var (
      ErrPaymentFailed = errors.New("billing: payment failed")          // definite: declined, nothing applied
      ErrRefused       = errors.New("billing: request refused")         // definite: an executed or validation 4xx; nothing applied
      ErrNotExecuted   = errors.New("billing: request not executed")    // 429 or another pre-execution refusal: resend the same bytes (fact 2)
      ErrInFlight      = errors.New("billing: request still executing") // 409 on the same key: wait, then resend the same bytes (fact 3)
      ErrNoResponse    = errors.New("billing: no response")             // transport error or timeout: resend the same bytes inside the window (fact 4)
      ErrIndeterminate = errors.New("billing: outcome indeterminate")   // 5xx: cached; a resend returns it again (fact 5)
      ErrIncomplete    = errors.New("billing: list incomplete")         // more than MaxListPages pages
      ErrNoHouseCoupon = errors.New("billing: no house coupon configured")
  )
  type Provider interface {
      // 6a's methods (ParseEvent, Subscription, CheckoutSubscription, Check), with CustomerSubscriptions removed (Task 5), plus:
      PrepareCustomer(accountSqid, key string) (Prepared, error)
      PrepareCheckout(req CheckoutRequest) (Prepared, error)
      PrepareExpire(sessionID, key string) (Prepared, error)
      PrepareChange(req ChangeRequest) (Prepared, error)
      PrepareRenewal(subscription string, renew bool, key string) (Prepared, error)
      Send(ctx context.Context, p Prepared) (Result, error) // exactly one HTTP request; outcome classes as in Task 5
      LiveSubscriptions(ctx context.Context, customer string) ([]string, error)                       // exhaustive
      CustomerCheckouts(ctx context.Context, customer string, createdAfter time.Time) ([]CheckoutInfo, error) // exhaustive
      Checkout(ctx context.Context, sessionID string) (CheckoutInfo, error)
      RenewalInvoice(ctx context.Context, subscription string, periodStart time.Time) (InvoiceQuantities, error) // exhaustive invoice pages, then exhaustive line pages
      PortalURL(ctx context.Context, customer, returnURL, key string) (string, error)
  }
  func FindItem(sub *Subscription, prices PriceMap, kind, name string) (Item, bool)
  ```
- `Recognise`: a team plan item needs quantity `MinMembers` to `MaxTeamMembers`, and sets `Seats`. Other plan items need 1.
- **The Fake:**
  - `Prepare*` encodes a canonical JSON body; `Send` checks the key against the body (a mismatch is an idempotency error).
  - It models: `FailPayment`, `DeclineHard`, `PayPending`, `ExpirePending`, `FailBeforeDelivery`, `LoseNextResponse`, `CompleteLater(n)`, `Cached500Before`, `Cached500After`, `InFlight(n)`, `RateLimit`, `PruneKeysOlderThan`, `Replayed`.
  - `Renew(sub)` moves the period a year on, keeps the items, drops any pending update, and writes a renewal invoice of the items' quantities.
  - `ApplyAfterRenewal(key)` holds a sent request and applies it after the next `Renew`.
  - **Stripe-faithful paging** for every list (subscriptions, sessions, invoices, invoice lines): `limit` up to 100, `has_more`, `starting_after`, each page counted in `CallsBy`. `InvoiceReadFails(n)` fails the next `n` invoice reads.
  - **Crash hooks:** `CrashBeforeSend` (the console's send returns an injected crash before the Fake receives anything) and `CrashAfterSend` (the Fake applies, then the console crashes before recording). Tests restart the server on the same store.
  - `ProviderClock` (the time in every response's `Date`) is independent of the console's injected wall clock (`SetConsoleClock`) and of an injected monotonic source (`AdvanceMonotonic`); `HeaderlessTimeout` fails before headers; `PageSize`; Checkout sessions and races; `CallsBy` per method (the probe is counted as `ClockProbe`).

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestRecogniseTeamSeats(t *testing.T)
  func TestRecogniseTeamRefuses(t *testing.T)
  func TestFindItem(t *testing.T)
  func TestFakePreparedIdempotency(t *testing.T)  // same Prepared twice: stored result, Replayed; same key, other body: error
  func TestFakeCompleteLater(t *testing.T)
  func TestFakeCached500(t *testing.T)
  func TestFakeInFlightAndRateLimit(t *testing.T)
  func TestFakePrune(t *testing.T)
  func TestFakePendingPayLaterExpire(t *testing.T)
  func TestFakeFailBeforeDeliveryAndLostResponse(t *testing.T)
  func TestFakeRenewWritesInvoice(t *testing.T)
  func TestFakeApplyAfterRenewal(t *testing.T)
  func TestFakePagesLikeStripe(t *testing.T)      // 250 invoices: 3 pages with has_more and starting_after; 0: 1 page
  func TestFakeCrashHooks(t *testing.T)
  func TestFakePagingAndIncomplete(t *testing.T)
  func TestFakeCheckoutRaces(t *testing.T)
  ```
- [ ] **Step 2: Run** `go test ./internal/billing/... -run 'Recognise|FindItem|Fake'`. Expected: FAIL.
- [ ] **Step 3: Implement,** with adapter stubs.
- [ ] **Step 4: Run** again, plus `go build ./...`. Expected: PASS.
- [ ] **Step 5: Commit** `billing: prepared requests sent verbatim, outcome classes, exhaustive lists, renewal invoices, and a fake that models every unclear-outcome and renewal case (plans 6b)`.

### Task 5: Stripe adapter: prepare, send, classify; discovery; readiness

**Files:**
- `internal/billingstripe/client.go`, `customer.go`, `adapter.go`;
- `cmd/console/billing.go`;
- `internal/console/billingpass.go` (discovery).

**Interfaces:**
- **`Prepare*`** builds the complete form body, with keys sorted, so the same request always produces the same bytes. It includes:
  - mode, currency, line items by price id, `adaptive_pricing[enabled]=false`, `billing_address_collection=required`, `customer_update[address]=auto`, `automatic_tax[enabled]=true`, `expires_at`, success and cancel URLs;
  - `discounts[0][coupon]=<req.Coupon>` when set, otherwise `allow_promotion_codes=true`;
  - metadata on the session and on `subscription_data`;
  - for changes: items by id, price, quantity or deleted; `proration_behavior`; `payment_behavior=pending_if_incomplete` for `ProrateNow`; `proration_date` exactly as given;
  - for renewal: `cancel_at_period_end`;
  - for expiry: the session path;
  - for a customer: metadata only, no address.
- **`Send`** sends `Body` verbatim with `Idempotency-Key: Key`, as one HTTP request with no client retry. It decodes by `Kind`, and reports `Replayed` (`Idempotent-Replayed`) and `ProviderTime` (`Date`).
- **Outcome classes:**

  | Answer | Class |
  | --- | --- |
  | 2xx | success |
  | 402 or `card_error` | `ErrPaymentFailed` |
  | 409 with a same-key request still executing | `ErrInFlight` |
  | an idempotency parameter mismatch | a programming error: panic in tests; logged and the operation `unresolved` in production |
  | 429 | `ErrNotExecuted` |
  | other 4xx | `ErrRefused` |
  | 5xx | `ErrIndeterminate` |
  | transport error or timeout | `ErrNoResponse` |
- **The house coupon, from where it lives on main.** Today it is a client parameter, `CreateCheckoutParams.HouseCoupon` (`client.go:548`), sent as `discounts[0][coupon]` (`client.go:614`). `ProviderConfig` has no coupon field.
  - `CARLOS_STRIPE_HOUSE_COUPON` is read once into `BillingConfig.HouseCoupon` (console) and a new `ProviderConfig.HouseCoupon` (adapter, readiness only).
  - When the console creates an intent for a house account, it copies `BillingConfig.HouseCoupon` into `CheckoutRequest.Coupon`.
  - `PrepareCheckout` fills `CreateCheckoutParams.HouseCoupon` from `CheckoutRequest.Coupon` and encodes the body. The coupon id is therefore frozen in the `Prepared` bytes.
  - Readiness verifies `ProviderConfig.HouseCoupon`: valid, this mode, 100% off, no `amount_off`, `forever`, unrestricted.
- **Provider time.** `Client.do` calls `billing.ObserveDate(ctx, date)` for every HTTP response with a parseable `Date` header, whatever its status, empty lists included. The request-scoped recorder installed by the console (`billing.WithClock`) keeps it with a monotonic receipt reading. `Provider.ClockProbe(ctx)` GETs `/v1/prices/<first configured price id>`, returns nothing but feeds the recorder, and is counted as one request. The adapter may log the observed skew at debug level; nothing reads that log.
- **The portal check:** active; this mode; payment method update on; invoice history on; subscription update and cancel off; customer update off or limited to address, name and tax id.
- `LiveSubscriptions` and `CustomerCheckouts` page with `starting_after` over every status, up to 10 pages. `RenewalInvoice` lists the subscription's invoices with `billing_reason=subscription_cycle` and a period start equal to the one given, then pages its lines exhaustively.
- **Discovery is migrated:** 6a's `billingDiscoveryPass` calls `LiveSubscriptions`. On `ErrIncomplete` it logs and changes nothing; it is an observing net. `CustomerSubscriptions` is deleted.
- Configuration: `CARLOS_STRIPE_PORTAL_CONFIGURATION` (required, `bpc_`), `CARLOS_STRIPE_HOUSE_COUPON` (optional).

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestPrepareIsDeterministic(t *testing.T)     // same request twice: identical bytes; httptest captures exactly those bytes
  func TestPrepareCheckoutCarriesResolvedCoupon(t *testing.T)
  func TestSendVerbatimOneRequest(t *testing.T)     // 500 or timeout: one HTTP request, body equals Prepared.Body
  func TestOutcomeClasses(t *testing.T)             // one case per table row
  func TestReplayedAndProviderTime(t *testing.T)
  func TestObserveDateOnEveryResponse(t *testing.T)   // success, 4xx, 5xx, empty list: recorder fed; transport timeout before headers: not fed
  func TestClockProbeIsOnePriceGet(t *testing.T)      // GET /v1/prices/<first>; recorder fed; CallsBy[ClockProbe] == 1
  func TestLiveSubscriptionsPagesToCompletion(t *testing.T) // 200 ended + 1 active on page 3: 3 requests
  func TestLiveSubscriptionsEmptyListIsOneRequest(t *testing.T)
  func TestLiveSubscriptionsIncomplete(t *testing.T)
  func TestCustomerCheckoutsPages(t *testing.T)
  func TestRenewalInvoiceQuantities(t *testing.T)   // lines on two pages: summed by price
  func TestDiscoveryUsesExhaustiveList(t *testing.T)
  func TestCollectingOf(t *testing.T)
  func TestCheckRefusesUnlockedPortal(t *testing.T) // inactive; other mode; payment method update off; invoice history off; update on; cancel on; email allowed
  func TestCheckRefusesBadHouseCoupon(t *testing.T) // invalid; other mode; 50%; once; amount_off; restricted
  func TestBillingConfigPortalAndCoupon(t *testing.T)
  ```
- [ ] **Step 2: Run** `go test ./internal/billingstripe/ ./cmd/console/ ./internal/console/ -run 'Prepare|SendVerbatim|OutcomeClasses|ReplayedAnd|LiveSubscriptions|CustomerCheckouts|RenewalInvoice|DiscoveryUses|CollectingOf|CheckRefuses|BillingConfig'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** again, plus `GOOS=darwin go vet ./internal/billingstripe/`. Expected: PASS.
- [ ] **Step 5: Commit** `billingstripe: deterministic prepared requests sent verbatim, outcome classes, exhaustive lists and renewal invoices; discovery migrated; readiness for the locked portal and house coupon (plans 6b)`.

### Task 6: Billing state: seats, facts, intents, house, retirement

**Files:** `internal/console/billingstore.go`, `billingsync.go`, `store_gate.go`, and their tests.

**Interfaces:**
- Produces:
  ```go
  // billingAccount gains Plan; Seats (current team quantity); PaidSeats (the period's highest paid); Live, Collecting,
  // PendingUpdate; PendingExpires; SeatsCheckedAt; SeatDriftAt, SeatDriftMembers; CustomerAttempt int;
  // CustomerPrepared *billing.Prepared; CustomerFirstSentAt (provider time, Invariant 9).
  // planChange gains Seats (0 for non-team plans).
  func billingRenewing(b *billingAccount) bool // Live && !CancelAtPeriodEnd
  type checkoutIntent struct {
      AccountID                    int64
      ID, Session, URL             string
      Book, Plan, Currency         string
      Seats                        int
      Packs                        map[string]int
      Prepared                     billing.Prepared  // the create, exactly as sent
      ExpirePrepared               *billing.Prepared // set when an expiry is prepared
      State                        string            // intentCreating | intentOpen | intentCompleted | intentExpired | intentAbandoned
      CreatedAt, ExpiresAt, FirstSentAt, ReturnedAt, ResolvedAt time.Time
  }
  func intentTerminal(ci *checkoutIntent) bool
  func (s *Store) PutCheckoutIntent(ci checkoutIntent) error
  func (s *Store) CheckoutIntent(accountID int64) (*checkoutIntent, error)
  func (s *Store) CheckoutIntentBySession(session string) (*checkoutIntent, error)
  func (s *Store) NonTerminalCheckoutIntents(limit int) ([]checkoutIntent, error)
  func (s *Store) SetBillingHouse(accountID int64, on bool, by, note string, now time.Time) error
  func (s *Store) BillingHouse(accountID int64) (bool, error)
  func (s *Store) BeginRetirement(accountID int64, by string, now time.Time) error
  func (s *Store) EndRetirement(accountID int64) error
  func (s *Store) Retiring(accountID int64, now time.Time) (bool, error) // rows older than retirementTTL (1 h) are stale and cleared
  ```
- Schema (guarded `ALTER TABLE`s on `billing_accounts`; new tables `NonApp`):
  - `billing_accounts` gains `plan`, `seats`, `paid_seats`, `live`, `collecting`, `pending_update`, `pending_expires`, `seats_checked_at`, `seat_drift_at`, `seat_drift_members`, `customer_attempt`, `customer_prepared`, `customer_first_sent_at`.
  - `billing_checkout_intents(account_id INTEGER PRIMARY KEY, intent_id TEXT NOT NULL UNIQUE, session TEXT NOT NULL DEFAULT '', url TEXT NOT NULL DEFAULT '', book TEXT NOT NULL, plan TEXT NOT NULL, currency TEXT NOT NULL, seats INTEGER NOT NULL DEFAULT 0, packs TEXT NOT NULL DEFAULT '{}', prepared BLOB NOT NULL, expire_prepared BLOB, state TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, first_sent_at INTEGER NOT NULL DEFAULT 0, returned_at INTEGER NOT NULL DEFAULT 0, resolved_at INTEGER NOT NULL DEFAULT 0)`, with a partial unique index on `session` where non-empty.
  - `billing_house(account_id INTEGER PRIMARY KEY, set_by TEXT NOT NULL, note TEXT NOT NULL, set_at INTEGER NOT NULL)`.
  - `billing_retirements(account_id INTEGER PRIMARY KEY, started_by TEXT NOT NULL, started_at INTEGER NOT NULL)`.
  - `billing_restore_checks(op_id TEXT PRIMARY KEY, account_id INTEGER NOT NULL, subscription TEXT NOT NULL, period_end INTEGER NOT NULL, price TEXT NOT NULL, target INTEGER NOT NULL, state TEXT NOT NULL, baseline TEXT NOT NULL DEFAULT '', attempts INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, checked_at INTEGER NOT NULL DEFAULT 0)`. State is `open`, `clear` or `flagged`. It is classified `NonApp`: "an account's late-restore verification obligations; names no app".
- `decideBilling`:
  - copies the facts;
  - paid and recognised: `Next.Plan`, `Next.Seats`;
  - `PaidSeats = Purchase.Seats` on a new period, plan or subscription identity, else the max;
  - `planChange.Seats = PaidSeats`;
  - ended clears the team fields.

  All of it goes through 6a's `applyBillingPlan` → `SaveBillingSync`, one transaction.

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestDecideTeamSeatsHoldUntilRenewal(t *testing.T) // community 14 then 11 same period: Seats 14; raised to 12: 14; new period with 11: 11
  func TestDecideUpgradeResetsSeats(t *testing.T)   // personal -> business x 10 same period: PaidSeats 10
  func TestDecideNewSubscriptionClearsSeats(t *testing.T) // old sub ended with PaidSeats 20, new sub community x 10: PaidSeats 10
  func TestDecideSavesFacts(t *testing.T)
  func TestSyncSeatsGoThroughOneTransaction(t *testing.T) // a trigger failing the plan write: billing row and seats unchanged
  func TestDiscoveryThenSeats(t *testing.T)
  func TestPendingReplacementThenPayment(t *testing.T)
  func TestMissingClosureRacesSeatWrite(t *testing.T) // a hook between steps; both orders end consistent
  func TestCheckoutIntentRoundTrip(t *testing.T)    // Prepared bytes round-trip exactly
  func TestIntentTerminal(t *testing.T)
  func TestBillingHouseOnOff(t *testing.T)
  func TestRetirementRowsExpire(t *testing.T)       // Retiring true; after 1 h false and cleared
  func TestBillingRenewingUsesFacts(t *testing.T)
  ```
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'DecideTeam|DecideUpgrade|DecideNewSubscription|DecideSaves|SyncSeats|DiscoveryThenSeats|PendingReplacementThen|MissingClosureRaces|CheckoutIntent|IntentTerminal|BillingHouse|Retirement|BillingRenewing'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** again, plus `go test ./internal/console/ -run 'Decide|Sync|BillingWebhook|BillingSyncPass|ClaimSQL'`. Expected: PASS.
- [ ] **Step 5: Commit** `console: billing keeps team seats, provider facts and prepared requests through 6a's one transaction; intents, house and retirement rows (plans 6b)`.

### Task 7: The billing hold, operations, finality, recovery and late-restore obligations

**Files:**
- Create: `internal/console/billinghold.go`, `billingops.go`, `billinglate.go`, their tests, and `billinglint_test.go`.
- Modify:
  - `billingsync.go`: lookup → `holdBilling` → `syncSubscriptionLocked`; `endMissingSubscriptionLocked` takes the `billingHold`; after each `applyBillingRead`, `settleOpsLocked` (which first adopts orphaned `sending` rows), then `restoreCheckLocked` for every open obligation of the subscription;
  - `billingpass.go`: readiness backoff, and operation observation (reads and problems only);
  - `server.go`: `POST /a/{sqid}/billing/confirm`;
  - `store_gate.go` (`billing_operations`);
  - `billingstore.go` (problem reasons `operation_unresolved`, `restore_after_renewal`);
  - `apibilling.go`: a new `closeBillingProblem` wrapper takes `holdBilling` and calls `closeBillingProblemLocked(h, ...)`, which no longer locks; plus the `operation_unresolved` close branch;
  - `billingstore.go`: `openBillingProblemTx`, `FlagRestoreCheck`, `StallRestoreCheck`;
  - `internal/billing/clock.go` (new): `WithClock`, `ObserveDate`, the recorder;
  - the claim entries.

**Interfaces:**
- Produces:
  ```go
  type billingHold struct{ sqid string }
  func (s *Server) holdBilling(sqid string) (billingHold, func())
  func (s *Server) syncSubscriptionLocked(h billingHold, ctx context.Context, acct *Account, subscriptionID string, now time.Time) error
  func (s *Server) refreshLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (*billingAccount, *billing.Subscription, error)
  func (s *Server) allowanceLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (*billingAccount, *billing.Subscription, billing.Purchase, error)
  const (restoreMargin = 25 * time.Hour; resendLifetime = 22 * time.Hour; periodMargin = time.Hour; observationMaxAge = 60 * time.Second; handlerRetries = 3)
  // package billing (clock.go):
  type ClockRecorder struct { /* last Date, monotonic receipt reading; injectable monotonic source for tests */ }
  func WithClock(ctx context.Context, r *ClockRecorder) context.Context
  func ObserveDate(ctx context.Context, date time.Time)          // called by the adapter on every response with a Date header
  func (r *ClockRecorder) Now() (time.Time, error)                // date + monotonic elapsed; errNoProviderTime past observationMaxAge
  // package console:
  func (s *Server) providerNow(ctx context.Context) (time.Time, error) // the recorder, else one ClockProbe, else errNoProviderTime
  const (opSending = "sending"; opUnresolved = "unresolved"; opPending = "pending"; opApplied = "applied"; opFailed = "failed"; opAbandoned = "abandoned")
  func opOutstanding(state string) bool // sending | unresolved | pending (Invariant 7)
  type billingOp struct {
      ID, Subscription, Kind string // opPack | opPlan | opSeat | opRestore | opRenewal
      AccountID              int64
      PeriodEnd              time.Time
      Target                 opTarget         // what a read must show: item price -> quantity, or CancelAtPeriodEnd
      Prepared               billing.Prepared // exact; never edited
      InviteToken            string           // opSeat / opRestore for one join
      AuthorisedBy           string           // the invite token whose authorisation an opSeat consumes
      State                  string
      Indeterminate          bool
      FirstSentAt, LastSentAt, SettledAt time.Time
  }
  func (op billingOp) resendUntil() time.Time // provider time: min(FirstSentAt+resendLifetime, PeriodEnd-periodMargin)
  func (s *Store) BeginBillingOp(op billingOp) error         // ErrOpOutstanding when an opOutstanding row holds the subscription
  func (s *Store) MarkOpApplied(opID string, now time.Time) error // the only route to applied; consumes AuthorisedBy in the same transaction
  func (s *Store) PutBillingOpState(opID, state string, indeterminate bool, now time.Time) error
  func (s *Store) LatestOpForInvite(token string) (*billingOp, error)
  func quantityPlan(current, target, paidHighest int64) (restoreTo, chargeTo int64)
  func (s *Server) sendOpLocked(h billingHold, ctx context.Context, op billingOp, now time.Time) (opOutcome, *billing.Subscription, error)
  func (s *Server) finishOpLocked(h billingHold, ctx context.Context, acct *Account, op *billingOp, now time.Time) (opOutcome, error)
  func (s *Server) settleOpsLocked(h billingHold, acct *Account, sub *billing.Subscription, now time.Time) error
  type resendState struct { State string; Indeterminate bool; FirstSent, ResendUntil time.Time; ContextCurrent bool; Restore bool; PeriodEnd time.Time }
  func recoveryEligible(r resendState, providerNow time.Time) (bool, string) // Invariant 8; the only resend gate; all times provider time
  func (s *Store) AdoptOrphanedSending(opID string, now time.Time) error // sending -> unresolved, in the read's transaction
  func (s *Store) OpenRestoreChecks(subscription string) ([]restoreCheck, error)
  func (s *Store) OpenRestoreChecksAll(limit int) ([]restoreCheck, error)
  func (s *Store) PutRestoreCheck(c restoreCheck) error // open or clear only
  // FlagRestoreCheck sets the obligation flagged and opens restore_after_renewal through openBillingProblemTx, in one
  // transaction (finding 1). StallRestoreCheck records stalled_at and opens restore_check_stalled the same way, leaving it open.
  func (s *Store) FlagRestoreCheck(opID, detail string, now time.Time) error
  func (s *Store) StallRestoreCheck(opID string, providerNow time.Time) error // called only when providerNow > PeriodEnd + 7 d
  func openBillingProblemTx(e sqlExecer, accountID int64, subscription, reason, detail string, now time.Time) (bool, error)
  func (s *Server) restoreCheckLocked(h billingHold, ctx context.Context, acct *Account, sub *billing.Subscription, now time.Time) error // every open obligation of sub
  func (s *Server) handleBillingConfirm(w http.ResponseWriter, r *http.Request)
  func billingCheckDelay(failures int) time.Duration
  ```
- **`sendOpLocked`:**
  1. `BeginBillingOp` (`sending`, with `Prepared`, and `FirstSentAt = providerNow` from the read that precedes it in this request; with no provider time, nothing is written or sent and the request answers `change.clock`).
  2. `Send`.
  3. On `ErrNoResponse`, `ErrInFlight` or `ErrNotExecuted`, up to `handlerRetries` times (backoff 1, 2, 4 s): read the subscription, which settles on positive evidence, then `Send` the same `Prepared` again, only if `recoveryEligible`.
  4. Record the outcome:
     - success at the target: `MarkOpApplied`;
     - success with `PendingUpdate`: `pending`;
     - `ErrPaymentFailed` or `ErrRefused`: `failed`;
     - `ErrIndeterminate`: `unresolved` with `Indeterminate` set;
     - otherwise: `unresolved`.
- **`finishOpLocked`** runs only in a user's request, for an op in `sending` or `unresolved` (an orphaned `sending` row is adopted as `unresolved` first):
  1. Read, then settle. Target visible: `MarkOpApplied`. `PendingUpdate`: `pending`.
  2. If `recoveryEligible(r, providerNow)` is false (indeterminate, past the provider-time window, no provider time, or an invite no longer pending): no send.
  3. Otherwise send the same `Prepared` once, and record the outcome as above.
- **`settleOpsLocked`** uses positive evidence only:
  - target visible: `MarkOpApplied`;
  - `PendingUpdate`: `pending`;
  - a `pending` op whose `PendingUpdate` is gone and whose target is unmet: `abandoned` (fact 8);
  - otherwise unchanged. A negative read never abandons an unresolved op.
- **`restoreCheckLocked`** (Risks R1), for each open obligation of the subscription:
  1. If the restore's operation is terminal and proved in its own period (applied with `PeriodEnd` equal to the obligation's), or proved never executed: `clear`.
  2. If the read's `PeriodEnd` still equals the obligation's: nothing to do yet.
  3. Otherwise, with no baseline stored: `RenewalInvoice(sub, obligation.PeriodEnd)`. On success, store the baseline. On failure (`ErrIncomplete`, any error), `attempts++` and `last_error`, and stay `open`.
  4. With a baseline: an item quantity above it, not explained by an `applied` op sent in the new period, is `FlagRestoreCheck`, one transaction for the flag and the problem. Otherwise, if the operation is terminal, `clear`; if not, stay `open`.
  5. `providerNow` (the recorder or one probe) past `obligation.PeriodEnd + 7 d`: `StallRestoreCheck`. With no provider time, the stall is decided at the next observation; nothing else waits on it.

  It writes nothing to the provider.
- **The observation pass:**
  - for each outstanding op, and for each subscription with an open restore obligation (`OpenRestoreChecksAll`): `holdBilling` and `syncSubscriptionLocked`. That adopts orphaned `sending` rows, settles on positive evidence, and runs `restoreCheckLocked`;
  - opens `operation_unresolved` for an op in `sending` or `unresolved` that `recoveryEligible` says can never become eligible again (indeterminate, or past its window);
  - never for `pending`;
  - **0 writes.**
- **The `operation_unresolved` close**, under the hold, after a fresh read:
  - target visible: `MarkOpApplied`, then close;
  - otherwise a note with `executed` or `not-executed` from the Dashboard request log. `executed` without the target visible is a 409. `not-executed` records `abandoned`.
- **Multi-step changes:**
  - a charge is computed only from a definite `applied` restore response in the same request;
  - the item id comes from that response;
  - the period must match.

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestBillingLockedHelpersNeverLock(t *testing.T)   // scope: billing files' *Locked + any func taking billingHold; names closeBillingProblemLocked and
                                                          // endMissingSubscriptionLocked; a planted billing-file fooLocked without billingHold fails; ensureLocked ignored
  func TestConsoleBillingHasNoProviderWords(t *testing.T)
  func TestOpOutstandingMatchesIndex(t *testing.T)       // the partial index's state list == opOutstanding's set
  func TestSyncSubscriptionLockedSharesTheLock(t *testing.T)
  func TestRefreshHasNoPeriodCheck(t *testing.T)
  func TestAllowanceAppliesDelayedRenewal(t *testing.T)
  func TestAllowanceRefusesEndedOrMismatched(t *testing.T)
  func TestQuantityPlan(t *testing.T)                    // (1,3,1) charge 3; (1,3,3) restore 3; (1,4,3) restore 3 charge 4; (0,4,3) restore 3 charge 4; (2,2,5) none
  func TestPreparedPersistedBeforeSend(t *testing.T)
  func TestHandlerRetryReadsThenResendsVerbatim(t *testing.T) // ErrNoResponse then success: CallsBy == 1 send + 1 read + 1 send; same bytes; Replayed
  func TestTimeoutStillProcessingIsNotReleasedByANegativeRead(t *testing.T)
  func TestInFlightWaitsAndResends(t *testing.T)
  func TestRateLimitResends(t *testing.T)
  func TestCached500GoesToTheOperator(t *testing.T)
  func TestCached500LaterSeenApplied(t *testing.T)
  func TestWindowClosesToOperator(t *testing.T)
  func TestNoResendAfterKeyLifetime(t *testing.T)
  func TestNoResendAfterPeriodMargin(t *testing.T)
  func TestNoProviderTimeNoSend(t *testing.T)            // the read and the probe both headerless: nothing sent; the op stays unresolved
  func TestPendingNeverEscalates(t *testing.T)
  func TestPendingExpiryAbandons(t *testing.T)
  func TestOperatorCloseNeedsEvidence(t *testing.T)
  func TestOneOutstandingPerSubscription(t *testing.T)
  func TestReorderedWebhooksSettleOnce(t *testing.T)
  func TestRecoveryEligibleIsTheOnlyGate(t *testing.T)   // AST: every Send call site for a resend is guarded by recoveryEligible
  func TestCrashBeforeSendRecovered(t *testing.T)        // CrashBeforeSend: row sending, Fake saw nothing; restart; pass: adopted as unresolved, no write;
                                                          // Confirm now: read, then the same bytes once; applied; CallsBy writes == 1
  func TestCrashAfterSendRecovered(t *testing.T)         // CrashAfterSend: Fake applied, row sending; restart; Confirm now: the read shows the target: applied, no resend
  func TestOrphanedSendingEscalates(t *testing.T)        // CrashBeforeSend, no user returns; past the window: the pass opens operation_unresolved
  func TestRestoreCheckClearsWhenAppliedInPeriod(t *testing.T) // definite response in P1: obligation clear at once; no invoice read
  func TestLateRestoreDetected(t *testing.T)             // restore held by ApplyAfterRenewal; Renew; observe: quantities match the invoice, obligation open;
                                                          // delayed apply; observe: flagged, restore_after_renewal; CallsBy: one invoice lookup I(v,l); writes == the original send
  func TestRestoreCheckSurvivesInvoiceReadFailure(t *testing.T) // InvoiceReadFails(2): open, attempts 2; third observation reads, flags
  func TestRestoreCheckSurvivesCrashAfterSync(t *testing.T) // crash after applyBillingRead saved P2, before the check; restart; the pass finds the open obligation and checks it
  func TestRestoreCheckBaselineIgnoresLaterInvoices(t *testing.T) // a proration invoice after the renewal: the stored baseline is used
  func TestRestoreCheckStalls(t *testing.T)              // invoice reads fail; at provider PeriodEnd + 7 d + 1 m: restore_check_stalled; obligation still open
  func TestRestoreStallUsesProviderTime(t *testing.T)    // invoice reads keep failing; console wall clock 14 days behind: stall opens at provider PeriodEnd + 7 d, not later;
                                                          // a second account with the console clock 14 days ahead: no stall before provider PeriodEnd + 7 d;
                                                          // clock corrected and console restarted mid-way: the deadline does not move
  func TestHeaderlessReadCostsOneProbe(t *testing.T)     // op recovery: the subscription read has no Date; providerNow probes; resend: CallsBy == {Subscription: 1, ClockProbe: 1, Send: 1}
  func TestStaleObservationCostsOneProbe(t *testing.T)   // in-handler retry after AdvanceMonotonic(61s): each retry's read then probe; counts per the budget's probed retry form
  func TestFailedProbeSendsNothing(t *testing.T)         // the read is headerless and the probe fails: CallsBy == {Subscription: 1, ClockProbe: 1}, no Send; op stays unresolved
  func TestPassSharesAFreshObservation(t *testing.T)    // headerless reads; three decisions on one account within 60 s of one probe: CallsBy[ClockProbe] == 1
  func TestPassProbesAgainAfterExpiry(t *testing.T)     // two restore obligations; the second's invoice pages are headerless and AdvanceMonotonic(10s) each for 7 pages:
                                                          // its stall decision finds the observation 70 s old and probes again: CallsBy[ClockProbe] == 2
  func TestFlagAndProblemCommitTogether(t *testing.T)    // a SQLite trigger fails the problem insert: obligation still open, no problem; restart; next observation:
                                                          // flagged and restore_after_renewal together
  func TestFirstSendUnderSkewThenLateRecoveryRefused(t *testing.T) // console wall clock 3 h ahead; renewal op first sent (FirstSentAt from the provider Date, correct);
                                                               // the wall clock corrected; restart; the provider clock advances 24.5 h; Confirm now: the read gives providerNow,
                                                               // FirstSentAt + 22 h has passed: no resend (CallsBy writes == 1), the pass opens operation_unresolved
  func TestFirstSendUnderSkewRecoveryInsideWindow(t *testing.T) // the same skew, recovery at provider + 21 h: resend allowed; console clock irrelevant both ways
  func TestQuietCustomerRecoveryUsesProbe(t *testing.T)  // first purchase: customer create times out before headers; 11 quiet minutes, no restart; Checkout POST:
                                                          // no customer, so no list read; recorder empty: one ClockProbe, then the same bytes once; bound;
                                                          // CallsBy == {ClockProbe: 1, Send: 2}
  func TestHeaderlessTimeoutRecoveredThroughProbe(t *testing.T) // customer create times out before headers; Confirm now 2 min later (observation > 60 s old): probe, resend, bound
  func TestObservationOlderThan60sIsNotUsed(t *testing.T)   // AdvanceMonotonic(61s) after the last read: providerNow probes
  func TestRestoreNeedsProviderTime(t *testing.T)          // a restore whose read has no Date and whose probe fails: change.clock, no send
  func TestExpiresAtAndProrationDateUseProviderTime(t *testing.T) // console wall clock 3 h off: expires_at == providerNow + 1 h; proration_date == providerNow
  func TestLateRestoreNotFlaggedWhenBilled(t *testing.T) // restore applied in P1: renewal invoice bills it: clear
  func TestPassesNeverWrite(t *testing.T)
  func TestReadinessBackoff(t *testing.T)
  ```
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'BillingLockedHelpers|ConsoleBillingHasNo|OpOutstanding|RecoveryEligible|FlagAndProblem|RestoreStallUses|HeaderlessReadCosts|StaleObservationCosts|FailedProbe|PassSharesAFresh|PassProbesAgain|FirstSendUnderSkew|QuietCustomerRecovery|HeaderlessTimeoutRecovered|ObservationOlder|RestoreNeedsProviderTime|ExpiresAtAndProration|NoProviderTime|Crash(Before|After)Send|OrphanedSending|RestoreCheck|SyncSubscriptionLocked|Refresh|Allowance|QuantityPlan|PreparedPersisted|HandlerRetry|TimeoutStillProcessing|InFlight|RateLimit|Cached500|WindowCloses|NoResend|Pending(Never|Expiry)|OperatorClose|OneOutstanding|ReorderedWebhooks|LateRestore|PassesNeverWrite|ReadinessBackoff'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** again, plus the sync, webhook, pass, missing and claim suites. Expected: PASS.
- [ ] **Step 5: Commit** `console: operations as prepared requests resolved by Stripe's idempotent result or a positive read; one outstanding predicate and one recovery gate; orphaned sends recovered; durable late-restore obligations; passes only read (plans 6b)`.

### Task 8: The billing page and the upgrade entry

**Files:**
- Create: `internal/console/billingpage.go`, `billingpage_copy.go`, `templates/billing.html`, `templates/billing_pick.html`, `billingpage_test.go`.
- Modify:
  - `server.go`: the routes, plus `page.Billing *billingView`, `page.BillingPick []Account` and `page.BillingNav bool` (set in `accountPage` when billing is configured);
  - `templates/layout.html`: the nav link;
  - claim entries: `route GET /upgrade` and `route GET /a/{sqid}/billing` as `claimRead`, with probes.

**Interfaces:**
- Produces:
  ```go
  type billingPageInput struct {
      Row        *AccountPlanRow
      Billing    *billingAccount
      Intent     *checkoutIntent
      Op         *billingOp // the outstanding operation, nil for none
      Problems   []string   // open problem reasons
      Retiring, Ready, Owner bool
      Now        time.Time
  }
  type billingPageState struct { Notice string; Offered []string } // button keys, in display order
  func decideBillingPage(in billingPageInput) billingPageState
  func (s *Server) requestCountry(r *http.Request) string // GeoIP ISO alpha-2 of s.clientIP(r), "" for none
  func currencyQuery(raw string, book *plans.PriceBook) (code string, refused bool, shown string)
  func (s *Server) handleBilling(w http.ResponseWriter, r *http.Request)
  func (s *Server) handleUpgrade(w http.ResponseWriter, r *http.Request)
  ```
- `decideBillingPage`, first match. Members get the notice plus `notice.owners_only` where an owner would act. Terminal intents are ignored.

  | Condition | Notice | Offered (owners) |
  | --- | --- | --- |
  | not ready | `notice.not_ready` | nothing |
  | retiring | `notice.retiring` | nothing |
  | `seats_unpaid` | `notice.seats_unpaid` | portal |
  | `operation_unresolved` | `notice.unresolved` | portal |
  | `restore_after_renewal` or another problem | `notice.problem` | portal if bound |
  | operator or sponsored row | `notice.operator_plan` | nothing |
  | op `unresolved` | `notice.confirming` | confirm, portal |
  | op `pending`, or `PendingUpdate` | `notice.pending_payment` | portal |
  | intent `open`, not live | `notice.checkout_open` | continue, start over, portal if bound |
  | intent `creating`, not live | `notice.settling` | confirm |
  | not `Live` | none | buy |
  | pending state | `notice.settling` | nothing |
  | `Collecting` | `notice.past_due` | portal |
  | `CancelAtPeriodEnd` | `notice.ending` | resume, portal |
  | seat drift | `notice.seat_drift` | match seats, change, stop, portal |
  | paid | none | change, stop, portal |
- The page shows the plan name, the packs with quantities, "members N, paid for M" on a team plan, the currency, and the renewal or end date (`2 January 2006`, UTC).
  - **Buy:** the paid plans with yearly prices (team: per member, for at least 10, and today's total at `Billed(MemberCount)`), a quantity input per offered pack (0 to `MaxQuantity`), and the currency radios.
  - **Change:** pack quantities, and upgrade buttons per Call 4.
- **Currencies:**
  - an absent query `currency` preselects `ChooseCurrency("", requestCountry(r))`;
  - a sold code preselects it;
  - anything else (upper case, `usd1`, `<script>`) shows `currency.refused` with the value only when `currencyQuery` returns a safe `shown` (`^[a-z0-9]{1,8}$` after case folding), else `currency.refused_unshown`, with nothing preselected;
  - an account with a fixed currency (from any earlier subscription) shows it as text with a hidden field and no radios; a different explicit value shows `currency.fixed`.
- **`/upgrade` contract** (Call 1), the URL the pricing page links to:
  - `GET /upgrade?plan=<plan>&currency=<currency>`, both optional.
  - `plan` is kept if it is a paid catalog plan. `currency` is kept as given if it matches `^[A-Za-z0-9]{1,8}$`; any other non-empty value becomes `invalid`.
  - Billing off: 404.
  - Signed out: 303 to `/?next=` + `url.QueryEscape("/upgrade?" + kept.Encode())`. The front door's form serves sign-in and sign-up, and `finishSignin` returns through `safeNext` after minting the account.
  - Signed in: own one, 303 to `/a/<sqid>/billing?` + kept; own several, `billing_pick`, most recent first; own none, `renderMessage(200, upgrade.not_owner_title, upgrade.not_owner)`.
- Draft copy (`billingCopy`):

  | key | draft |
  | --- | --- |
  | `page.title` | Billing |
  | `notice.not_ready` | Billing isn't available right now. Try again in a few minutes. |
  | `notice.retiring` | This account is being deleted, so nothing can be bought or changed. |
  | `notice.problem` | We're checking this purchase. Your plan hasn't changed yet, and nothing more will be charged. |
  | `notice.seats_unpaid` | This account has more members than it pays for. Remove members, or ask an operator. |
  | `notice.unresolved` | We couldn't confirm a recent change, and someone is checking it. Nothing more will be charged. |
  | `notice.operator_plan` | An operator set this account's plan, so there's nothing to buy here. |
  | `notice.confirming` | We're confirming a recent change. Nothing more will be charged. |
  | `notice.settling` | We're confirming your payment. This page shows your new plan once it's done. |
  | `notice.pending_payment` | A change is waiting for payment. Pay it from Payment and invoices, or it's dropped after a day. |
  | `notice.checkout_open` | Your payment page is still open. |
  | `notice.past_due` | Your last payment didn't go through. Update your card in Payment and invoices. Your plan stays while we retry. |
  | `notice.ending` | Your plan ends on %s. After that the account moves to the free plan. |
  | `notice.seat_drift` | Your next renewal bills %d seats for %d members. |
  | `notice.owners_only` | Only an owner of this account can change its plan. |
  | `currency.refused` / `currency.refused_unshown` | We don't sell in %q. Choose usd, eur or gbp. / We don't sell in that currency. Choose usd, eur or gbp. |
  | `currency.fixed` | This account pays in %s. To change that, ask an operator. |
  | `buy.title` / `buy.button` | Choose a plan / Continue to payment |
  | `team.price` / `team.members` | %s per member a year, for at least %d members / %d members, paid for %d |
  | `renews` | Renews on %s |
  | `button.confirm` / `button.continue` / `button.start_over` / `button.match_seats` / `button.portal` | Confirm now / Continue to payment / Start over / Match seats to members / Payment and invoices |
  | `upgrade.not_owner_title` / `upgrade.not_owner` | Only owners can upgrade / Only an owner of an account can upgrade it. Create an account of your own to choose a plan. |
  | `pick.title` | Which account? |

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestDecideBillingPage(t *testing.T)        // every row; member vs owner; terminal intents ignored
  func TestBillingPageOffAndGate(t *testing.T)    // billing nil 404; non-member 404; member no forms; owner free: buy with three plans
  func TestBillingPageCurrencyRefusals(t *testing.T) // GeoIP DE: eur; gbp: gbp; jpy shown "jpy"; USD shown "usd"; usd1 shown "usd1"; <script>: unshown, no "<script" in the body
  func TestBillingPageFixedCurrency(t *testing.T)
  func TestBillingPageTeamTotals(t *testing.T)    // 4 members: community 6000; 12: 7200
  func TestUpgradeEntry(t *testing.T)             // next local and escaped; plan=../x dropped; currency=<script> becomes invalid; owner of one, two, none; billing nil 404; hostile next variants
  func TestUpgradeAfterSignupLandsOnBilling(t *testing.T)
  ```
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'DecideBillingPage|BillingPage|UpgradeEntry|UpgradeAfterSignup'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** again, plus the claim suite (niced). Expected: PASS.
- [ ] **Step 5: Commit** `console: billing page from neutral facts, with continue, confirm and match-seats actions, and the /upgrade entry (plans 6b)`.

### Task 9: Checkout: start, continue, start over, return

**Files:**
- `internal/console/billingcheckout.go` and its test;
- routes `POST /a/{sqid}/billing/checkout`, `GET /a/{sqid}/billing/continue`, `GET /a/{sqid}/billing/done`;
- `billingpass.go` (intent observation, reads only);
- `billingwebhook.go` (`EventCheckout` observes its intent);
- the claim entries.

**Interfaces:**
- Produces:
  ```go
  const checkoutLifetime = time.Hour
  func (s *Server) ensureCustomerLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) (string, error)
  func (s *Server) createSessionLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, now time.Time) error
  func (s *Server) observeIntentLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, now time.Time) error // reads only
  func (s *Server) replaceIntentLocked(h billingHold, ctx context.Context, acct *Account, ci *checkoutIntent, now time.Time) error // Start over or retirement only
  func (s *Server) handleBillingCheckout(w http.ResponseWriter, r *http.Request)
  func (s *Server) handleBillingContinue(w http.ResponseWriter, r *http.Request)
  func (s *Server) handleBillingDone(w http.ResponseWriter, r *http.Request)
  func (s *Server) billingIntentPass(ctx context.Context, now time.Time)
  ```
- **The customer:**
  1. The first attempt prepares `PrepareCustomer(sqid, "customer:<sqid>:1")` and stores it on the billing row with `CustomerFirstSentAt = providerNow` (the recorder, else one `ClockProbe`) before sending. With no provider time, nothing is sent.
  2. No response, 409 or 429: the handler retries (a read is not possible for a customer, so the resend is the check) while `recoveryEligible(r, providerNow)` (provider-time window `CustomerFirstSentAt + 22 h`). There is no customer id to read, so `providerNow` comes from the recorder (any response in the last 60 s of this request) or one `ClockProbe`. `CustomerFirstSentAt` itself was stamped the same way before the first send. A later Checkout request finishes it the same way. A crash leaves the attempt recorded with `CustomerFirstSentAt` set and no customer bound, so it is recovered exactly as a no-response.
  3. A cached 5xx or a closed window: `CustomerAttempt++` with a new key (Risks R3). Only a definite answer is bound.
- **The Checkout create:**
  1. The intent is put with its `Prepared`: every parameter resolved, including the coupon id from `BillingConfig.HouseCoupon` at that moment for a house account, URLs, and `expires_at = providerNow + checkoutLifetime` (provider time, so a wrong console clock cannot make Stripe refuse or mis-time it).
  2. Send, with handler retries: an exhaustive `CustomerCheckouts` read looking for the intent id, then the same bytes, while `recoveryEligible(r, providerNow)` (provider-time window `min(FirstSentAt + 22 h, ExpiresAt)`, context: not expired). The `CustomerCheckouts` read supplies `providerNow`. A crash leaves the intent `creating` with `FirstSentAt` set, which is recovered the same way by the next owner request.
  3. Success: open. `ErrRefused`: abandoned. Otherwise it stays creating, and the page offers confirm.
  4. When indeterminate or out of the window, observe `CustomerCheckouts` by intent id: found, record it; not found, abandoned (Invariant 1's stated exception, Risks R2).
- **Expiry** (Start over and retirement only): `PrepareExpire(session, "expire:<intent id>")` is stored on the intent. Send, with retries. The session's state from a read decides: expired, or complete (then sync it, completed).
- **Checkout POST:**
  1. Owner, CSRF, ready; parse; `currencyQuery`.
  2. `holdBilling`.
  3. Refuse when retiring, on an operator or sponsored row, on a problem, or on a currency mismatch.
  4. `refreshLocked`; refuse if the recorded subscription is `Live`.
  5. `LiveSubscriptions` (exhaustive): live means sync, then refuse; `ErrIncomplete` refuses.
  6. A non-terminal prior intent:
     - `creating`: finish its create;
     - `open`: observe it;
     - completed: refuse;
     - same request and open: 303 to its URL;
     - Start over or a different request: `replaceIntentLocked`.
  7. `ensureCustomerLocked`, then put and create the new intent.
- **Continue (GET):** owner. A session read: open and `ExpiresAt > providerNow + 5 min` (the read's provider time) gives a 303 to its URL; otherwise a flash and back.
- **Done:** owner; the intent named by the session; mark returned; observe; then 303.
- **The pass:** open intents get a session read; creating intents past `ExpiresAt` get a `CustomerCheckouts` read. **0 writes.**
- Draft copy:
  - `checkout.already` "This account already has a paid plan, or a payment is finishing. Check back in a minute.";
  - `checkout.failed` "We couldn't start the payment. Try again in a minute.";
  - `checkout.uncertain` "We couldn't confirm the payment page was created. Use Confirm now, or try again in a few minutes.";
  - `checkout.done` "You're on %s.";
  - `checkout.expired` "That payment page has expired. Start again.";
  - `billing.retiring` "This account is being deleted.".

- [ ] **Step 1: Write the failing tests** (asserting `CallsBy`, reads included)
  ```go
  func TestCheckoutStartsSession(t *testing.T)
  func TestCheckoutTeamSeats(t *testing.T)                 // 4 members: qty 10; 13: 13
  func TestCheckoutContinueSameRequest(t *testing.T)
  func TestCheckoutStartOverReplaces(t *testing.T)
  func TestCheckoutExpiryLosesToCompletion(t *testing.T)
  func TestCheckoutAfterCancellationWithOldRecorded(t *testing.T)
  func TestCheckoutRefusesScheduledCancellation(t *testing.T)
  func TestCheckoutSeesLiveSubscriptionOnPageTwo(t *testing.T)
  func TestCheckoutRefusesIncompleteList(t *testing.T)
  func TestLostCreateResentInHandler(t *testing.T)
  func TestLostCreateContinuedFromThePage(t *testing.T)    // create unresolved; page Confirm resolves to open; page Continue; GET continue 303; one session
  func TestCheckoutResendBytesSurviveConfigChange(t *testing.T) // house intent with coupon A; LoseNextResponse; config to coupon B; Confirm now:
                                                                 // the adapter's captured HTTP body equals the first send's byte for byte; one session
  func TestCreateCached500ObservedByIntentID(t *testing.T)
  func TestCreateWindowClosedNotFoundAbandoned(t *testing.T)
  func TestCustomerCreateNoResponseResent(t *testing.T)
  func TestCustomerCreateCached500NewAttempt(t *testing.T)
  func TestCreateRetryCountsSessionPages(t *testing.T)     // 250 sessions since the intent, 2 retries: 1 + 2 x (3 + 1) == 9 requests
  func TestCustomerRetryCountsNoRead(t *testing.T)         // 3 retries: 4 requests
  func TestCreateCrashRecovered(t *testing.T)              // CrashAfterSend on the create; restart; Confirm now: found by intent id, open; no resend
  func TestExpiryNoResponseResent(t *testing.T)
  func TestPassRightAfterCheckoutKeepsSession(t *testing.T)
  func TestPassObservesCompletedIntent(t *testing.T)
  func TestCompletedIntentDoesNotBlockNextPurchase(t *testing.T)
  func TestCheckoutRefusesOperatorRows(t *testing.T)
  func TestCheckoutNotReadyStartsNothing(t *testing.T)
  func TestCheckoutHouseWithoutCoupon(t *testing.T)        // house account, no coupon configured: checkout.failed, nothing prepared or sent
  func TestCheckoutCurrencyRules(t *testing.T)
  func TestCheckoutDoneSyncs(t *testing.T)
  func TestCheckoutDoneSettling(t *testing.T)
  ```
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'Checkout|LostCreate|CreateCached|CreateWindow|CustomerCreate|ExpiryNoResponse|PassRightAfter|PassObserves|CompletedIntent'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** again, plus the claim suite. Expected: PASS.
- [ ] **Step 5: Commit** `console: Checkout with prepared customer, create and expiry requests resent verbatim; continue and start over from the page; passes only observe (plans 6b)`.

### Task 10: Pack changes, plan upgrades and renewal

**Files:** `internal/console/billingchange.go` and its test; the change and renewal routes; the claim entries.

**Interfaces:** `prorateEstimate(annualMinor, qty int64, now, periodEnd time.Time) int64`, `handleBillingChange`, `handleBillingRenewal`.

- **Change:**
  1. Owner, CSRF, and `requireFreshAuth` for a confirmed charge, before the hold.
  2. `holdBilling`. Refuse when retiring, on a problem, or on a row that isn't billing-owned.
  3. For each outstanding op on the subscription, `finishOpLocked`. Still outstanding: `change.outstanding`.
  4. `allowanceLocked`.
  5. **pack:** `quantityPlan(current, target, PaidPacks[name])`:
     - a reduction is one `opPack` with `ProrateNone`;
     - a restore needs `PeriodEnd − providerNow > restoreMargin`, with `providerNow` from the allowance read, else the whole request is refused (`change.near_renewal`, or `change.clock` when no provider time is available);
     - a charge is computed only after a definite applied restore.
  6. **plan (Call 4):** one swap with `ProrateNow`, at `Billed(MemberCount)` or 1. The target must be higher in the configured book and offer every held pack.
  7. No step: `change.none`. A charge without `confirmed`: release, then the confirm page with `prorateEstimate`.
  8. The proration timestamp is `providerNow`, captured once, in the `Prepared`.
  9. Settle, then flash.
- **Renewal:** owner, CSRF, `holdBilling`, then refuse when retiring. Finish outstanding ops, `refreshLocked`, then one `opRenewal` via `sendOpLocked`, then settle.
- Draft copy:

  | key | draft |
  | --- | --- |
  | `confirm.title` | Pay for this change? |
  | `confirm.line` | You'll pay about %s now for the rest of the year, plus any tax. |
  | `change.no_estimate` | Stripe charges the difference for the rest of the year. |
  | `confirm.button` | Pay now |
  | `change.done` | Done. Your new limits apply now. |
  | `change.pending` | Your card didn't go through, so nothing changed. Pay from Payment and invoices to finish. |
  | `change.declined` | Your card was declined, so nothing changed. |
  | `change.uncertain` | We couldn't confirm that change yet. Use Confirm now. Nothing more will be charged. |
  | `change.outstanding` | Another change is still being confirmed or paid for. Finish or wait for it first. |
  | `change.none` | That's already your plan. |
  | `change.failed` | We couldn't make that change. Try again in a minute. |
  | `change.book` | This change isn't available on your current prices. An operator can make it at renewal. |
  | `change.retry` | Your plan just renewed. Try again in a minute. |
  | `change.near_renewal` | Your plan renews within a day. Try again after it renews; the pack will then be a normal purchase. |
  | `change.clock` | We can't make that change right now. Try again in a few minutes. |
  | `renewal.stopped` / `renewal.resumed` | Renewal stopped. Your plan ends on %s. / Renewal is back on. |

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestPackRaiseCharges(t *testing.T)
  func TestPackReduceAndBuyBack(t *testing.T)
  func TestDeletedPackRestoreThenCharge(t *testing.T)      // 0 -> restore 3 (si_n from the response) -> charge si_n to 4; two ops
  func TestRestoreRefusedNearRenewal(t *testing.T)         // ProviderTime = PeriodEnd - 24h: refused, no write
  func TestRestoreIgnoresConsoleClock(t *testing.T)        // console wall clock 2 days behind: the margin uses providerNow; refused at provider PeriodEnd - 24h
  func TestRestoreResendWindowEndsBeforeRenewal(t *testing.T)
  func TestOneOutstandingOperation(t *testing.T)
  func TestRetryAfterDeclineIsRefusedUntilSettled(t *testing.T)
  func TestChangeTwiceChargesOnce(t *testing.T)
  func TestChangeComputesFromTheFreshRead(t *testing.T)
  func TestChangeAfterDelayedRenewal(t *testing.T)
  func TestChangeAfterReplacementSubscription(t *testing.T)
  func TestChangeUnresolvedFinishedOnNextRequest(t *testing.T)
  func TestPlanUpgrade(t *testing.T)
  func TestUpgradeRefusedWhenPackNotOffered(t *testing.T)
  func TestChangeUsesTheSubscriptionsBook(t *testing.T)
  func TestRenewalStopAndResume(t *testing.T)
  func TestChangeAndRenewalReturnUnderTimeout(t *testing.T)
  ```
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'Pack|DeletedPack|Restore|OneOutstanding|RetryAfterDecline|ChangeTwice|ChangeComputes|ChangeAfter|ChangeUnresolved|PlanUpgrade|UpgradeRefused|ChangeUses|Renewal|ChangeAndRenewal'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** again, plus the claim suite. Expected: PASS.
- [ ] **Step 5: Commit** `console: pack changes and upgrades as prepared operations; no restore within 25 provider-time hours of renewal; stop and resume renewal (plans 6b)`.

### Task 11: Seats: authorised invites, admission, revocation, drift

**Files:**
- `internal/console/billingseats.go` and its test;
- `store.go`: invite columns `seat_plan`, `seat_book`, `seat_currency`, `seat_price_minor`, `seat_authorised_by`, `seat_authorised_at`, `seat_consumed_at`;
- `server.go`: invite, accept, revoke, and `POST /a/{sqid}/billing/seats`;
- `ownership.go`: removal;
- `billingpass.go`: drift observation;
- `apibilling.go`: the `seats_unpaid` close;
- `billingstore.go`: `problemSeatsUnpaid`, `CloseBillingProblemsByReason`;
- the claim entries.

**Interfaces:**
- Produces:
  ```go
  type seatAuthorisation struct { Plan, Book, Currency string; PriceMinor int64; By string; At, ConsumedAt time.Time }
  func (s *Store) SetInviteSeatAuthorisation(token string, a seatAuthorisation) error
  func seatCovered(a *seatAuthorisation, row *billingAccount, book *plans.PriceBook) bool // unconsumed, same plan, book, currency, price not above
  type admitOutcome int // admitJoined | admitWaitPayment | admitNeedsConsent | admitOutstanding | admitUncertain | admitNearRenewal | admitRefused
  func (s *Server) admitMember(ctx context.Context, acct *Account, token, addr string, now time.Time) (admitOutcome, error)
  func (s *Server) reconcileSeatsLocked(h billingHold, ctx context.Context, acct *Account, members int, now time.Time) error
  func (s *Server) closeSeatsUnpaidLocked(h billingHold, ctx context.Context, acct *Account, by, note string, now time.Time) (bool, error)
  func (s *Store) CloseBillingProblemsByReason(accountID int64, reason, by, note string, now time.Time) (int, error)
  func (s *Server) handleBillingSeats(w http.ResponseWriter, r *http.Request) // owner: Match seats to members
  ```
- **Invite** (Calls 6 and 11), on a billing-owned team row, under the member lock and `holdBilling`:
  1. `allowanceLocked`.
  2. If `Billed(members + pending + 1) > max(cur, PaidSeats)`: release, then render the confirm with the per-seat estimate, carrying `to`.
  3. On a confirmed POST: `requireFreshAuth`, then `CreateInvite` and `SetInviteSeatAuthorisation` (the current plan, book, currency and per-seat price), under the locks again.
- **`admitMember`** (Invariant 2), under `lockMembers`:
  1. Re-check the invite (`PendingInviteFor`), existing membership and the cap.
  2. Not a billing team: `membershipTransition(acceptInviteTx)`.
  3. Billing team: `holdBilling`, then refuse when retiring. `finishOpLocked` each outstanding op of the subscription. Still outstanding: this invite's `pending` op gives `admitWaitPayment`; anything else gives `admitOutstanding`.
  4. `allowanceLocked`. Then **use available capacity first, never reduce:** `need = Billed(members+1)`, `cur` = the plan item's quantity, `paid = PaidSeats`.
     - `need ≤ cur`: free, with no write. This covers a paid seat left by an earlier credit, even inside the renewal margin.
     - `cur < need ≤ paid`: a restore, needing the provider-time margin, else `admitNearRenewal`.
     - `need > paid`: `seatCovered`, else `admitNeedsConsent`. Then a restore if `paid > cur` (margin rules), then the `opSeat` charge with `AuthorisedBy` and `InviteToken`, only after a definite applied restore.
  5. `membershipTransition(acceptInviteTx)`, then settle.
  6. `reconcileSeatsLocked(h, ctx, acct, members+1)`, **never reducing at a join**: it only opens or closes `seats_unpaid`.
- **Revocation** (inlined; Invariant 7). `handleRevokeInvite`, under `lockMembers` and, with billing configured, `holdBilling`:
  1. `op := LatestOpForInvite(token)`.
  2. If `op != nil && opOutstanding(op.State)`: refuse with `seats.revoke_wait`. That covers `sending`, `unresolved` and `pending`.
  3. Otherwise revoke as today.

  Independently, `finishOpLocked` never sends for an op whose invite is no longer pending, however that came about (revoked, expired or used). Such an op stays unresolved until a positive read or the operator path settles it.
- **Removal** (web): under the member lock, `membershipTransition(removeMemberTx)`, then with billing `holdBilling` and `reconcileSeatsLocked(h, ctx, acct, membersAfter)`, which reduces with `ProrateNone` (Call 12) and opens or closes `seats_unpaid`.
- **Match seats** (owner POST): `holdBilling`, finish outstanding ops, `allowanceLocked`, then `reconcileSeatsLocked(h, ctx, acct, MemberCount)`.
- **The drift pass** reads only. It records `SeatDriftAt` and `SeatDriftMembers` when the stored quantity exceeds `Billed(MemberCount)`. It opens `seats_unpaid` when members exceed paid seats, and closes it when a read shows they no longer do. It re-checks an open `seats_unpaid` at most daily. **0 writes.**
- **The `seats_unpaid` close door:** 6a's operator close gains a reason branch. Under `holdBilling` with a fresh read, it closes only when members ≤ paid seats, else 409 `billingCopySeatsStillOver`. The other reasons keep their gates, including `subscription_missing`.
- Draft copy:

  | key | draft |
  | --- | --- |
  | `seats.invite_line` | When %s joins, the account pays about %s now for the rest of the year, plus any tax. |
  | `seats.join_wait_title` | Not yet |
  | `seats.join_wait` | This account can't add you yet because its payment didn't go through. Its owners can see this on their billing page. Try the link again later. |
  | `seats.join_consent` | This invitation doesn't cover a new paid seat. Ask an owner to invite you again. |
  | `seats.join_busy` | This account is in the middle of another change. Try the link again in a minute. |
  | `seats.join_uncertain` | We couldn't confirm the account's payment for your seat. Try the link again in a few minutes. |
  | `seats.join_near_renewal` | This account renews within a day. Try the link again after it renews. |
  | `seats.revoke_wait` | This person's payment is still going through. Try again in a minute. |
  | door `billingCopySeatsStillOver` | the account still has more members than paid seats. remove members first |

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestInviteRecordsSeatAuthorisation(t *testing.T)
  func TestJoinChargesAuthorisedSeat(t *testing.T)
  func TestJoinWaitsForPayment(t *testing.T)
  func TestJoinNeedsConsentWithoutAuthorisation(t *testing.T)
  func TestJoinNeedsConsentAfterPlanSwitch(t *testing.T)
  func TestConcurrentJoinsShareNoSeat(t *testing.T)
  func TestAppliedInviteChargeIsACreditNotAPass(t *testing.T) // A's charge applied on the definite path; A's membership write fails; B joins free;
                                                               // A retries: admitNeedsConsent; members 11, paid 11; CallsBy[Send] == 1 in total
  func TestJoinUsesPresentPaidSeatInsideMargin(t *testing.T) // as above but B accepts at PeriodEnd - 24h: B joins, no write, no admitNearRenewal
  func TestJoinNeverReduces(t *testing.T)                   // cur 13, paid 13, 10 members: a join writes nothing; seat drift still shown
  func TestConsumptionIsAtomicWithApplied(t *testing.T)
  func TestRevokeRefusedWhileUnresolved(t *testing.T)       // FailBeforeDelivery on an opSeat: unresolved; revoke: seats.revoke_wait; pending and sending too
  func TestConfirmNeverSendsForAGoneInvite(t *testing.T)    // unresolved opSeat; invite expired; Confirm now and another invite's accept: no Send for it; positive read still settles it
  func TestJoinUnresolvedFinishedOnRetry(t *testing.T)
  func TestJoinFailBeforeDeliveryResent(t *testing.T)
  func TestSeatRestoreRefusedNearRenewal(t *testing.T)
  func TestRevokedInviteStartsNoPurchase(t *testing.T)
  func TestJoinAfterDelayedRenewal(t *testing.T)
  func TestRejoinRestoresBeforeAdmission(t *testing.T)
  func TestLeaveReducesAtRenewal(t *testing.T)
  func TestDriftPassOnlyObserves(t *testing.T)
  func TestMatchSeatsReduces(t *testing.T)
  func TestPassOpensAndClosesSeatsUnpaid(t *testing.T)
  func TestSeatsUnpaidCloseDoor(t *testing.T)
  func TestSeatsUnpaidRecheckedDaily(t *testing.T)
  func TestAcceptAndRemoveReturnUnderTimeout(t *testing.T)
  ```
- [ ] **Step 2: Run** `go test ./internal/console/ -run 'InviteRecords|Join|ConcurrentJoins|AppliedInvite|Consumption|Revoke|ConfirmNever|SeatRestore|RevokedInvite|Rejoin|Leave|Drift|MatchSeats|SeatsUnpaid|PassOpens|AcceptAndRemove'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** again, plus the invite, pass and claim suites. Expected: PASS.
- [ ] **Step 5: Commit** `console: team seats use present paid capacity first and never reduce at a join; revocation and resends share one outstanding predicate; drift observed and matched by owners (plans 6b)`.

### Task 12: The locked portal

**Files:** `internal/console/billingportal.go` and its test; `server.go` (`POST /a/{sqid}/billing/portal`); claim entries (`claimNonApp`, writes nothing locally).

**Interfaces:** `handleBillingPortal`:
1. Owner, CSRF, ready.
2. A bound customer, else `portal.none`.
3. `requireFreshAuth`.
4. `PortalURL(customer, s.cfg.Origin+"/a/"+sqid+"/billing", "portal:"+customer+":"+nonce)`, then 303. An error flashes `portal.failed`.

There is no hold. Draft copy: `portal.none` "This account hasn't bought anything yet."; `portal.failed` "We couldn't open Payment and invoices. Try again in a minute."

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestPortalOpens(t *testing.T) // owner with customer and fresh auth: 303; return URL origin + /a/bab/billing
  func TestPortalGates(t *testing.T) // member 404; no customer: portal.none; stale auth: step-up, no call; billing nil: 404; not ready: no call
  ```
- [ ] **Steps 2 to 5:** run them (FAIL), implement, run them (PASS), commit `console: owners reach the locked portal for cards and invoices (plans 6b)`.

### Task 13: The retirement gate for account deletion

**Files:** `internal/console/billingretire.go` and its test; `ownership.go` (`handleDeleteAccount`).

**Interfaces:** `func (s *Server) retireGateLocked(h billingHold, ctx context.Context, acct *Account, now time.Time) error`, which returns nil or a refusal carrying a `billingCopy` key. **The order is load-bearing** (finding 1):
1. **Finish outstanding work first.** `finishOpLocked` for every outstanding op of every subscription the account records. If any is still outstanding (`opOutstanding`): refuse with `delete.pending`.
2. **Resolve non-terminal intents.** `creating`: finish its create. `open`: `replaceIntentLocked`. Still non-terminal: refuse with `delete.checkout`.
3. **Then judge subscriptions, last.** `LiveSubscriptions` (exhaustive; `ErrIncomplete` refuses with `delete.unverified`). For each live id, `syncSubscriptionLocked`, then require `CancelAtPeriodEnd && !Collecting && !PendingUpdate` (refusals `delete.renewing`, `delete.collecting`).

Nothing after step 3 writes to the provider before `DeleteAccount`. Steps 1 and 2 are the only writes, and step 3 always runs after them.

- **`handleDeleteAccount`,** with billing configured, after its existing checks and CSRF:
  - **Fresh proof already present:** one hold for `BeginRetirement`, the gate, then `DeleteAccount`.
  - **Otherwise:** hold, `BeginRetirement`, the gate (refusal: `EndRetirement` and a flash), release, then `requireFreshAuth` stashes. On the replay: hold, `Retiring` must still hold, the gate again, then `DeleteAccount`.
  - Every purchase, change, renewal, join, reconciliation and Match seats path refuses while retiring, checked after taking the hold.
- Draft copy:
  - `delete.renewing` "This account renews on %s. Stop renewal first, then you can delete it.";
  - `delete.collecting` "A payment for this account is still being collected. Settle it in Payment and invoices first.";
  - `delete.pending` "A change is still being confirmed or paid for. Finish it first.";
  - `delete.checkout` "A payment for this account is finishing. Try again in a few minutes.";
  - `delete.unverified` "We couldn't check every subscription for this account. Try again later, or ask an operator.".

- [ ] **Step 1: Write the failing tests** (asserting `CallsBy` against the deletion row)
  ```go
  func TestDeleteFinishesOpsBeforeChecksWithFreshProof(t *testing.T) // renewal stopped; an unresolved resume-renewal op that never reached Stripe; fresh step-up:
                                                                      // the gate resends it (renewal resumes), then judges: delete.renewing, nothing deleted
  func TestDeleteRefusedWhileRenewing(t *testing.T)
  func TestDeleteAfterCompletedPurchaseAndStop(t *testing.T)
  func TestDeleteRefusedWhileCollecting(t *testing.T)
  func TestDeleteFinishesUnresolvedOp(t *testing.T)
  func TestDeleteRefusedWithIndeterminateOp(t *testing.T)
  func TestDeleteSeesLiveSubscriptionOnPageTwo(t *testing.T)
  func TestDeleteRefusesIncompleteList(t *testing.T)
  func TestDeleteExpiresOpenCheckoutThenJudges(t *testing.T)     // CompleteBeforeExpire: the completed sub is judged in step 3 and refuses
  func TestDeleteFinishesCreatingIntent(t *testing.T)
  func TestResumeDuringRetirementRefused(t *testing.T)
  func TestDeleteGateRerunsAfterStepUp(t *testing.T)
  func TestStaleRetirementClears(t *testing.T)
  ```
- [ ] **Steps 2 to 5:** run them (FAIL), implement, run them (PASS), commit `console: a retirement gate that finishes outstanding work before judging every live subscription (plans 6b)`.

### Task 14: The house flag

**Files:**
- Create: `internal/console/apibillinghouse.go`.
- Modify:
  - `apibilling_copy.go`, `billing_cli.go` and `billing_cli_copy.go` (`carlos billing house`);
  - `authcli.go`: `s.cliRoute("POST /api/cli/billing/house", svcrole.Set{}, s.handleAPIBillingHouse)`;
  - the empty-role allowlist and the closed-door count (`TestEveryCLIDoorNamesItsRoles`, `TestEveryClosedDoorRefusesAServiceCredential`);
  - the claim entries.

**Interfaces:** `handleAPIBillingHouse`:
- body `{"account":"<sqid>","on":true,"note":"..."}`;
- operator only, through 6a's `billingDoor`;
- an empty note is 400; an unknown account is 404;
- writes an audit line.

CLI: `carlos billing house -account <sqid> -on|-off -note "..."`, console mode only. Draft strings: `cli.house_on` "account %s is now the house: its checkout is free"; `cli.house_off` "account %s pays like everyone else".

- [ ] **Step 1: Write the failing tests**
  ```go
  func TestBillingHouseDoor(t *testing.T) // member 404; operator on: BillingHouse true, audit; off: false; empty note 400; billing off 409
  func TestBillingCLIHouse(t *testing.T)  // httptest console: -on sends on true; neither flag: usage error
  ```
- [ ] **Steps 2 to 5:** run them (FAIL), implement, run them (PASS), commit `console, cli: operators mark house accounts, whose checkout carries the 100% coupon (plans 6b)`.

### Task 15: Copy, docs, census and gates

- [ ] **Luna copy pass.**
  - Commit `docs/superpowers/specs/LUNA-COPY-BRIEF-PLANS-6B.md`, shaped like 6a's. It carries:
    - the house rules: no em dashes; `cli.` and `door.` keys lower case with no final full stop; placeholders kept in order; no product name; Stripe may be named;
    - the facts that must stay true:
      - nothing is charged without the owner's button or a stored seat authorisation;
      - reductions keep limits until renewal;
      - a join waits for payment;
      - the currency is fixed after the first purchase;
      - the portal is for cards and invoices only;
      - deletion needs renewal stopped and payments settled;
      - an unclear change is confirmed with Stripe, never charged twice;
      - buying back is refused within a day of renewal;
    - every new string, with example renderings.
  - Run Luna (gpt-5.6-luna via codex), commit the result unedited, apply it verbatim, and show Paul only the strings it flags.
- [ ] **Docs.** Extend `docs/site/plans.md`:
  - "Billing (operators)": the variables, the house flag, and the meaning and closing of `seats_unpaid`, `operation_unresolved` (from the Dashboard request log) and `restore_after_renewal`;
  - an owners' section: buying, packs, members and seats, Confirm now, Continue to payment, Match seats, stopping renewal, deleting a paid account, the portal;
  - `carlos billing house` in the CLI reference.
- [ ] **Census from the final diff.**
  - `make census-card` on the finished branch; units and envelopes come from its output.
  - Expect among them: `Prepare*`, `Send`, `sendOpLocked`, `finishOpLocked`, `settleOpsLocked`, `restoreCheckLocked`, `recoveryEligible`, `AdoptOrphanedSending`, `MarkOpApplied`, `ensureCustomerLocked`, `createSessionLocked`, `observeIntentLocked`, `replaceIntentLocked`, `admitMember`, `reconcileSeatsLocked`, `retireGateLocked`, the passes, eleven routes and five tables.
  - `census-propose` takes the body and sites changes. New units are hand-written decisions.
  - Review every changed function in each re-pinned envelope. Keep the record-write gate.
  - Astra approves; Paul takes the decisions.
- [ ] **Gates:**
  - `GOOS=darwin go build ./...` and `GOOS=windows go build ./...`;
  - `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestPlan9B8|Census'`;
  - `go test ./internal/plans/ ./internal/billing/... ./internal/billingstripe/ ./cmd/console/ ./cmd/pricebook-export/ ./internal/docsite/`.
- [ ] **Finish:** merge main (with 6a), CI green, then Astra's whole-branch review.

## Done when

- Every task's tests pass, including the call-count assertions, and Review Focus 1 to 5 are pinned.
- With billing unset, nothing user-facing changes beyond `max_members` and team limits under a catalog.
- The census is approved from the final diff; CI is green; the whole-branch review has no open Critical or Important finding.
- The website has the schema-3 document and the `/upgrade` contract.

## Review record

**Rounds 1 to 3:** see revisions 2 to 4 (`c86d0692`, `b505823d`, `3da59f32`). Round 4 confirmed round 3's findings 3 to 8 fixed, and the discovery migration.

**Round 4** (`98fc42c8`):

| Finding | Revision 5 |
| --- | --- |
| 1. retirement retries invalidate passed checks | The gate finishes outstanding ops (step 1), resolves intents (step 2), and only then enumerates and judges subscriptions (step 3), with no write after step 3. Tested with an already-fresh proof (`TestDeleteFinishesOpsBeforeChecksWithFreshProof`). |
| 2. reconciliation before admission removes the paid seat | Admission uses present capacity first and never reduces; reconciliation at a join uses `members+1` and only opens or closes `seats_unpaid`. The credit test keeps one send; new `TestJoinUsesPresentPaidSeatInsideMargin` and `TestJoinNeverReduces`. |
| 3. revocation omits `unresolved` | Invariant 7: `opOutstanding` (sending, unresolved, pending) for the index, revocation, retries, admission, changes and retirement, with a test pinning the index to it. Revocation is inlined. `finishOpLocked` never sends for a gone invite (`TestRevokeRefusedWhileUnresolved`, `TestConfirmNeverSendsForAGoneInvite`). |
| 4. persisted Checkout request loses the coupon | Every write is a `billing.Prepared`, the adapter's exact bytes with every parameter resolved (coupon id, price ids, URLs, constants), persisted before the first send and resent verbatim. Tested on the adapter's captured HTTP body across a coupon change (`TestCheckoutResendBytesSurviveConfigChange`). |
| 5. budget omits the read before each resend | `R` counts a read and a resend per retry (`1 + 2R`); `F` is a read plus at most one resend; the tests count reads. |
| inherited 2 (execution after renewal) | Stated as Risk R1 with detection: `lateRestoreCheckLocked` compares the renewal invoice with item quantities and opens `restore_after_renewal`, with no provider write (`TestLateRestoreDetected`). It fails toward free capacity, never an overcharge. Clock skew is capped at 5 minutes, and the margin is measured in provider time. |
| inherited 1 (Checkout create exception) | Stated as Invariant 1's exception and Risk R2. |
| single file | Revisions 2 and 3's binding text, draft strings and test assertions are inlined; no task points elsewhere. |

**Round 5** (`51a331c2`):

| Finding | Revision 6 |
| --- | --- |
| 1. R1 detection stops after the first renewal observation | A `billing_restore_checks` obligation per restore (subscription, period, op), written with the op. It is re-checked on every observation and selected directly by the pass, until it is proven applied in its own period, never executed, or compared against a stored renewal-invoice baseline (flagged or clear). It survives invoice-read failures, `ErrIncomplete` and restarts, and stalls to an operator after 7 days. Tests: renew, observe, delayed apply, observe; invoice-read failure; crash after sync; later proration invoice. |
| 2. orphaned `sending` rows | Invariant 8: a `sending` row seen under the hold is orphaned and adopted as `unresolved`. `recoveryEligible` is the single resend gate for ops, customer creates, Checkout creates and expiries, and the pass escalates rows that can never become eligible. Tests: crash before send, crash after send, an orphan escalating, a Checkout create crash. |
| 3. retry costs | Per-branch retry costs: operation `1 + 2N`, Checkout create `1 + N × (L(c) + 1)`, customer `1 + N`, expiry `1 + 2N`. `I(v, l)` counts invoice and line pages. Counts are asserted against a fake that pages like Stripe. |
| Invoices read | Granted by Paul (Call 18, 2026-10-25). |

**Round 6** (`09060b49`):

| Finding | Revision 7 |
| --- | --- |
| 1. flagging can lose its problem | `Store.FlagRestoreCheck` writes the flag and the problem in one transaction through `openBillingProblemTx` (factored from 6a's `OpenBillingProblem`), so a failure leaves the obligation open and retried. Stalling leaves it open too (`TestFlagAndProblemCommitTogether`). |
| 2. recovery needs provider time some branches can't get | Provider time is required only for restores, from the subscription read before each restore send. Every other resend deadline is console time, `FirstSent + 22 h`, justified against the 5-minute skew bound (1 h 55 min inside Stripe's 24 h). A clock hook on every provider response records skew in `billing_clock`. More than 5 minutes off, or older than 10 minutes, refuses all resends and opens `clock_skew`. Every resend path reads in the same request first, with no new requests (`TestHeaderlessTimeoutThenRestartWithSkew`, `TestCustomerResendUsesConsoleWindow`). |
| 3. 6a names | Re-checked against main `7f79385e`: `endMissingSubscriptionLocked(ctx, acct, subscriptionID, now)`, whose caller holds the lock; `closeBillingProblemLocked` takes the lock itself, and 6b moves it to `holdBilling`; the house coupon moves from `CreateCheckoutParams.HouseCoupon`, not `ProviderConfig`; `OpenBillingProblem`, `billingDoor` and `CustomerSubscriptions` are listed. |

**Round 7** (`a0654af6`):

| Finding | Revision 8 |
| --- | --- |
| inherited 2 (customer recovery has no clock refresh without a customer id) | A path with no provider response in the last 60 s makes one `ClockProbe` (a price GET, no customer needed), counted as `P` on those branches only (`TestQuietCustomerRecoveryUsesProbe`, with no restart; `TestHeaderlessTimeoutRecoveredThroughProbe`). |
| 1. first-send stamps trust the wall clock | Invariant 9: every `FirstSentAt`, deadline, margin, `expires_at` and `proration_date` is provider time, a response `Date` at most 60 s old plus monotonic elapsed, so neither endpoint uses the console's wall clock. The skew record, its refusal rule and `clock_skew` are deleted (`TestFirstSendUnderSkewThenLateRecoveryRefused`: 3 h skew, correction, restart, recovery at provider + 24.5 h refused). |
| 2. the lock-taking wrapper | `closeBillingProblem` takes `holdBilling` and calls `closeBillingProblemLocked(h, ...)`, which no longer locks. `TestBillingLockedHelpersNeverLock` enforces "every `*Locked` takes a hold and never locks" globally by name, unchanged. |

**Round 8** (`0d2b5e05`):

| Finding | Revision 9 |
| --- | --- |
| 1. the 7-day stall crosses clock domains | The deadline is `obligation.PeriodEnd + 7 d` against `providerNow` (the recorder or one probe), and is removed from Invariant 9's console-time exceptions. The remaining console timers are measured from console-recorded starts (`TestRestoreStallUsesProviderTime`: 14 days behind, 14 days ahead, correction and restart). |
| 2. the lock test catches unrelated helpers | Scoped to billing files' `*Locked` functions plus any function taking `billingHold`. Both migrated 6a helpers are named. A billing-file `*Locked` without `billingHold` fails; `ensureLocked` and the lifetimes helpers are out of scope. |
| 3. fallback probes missing from budgets | `P?` (0 or 1 at each provider-time decision) in every affected row: first-send stamps, resends, the restore margin, `expires_at`, continue, pass escalations and the stall deadline, with probed retry forms. Tests for a headerless read, a stale observation and a failed probe. |

**Round 9** (`d0c138dc`, accept with fixes):

| Finding | Revision 10 |
| --- | --- |
| Minor: one probe per account per pass is not a bound | The per-account ceiling is removed. `P?` stays per decision: a fresh observation is shared while it is at most 60 s old, and a later decision probes again (`TestPassSharesAFreshObservation`, `TestPassProbesAgainAfterExpiry`). |

---

## Plan 6c: Stripe setup runbook (outline)

The runbook goes at `docs/superpowers/plans/2026-10-XX-plans-6c-stripe-setup.md`, following `165472b8:implementation/carloku-paid-launch/ENABLEMENT.md`, reshaped. **Every live step is Paul's.** Test mode on dev comes first, and live comes after spec §12 steps 1 to 4.

1. **Products:** Personal, Community, Business and the five packs (8). The tax code is to be confirmed with the accountant.
2. **Prices:** 24, yearly, licensed, per unit, tax exclusive, one currency each, with `metadata[price_key]` set to the key. In minor units, usd / eur / gbp:

   | Item | usd | eur | gbp |
   | --- | --- | --- | --- |
   | personal | 2800 | 2400 | 2200 |
   | community, per member | 600 | 500 | 450 |
   | business, per member | 6000 | 5000 | 4500 |
   | apps | 1200 | 1000 | 900 |
   | disk | 3600 | 3100 | 2800 |
   | storage | 1200 | 1000 | 900 |
   | email | 2400 | 2100 | 1900 |
   | bandwidth | 4800 | 4100 | 3800 |

   The book becomes a new `approved` version before live.
3. **The locked portal configuration:**
   - on: payment method update and invoice history;
   - customer update limited to address, name and tax id;
   - off: subscription update, cancel and pause.

   Its id goes to `CARLOS_STRIPE_PORTAL_CONFIGURATION`.
4. **The house coupon:** 100% off, forever, unrestricted, no promotion code. Its id goes to `CARLOS_STRIPE_HOUSE_COUPON`.
5. **The webhook:** `https://<console>/billing/webhook`, with `checkout.session.completed`, `customer.subscription.created`, `customer.subscription.updated`, `customer.subscription.deleted`, `invoice.paid` and `invoice.payment_failed`; API version `2025-02-24.acacia`; the secret goes to `CARLOS_STRIPE_WEBHOOK_SECRET`.
6. **Retry settings:** cancel after all retries fail.
7. **The restricted `rk_` key:**
   - granted: Checkout Sessions write (which also lists a customer's sessions), Customers write, Subscriptions write, Customer portal write, Billing portal configurations read, Prices read, Products read, Coupons read, and **Invoices read (Call 18, granted 2026-10-25)** for Risk R1's detection;
   - not granted: refunds, charges, events, webhook endpoints, keys, subscription schedules.
8. **Console variables** (EnvironmentFile only): `CARLOS_BILLING`, `CARLOS_PLAN_CATALOG`, `CARLOS_PRICE_BOOK`, `CARLOS_BILLING_PRICES`, `CARLOS_STRIPE_SECRET_KEY`, `CARLOS_STRIPE_ACCOUNT`, `CARLOS_STRIPE_WEBHOOK_SECRET`, `CARLOS_STRIPE_PORTAL_CONFIGURATION`, and optionally `CARLOS_STRIPE_HOUSE_COUPON`.
9. **Test-mode rehearsal on dev** (test clocks):
   - `/upgrade` while signed out, through sign-up, to Checkout;
   - Personal with packs; Community at 4 and at 12 members;
   - a declined pack raise, then paid from the portal; a resubmit refused while pending; a pending update left to expire;
   - a deleted pack restored and charged above its paid count;
   - a buy-back refused within 25 h of renewal and allowed after it;
   - a delayed renewal webhook, followed by a pack request;
   - member joins with a good card, a declining card and a dropped connection (check `Idempotent-Replayed`); two joins at once; a join using an already-paid seat inside the margin;
   - a leave, then a rejoin; Match seats after a CLI removal;
   - Personal to Business (`pending_if_incomplete` with a price swap);
   - stopping and resuming renewal;
   - deletion refused while renewing, collecting, or with an unresolved resume-renewal request, then allowed;
   - an expiry racing a completed Checkout;
   - a Checkout create with a lost response, continued from the page;
   - a 409 while a request is in flight;
   - an operator closing `operation_unresolved` from the Dashboard request log;
   - the renewal invoice read used by the late-restore check;
   - a failed renewal, then cancellation; out-of-order events; `incomplete_expired`; webhook secret rotation;
   - readiness refusing a wrong price, an unlocked portal and a bad coupon, with backoff;
   - a house account at zero; the customer-currency lock.
10. **Flagship:** the same in live mode on Paul's approval, then publish `https://<console>/upgrade?plan=<plan>&currency=<cur>`.
