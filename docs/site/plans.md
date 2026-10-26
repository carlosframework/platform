# Plans

A deployment can give each account a plan. A plan sets limits: how many apps and instances an account runs, how soon its apps sleep, how much disk, storage, email and bandwidth it gets, and whether it can use custom domains or its own boxes. Packs raise some of those limits.

Plans are off unless you turn them on. A deployment with no plan catalog has no limits, which is how every deployment has run until now.

## Turning plans on

Write a catalog file and point the console at it:

```sh
CARLOS_PLAN_CATALOG=/etc/carlos/plans.json
```

The console reads the file when it starts. If the file is missing or wrong, the console refuses to start rather than run with no limits.

## The catalog

```json
{
  "version": "2026-10-20-v1",
  "default_plan": "free",
  "free_accounts_per_person": 1,
  "plans": {
    "free": {"paid": false, "limits": {"running_things": 3, "idle_seconds": 90, "memory_tier": "small"}},
    "personal": {"paid": true, "limits": {"running_things": 25, "idle_seconds": 900}, "packs": ["apps"]}
  },
  "packs": {
    "apps": {"adds": {"running_things": 5}, "max_quantity": 20}
  },
  "ceilings": {"running_things": 200}
}
```

Every account without a plan of its own is on `default_plan`. Packs may only raise counts and sizes: apps and instances, disk, storage, email and bandwidth. A ceiling is the most any plan with packs can reach.

Change `version` whenever you change the file. The console notices an edit that kept the old version and treats it as a new catalog anyway, so every account's limits are written again.

## Assigning a plan

```sh
carlos accounts plan --account bac --set personal --reason "upgraded"
```

The console writes each account's limits to `accounts/<sqid>/limits.json` in the deployment bucket, and the boxes read them from there. A change reaches the bucket straight away, or within a minute if the bucket was unavailable.

## Sponsored accounts

A sponsored account keeps its plan but gets limits of its own where those are more generous, for example the usage it already had when plans were turned on:

```sh
carlos accounts plan --account bac --set free --sponsored limits.json --reason "existing account"
```

`limits.json` holds any of the limit names from the catalog. A sponsored limit can go above a ceiling: that is a decision you made for that account.

## Rate limit ceilings

A plan can cap how far an account may raise an instance's rate limits, with `rate_client_share`, `rate_per_second` and `rate_burst` in its limits or in `ceilings`. Leave one out and that number has no ceiling. Packs cannot raise them. A `rate_per_second` below 300 or a `rate_burst` below 1000 is refused when the catalog loads, because a plan may never make limits stricter than the platform's defaults. See [Rate limits](rate-limits.md).

## Warnings and grace

Once an hour the console compares each account's usage with its limits, for five caps:

- apps and instances running;
- object storage;
- emails sent today;
- bandwidth this month;
- awake hours this month.

The figures come from what the console already records: its own app list, the monthly usage statements, the daily storage sweep and the mail counts. A cap whose limit is 0 is skipped.

At 80% of a limit, the account's owners get an email, and a banner appears on every account page. A `carlos` command run against the account prints a line starting `warning:`, from a CLI new enough to print it.

Going over the limit starts a grace period:
- 7 days for apps and instances, and for storage;
- the rest of the UTC day for email;
- the rest of the UTC month for bandwidth and awake hours.

While an account is over, its owners get one reminder a day, saying when grace ends and how to get back under: buy a pack, move to a bigger plan, or clean up.

After grace, only the capped action is refused, and each refusal lifts by itself:

- **Email.** When an account has sent twice its daily limit, every sender of every app is paused until midnight UTC. This does not wait for notice, because sending reputation is shared by every tenant. The catalog's email ceiling caps it.
- **Storage.** New uploads to the account's stores are refused once grace has ended and an owner has had notice for 3 days, or straight away at twice the limit. Downloads, listing and deletes keep working, so the account can clean up. Uploads come back once usage is under the limit or the limit is raised.

