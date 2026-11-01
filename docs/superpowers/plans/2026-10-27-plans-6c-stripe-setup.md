# Plans 6c: Stripe setup runbook

This runbook sets up the Stripe objects that console billing (Plans 6a and 6b, merged to main) reads when it starts. It runs in the Carloku Sandbox (`acct_1UVFkoIiAD0xflDQ`) against the dev console, and in the live Carloku account against the flagship console (section 6).

It replaces the outline at the end of `2026-10-25-plans-6b-checkout-flow.md` ("Plan 6c: Stripe setup runbook (outline)"). Where the outline and the code differ, the code wins, and the differences are listed below.

These files come with it:

- `scripts/stripe-setup.sh` makes the objects with the stripe CLI, in the sandbox by default and in live mode with `--live` (section 6.3).
- `deploy/billing/pricebook-2026-11-01-v1.json` is the price book the prices are made from. It is `approved` (Paul, 2026-11-01), and it is the script's default.
- `deploy/billing/pricebook-2026-10-27-v1.json` is the draft it was approved from, with the same amounts. It stays as it is.
- `cmd/console/stripesetup_script_test.go` runs the script against a fake stripe CLI and checks its mode guards. No test calls Stripe.
- This runbook.

This file records no run against Stripe yet.

## 1. What the console needs

| Object | Count | Where its id goes |
| --- | --- | --- |
| Products: personal, community, business and the packs apps, disk, storage, email, bandwidth | 8 | nowhere; each price names its product |
| Prices: one per product and currency (usd, eur, gbp) | 24 | `CARLOS_BILLING_PRICES` |
| The locked customer portal configuration | 1 | `CARLOS_STRIPE_PORTAL_CONFIGURATION` |
| The house coupon | 1 | `CARLOS_STRIPE_HOUSE_COUPON` |
| The webhook endpoint at `https://<console>/billing/webhook` | 1 | its signing secret goes to `CARLOS_STRIPE_WEBHOOK_SECRET` |
| A restricted key, `rk_test_` or `rk_live_`, made by Paul in the Dashboard | 1 | `CARLOS_STRIPE_SECRET_KEY` |

The amounts, in minor units a year:

| Item | usd | eur | gbp |
| --- | --- | --- | --- |
| personal | 2800 | 2400 | 2200 |
| community, per member | 600 | 500 | 450 |
| business, per member | 6000 | 5000 | 4500 |
| pack apps | 1200 | 1000 | 900 |
| pack disk | 3600 | 3100 | 2800 |
| pack storage | 1200 | 1000 | 900 |
| pack email | 2400 | 2100 | 1900 |
| pack bandwidth | 4800 | 4100 | 3800 |

Community and Business are team plans: a price per member, with a minimum of 10 members (`internal/plans/testdata/example-catalog.json:56` and `:72`). In Stripe they are ordinary per-unit prices. The console sets the quantity.

## 2. Exact requirements from the code

These are what the console checks when it starts. The setup script applies the same rules to anything it finds or makes, and stops if an object breaks one.

### The console's variables (`cmd/console/billing.go`)

The console reads them in this order and stops at the first bad one, naming the variable and never its value.

- `CARLOS_BILLING` is `off`, `test` or `live`. Unset is off (`billing.go:25-31`).
- `CARLOS_PLAN_CATALOG` must be set when billing is on (`billing.go:33-35`, `cmd/console/main.go:1953`). It is a file path.
- `CARLOS_STRIPE_SECRET_KEY` starts `rk_test_` in test mode and `rk_live_` in live mode (`billing.go:36-43`, again in `internal/billingstripe/adapter.go:63-69`). A standard `sk_` key is refused.
- `CARLOS_STRIPE_ACCOUNT` starts `acct_` (`billing.go:44-47`). The readiness check also requires it to be the account the key belongs to, read from `GET /v1/account` (`adapter.go:267-273`, `merchant.go:17`).
- `CARLOS_STRIPE_WEBHOOK_SECRET` starts `whsec_` (`billing.go:48-51`). `CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS` is optional: up to two older `whsec_` secrets, comma separated, for a rotation (`billing.go:53-66`).
- `CARLOS_PRICE_BOOK` is the path to the price book file, not its content (`billing.go:67-74`). A live console refuses a draft book (`billing.go:72`).
- `CARLOS_BILLING_PRICES` is the price map (`billing.go:75`; format below).
- `CARLOS_STRIPE_PORTAL_CONFIGURATION` must start `bpc_` and be id-shaped (`billing.go:79-82`, `adapter.go:39-41`).
- `CARLOS_STRIPE_HOUSE_COUPON` is optional. If set, it must match `^[A-Za-z0-9_-]{1,200}$` (`billing.go:83-86`, `internal/billingstripe/catalog.go:285`).

