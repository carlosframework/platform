# Private Instances: platform-provisioned dedicated boxes

**Date:** 2026-08-12
**Status:** Approved design (Paul, via brainstorming session)
**Implementation status (2026-08-19):** these two specs are merged to `main` ahead of their code so the classification vocabulary is citable. The stage-1/2 implementation — compute provisioner, private-instance walks, `box_hours` accrual, console rent flow — lives on PR #183, which is unmerged, conflicting with `main`, and carries three deploy preconditions. Nothing here describes shipped behaviour except the estate classification in §4, which records apps as they are built today.
**Stage:** 2 of the global-mesh arc. Depends on
`2026-08-12-app-trust-classes-design.md` for host-tier vocabulary only.
**Builds on:** customer fleets v1 (`2026-08-05-customer-fleets-design.md`),
fleets console (`2026-08-10-fleets-console-design.md`), fleet API surface
(`2026-08-11-fleet-api-surface-design.md`, merged), unit economics
(`2026-08-11-unit-economics-design.md`, merged), object storage primitive
(`2026-08-10-object-storage-primitive-design.md` — the provisioning
pattern), platform spec §6 pools/dedicated-tier vocabulary.

## The product

A member picks a number of boxes, regions, and instance types on the
console; the platform provisions dedicated EC2 boxes in the **operator's
AWS account** and attaches them to the member's account as a managed
fleet. The member's apps are placed on them exactly as on a BYO fleet.
"Customer fleet, except the platform runs the metal."

**Rulings (Paul, 2026-08-12):**
- **Operator's cloud account.** Private instances are tier-0 hosts (the
  operator controls root), so they may carry **B and C apps** under the
  customer's existing DPA with the deployment. Buying isolation does not
  change who holds root. The variant that provisions into the *customer's*
  cloud account is a different product (customer-controlled host, their
  bill, no automatic B/C carriage) and is **explicitly out of scope**.
- **Billing = `box_hours` meter.** Rent is a new additive meter —
  `box_hours` × per-(provider, region, type) rate — flowing through the
  existing `Statement`/`Scenario` machinery. EC2-like: hourly while
  provisioned. Reservations/commitments arrive later as discounts on the
  same meter, not as a subscription object.
- **No customer shell access.** Matches the no-SSH-ingress box design; the
  console and CLI are the entire interface. Said out loud in the product
  copy.
- **Deletion terminates the box, parks the bucket.** Returning a rented
  box destroys the EC2 instance immediately; the fleet data bucket
  survives behind a retention window (default 30 days) before reap, so
  "returned the box" is never "lost the data" on the same day.
- **arm64-only Graviton catalog at v1** (t4g/m7g families). The build
  pipeline ships linux-arm64; a wrong-arch box resolves no artifact at
  all. x86 providers (DigitalOcean has no arm64) are gated on multi-arch
  build work, not on provisioner code — recorded so provider expansion is
  understood to be builds-first.
- **Multi-provider designed-for, AWS-only built.** Provisioning goes
  behind a `ComputeProvisioner` seam (§3); DO/Hetzner/GCP are future
  implementations of the same interface. Tofu stays operator-side for the
  durable estate; the runtime never embeds tofu (no state files, no
  runtime provider downloads — the objstore precedent, extended).

## 1. Shape: a managed fleet

A private-instance pool is a **fleet** owned by the member's account, with
one new bit: `managed` — the platform provisioned it and owns its cloud
resources. Everything merged for fleets applies unchanged: hashed box
tokens, dynamic edge channel auth, 5s pings, store-door access (no AWS
credentials against the platform bucket, self-update via
`bootstrap/carlos`), placement via `place=fleet/<name>`, dark-fleet 503,
advisory bindings with the S3 lease as authority. A managed fleet's boxes
need **no certs and no inbound ports** — traffic arrives through the edge
tunnel like any fleet box.

New registry/record state (additive):
- `fleets.managed` (bool) — platform-provisioned; managed fleets refuse
  `add-box` of BYO boxes (one fleet is one trust story).
