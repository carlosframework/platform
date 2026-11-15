# 🤖 Free storage, scanning and hourly email (#1076): what Paul and an operator run

Branch `free-storage-250`. Nothing here has been run, and no deployment has
changed. Every step is for Paul or an operator.

## Where the catalogs live now

`deploy/billing/catalog-<version>.json`, beside the price books that price
them. Each is the exact file a console installs as `/etc/carlos/plans.json`
and the file the public export is built from. `internal/plans/testdata/`
keeps fixtures only.

- `catalog-2026-11-14-v1.json`: the flagship's catalog as installed
  (`2026-11-14-v1@6f2e7f29d318`, read from `control/plans.json` on
  2026-11-15). `TestRepoCatalogIsTheFlagships` pins that id. Never edit it.
- `catalog-2026-11-15-v1.json` (draft, with draft book
  `pricebook-2026-11-15-v1.json`): Free gets 50 MB of object storage,
  self-serve, always scanned (`storage_self_serve`,
  `storage_scan_required`), 5 emails an hour beside 50 a day
  (`email_per_hour`), and keeps 1 GB for accounts approved for storage
  before 2026-11-15 (`kept_storage`). Every paid plan, pack, ceiling, the
  PDF allowances and the sponsor cutoff are the flagship's.

## 1. Paul approves (done, 2026-11-15, #1086)

Paul approved the figures, the cutoff, the copy (two reviews) and the book.
As the process requires, the approval is a new file,
`deploy/billing/pricebook-2026-11-15-v2.json`: the draft's amounts with
`"status": "approved"`. It is the script's default `PRICE_BOOK` and the
test's `approvedBook`. The catalog keeps its version, `2026-11-15-v1`.

## 2. Stripe: needed, even though Free has no price

The console's price map must hold a price for every key of the book it
runs (`billing.ParsePriceMap`), and keys carry the book version
(`2026-11-15-v2/personal/eur`). One Stripe price cannot serve two keys.
So the new book needs 24 new prices, at the same amounts, live and in the
sandbox: `scripts/stripe-setup.sh` as in the flat-plans runbook, steps 2
and 3 (`--check`, then `--apply`; it reuses the products, portal, coupon
and webhook). Then merge its printed map into `CARLOS_BILLING_PRICES`
beside the current keys, so subscriptions bought under 2026-11-14-v2 stay
recognised:

```
jq -cS -s '.[0] + .[1]' <(printf '%s' "$OLD") <(printf '%s' "$NEW")
```

No subscription moves: the amounts are unchanged, and an earlier book's
subscription keeps its price keys for life.

## 3. Order: binary first, then the catalog

A console from before this branch refuses the new catalog (unknown fields
`storage_scan_required`, `email_per_hour`, `kept_storage`). This branch's
console reads the old catalog unchanged. So: release, roll the console, then
swap `/etc/carlos/plans.json` (copied byte for byte from
`deploy/billing/catalog-2026-11-15-v1.json`), the approved book and the price
map together, and restart. Check before restarting: the installed file's id
(`go test ./internal/plans -run TestRepoCatalogsLoad` names it) and that the
book loads against it.

The first limits pass after the restart records 1 GB kept on each Free
account approved before the cutoff (one today, `bgc`; the eleven other
approved accounts are launch-sponsored and unaffected) and republishes every
account's limits under the new catalog id.

## 4. Behaviour changes to expect

- Every non-sponsored account whose plan sets `storage_self_serve` (Free
  under the new catalog, and Personal, Teams and Business already) can
  provision its app's store with `carlos store create` and no approval. Paid
  plans' flag was never read before this branch. Sponsored accounts still
  apply.
- Free self-serve stores are scanned and enforce from creation. They need
  the deployment's engine on (`carlos system antivirus`), and refuse an
  environment store or a client-encrypted attestation.
- CLIs from before this release do not know `self_serve` and keep telling a
  Free member to apply; the release notes should say to update.
- Free accounts are held back for the rest of the UTC hour after about 5
  sends in it. The resume runs on the hourly grace pass, so a hold can last
  into the next hour.

## 5. Export and the pricing page

```
go run ./cmd/pricebook-export -catalog deploy/billing/catalog-2026-11-15-v1.json \
  -book deploy/billing/pricebook-2026-11-15-v2.json
```

The export carries `email_per_hour` and `storage_scan_required` in Free's
limits (additive in schema 3). The carloku page needs copy for both before
it shows them.