The console records each book version's digest the first time it starts with it. If the file under that version changes later, the console refuses to start (`cmd/console/main.go:377`). To change a price, write a new book with a new version.

### Price keys and the price map (`internal/billing/prices.go`)

- A plan's key is `<book>/<plan>/<currency>`. A pack's key is `<book>/pack/<pack>/<currency>` (`prices.go:35-42`). The book's version is part of every key, so the approved book has keys of its own: `2026-11-01-v1/personal/usd`, `2026-11-01-v1/community/eur`, `2026-11-01-v1/pack/apps/gbp` and so on, 24 in all.
- The currency must be `usd`, `eur` or `gbp`, lower case (`prices.go:59`, `internal/plans/pricebook.go:34`).
- `CARLOS_BILLING_PRICES` is one JSON object from price key to Stripe price id, for example `{"2026-11-01-v1/personal/usd":"price_..."}` (`prices.go:77-119`). Each id must match `^price_[A-Za-z0-9]{1,250}$` (`prices.go:26`). The same key twice is refused (`prices.go:92`), and so is one id under two keys (`prices.go:104`). Every price of the configured book must be in it (`prices.go:113-117`). Keys of other book versions are allowed, so a subscription bought under an older book keeps working (`prices.go:107`). The whole value is at most 64 KiB (`prices.go:24`).
- In a systemd EnvironmentFile the value must be inside single quotes. Without them, systemd treats the JSON's double quotes as quoting and strips them. The script prints it that way.

### Each price (`internal/billingstripe/adapter.go:385-449`)

For every price in the map under the configured book, the readiness check reads `GET /v1/prices/<id>` with `currency_options` expanded (`catalog.go:107`) and requires all of these:

- the book prices it (`adapter.go:394`);
- active (`:396`), and in the console's mode (`:398`);
- in the key's currency (`:400`), at the book's amount exactly (`:402`);
- recurring once a year: interval `year`, interval count 1 (`:404`);
- usage type `licensed` (`:406`), billing scheme `per_unit` (`:408`), tax behaviour `exclusive` (`:410`);
- no `transform_quantity` (`:412`);
- no currency option except its own currency at its own amount (`:414`, `:430-449`);
- `metadata[price_key]` equal to its key (`:416`).

Each price's product must be active and in the same mode (`adapter.go:285-295`). The product's tax code is not checked.

The code never reads a price's `lookup_key`. The script sets `lookup_key` to the price key anyway, so it can find a price again. The products carry `metadata[carlos_product]` (`personal`, `pack/apps` and so on) for the same reason. The code does not read that either.

### The price book (`internal/plans/pricebook.go`)

- Unknown fields, the same key twice and trailing content are refused (`pricebook.go:74-89`).
- `status` is `draft` or `approved` (`:142`). `catalog_version` must equal the installed catalog's `version` (`:145`).
- Every paid plan in the catalog is priced, and nothing else is (`:183-205`). Every pack a paid plan offers is priced, and nothing else is (`:206-218`). No paid plan may be called `pack` (`:191`).
- Each price is above 0 and at most 100,000,000 minor units (`:41`, `:233-238`), in exactly the book's currencies (`:228-244`).

Both books are priced against catalog `2026-10-20-v1`, the spec's catalog (`internal/plans/testdata/example-catalog.json:2`). That is the catalog dev runs: on 2026-11-01 the dev bucket's `control/plans.json` said `2026-10-20-v1@063079f07e32`, the example catalog's exact id. The flagship runs no catalog yet. Both books load cleanly, and `TestRepoPriceBooksLoad` keeps it so:

```sh
go run ./cmd/pricebook-export -catalog internal/plans/testdata/example-catalog.json \
  -book deploy/billing/pricebook-2026-11-01-v1.json
```

Its `country_currency` list is the one from the example book: the 27 EU states pay in eur, GB in gbp and everyone else in usd. Paul approved it with the amounts.

Plan 6a's outline expects deployment catalogs and books to live in the deployment's own infrastructure repo, in a `plans/` directory that Plan 7 creates. Until that exists, the book lives here, and the console box keeps a copy at the path `CARLOS_PRICE_BOOK` names.

### The locked portal configuration (`adapter.go:308-349`)

The check reads `GET /v1/billing_portal/configurations/<id>` and requires:

