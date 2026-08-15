# Carloku business model — the ladder, the pool, and fleet pricing

**Date:** 2026-08-13 (approved in conversation 2026-08-13/14, Paul)
**Status:** Approved direction — a starting point, tweakable by construction:
every number here lives in scenario JSON or in this doc, not in code.
**Grounding:** the live unit-economics instrument
(`2026-08-11-unit-economics-design.md`): real meters, real pulled AWS
bills, per-account cost attribution on both consoles since 2026-08-12.

## What this is

The commercial model for Carloku (the flagship CARLOS deployment):
who pays, what they pay on, what free means, and what operating a
customer fleet charges. It is a modelling-instrument output — prices are
decision-grade anchors to be tuned against real usage in the economics
dashboard, not published commitments.

## The one rule

**You pay per app or per box, never both.**

- **App-months** bill only on shared multi-tenant capacity (our boxes,
  many tenants).
- **Box-months** bill for metal we operate whole for you: your own boxes
  (fleet) or our boxes rented dedicated. A box that bills runs unlimited
  apps free.
- **Egress and storage** are their own metered axes everywhere and never
  fold into either price above. Fleet direct-served traffic never bills —
  it never touches our infrastructure, and the meter boundary is the cost
  boundary.

## The ladder

| Rung | Who | Pays | Anchor price |
| --- | --- | --- | --- |
| **Try** | everyone, forever | $0 (our permanent marketing cost) | 1 tiny hosted app; hard caps (1 GB egress/mo, 250 MB storage); sleeps aggressively |
| **Free pool** | hobbyists | $0 (pool-funded — see below) | generous limits (10 GB egress, 1 GB storage shape) while the pool covers it |
| **Hosted** | indies, agencies | per app + usage | **$1/app-month baseline** + **$0.004/instance-hour** (a hibernating app ≈ $1/mo; an always-on app ≈ $3.90/mo — hibernation is the product and the price says so); egress $0.15/GB and storage $0.05/GB-month past allowances; durability TTL baseline 5 min + flush-on-hibernate, tighter TTL metered at S3-write cost × 5 (see Durability axis) |
| **Fleet** | self-hosting companies (Eleven shape), edge/IoT (Pi shape), agencies on own metal | per box, tiered by device class | **$5/box-month server class**, **$1/box-month device class**; 10+ boxes → 40% off; relay egress $0.15/GB past 20 GB/box/mo; direct-served traffic free (unmetered by construction); **apps free** |
| **Dedicated** | big orgs wanting the efficiency without self-hosting | per dedicated box we run | **cost × multiple** all-in; at the standard 5× a t4g.small is ≈ $95/box-mo and a t4g.medium ≈ $170 (2026-08 all-in costs ≈ $19/$34) — the dedicated multiple is expected to settle LOWER than 5× (managed capacity competes with raw EC2 at ~$13); it is a first-class knob. **Apps free**; metered egress/storage on top; idle included — they rent the whole box, so no idle-smearing question exists |

Graduation is monotonic (Try → pool → Hosted → Fleet → Dedicated) and the
vocabulary never changes. Named plans (Heroku-style bundles) are a
POSSIBLE FUTURE presentation layer over this model, not part of it.

## The pool (the free tier is a budget, not a promise)

Mechanism (Paul's Eleven-conversations design, made concrete):

- `pool = 10% × recognised monthly revenue + bootstrap top-up`.
- The bootstrap top-up is set by hand monthly during the kickstart phase;
  starting anchor **$200/month** (~2× the entire flagship fleet's current
  all-in cost, so genuinely generous).
  The top-up accrues per-day against each day's own month length (Σ TopupUSD/daysInMonth(d)),
  so month-to-date and closed-month ledgers both read honestly.
- Free-pool accounts draw from the pool at **cost** — the economics
  dashboard's per-account cost-to-us figure (allocated box share + direct
  meters) IS the draw. The pool report is arithmetic over numbers the
  dashboard already computes.
- As the month's draw approaches the pool, **generosity degrades, never
  availability**: pool-tier limits step down toward Try caps for new
  consumption. Nothing is killed for budget reasons; apps sleep harder and
  cap harder.
- Try sits outside the pool: unconditional, permanent, small.

