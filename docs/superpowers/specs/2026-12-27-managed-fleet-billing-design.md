# Paying for managed boxes

Status: direction approved by Paul on 2026-12-27; revised after two rounds of design review. It replaces the "Monthly billing" part of
Phase 3 in `2026-10-28-managed-fleets-design.md`. The rest of that spec
stands.

## The change of direction

The first spec launched boxes held back from the member, charged, then
handed them over. This one sells box places first:

> An owner pays for a number of boxes of each size, by the month. Any member
> can then create boxes up to that number.

A place is like a pack, except that it is monthly and on its own
subscription. It isn't tied to one machine. Removing a box frees its place,
and a new box can use it at no extra cost.

Why it is better than hold, charge, hand over:

- No charge happens in the background. Billing's rule is that only a
  person's request ever charges a card, and this keeps it.
- There is no held box: no new box state, no stopped readiness clock, and no
  machine running for an hour behind an abandoned payment page.
- A box that fails to start, or is lost later, costs the member nothing
  more. Their place is still there, so they create it again.
- "How many may run" is one comparison: boxes against paid places.

What it costs: if we can't deliver a box at all, the member has already paid.
An operator refunds that month in Stripe. The first spec avoided this case
by charging last.

## The first version

An owner can buy places, buy more, and stop. That is all. Anything else, such
as fewer places, resuming, a refund or a promotion code, is done by us on
request. Self-service for those comes when customers ask for it.

## Rules

1. **Two subscriptions.** The plan stays yearly. Boxes are one monthly
   subscription on the same Stripe customer, in the plan's currency, with one
   line per size and the role `boxes` in its metadata, set at checkout.
2. **Telling them apart.** A subscription is routed before anything else
   reads it. It is a box subscription only when it has the role and every
   line is a configured monthly box price. One with a role that isn't that,
   or with a box price and no role, opens a billing problem, grants nothing
   and is never adopted as either, whatever the state of the other
   subscription. Everything else has no role and no box price, and goes
   through the yearly plan's rules exactly as today. That includes a plan
   whose price is missing from the price map: it is still recorded with a
   problem, so correcting the map recovers it.
   A plan already on record that someone edits into something else keeps what
   it had, gains nothing more, and still ends when Stripe says it has.
3. **What counts as paid.** Places are the quantities on the box subscription
   while Stripe calls it `active`. If its latest invoice is the first one or a
   renewal, that invoice must be paid, or be a renewal Stripe is still
   drafting, which takes about an hour. An invoice for more places doesn't
   matter here: rule 7 keeps the old quantity until it is paid, so a failed
   increase never takes away a place already paid for. Past due, trialing,
   unpaid and unknown grant no new boxes. This is stricter than the plan's
   rule, which is unchanged.
4. **Stripe is asked when it matters.** Buying places and creating boxes are
   both a person's request, so each reads Stripe at that moment. If Stripe
   can't answer, the request is refused. Buying reads the customer's open
   checkout sessions first and refuses while one is open, then reads every
   subscription. In that order, a checkout that completes in between is
   seen. So a missed webhook, a crash after checkout or a restored database
   can't grant a place, hide a paid one or sell it twice. There is no new
   regular polling.
5. **Who.** Owners buy, with a fresh sign-in before a charge, as packs do.
   Any member creates and removes boxes. Buying needs a paid plan that
   allows fleets.
6. **Before buying,** the console checks that managed fleets are on, that the
   account is allowed, that the size is on offer, and that the total stays
   within the account's own box limit. It doesn't add up what every account
   has bought (Paul, 2026-12-28): the operator lets accounts in one by one,
   and sets the deployment's total to cover them. That total still applies
   when a box is created. If we can't deliver, an operator raises it or
   refunds the month in Stripe. An earlier checkout is never handed back
   (Paul, 2026-12-28): it is closed, the plan is read again, and a new one is
   made. Buying a place and creating a box ask the same plan check.
7. **Buying.** The first purchase goes through Stripe Checkout. More places
   are charged at once for the rest of the month, using Stripe's
   `pending_if_incomplete`, so the quantity changes only when the payment
   succeeds. A purchase whose answer was lost is settled, by the journal pack
   changes use, before another can start. It is never sent again without a
   fresh confirmation from an owner. While an increase is pending or its
   outcome is unclear, no other purchase can start.
8. **Creating a box** needs a free place of its size. A place is used from the
   request until the machine is terminated, including boxes asked for and not
   yet allocated. The count is in the transaction that already enforces the
   box limits, under the account's billing lock, so two requests can't share
   a place.
9. **Stopping** keeps everything until the paid month ends. The page says
   which boxes will be stopped, and when.