- active (`:325`), in the console's mode (`:327`);
- payment method update on (`:329`) and invoice history on (`:331`);
- subscription update off (`:333`) and cancellation off (`:335`);
- customer update either off, or limited to `address`, `name` and `tax_id` (`:311`, `:337-343`).

The code does not read pause. The outline wants it off, and it is off unless someone turns it on. The script does not send it, and refuses a configuration whose read-back shows it on. The code ignores `business_profile` and the default return URL (`portal.go:34-39`). The console passes its own return URL with each portal session (`client.go:749`).

### The house coupon (`adapter.go:351-383`)

The check reads `GET /v1/coupons/<id>` with `applies_to` expanded (`catalog.go:298`) and requires:

- valid (`:362`), in the console's mode (`:364`);
- 100% off (`:366`) with no amount off (`:368`);
- duration `forever` (`:370`);
- not limited to any products (`:372`);
- no `max_redemptions` (`:374`) and no `redeem_by` (`:376`).

The code does not check for a promotion code. A house Checkout sends the coupon directly as `discounts[0][coupon]`, and only other Checkouts allow promotion codes (`client.go:704-711`). The script makes no promotion code.

### The webhook endpoint

- The route is `POST /billing/webhook` (`internal/console/server.go:1935`). It answers 404 with billing off and 503 until the readiness check has passed, so Stripe tries again later (`internal/console/billingwebhook.go:16-38`).
- The console uses six events: `checkout.session.completed`, `customer.subscription.created`, `customer.subscription.updated`, `customer.subscription.deleted`, `invoice.paid` and `invoice.payment_failed` (`adapter.go:176-199`). Other events are ignored.
- The API version is pinned to `2025-02-24.acacia` on every call (`client.go:34`, `:251`). The endpoint must use the same version, because the handler reads `subscription` directly off an invoice event (`adapter.go:187-198`), and later versions move that field.
- A signature older or newer than 5 minutes is refused (`webhook.go:15`), so the console box's clock matters.

### The restricted key

These are the endpoints `internal/billingstripe` calls:

| Endpoint | Method | Used for |
| --- | --- | --- |
| `/v1/account` | GET | the readiness check's account match (`merchant.go:17`) |
| `/v1/prices/<id>` | GET | readiness and the clock probe (`catalog.go:107`, `prepared.go:461`) |
| `/v1/products/<id>` | GET | readiness (`merchant.go:67`) |
| `/v1/coupons/<id>` | GET | readiness (`catalog.go:298`) |
| `/v1/billing_portal/configurations/<id>` | GET | readiness (`portal.go:123`) |
| `/v1/billing_portal/sessions` | POST | Payment and invoices (`client.go:764`) |
| `/v1/customers`, `/v1/customers/<id>` | POST, GET | the account's customer (`customer.go:171`, `:205`, `:221`) |
| `/v1/checkout/sessions` and `.../<id>`, `.../<id>/expire` | POST, GET, list | Checkout (`prepared.go:72`, `client.go:726`, `:738`, `catalog.go:162`, `prepared.go:346`) |
| `/v1/subscriptions/<id>`, `/v1/subscriptions` | GET, POST, list | sync, packs, upgrades, renewal (`client.go:786`, `:940`, `prepared.go:138`, `:149`, `:321`) |
| `/v1/subscription_items/<id>` | POST | seat and pack quantities (`client.go:839`, `:891`) |
| `/v1/invoices`, `/v1/invoices/<id>/lines` | list | the late-restore check (`prepared.go:398`, `:420`) |

`ActiveTaxRegistrations` (`catalog.go:209`) has no caller, so the key does not need tax registrations. Plan 6a's outline listed them; the 6b outline does not.

## 3. Where the outline and the code differ

- **Price keys.** The outline says only "set to the key". The keys are `<book>/<plan>/<currency>` and `<book>/pack/<pack>/<currency>`. The team plans' keys are plain `community` and `business`, with no "per member" in them.
- **`CARLOS_BILLING_PRICES`.** The outline gives no format. It is a JSON object from price key to price id. Every price of the configured book must be there, and it must be single-quoted in an EnvironmentFile.
- **`CARLOS_PRICE_BOOK`.** It is a file path. The book's `catalog_version` must equal the installed catalog's version.
- **Pause.** The outline wants it off. The code does not check it.
- **The house coupon.** The code also refuses an amount off, and "unrestricted" means three things: no products, no redemption limit and no deadline. "No promotion code" is not checked. The console just never offers one with the house coupon.
- **Price checks the outline leaves out.** Active, the right mode, an active product, no quantity transform, no second currency, and an interval count of 1.
- **The account read.** The readiness check reads `GET /v1/account`. The outline's key permissions have no row for it (see step 4).
- **The webhook path, the API version, the six events and `metadata[price_key]`** all match the outline.
- **Rotation.** `CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS` exists but is missing from the outline's list of variables.

