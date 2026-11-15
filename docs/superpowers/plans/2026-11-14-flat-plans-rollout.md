# 🤖 Flat plans rollout (#1033): what Paul and an operator run

Branch `flat-plans`. Nothing here has been run against Stripe, live or
sandbox, and no deployment has changed. Every step below is for Paul or an
operator.

## What the branch changes

- Catalog `2026-11-14-v1` (`internal/plans/testdata/example-catalog.json`,
  the file the flagship installs as `/etc/carlos/plans.json`). Teams (key
  `community`) and Business are flat, with the limits a 10-member team had
  in `2026-10-20-v1`. Their ceilings are their own, scaled the same way, so
  no plan reaches more or less with packs than before. `max_members` is 3
  on Free and unset on every paid plan.
- Draft price book `deploy/billing/pricebook-2026-11-14-v1.json`. Teams is
  €50 / $60 / £45 a year and Business €500 / $600 / £450, the old per-member
  price times the 10-member minimum. Personal and the packs are unchanged.
- The console sells one plan item at quantity 1. Inviting, joining and
  removing people never touches billing. Seat authorisations, Match seats,
  seat drift and `seats_unpaid` are gone.
- A subscription bought under an earlier book is still recognised at any
  plan quantity from 1 to 10,000, and gets the flat plan's limits. It cannot
  upgrade in place: the earlier book's Teams and Business prices are per
  member, so quantity 1 would undercharge. The door refuses with the
  existing `change.book` copy, and the page offers no upgrade.

## Order: binary and config change together

The new console refuses a catalog with a `team` block (the current
`2026-10-20-v1`), naming the problem. The current console refuses the new
catalog, because `name` and `ceilings` are unknown fields to it. So the
binary, the catalog, the book and the price map swap in one restart, on
every console that runs plans: the flagship and dev.

A live console refuses a draft book. Until Paul approves the book, no
flagship console can run a binary built from this branch. **Merge only once
the approved book is on the branch**, or every console release from `main`
is blocked until then.

## 1. Paul approves (done, 2026-11-14)

Paul approved the draft `2026-11-14-v1` and the console copy (#1058,
#1057). As the process requires (`docs/site/plans.md`, "A book is never
edited"), the approval is a new file, `deploy/billing/pricebook-2026-11-14-v2.json`:
the draft's amounts with `"status": "approved"`. It is the script's default
`PRICE_BOOK` and the test's `approvedBook`. Its price keys start
`2026-11-14-v2/`. Below, `<book>` is `pricebook-2026-11-14-v2.json`.

## 2. Stripe sandbox (test mode; optional rehearsal)

```
CONSOLE_URL=https://console.carloku.com scripts/stripe-setup.sh --check
# then the same with --apply
```

It reuses the 8 products, the portal configuration, the coupon and the
webhook endpoint, and makes 24 prices with lookup keys
`2026-11-14-v2/...`. The script never renames anything, so rename the
product whose `metadata[carlos_product]` is `community` from "Community" to
"Teams" in the sandbox Dashboard.

## 3. Stripe live (after approval)

The script's default book is the approved one:

```
STRIPE_LIVE_ACCOUNT=acct_... CONSOLE_URL=https://console.carloku.com \
scripts/stripe-setup.sh --live            # dry run
... scripts/stripe-setup.sh --live --check
... scripts/stripe-setup.sh --live --apply
```

Then:

1. Rename the live product with `metadata[carlos_product]=community` to
   "Teams": Dashboard, Product catalog, the product, Edit. Or
   `stripe products update <prod_id> -d name=Teams --live`. Checkout pages
   and invoices show this name.
2. Build the console's price map from **both** books, so the existing
   subscription stays recognised. `OLD` is the current
   `CARLOS_BILLING_PRICES` from `/etc/carlos/billing.env`, `NEW` the one the
   live `--apply` printed:

   ```
   jq -cS -s '.[0] + .[1]' <(printf '%s' "$OLD") <(printf '%s' "$NEW")
   ```

## 4. Console config and release (flagship, then dev)

1. Cut a release with this branch, as usual.
2. On the console box, together:
   - `/etc/carlos/plans.json`: the new catalog, with the current file's
     `sponsor_accounts_before` line added back (it changes the catalog id,
     not its version, as before);
   - `/etc/carlos/<book>`: the approved book, root:root 0644, never edited
     afterwards;
   - `/etc/carlos/billing.env`: `CARLOS_PRICE_BOOK` pointing at it and
     `CARLOS_BILLING_PRICES` set to the merged map, in single quotes;
   - the new console binary;
   then restart `console.service`.
3. Rollback is the same four things put back together.
4. Dev runs in test mode, which accepts the draft book, so dev can take the
   draft with sandbox prices before approval.

The new catalog id republishes every account's limits record, as any
catalog change does.

## 5. The existing subscription

There is one paying customer. After step 4 their subscription is still on
book `2026-11-01-v1` at its current quantities, and the console gives it
the flat plan's limits.

- **Check first** which plan it is on and its plan item's quantity. On
  Teams or Business above 10 seats, the limits fall to the 10-member values
  at the restart, before the renewal they paid for. If so, give the account
  sponsored limits until renewal (`carlos accounts plan --sponsored`), or
  move it before the restart.
- **Move it to the flat price at renewal**, any time before its renewal
  date: one subscription update that swaps every item to the new book's
  price for the same plan or pack, the plan at quantity 1 and each pack at
  its current quantity, with no proration. All items in one call: a
  subscription with items from two books is not recognised.

  ```
  stripe subscriptions update sub_... --live -d proration_behavior=none \
    -d "items[0][id]=<plan item>"  -d "items[0][price]=<new plan price>" -d "items[0][quantity]=1" \
    -d "items[1][id]=<pack item>"  -d "items[1][price]=<new pack price>" -d "items[1][quantity]=<its current quantity>"
  ```

  Give every pack item its quantity explicitly: Stripe sets an item whose
  price changes to quantity 1 unless the request says otherwise, which
  would drop the packs the customer paid for. Before sending, list the
  subscription's items and quantities (`stripe subscriptions retrieve
  sub_... --live`); after, retrieve it again and check that each item's
  price is the new book's price for the same plan or pack, the plan item's
  quantity is 1, and each pack item's quantity matches the saved list.

  Nothing is charged now; the renewal invoice charges the flat price. The
  console's next sync adopts it under the new book, and in-place upgrades
  work again. This loosens the price, which the published promise allows
  ("tightening applies to new subscriptions only").

## 6. Verify

- `curl -sI https://console.carloku.com/` reports the new version.
- A Teams account's billing page shows "Teams" and a flat yearly price.
- `go run ./cmd/pricebook-export -catalog deploy/billing/catalog-2026-11-14-v1.json -book deploy/billing/<book>`
  regenerates the public export for the carloku pricing page, which
  follows in its own repo. (Until #1076 this said the testdata example
  catalog, which lacks the flagship's PDF allowances and sponsor cutoff, so
  the export named a catalog id the flagship does not run. The flagship's
  catalog is now recorded in `deploy/billing/`.)