- **Bandwidth.** At twice the month's limit, the account's apps are served more slowly until the month ends or the plan grows: one shared allowance of 5 requests a second, with bursts up to 30, across all its instances. This does not wait for notice, because twice the limit is bandwidth's hard ceiling.
- **Awake hours.** At twice the month's limit, once an owner has had notice for 3 days, the apps are slowed the same way. Open live connections (WebSockets) are closed, new ones are refused, and each instance is put to sleep after 15 minutes awake. It wakes on its next request.

The slowdown is a plan stage, not abuse protection, so it applies whatever `CARLOS_RATE_LIMIT` says. `CARLOS_PLAN_LIMITS=off` on a box turns it off with every other plan limit. Each box drops a throttle at the start of the next month even if it can't reach the console.

The account banner and the CLI warning line say which stage is in force.

The console also records when an owner actually received notice: an email that was accepted for delivery, an owner viewing an account page with the banner, or an owner's CLI printing the warning. Apart from the ceilings above (email, storage and bandwidth at twice their limits), whatever acts after grace starts only once grace has ended and an owner received notice at least 3 days earlier. So an account nobody has heard from is never cut off for anything short of a ceiling.

## When a plan lapses

When a paid account's limits fall, what the smaller plan no longer covers is turned off after a grace period. This happens when a plan change moves an account from a paid plan, or from any pack, to limits that are lower for apps and instances running, workers per app, custom domains, fleets or the shortest schedule. A downgrade, a lapsed subscription and a pack taken away all count. Two things never start it:

- an account that never paid, even if it is over its limits. It gets the warnings above and new apps are refused, and nothing is turned off;
- a sponsored account. Making an account sponsored turns back on anything a lapse turned off.

Editing the catalog so a plan gets smaller does not start a lapse either. Change the accounts you mean one at a time.

Each fall starts 7 days of grace, with the same notice rule as above: nothing is turned off until grace has ended and an owner received notice at least 3 days earlier. During grace everything keeps working. After it, these are turned off:

- apps and instances beyond the plan's count, newest first, unless an owner chose which stay. Turning an app off turns off all its instances and workers;
- workers beyond the per-app count, newest first within each app;
- every custom domain, on a plan without custom domains. The platform address of an instance that is still covered keeps working.

Turned-off apps and instances still count toward the plan's limit, so new ones stay refused until the account deletes something or the plan grows. Deleting something brings the next turned-off thing back on within the hour.

A visitor to a turned-off site gets a plain page with a 503 status, marked not to be indexed. It says the site is not available and that the owner can sign in to find out why. It says nothing about plans or payment. A turned-off instance or worker is never woken: not by a request, a schedule or a scheduled run. One that was running stops at the next check. A move between regions still works.

Settings and data are kept. A custom domain stays attached, so nobody else can claim it, and its certificate keeps renewing. `carlos db pull` and `carlos db query` still work on a turned-off instance, because they read the copy the platform keeps, not the instance itself. The copy is as recent as the instance's last sync before it stopped.

Owners choose which apps, instances and workers stay on the account's keep page, `/a/<account>/plan/keep`, linked from the banner. Keeping an instance keeps its app, and the choice can be changed at any time. A change takes effect at once: whatever it turns back on, and whatever it now turns off if grace is over.

The account's owners get one email when something is turned off and then one a week, listing what is off and linking the keep page. The banner and the CLI warning line say the same.

Paying again turns everything back on straight away. The console records the change in the same request, and each box picks it up on its next check, within about five minutes. A further fall while things are off keeps what is already off and gives anything new its own 7 days.

`CARLOS_PLAN_LIMITS=off` on a box turns this off there, with every other plan limit: that box serves everything it hosts. So does a box that has never read the account's limits.

## Billing (operators)

Billing keeps each paying account's plan in step with its subscription at Stripe. When a subscription is paid, the account is on the plan and packs it bought. When the subscription ends, the account goes back to the default plan, and a fall from a paid plan or pack starts a lapse exactly as described above. Nobody can buy anything through the console yet: checkout, pack changes and the billing page come later. Until then, this section is for operators setting billing up in test mode.