## 4. The sandbox run

Everything in this section happens in the Carloku Sandbox (`acct_1UVFkoIiAD0xflDQ`) and on the dev console (`https://platform.dev.carlosframework.com`). None of it touches live.

### 4.1 Before you start

- The dev console runs a build that includes Plans 6a and 6b, with billing off. `https://platform.dev.carlosframework.com/billing/webhook` answers 404.
- The dev console has a plan catalog with version `2026-10-20-v1`. It has had one since 2026-10-28 (the marker above). If it ever has none, install `internal/plans/testdata/example-catalog.json` as `/etc/carlos/plans.json`, with `sponsor_accounts_before` set as in 6.4, and set `CARLOS_PLAN_CATALOG`.
- The stripe CLI is logged in to the sandbox: `stripe login`, then pick the Carloku Sandbox. Unset `STRIPE_API_KEY` in that shell; the script refuses a live key there anyway.

### 4.2 Run the script

From a checkout of main:

```sh
export CONSOLE_URL=https://platform.dev.carlosframework.com
export STRIPE_TAX_CODE=txcd_10103000   # the default; see 6.2
scripts/stripe-setup.sh                # dry run: sends nothing, prints every command
scripts/stripe-setup.sh --check        # reads only: what exists, what is wrong, what is missing
scripts/stripe-setup.sh --apply        # makes what is missing
scripts/stripe-setup.sh --check        # again: everything exists and nothing is wrong
```

Optional inputs: `PORTAL_HEADLINE`, `PORTAL_PRIVACY_URL`, `PORTAL_TERMS_URL`, `PORTAL_RETURN_URL` (default `$CONSOLE_URL/`), `PORTAL_CUSTOMER_UPDATES` (default `address name tax_id`), `HOUSE_COUPON_NAME`, `PRODUCT_NAME_<NAME>` and `STRIPE_PROJECT_NAME`. `scripts/stripe-setup.sh --help` lists them.

What the script does:

- It checks that the CLI is on the expected account (`STRIPE_ACCOUNT`, default `acct_1UVFkoIiAD0xflDQ`) and in test mode: `GET /v1/balance` must say `livemode: false`. Every object it reads or makes must say `livemode: false`. Without `--live` it never passes `--live`, and it refuses a live `STRIPE_API_KEY` or a set `STRIPE_LIVE_ACCOUNT`.
- It finds existing objects first: products by `metadata[carlos_product]`, prices by `lookup_key` or `metadata[price_key]` on their product, the portal configuration by `metadata[carlos_portal]=locked`, the coupon by `metadata[carlos_coupon]=house` and the endpoint by its URL. It looks only at live objects: active products, prices and portal configurations, valid coupons and enabled endpoints. It makes only what is missing, so running it twice makes nothing the second time.
- It never deletes, archives or edits anything. If something exists but breaks a rule in section 2, it stops, names the object and the rule, and leaves the fix to you in the Dashboard.
- Each create carries an idempotency key naming the book version (`stripe-setup:<book>:<kind>:<name>`). If a response gets lost, running again within 24 hours returns the same object instead of a second one.
- After every create it reads the object back by id. It stops unless the object is active, in the run's mode, and the one it asked for (key, amount, metadata). A create Stripe answers by replaying an earlier response, for an object archived since, therefore stops the run (section 7).
- If it makes the webhook endpoint, it writes `CARLOS_STRIPE_WEBHOOK_SECRET=whsec_...` to a file of its own and prints only the file's path. Before any write, `--apply` makes a new 0700 directory with `mktemp -d` (under `$TMPDIR`) and creates the file in it, 0600, holding it open; the secret goes through that descriptor. If no endpoint is made, the file and directory are removed. The secret never goes to stdout or stderr, so it stays out of logs and transcripts. Move it into 1Password and the console's EnvironmentFile (4.4), then delete the file and its directory. If you lose it, roll the secret in the Dashboard.
- It refuses to run traced (`bash -x`, `xtrace` in an inherited `SHELLOPTS`, or `BASH_XTRACEFD` set) or with `BASH_ENV` set, before it touches a key: a trace would print the secret.
- It looks only at the account's own webhook endpoints. An endpoint of a Connect application (`application` set) at the same URL gets connected accounts' events, so it is ignored and the account's endpoint is made beside it.
- At the end it prints the console's non-secret variables, ready to paste.