Properties this buys: the free tier is self-limiting by construction
(no "free tier is eating us" cliff); "how generous can we afford to be"
is a dashboard line, not a debate; paying customers visibly fund the
commons, which is a story we can tell.

## Fleet axis — rulings

- **Box-months from presence**: a fleet box's metrics reporting into the
  deployment bucket is its billable presence; box-months prorate by
  metered hours (attach mid-month = half a month; honest by default).
- **Device class is a tag**: the tag grammar has no `=`; device class =
  literal `device` tag present in the box's comma-list (registry
  `ValidBoxTags` grammar), server class otherwise. Set via `carlos fleets
  tag-box` by the customer. Trust-first: a mis-tagged box is visible in
  its own metrics; auditing is a later policy question, not launch
  machinery.
- **Relay is the billing boundary for traffic**: tunnel-relayed traffic
  flows through our edge and is already metered (`usage/edge/*`) —
  billable past the allowance. Direct-served traffic is invisible to us,
  costs us nothing, bills nothing. No code enforces this; the
  architecture does.
- **Volume break**: 10+ boxes in an account → 40% off box prices. One
  break only at launch; more tiers when real fleets exist.

## Dedicated axis — rulings

- Dedicated = one of our boxes, in our AWS account, allocated whole to
  one account. Priced at that box's **all-in cost × a dedicated
  multiple**, where all-in cost is the rate card's number for that box
  (EC2 + EBS + its overhead share). The standard 5× is the starting
  anchor, but dedicated is the rung where the multiple most plausibly
  settles lower — managed whole-box capacity competes visibly with raw
  EC2 — so the multiple is a first-class scenario knob, not a constant.
- Apps free (the one rule). Egress/storage metered on top — a dedicated
  box's traffic leaves through our pipes, unlike fleet direct-serve.
- Idle included: renting the whole box IS buying its idle. The
  per-box utilization view stays useful to the customer, not to a
  pricing argument.
- **Dedicated is per-region** (Paul, 2026-08-14): a box lives in one
  region, so multi-region presence = one dedicated box per region, each
  at its region's cost × the dedicated multiple (regional rate-card
  prices differ and the price follows them). There is no bundled "multi-region dedicated" SKU —
  the region count IS the box count, which keeps the price sheet honest
  and makes HA/residency a natural multiplier instead of a negotiation.

## Durability axis — TTL scales with payment (Paul, 2026-08-15)

The Eleven mechanism applied to storage durability. A tenant app's data
durability is defined by its litestream replication TTL, and the TTL is
a priced choice because its cost driver is S3 PUTs:

- **Baseline (included in $1/app-month):** long TTL (anchor: 5-minute
  sync) plus a **guaranteed flush at hibernation** — the durability
  promise every app gets is "hibernate = durable". Between periodic
  syncs, a box loss can cost up to one TTL of writes; that bound is the
  product tier, stated plainly. Cost to us ≈ $0.04/month even for a
  busy app (8.6k PUTs at $0.005/1k) — safely inside the $1.
- **Paid tightness:** the customer picks a shorter TTL, down to 1–2 s
  (continuous litestream), and pays **metered replication writes at S3
  write cost × 5** (~$0.025/1k PUTs). Litestream only uploads on
  change, so the meter charges actual sync PUTs, not wall-clock: a
  worst-case continuous writer at 1 s TTL ≈ 2.6M PUTs/mo ≈ $13 cost →
  ≈ $65 billed; a sporadic writer at the same TTL pays cents. Fair by
  construction — you pay for the durability you actually consumed.
- **Scope:** applies where OUR buckets carry the writes — hosted and
  dedicated. Fleet boxes replicate to the customer's own storage, so
  their durability cadence is their business and their bill (consistent
  with "direct-served traffic never bills": the meter boundary is the
  cost boundary).
- **Machinery this needs** (joins the follow-up spec): per-app/instance
  litestream sync-interval config, the hibernate-flush guarantee as a
  tested invariant, and per-tenant S3 write metering — the same meter
  already named as the litestream-spam guard, now also a revenue axis
  (`durability_writes_1k` in the meter vocabulary, priced in the rate
  sheet).

## Unit maths (2026-08 real data)