- A **box-as-product record** per box: `{account, fleet, label, provider,
  region, instance_type, cloud_instance_id, provisioned_at,
  terminated_at}` — the record `box_hours` accrues against and the
  deletion walk reads. Lives console-side (the console spends the money
  and owns the ledger), mirrored to the bucket for the box's own
  visibility.
- `fleet_boxes` rows for managed boxes carry the instance type in tags
  until `status.BoxMetrics` gains a class/type field (additive), which
  also lets `BoxSpec` in economics stop being hand-entered.

## 2. Bootstrap: cloud-init only, no SSM

The console mints the fleet token (`mintFleetToken`) at the same moment it
calls the provisioner, so **everything a box needs at first boot bakes
into user-data**: create user/dirs (the host-init shape), fetch the binary
via the store door (`bootstrap/carlos` — the sanctioned no-credentials
path), write `host.env` (fleet contract: `CARLOS_FLEET`, `CARLOS_FLEET_BOX`,
`CARLOS_REGION=fleet/<name>`, `CARLOS_RELEASE_PUBKEY`, `CARLOS_TUNNEL_URL/
_NAME/_TOKEN`, `CARLOS_TRUST_TIER=0`, `CARLOS_STATUS_PREFIX=fleets/<name>/`),
run `carlos bootstrap` (plain: the box authenticates via its instance
profile; `-offcloud` exists for boxes without one), start `carlos-edge`.
The operator-run SSM bootstrap step disappears for managed boxes — which
is what the no-box-commands rule requires anyway. AMI selection is pinned
per region in the catalog (§4), never `most_recent` at provision time (the 2026-08-03
"destroy the production box" lesson).

No SSM agent ships on a managed box at all: the fleet instance profile
grants no `ssmmessages` permissions, so the agent could never connect even
if installed. The substitute for a box with no SSM and no SSH is a
console breadcrumb — every failure path (plus an ERR trap) and success
write one line to `/etc/motd` and `/dev/console`, readable with zero box
access via `aws ec2 get-console-output`.

Managed boxes in the operator's account still use an **instance profile**,
not a minted IAM user — scoped to the fleet's data bucket only, same
boundary as `region-remote-host` but without long-lived keys.

## 3. ComputeProvisioner

Mirrors `objstore.Provisioner` exactly: an interface with an AWS
implementation and a fake; **idempotent by contract** ("already exists"
and "already gone" are successes; deterministic naming/tagging by
`(fleet, label)` replaces state files); sync walk in the handler, no
reconciler. Verbs: `EnsureBox` (RunInstances with user-data, SG,
instance profile), `DescribeBox`, `TerminateBox`, plus reuse of
`objstore.EnsureBucket` (+ the missing hardening: versioning, SSE,
public-access block) for the fleet data bucket.

Authority: a new scoped pinfra grant to the console box role —
`ec2:RunInstances/TerminateInstances/Describe*` restricted by resource
tags (`carlos:managed-fleet=*`) and by instance profile passrole, in the
`tito/object-store.tf` mould. Fatal-at-boot coordinates
(`CARLOS_COMPUTE_BACKEND=aws`, region allowlist), fail-closed like
`CARLOS_STORE_*`.

**Spend authority and admission.** Store provisioning is operator-gated;
box rental is *members spending the operator's money continuously*, so it
gets its own gate, not a widened operator list: per-account box quota
(default small, operator-raised), a priced catalog the member must select
from (no free-form instance types), and the write limiter + audit line on
every provision/terminate. A failed provision walk is repaired by re-run
(idempotence), never by a background reconciler.

## 4. Catalog and pricing

A bucket object `economics/catalog.json` (root-signed, versioned):
rows of `{provider, region, instance_type, arch, hourly_usd, ami}`. The
console renders it; `carlos boxes create` validates against it; the
`box_hours` meter prices from the catalog row captured **at provision
time** onto the box-as-product record (price changes never silently
reprice running boxes). This is the first published price surface — it
consciously retires carloku's "no pricing language until billing exists"
rule for exactly this product, nothing else.