Two questions only the sandbox can answer:

- Whether Stripe accepts `name` in the portal's `allowed_updates` at `2025-02-24.acacia`. If it refuses, run again with `PORTAL_CUSTOMER_UPDATES="address tax_id"`. The console accepts any subset.
- Whether the portal configuration needs a `business_profile` at this API version. If it does, set `PORTAL_PRIVACY_URL` and `PORTAL_TERMS_URL`.

### 4.3 What Paul does in the Dashboard

All of this happens in the sandbox. The CLI cannot do it, or should not.

1. **Stripe Tax.** Every Checkout sets `automatic_tax[enabled]=true` (`client.go:697`). Stripe Tax needs to be set up in the sandbox (head office address, and at least one registration if you want to see a tax line), or every Checkout create fails.
2. **Retries.** Billing, Revenue recovery, Retries: when all retries fail, cancel the subscription (outline step 6). There is no API for this.
3. **The restricted key.** Developers, API keys, Create restricted key. Name it after the console it is for, for example `console dev`. Set these permissions and leave every other one at None:

   | Dashboard permission | Level | Why |
   | --- | --- | --- |
   | Checkout Sessions | Write | create, read, list and expire Checkout sessions, including a customer's |
   | Customers | Write | create, update and read the account's customer |
   | Subscriptions | Write | read, list and change subscriptions, and their items (seat and pack quantities) |
   | Customer portal | Write | open portal sessions |
   | Billing portal configurations (if the Dashboard lists it on its own row) | Read | the readiness check reads the locked configuration |
   | Prices | Read | readiness and the clock probe |
   | Products | Read | readiness |
   | Coupons | Read | readiness reads the house coupon |
   | Invoices | Read | the late-restore check (Call 18, granted 2026-10-25) |
   | Accounts | Read | the readiness check's account match, `GET /v1/account` |

   Leave these at None: Refunds, Charges, Events, Webhook endpoints, API keys and Subscription schedules.

   The outline had no row for `GET /v1/account`. The sandbox key has Accounts Read for it. If the readiness check still fails with "reading the account", note here which row fixed it.

   If the Dashboard shows subscription items on a row of its own, set it to Write.

   The key starts `rk_test_`. Stripe shows it once. It goes into 1Password and the console's EnvironmentFile (4.4), and nowhere else: not a file in a repo, not a ticket, not a chat.

### 4.4 The dev console's environment

The dev console's systemd unit, `/etc/systemd/system/console.service`, exists only on the dev console box (carlos-dev-ie: profile `kass`, eu-west-1, `i-05498eada6f0afd23` when last recorded; confirm the instance before using it). It is not in any repo. Its drop-ins already follow one pattern: `console.service.d/release-key.conf` loads `EnvironmentFile=-/etc/carlos/release.env` (root:root 0600). Billing gets a drop-in of its own the same way.

1. Look at what the unit loads now:

   ```sh
   systemctl cat console.service | grep -i EnvironmentFile
   ```

   `/etc/carlos/host.env` is shared with the box's other units, so the Stripe secrets do not go there.
2. Copy `deploy/billing/pricebook-2026-11-01-v1.json` to `/etc/carlos/pricebook-2026-11-01-v1.json` (root:root 0644). Never edit it in place afterwards (section 2).
3. Write `/etc/carlos/billing.env`, root:root, mode 0600, holding:
   - the block the script printed (`CARLOS_BILLING=test`, `CARLOS_PLAN_CATALOG`, `CARLOS_PRICE_BOOK`, `CARLOS_BILLING_PRICES` in single quotes, `CARLOS_STRIPE_ACCOUNT`, `CARLOS_STRIPE_PORTAL_CONFIGURATION`, `CARLOS_STRIPE_HOUSE_COUPON`);
   - `CARLOS_STRIPE_SECRET_KEY=rk_test_...`, the key from 4.3;
   - `CARLOS_STRIPE_WEBHOOK_SECRET=whsec_...`, the line in the file whose path the script printed.

   Keep the secrets off any command line, and out of SSM send-command output. Either put them in SSM Parameter Store as SecureStrings and have the box read them (the pattern in `2026-10-05-scanner-host-rollout.md`, Task 9, steps 3 and 5), or type them in an interactive session on the box.
4. Add `/etc/systemd/system/console.service.d/billing.conf`:

   ```ini
   [Service]
   EnvironmentFile=/etc/carlos/billing.env
   ```

   There is no leading `-`. If the file goes missing, the unit fails to start, instead of starting with billing quietly off.