10. **Fewer places** is done by us in Stripe. The operator takes the account
    off the managed fleet allow list, waits for open requests to finish,
    checks that few enough boxes are left, lowers the quantity, and puts the
    account back. If the hourly sync ever finds more boxes than places, it
    raises an incident. It stops nothing.
11. **A failed renewal.** While Stripe retries, boxes run and no new ones can
    be created. When the subscription ends, by failure or by choice, the
    owners get 7 days and the notices a plan lapse sends.
12. **After those 7 days** the console raises an incident naming the account
    and its boxes, and nothing stops them. An operator reads the subscription
    in Stripe again and writes to the owner, who pays or removes the boxes
    with `boxes remove`, which already checks for databases with no saved
    copy. We pay for the boxes meanwhile. Notices say we can stop the boxes
    after that date, not that we will. If the owner pays again, every notice
    and the incident stop at once, whatever the hourly pass last wrote.
    Before managed fleets open to everyone, operators get a command that
    stops an account's unpaid boxes with the same checks.
13. **A plan that ends** while boxes are still paid: the boxes run, and renew,
    until an owner stops them. The plan's lapse notice says so. New boxes and
    more places are refused, because fleets need a plan.
14. **Deleting an account** is refused until both subscriptions have ended, no
    purchase is unsettled, no checkout is open and every box is terminated.
    Deletion never sends an unsettled box purchase again.
15. **Not charged twice.** Managed boxes no longer add to the fleet box hours
    that usage and cost figures count.
16. **Where billing is off,** or box prices were never configured, nothing
    changes: boxes are limited by the operator's settings alone. To stop
    selling later, an operator turns sales off and leaves the prices in
    place, so places already paid for are still recognised.

House accounts keep their coupon, so our own test accounts pay nothing. An
invoice of zero is a paid one.

After a restored database, managed fleets are already off until an operator
has settled the machines (`docs/managed-fleets-runbook.md`). Rule 6 keeps
sales off with them. The operator also settles the account's Stripe customer,
open checkouts and unsettled purchases before turning either on again.

## What has to be built

1. **Routing.** Rule 2, for webhooks, the hourly sync, discovery, the plan
   checkout's "already subscribed" check and account deletion. It ships and
   runs first, with no box prices anywhere, so it goes by the role alone.
2. **Buying and enforcing, together.** Box prices, the Boxes section on the
   Billing page (buy, more, stop), the place check, and what `carlos fleets
   create`, `boxes add` and `show` say. Box prices live in their own settings,
   not in the yearly price book, so existing books keep their digests and a
   mistake in box prices can't stop the yearly sync. Leaving them out keeps
   all of it off. This part also adds the box-price half of rule 2, counts a
   live box subscription as a paying customer wherever automated moderation
   asks (`accountSubscribed`), and changes the restore steps in the runbook so
   that managed fleets are off before the restored console first starts. Once
   we sell boxes, the console must not be rolled back
   below this release: an older one would not check places, and one from
   before slice 1 could take a box subscription for a plan. The release notes
   and runbook say so.
3. **Lapse.** The notices, the two incidents, the runbook steps and the usage
   exclusion.
4. **Proof on dev, in Stripe test mode.** Buy, more, a declined card, stop, a
   failed renewal and an ended subscription, using Stripe's test clocks, with
   one real small box. Then the owner's removal, and paying again.
5. **Reporting,** later: box revenue in MRR and ARR, and in each account's
   margin.

Box prices are set on Carloku only after 1 to 4.

## Checks that must hold

- A box subscription arriving by webhook, by the hourly sync or by discovery
  never changes the account's plan, in every order relative to the plan's own
  events. The same is true the other way round, and for one made by hand in
  Stripe with the role missing or wrong.
- No sequence of purchases, renewals and removals creates a box beyond the
  places paid for at that moment, counting the hour a renewal is drafted.
- A declined or abandoned payment adds no place and takes none away.
- A lost answer from Stripe, a crash or a restored database never charges
  twice, and never loses a place that was paid for.
- Turning sales off stops new purchases and leaves running boxes, the
  renewals already agreed and the limit on new boxes as they are.

## Left out

Self-service fewer, resume and promotion codes; discounts for a year of
boxes; moving a place from one size to another; automatic refunds; automatic
removal of unpaid boxes; and private connections to a member's own databases.

## Decided by Paul, 2026-12-27

1. Pay first, as above, instead of hold, charge, hand over.
2. After an unpaid end, an operator settles it instead of the console. On
   2026-12-28: for now that means writing to the owner. Nobody terminates
   machines by hand, and the operator command comes before opening to
   everyone.
3. Three sizes, each with a monthly price in dollars, euros and pounds. The
   prices live in the console's settings, not in this repository.