Economics integration (small, necessary): the hourly sweep learns
fleet-prefixed telemetry (`fleets/<f>/metrics/boxes/…`,
`fleets/<f>/usage/edge/…`) so managed boxes appear on the operator
dashboard; a managed box reports as **both** a cost line (AWS bill) and a
revenue line (`box_hours` × rate) — margin per box becomes visible for
free. Idle on a dedicated box is the customer's to spend, never smeared.

**`box_hours` vs compute telemetry — never bill both (billing-engine
ruling, 2026-08-15).** A managed box's compute telemetry
(`instance_hours` / `cpu_core_hours` / `mem_gb_hours`) still accrues onto
the renter's statement alongside `box_hours`, because the sweep attributes
a fleet box's units to the fleet's owning account. That compute telemetry
is retained for the operator's **utilization** view only and MUST NOT be
billed to the customer alongside `box_hours`: `box_hours` is the
customer-facing rental meter, and the future billing engine bills
`box_hours` **or** compute usage for a given box, **never both** — pricing
a flat rental rate and the same box's metered compute would double-bill the
customer. There is no double-charge today (nothing prices `box_hours` yet);
this records the rule so the biller is built to honour it.

A rented-box tenant's **account** revenue column on the dashboard reflects
cost-plus on modelled compute usage, **not** the flat rental price the
customer actually pays for the box — that flat price is the box row's
revenue (`box_hours` × captured rate). The two views answer different
questions and are not meant to sum.

## 5. CLI and console surface

- `carlos boxes create -fleet <name> -region <r> -type <t> [-count n]` —
  creates the managed fleet on first use; prints per-box progress and the
  final placement hint. Completes the job end-to-end (no follow-up verb
  needed to verify: the command waits for the box's first heartbeat).
- `carlos boxes ls` / `carlos boxes rm -fleet <name> -label <l>` —
  rm = terminate + park bucket behind retention; prints both facts.
- Console: the account Fleet tab gains a "Rent boxes" flow next to BYO;
  per-box page shows type/region/hourly rate/accrued `box_hours`.
- Placement is unchanged: `carlos apps place -app X -target fleet/<name>`.

## 6. Honesty items (product copy and docs)

- **Single-box apps 503 when the box is down; nothing migrates.** ≤10s
  detection, `Retry-After: 2`, no automatic replacement in v1. Multi-box
  fleets get the existing deterministic fallback. HA is the HA-posture
  work, not this spec.
- The flagship edge remains a shared SPOF (#153) — a private instance
  buys isolation and reserved capacity, not availability.
- Apps behind the tunnel see the edge's IP, not the client's; WebSockets
  fail closed. Both pre-existing fleet properties, stated in the rental
  copy.

## 7. Dependencies and stacking

1. **PR #137 (route records / fleet-route materialization)** — hard
   dependency. Until placement mints the platform-side route without an
   operator running `carlos add` on the edge box, nothing here is
   self-serve. Stage 2 stacks on #137, not around it.
2. Economics sweep fleet-prefix change (§4) — small, ships with this.
3. Instance-type in box telemetry (additive `status.BoxMetrics` field) —
   ships with this; retires hand-entered `BoxSpec` for managed boxes.
4. Trust classes (stage 1) — only the tier stamp (`CARLOS_TRUST_TIER=0`)
   is consumed; private instances ship even if class enforcement is still
   advisory.

## Genuinely new build (nothing else is)

`ComputeProvisioner` + AWS impl + fake; box-as-product record + quota
gate; catalog object + pricing capture; `box_hours` meter; `carlos boxes`
verb family + console rent flow; cloud-init template; pinfra EC2 grant;
sweep prefix + BoxMetrics additions; deletion walk (terminate → park →
retention reap, reusing the releases-retention reap shape).

## Out of scope

Provisioning into customer cloud accounts; non-AWS providers (seam only);
x86/multi-arch builds; reservations/commitment pricing; automatic
replacement or migration of dark boxes; payments/invoices (the meter
records truth; collecting money stays manual until a payments design);
mesh contribution of private instances (stage 3 — but the tier-0
consequence is recorded there: contributed private instances remain
operator-controlled and could take B/C overflow under the existing DPA
umbrella).
