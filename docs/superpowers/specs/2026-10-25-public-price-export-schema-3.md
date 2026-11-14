# Public price export, schema 3

The public export is what a pricing page renders from. It joins a plan
catalog and the price book that prices it into one JSON file, so the page
and the console can never quote different prices or limits. Schema 3
replaces schema 2, which replaced schema 1 (amadan discussion #198). Schema
1 carried bands, country bands and metered overage rates, and schema 2
dropped all three. Schema 3 adds team plans, which are priced per member.

## Since catalog 2026-11-14-v1: flat plans (#1033)

Every plan is flat, priced on resources, with no limit on people except
the free plan's. The schema number stays 3, because a schema 3 reader
already treats a plan with no `team` block as flat. What a page sees:

- No plan has a `team` block. `annual_minor` is the whole account's
  yearly price, and `limits` are the catalog's own.
- Every plan has `name`, what people see it called. The key `community`
  is named "Teams"; the other plans are named after their keys
  ("Personal"). Show `name`, and keep using `key` for links and the
  checkout form.
- `max_members` is set only on the free plan (3). No other plan caps
  people.
- Plans are ordered by price in the default currency, unpaid first.

The sections below describe schema 3 as it was written for team plans.
They still hold for a catalog that has them, which this console no longer
loads.

## What changed from schema 2 (for the website)

1. `schema` is `3`. A page that reads schema 2 must refuse this file, and
   the other way round.
2. A plan may have a `team` block. A plan with one is a team plan:
   - Its `annual_minor` is the price per member per year, not per account.
     The yearly bill is that price times the number of members, and a
     team is billed for at least `team.min_members`.
   - `team.base` is the plan whose limits it multiplies. `team.per_member`
     is the multiple per member as a decimal string ("0.2" or "2").
     `team.pooled` names the limits that are shared across the team.
     Disk is not one of them: it stays per running thing.
   - Its `limits` are already worked out at `team.min_members`. The pooled
     limits there are the base plan's, times `per_member`, times the
     minimum. Show them as "from" figures, and say they grow with each
     member.
3. A plan that is not a team plan may have `max_members`: the most members
   the account may have. It is absent when there is no cap.
4. Plan order changed. Unpaid plans still come first. The rest are ordered
   by the yearly price in the default currency times the larger of 1 and
   `min_members`, then by key. So a team plan sorts by what its smallest
   possible team pays, not by its per-member price.
5. A card for a team plan can show `annual_minor` with "per member", and
   the smallest yearly bill as `annual_minor` times `team.min_members`.
6. The pricing page links each plan's button to the console's
   `/upgrade?plan=<plan>&currency=<currency>`. Both parameters are optional.
   `plan` is a paid plan key from this file. `currency` is a code from
   `currencies`, in lower case. Without it the console preselects by the
   visitor's country and lets them change it. A currency the book does not
   sell is refused with a notice and nothing is preselected. An account that
   has already paid keeps its first currency. A visitor who is not signed in
   goes through sign-in or sign-up first and lands on the same page
   afterwards.

The Go helper `plans.FormatMinor(currency, minor)` writes an amount the way
the page should: `$28`, `€24`, `£4.50`, `$0.07`. A whole amount has no
decimals and any other has two. A currency the export does not sell is
written as its upper-case code, a space and the amount (`CHF 15`).

## Making one

```
go run ./cmd/pricebook-export -catalog <catalog.json> -book <pricebook.json> [-o <file>]
```

Without `-o` the export goes to stdout. The command refuses a book that
prices another catalog version, or that fails any of the book's checks
(`internal/plans/pricebook.go`). It never refuses a draft: the site does
that, so a draft export can be previewed but never published.

The same inputs always give the same bytes. A changed export means a
changed catalog or book.

## What it never carries

No billing provider's identifiers. Stripe price ids live only in the
console's `CARLOS_BILLING_PRICES`, keyed by price key. The book has no
field for them and neither does the export.

## Shape

Field order is fixed and part of the contract. Two-space indent, a
trailing newline.

```json
{
  "schema": 3,
  "price_book": "example-v1",
  "price_book_id": "example-v1@5abc547e3db4",
  "status": "draft",
  "catalog_version": "2026-10-20-v1",
  "catalog_id": "2026-10-20-v1@7a9ba092f2c0",
  "default_currency": "usd",
  "currencies": [
    {"code": "usd", "symbol": "$", "minor_per_major": 100},
    {"code": "eur", "symbol": "€", "minor_per_major": 100},
    {"code": "gbp", "symbol": "£", "minor_per_major": 100}
  ],
  "country_currency": {"AT": "eur", "GB": "gbp"},
  "free_accounts_per_person": 1,
  "plans": [
    {"key": "free", "paid": false, "default": true, "annual_minor": {},
     "memory_mb": 0, "limits": {"running_things": 3}, "packs": []},
    {"key": "personal", "paid": true, "default": false,
     "annual_minor": {"eur": 2400, "gbp": 2200, "usd": 2800},
     "memory_mb": 512, "limits": {"running_things": 25},
     "packs": ["apps", "bandwidth", "email", "storage"],
     "max_members": 3},
    {"key": "community", "paid": true, "default": false,
     "annual_minor": {"eur": 500, "gbp": 450, "usd": 600},
     "memory_mb": 512, "limits": {"running_things": 50},
     "packs": ["apps", "bandwidth", "email", "storage"],
     "team": {"base": "personal", "per_member": "0.2", "min_members": 10,
              "pooled": ["running_things", "awake_hours_month",
                         "storage_bytes", "email_per_day",
                         "bandwidth_bytes_month"]}}
  ],
  "packs": [
    {"key": "apps", "adds": {"running_things": 5}, "max_quantity": 20,
     "annual_minor": {"eur": 500, "gbp": 450, "usd": 600}}
  ]
}
```

`limits` and `adds` are abbreviated above. The full example, generated by
the command, is `internal/plans/testdata/example-public-pricebook.json`.

## Fields

| Field | Meaning |
| --- | --- |
| `schema` | Always `3`. A page refuses any other number. |
| `price_book`, `price_book_id` | The book's version, and its version plus a 12-hex content digest. |
| `status` | `draft` or `approved`. A published page needs `approved`. |
| `catalog_version`, `catalog_id` | The same pair for the catalog. |
| `default_currency` | The currency for a country the map does not list. |
| `currencies` | The currencies the book sells, in the book's order. Each is lower case, with its symbol and minor units per major unit (100 for all three today). |
| `country_currency` | ISO 3166-1 alpha-2 country, upper case, to currency. Keys sorted. Countries on the default currency are absent. |
| `free_accounts_per_person` | From the catalog. |
| `plans` | Unpaid plans first, then by price in the default currency times the larger of 1 and `team.min_members`, then by key. |
| `plans[].default` | True for the plan new accounts get. |
| `plans[].annual_minor` | Currency to the yearly price in minor units, tax exclusive. Empty for an unpaid plan. Keys sorted. Per member on a team plan. |
| `plans[].memory_mb` | Memory per app for the plan's memory tier. `0` when the tier has no published figure yet: leave the memory row out. |
| `plans[].limits` | The plan's limits exactly as the catalog writes them, except on a team plan, where the pooled limits are worked out at `team.min_members`. A limit that is not set is absent, not zero. Ignore keys you don't use (the rate-limit ceilings, for example). |
| `plans[].packs` | Pack keys the plan may buy, sorted. |
| `plans[].max_members` | The most members an account on this plan may have. Absent when there is no cap. Never set on a team plan. |
| `plans[].team` | Present only on a team plan. |
| `plans[].team.base` | The paid plan whose pooled limits are multiplied. |
| `plans[].team.per_member` | The multiple per member, as a decimal string: `"0.2"`, `"2"`. |
| `plans[].team.min_members` | The fewest members a team is billed and limited at. |
| `plans[].team.pooled` | The limits that are the base plan's times `per_member` times the members: `running_things`, `awake_hours_month`, `storage_bytes`, `email_per_day`, `bandwidth_bytes_month`. Disk is not pooled. |
| `packs` | Every pack a paid plan offers, sorted by key. |
| `packs[].adds` | What one unit adds, in the same keys as `limits`. |
| `packs[].max_quantity` | The most units one account may hold. |
| `packs[].annual_minor` | Currency to the yearly price of one unit in minor units, tax exclusive. |

Byte sizes (`disk_bytes`, `storage_bytes`, `bandwidth_bytes_month`) are
binary: 1 GB is 1073741824 bytes. `idle_seconds` and
`min_schedule_seconds` are seconds.