Billing is off unless you turn it on, and it needs plans: `CARLOS_BILLING` without `CARLOS_PLAN_CATALOG` stops the console at start. Nothing switches billing on by itself.

### Turning it on

Every billing setting lives in the console's EnvironmentFile. None of them is a flag, a file in the bucket or a `carlos secrets` value, and the console never logs the key.

| Variable | What it holds |
| --- | --- |
| `CARLOS_BILLING` | `off`, `test` or `live`. Unset is `off`. |
| `CARLOS_PRICE_BOOK` | The path to the price book file. |
| `CARLOS_BILLING_PRICES` | A JSON object from each price key to its Stripe price id. |
| `CARLOS_STRIPE_SECRET_KEY` | A restricted key: `rk_test_` in test mode, `rk_live_` in live mode. |
| `CARLOS_STRIPE_ACCOUNT` | The Stripe account the key belongs to (`acct_`). |
| `CARLOS_STRIPE_WEBHOOK_SECRET` | The webhook signing secret (`whsec_`). |
| `CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS` | Optional. Up to two older signing secrets, comma separated, while you rotate. |

If any of them is wrong, the console refuses to start and names the variable, never its value.

Point Stripe's webhook at `https://<console>/billing/webhook`. When the console starts, it checks the account and every price in the book against Stripe before it accepts a webhook. Until that check passes, the webhook answers 503 and Stripe tries again later, so a console that starts while Stripe is unreachable catches up by itself.

### The price book

The price book is a file beside the catalog. It gives one yearly price for each paid plan and each pack, in each currency you sell (`usd`, `eur` and `gbp`), and names the catalog version it prices. Its status is `draft` or `approved`. Test mode accepts a draft. Live mode refuses one.

The price keys in `CARLOS_BILLING_PRICES` are `<book>/<plan>/<currency>` for a plan and `<book>/pack/<pack>/<currency>` for a pack, for example `2026-11-01-v1/personal/usd`. Give each Stripe price the same key in its `price_key` metadata. The start-up check compares them, so two prices can't be swapped by mistake. Stripe price ids never go in the book.

A book is never edited. To change a price, or to approve a draft, write a new book with a new version. The console remembers each version it has started with, and refuses to start if a version's content has changed.

### Billing problems

When the console sees something about a subscription it can't settle on its own, it leaves the plan alone and opens a billing problem. List them, and close one once you've dealt with it in the Stripe Dashboard:

```sh
carlos billing problems          # open problems
carlos billing problems -all     # closed ones too
carlos billing close -id 12 -note "refunded and cancelled in the dashboard"
```

The console can't close a problem while Stripe can still charge the subscription, an unpaid one included, and it can't see refunds, so your note is the record of what you did.

| Reason | What it means | What to do in Stripe |
| --- | --- | --- |
| `unrecognised` | A paid subscription whose prices aren't a purchase the console sells: an unknown price, mixed currencies, a second plan. | Refund the payment and cancel the subscription. |
| `second_subscription` | The account already has a live subscription and another one appeared. | Refund and cancel the newer one. |
| `not_billing_owned` | A paid subscription on an account whose plan an operator set or sponsored. Billing never overwrites those. | Refund and cancel, or move the account back to the default plan first if it should be billed. |
| `unknown_customer` | A subscription on a Stripe customer the console never created. | Find out where it came from, then refund and cancel. |
| `account_mismatch` | The subscription's metadata names a different account from its customer's. | Check both accounts, then refund and cancel. |
| `mode_mismatch` | A test-mode subscription reached a live console, or the other way round. | Check the webhook endpoints in each mode. |
| `discovery_failing` | For a day, the console has failed to read the subscriptions of a customer whose purchase it may have missed. It keeps trying every hour, and closes the problem itself once a read succeeds. | Check the customer in Stripe. If a subscription is paid, find out why the console can't read it. |
| `subscription_missing` | Stripe has no record of the account's current subscription. The account keeps its paid limits while the problem is open. | Find out what happened to it. Closing the problem while Stripe still has no such subscription ends it in the console and moves the account to the default plan. |