5. Restart and check:

   ```sh
   systemctl daemon-reload && systemctl restart console.service
   journalctl -u console.service -n 50
   ```

   If a variable is wrong, the console stops and names it. If so, fix the file and run `systemctl reset-failed console.service` before you start it again. Otherwise, wait for the readiness check to pass. `/billing/webhook` then stops answering 503, and the Dashboard's webhook page shows deliveries succeeding once there are events.

To turn billing off again, set `CARLOS_BILLING=off` and restart. Nothing at Stripe changes.

## 5. The dev rehearsal (outline step 9)

Use test clocks, and the sandbox's test cards. Tick each line on dev:

- [ ] `/upgrade` while signed out, through sign-up, to Checkout.
- [ ] Personal with packs. Community at 4 members and at 12.
- [ ] A declined pack raise, then paid from the portal. A resubmit refused while it is pending. A pending update left to expire.
- [ ] A deleted pack restored and charged above its paid count.
- [ ] A buy-back refused within 25 h of renewal, and allowed after it.
- [ ] A delayed renewal webhook, followed by a pack request.
- [ ] Member joins with a good card, a declining card and a dropped connection (check `Idempotent-Replayed`). Two joins at once. A join using an already-paid seat inside the margin.
- [ ] A leave, then a rejoin. Match seats after a CLI removal.
- [ ] Personal to Business (`pending_if_incomplete` with a price swap).
- [ ] Stopping and resuming renewal.
- [ ] Deletion refused while renewing, while collecting, and with an unresolved resume-renewal request, then allowed.
- [ ] An expiry racing a completed Checkout.
- [ ] A Checkout create with a lost response, continued from the page.
- [ ] A 409 while a request is in flight.
- [ ] An operator closing `operation_unresolved` from the Dashboard request log.
- [ ] The renewal invoice read used by the late-restore check.
- [ ] A failed renewal, then cancellation. Out-of-order events. `incomplete_expired`. Webhook secret rotation (with `CARLOS_STRIPE_PREVIOUS_WEBHOOK_SECRETS`).
- [ ] Readiness refusing a wrong price, an unlocked portal and a bad coupon, with backoff.
- [ ] A house account at zero. The customer-currency lock.

Also record the answers to the questions the code leaves open:

- [ ] What shape Stripe returns for a single-currency price's expanded `currency_options` (`adapter.go:422-429`). Either shape passes.
- [ ] Whether `name` was accepted in the portal's `allowed_updates` (4.2).
- [ ] That Accounts Read is enough for `GET /v1/account` (4.3).

## 6. Live

### 6.1 Decided (Paul)

- **Product names (2026-10-31, copy review):** Personal, Community, Business, Apps pack, Disk pack, Storage pack, Email pack, Bandwidth pack. These are the script's defaults. The coupon is named `House`, also the default.
- **Price book (2026-11-01, "Go ahead with live price book"):** `deploy/billing/pricebook-2026-11-01-v1.json`, status `approved`, with the draft's amounts, currencies and country map. Its price keys are `2026-11-01-v1/<plan>/<currency>` and `2026-11-01-v1/pack/<pack>/<currency>`.
- **Tax (2026-10-31):** as Tito Go does it. Irish customers always pay VAT. An EU business with a VAT number gets the reverse charge, and other EU customers pay VAT through OSS. Everyone else pays no tax. Prices are exclusive: tax is added on top.
- **Existing accounts (2026-10-31):** every account that exists at switch-on is sponsored with no limits, through the catalog's `sponsor_accounts_before` (6f1f6ca, in v0.33.1 and later; `docs/site/plans.md`, "Sponsored accounts"). This replaces per-account `carlos accounts plan --sponsored` and the measurement tool, which is not needed for launch. It meets the switch-on condition (2026-10-27, #439): existing users do not start paying.
- **What "existing" means (2026-11-01):** an account created before the cutoff; one created at or after it, during the switch-on window included, is a new account on the normal plan, like any later signup.
- **One-off sponsoring:** `deploy/billing/sponsored-unlimited.json` holds exactly the limits the console gives at launch, for an operator who later sponsors one account by hand: `carlos accounts plan --console https://console.carloku.com --account <sqid> --set free --sponsored deploy/billing/sponsored-unlimited.json --reason "..."`. `TestSponsoredUnlimitedFileIsTheLaunchSponsorship` keeps it equal to the console's own and checks the plan door accepts it.
- **The ops account** (`bab`) is exempt from plans and billing (a2e23ba, in v0.33.0 and later). Nothing to do for it.