- Whole flagship fleet (4 × t4g.small in IE/US/UK/AU + overheads):
  ≈ **$91/month all-in** at steady state (live rate card
  `actual-prices`, AWS Pricing API rates, EIP/Route53/S3-churn/DNS
  overheads included).
- Per-app cost truth (2026-08-15, live meters + CE usage-type split): a
  **hibernating app costs cents** (storage at $0.023/GB; no running unit
  = no box allocation, by metering construction); an always-on ~190 MB
  app allocates ≈ **$1.20–1.80/month** of box. Hence the $1 + $0.004/h
  shape: sleeper ≈ $1 (very high margin on cents of cost), always-on
  small ≈ $3.90 (~60–70% margin — acceptable for the volume play;
  a `mem_gb_hour` overage price axis is the v2 lever for heavy apps).
- **S3 cost anatomy** (flagship MTD, CE by usage type): $4.32 total =
  $2.31 PUT/LIST + $1.71 GET + **$0.26 storage** — 94% requests, and the
  GETs are our own 2 s control-plane polling (~$1/box/month of
  heartbeat), NOT litestream. Litestream is currently quiet on flagship
  (uploads only on change) but Eleven's litestream-spam lesson is an
  inherited RISK as tenant data planes grow — recorded as a watch-item,
  and per-tenant S3-request metering is the future guard.
- A fleet box costs us ≈ **$0.20–0.50/month** (control-plane bucket
  churn) plus relay egress at $0.09/GB when tunnelled → $5/box-month is
  ~90%+ margin; $1/box-month device class still >50% margin if the
  device is quiet, and the 20 GB relay allowance bounds the loss if not.
- Dedicated all-in costs (real rate card): t4g.small ≈ **$19/mo**
  (730 h × $0.0184 = $13.43 EC2 + $1.78 EBS + $3.65 IPv4 + overhead
  share) → ≈ **$95/box-month at 5×**; t4g.medium ≈ **$34/mo** → ≈
  **$170/box-month at 5×**. (An earlier conversational draft said $23/$45
  — that was an arithmetic error, cost × ~1.2, recorded here so the
  wrong anchors don't survive in anyone's head.)
- August whole-account bills for reality-checking: flagship $24 MTD,
  titogo $3,397 MTD (dominated by non-CARLOS legacy; the reconcile
  knob's whole point).

## What exists today vs what this needs

**Expressible now (scenarios, no code):** hosted app pricing, egress and
storage prices/allowances, margin multiples, the free-tier allowance
shapes — saved as scenarios `ladder-launch` (bootstrap-generous pool
assumptions) and `ladder-lean` (10%-of-revenue pool only) on the flagship
console.

**Built in economics-v2 plan (2026-08-15, this branch):**

1. `fleet_box_hours_server` and `fleet_box_hours_device` meters (device-class split)
   derived in the statements pass from fleet-labelled metrics presence,
   attributed to the owning account.
2. `box_month_server_usd` and `box_month_device_usd` in the rate sheet;
   `mem_gb_hour_usd` overage axis; fleet volume break as a knob.
3. Pool ledger line on `/fleet/economics`:
   `pool = 10% × revenue + top-up · draw = Σ free-pool accounts' cost ·
   headroom`, with the top-up and percentage as scenario knobs.
4. Account-tier marker (try/pool/hosted/fleet/dedicated) as a console-store
   column and operator door, so the dashboard can group accounts by rung.

**Explicitly out of scope here:** payments and invoicing (the
unit-economics spec's phase-2 stance holds: statements × promoted
scenario = future invoices); cap ENFORCEMENT for Try/pool (provisioning
work, own spec); the carloku.com pricing page (follows this doc).

## Follow-ups recorded

- Durability machinery spec: per-app/instance litestream sync-interval config,
  the hibernate-flush guarantee as a tested invariant, and per-tenant S3-request
  metering (the litestream guard and a revenue axis).
- Control-plane polling efficiency: ~$1/box/month of 2 s heartbeat GETs
  is the platform's own S3-cost floor — a poll-interval/long-poll lever
  worth a look before the fleet is 50 boxes.
- Enforcement spec for Try/pool caps (sleep/cap policy hooks).
- Pricing-page copy for carloku.com once numbers survive a month of
  dashboard contact.
- Revisit the volume break and device-class prices when the first real
  external fleet attaches.