### 6.2 Tax in the code

Every Checkout sets `automatic_tax[enabled]=true` (`client.go:708`) and `tax_id_collection[enabled]=true` (`prepared.go:80`). Stripe Tax works out the tax from the customer's address and VAT number, using the account's registrations, and charges none where there is no registration. Every price is `tax_behavior=exclusive`. So the Tito Go rules come from the registrations: Ireland, and the EU One Stop Shop.

The product tax code is `txcd_10103000`, "Software as a service (SaaS), personal use". Stripe's note says personal versus business use (`txcd_10103001`) matters only for US sales. **The accountant confirms the code.** This does not block switch-on, because the console never reads it. If the accountant picks another code before the live `--apply`, set `STRIPE_TAX_CODE`. After that, change it on each product in the Dashboard; the script only warns about a different code. A question to take along: does anywhere outside the EU, the UK for example, need a registration of its own? Until there is one, Stripe charges no tax there.

### 6.3 The script's live path

`scripts/stripe-setup.sh --live` makes the same objects as the sandbox run, from the approved book. The guards:

- `--live` needs `STRIPE_LIVE_ACCOUNT=acct_...`, the live account's id. That is the second confirmation. The script refuses the run if the variable is unset, names the sandbox, or disagrees with `STRIPE_ACCOUNT`. Without `--live`, a set `STRIPE_LIVE_ACCOUNT` is refused.
- It refuses a price book that is not `approved`, dry runs included.
- Every call carries `--live`. `GET /v1/account` must report `STRIPE_LIVE_ACCOUNT`, `GET /v1/balance` must say `livemode: true`, and every object it lists or makes must say `livemode: true`. A test object in a live list stops the run.
- `STRIPE_API_KEY`, if set, overrides the CLI's login. With `--live` it must be an `sk_live_` or `rk_live_` key. Without `--live` a live key is refused.
- The dry run sends nothing, and `--check` only reads, exactly as in the sandbox.
- As in the sandbox, every create is read back by id before it is used, the webhook signing secret goes only to the script's own file, and a traced run is refused (4.2).
- The printed block says `CARLOS_BILLING=live`.

`cmd/console/stripesetup_script_test.go` runs every one of these against a fake stripe CLI.

The script talks to Stripe through the stripe CLI. That uses the `stripe login` session unless `STRIPE_API_KEY` is set. For the live run, use the login, so no extra live key exists. If the login cannot get live access, Paul can make a one-off `rk_live_` setup key instead. It needs Write on Products, Prices, Coupons, Customer portal and Webhook endpoints, and Read on Balance and the account. Export it as `STRIPE_API_KEY` in the one shell that runs the script, and delete the key in the Dashboard straight after.

### 6.4 Still open before live

Paul's four steps in 6.5 (1 to 4), and the accountant's word on the tax code (6.2), which does not block. The sandbox run (section 4) and the dev rehearsal (section 5) are not recorded here as done. A sandbox `--apply` with the approved book is the cheap way to catch a problem before the live run.

The flagship console's files are set by hand on its box, as in 4.4, until #453 brings console configuration into carloku-infrastructure.

### 6.5 Switch-on, in order

Paul, in the live Carloku account's Dashboard:

1. **Stripe Tax:** the head office address, and registrations for Ireland and the EU One Stop Shop (Union scheme). Without Stripe Tax set up, every Checkout create fails.
2. **Retries:** Billing, Revenue recovery, Retries: when all retries fail, cancel the subscription. There is no API for this.
3. **Live access for the setup run:** on DOCS-T1, run `stripe login`, choose the live Carloku account, and allow live mode. If the Dashboard asks, an Administrator first turns on CLI access (Settings, Team and security, MCP and CLI access). Send us the live account id (`acct_...`).
4. **The console's key:** Developers, API keys, Create restricted key, in live mode. Name it `console carloku`. Give it the same permissions as the sandbox key, the table in 4.3 with Accounts Read included, and leave everything else at None. It starts `rk_live_`, and Stripe shows it once. Save it in 1Password beside the sandbox key, and nowhere else.

Then us:

5. **The live setup run,** from a checkout of main with this change merged:

   ```sh
   export CONSOLE_URL=https://console.carloku.com
   export STRIPE_LIVE_ACCOUNT=acct_...        # from step 3
   scripts/stripe-setup.sh --live             # dry run: sends nothing
   scripts/stripe-setup.sh --live --check     # reads only
   scripts/stripe-setup.sh --live --apply     # makes the 8 products, 24 prices, portal, coupon, endpoint
   scripts/stripe-setup.sh --live --check     # everything exists, nothing wrong
   ```

   The webhook signing secret is only in the file whose path the `--apply` run printed. Move it into 1Password, and from there into the flagship's `billing.env` (step 6). Then delete the file and its directory, by the printed path. Whatever the sandbox run learnt about the portal (4.2) applies here too.
6. **The flagship console's files,** shaped as in 4.4, on a console running v0.33.1 or later:
   - `/etc/carlos/plans.json`: the example catalog, version `2026-10-20-v1`, plus `"sponsor_accounts_before"`, written last (step 7). Keep the version: the book prices `2026-10-20-v1`, and a new catalog version would need a new book.
   - `/etc/carlos/pricebook-2026-11-01-v1.json`, root:root 0644, never edited afterwards.
   - `/etc/carlos/billing.env`, root:root 0600: the block step 5 printed (`CARLOS_BILLING=live`, `CARLOS_PLAN_CATALOG`, `CARLOS_PRICE_BOOK`, `CARLOS_BILLING_PRICES` in single quotes, `CARLOS_STRIPE_ACCOUNT`, `CARLOS_STRIPE_PORTAL_CONFIGURATION`, `CARLOS_STRIPE_HOUSE_COUPON`), plus `CARLOS_STRIPE_SECRET_KEY` from step 4 and `CARLOS_STRIPE_WEBHOOK_SECRET` from step 5. The secrets reach the box through SSM SecureStrings or an interactive session, never a command line.
   - `console.service.d/billing.conf` with `EnvironmentFile=/etc/carlos/billing.env`, no leading `-`.

   With the catalog in `billing.env`, plans and billing go on together.
7. **The cutoff, then one restart.** The console refuses a cutoff later than its start, so the cutoff comes before the restart. An account created between the two is a new account (6.1), not sponsored.
   1. With every other file in place, set `sponsor_accounts_before` in `/etc/carlos/plans.json` to the next whole second, for example the output of `date -u -d '+1 second' +%Y-%m-%dT%H:%M:%SZ`.
   2. Once that second has passed, `systemctl daemon-reload && systemctl restart console.service`.
   3. In the log:
      - `console: sponsored N existing accounts with no limits (created before ...)`. N is every account created before the cutoff but the ops one. `PLANS ARE OFF` instead means sponsoring failed: plans and billing both stay off, and the log says why.
      - `console: billing is ready`. `billing not ready:` names the object and the rule. `scripts/stripe-setup.sh --live --check` shows the same from Stripe's side.
      - `https://console.carloku.com/billing/webhook` no longer answers 503.
8. **A first house-account Checkout at zero,** on a new account. Billing refuses Checkout for a sponsored account, and every account from before the cutoff is sponsored now, so make a fresh one. Never use `bab`, which has no billing:

   ```sh
   carlos accounts create --console https://console.carloku.com --name house-checkout
   carlos billing house --console https://console.carloku.com -account <its sqid> -on -note "first live checkout"
   ```

   Buy Personal from its billing page. Checkout shows a total of 0, the webhook delivery succeeds in the Dashboard, and the account's billing page shows Personal.
9. Then publish `https://console.carloku.com/upgrade?plan=<plan>&currency=<cur>` and the pricing page (Plan 7).

To turn billing off again, set `CARLOS_BILLING=off` and restart. Nothing at Stripe changes. Plans stay on, and the existing accounts stay sponsored.

## 7. If something is wrong

- **The console refuses to start.** The log names the variable. Fix `/etc/carlos/billing.env`, run `systemctl reset-failed console.service` and start it again. Or set `CARLOS_BILLING=off`.
- **The readiness check fails.** The log names the price key or the object, and the rule it broke. Run `scripts/stripe-setup.sh --check` to see the same thing from the Stripe side.
- **A wrong object was made.** Replacing an object within one book version is not supported. Archive the wrong object in the Dashboard (archive a price or product, deactivate a portal configuration, delete a coupon, disable an endpoint). Then write a new book version: a new file and version, with the same or corrected amounts, which gives every price a new key and every create a new idempotency key. Run the script with `PRICE_BOOK` set to the new book, and point `CARLOS_PRICE_BOOK` and `CARLOS_BILLING_PRICES` at it. Prices and products that have been used cannot be deleted, only archived.
- **The script stops with "Stripe replayed an earlier create".** That is the same case: it asked for an object under a key it used before, and Stripe answered with the earlier object, which has since been archived or changed. The script will not use it. Write a new book version, as above.
