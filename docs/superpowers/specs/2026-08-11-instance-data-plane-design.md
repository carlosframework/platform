# Instance Data Plane: the last credential, and where data lives

**Date:** 2026-08-11
**Status:** Draft — direction approved by Paul in-session ("All sounds
good"), plus two added requirements recorded verbatim below. Build gates on
PR #145 (the store door) merging; this branch stacks on it.
**Depends on:** #73's store door (F1-F8); fleets v1+v2 (live); the
object-storage primitive (#55, merged — `internal/objstore`/`s3compat`).
**Related:** the regions build-out (pinfra PR #15); Eleven runbook
(`infra/eleven-fleet.md`).

## The asks (Paul, 2026-08-11)

1. Why doesn't data move on placement change? → make data location a
   first-class fact and moving it an explicit, auditable operation.
2. Lose the last S3 credential on fleet boxes (the hibernate bucket) and
   pipe instance data through the platform so the control plane decides
   where data goes.
3. Full relocation of an instance to a region — "that's what data
   sovereignty is all about".
4. Provider portability — drop in another object-storage provider; not
   tied to S3.
5. **Per-instance location choice** — not only per-app: Eleven's new
   instances pick a region; and because Eleven is append-only/multi-write,
   an instance may name a SET of serving edges, not just one.
6. **Dynamic DNS, no country prefixes**: each instance has a hostname;
   DNS points it at the right box in the background, repointed by the
   platform.

## Decisions

| # | Decision | Why |
|---|---|---|
| D1 | **Data location is a per-instance record field**: `data` = { backend ref, region } with a **set shape** — `locations: [ … ]`, exactly one entry for ordinary (single-writer) instances; multiple entries are reserved for the `mergeable` class (D6). Stamped at instance create; the console/CLI surface is the existing `instances create -region` (the manifest `Regions` allow-list already gates values per app — that machinery is live today, only the region VALUES await the build-out). | Sovereignty is a declared fact, not an emergent property of which box happened to serve. Per-instance (ask 5), not per-app: one app can have an IE instance and an AU instance. |
| D2 | **The data door**: #73's store door grows an instance-data scope — `data/<host>/…` keys, CAS passthrough intact — and the edge resolves each host's backend through the **objstore abstraction** (#55): the record's backend ref picks S3/R2/Hetzner/Minio/… per instance. The box-side activator (lease, restore, replicate) selects the door exactly like F5: fleet identity + no `CARLOS_HIBERNATE_BUCKET` → door; bucket set wins (platform boxes and grandfathered fleet boxes byte-identical). | End state for a fleet box: **zero cloud credentials — one fleet token** (ask 2). Provider portability falls out of #55's abstraction rather than a new one (ask 4). CAS through the door is the lease's conditional-PUT requirement — already proven on the wire by #73's e2e. |
| D3 | **ACL for the data scope**: read+write+CAS+delete on `data/<host>/…` only for hosts whose instance record places them on the authenticated fleet (edge-side check against the record, cached on the same reload cadence as fleet tenancy); plus the account-scoped read the box already has. Byte-identical 404 discipline unchanged. | The door must not let one fleet box read another fleet's instance state even within an account — instance data is the most sensitive keyspace the door will ever carry. |
| D4 | **Backend capability gate**: a backend configured for lease-bearing data MUST support conditional PUT; refused at config time otherwise (bunny.net and Backblaze B2 stay disqualified — same ruling as the control-plane compat survey). | A lease without CAS is not a lease. Refuse at configuration, not at 3am. |
| D5 | **Relocation is its own spec** (phase 3): sleep → hold the wake lease → server-side copy → verify → CAS-flip the record's location → serial bump → route re-mints in the new region → wake → **audited deletion of the source copy**. Recorded here as the destination; not designed here — crash-mid-copy, wake-during-move, and deletion attestation deserve their own failure analysis. | The v1 "data does not move" warning retires only when the move is explicit, verified, and deletes what it left behind. |
| D6 | **Mergeable multi-edge is requirement-recorded, design-gated**: a `mergeable`-class instance may carry multiple `locations` and serve on several edges at once, each appending locally through its own data door path. **Gate: Eleven's actual merge rule is still unconfirmed** (platform design §11 open question) — no merge machinery gets built until it is. Until then the set shape exists in the record and validation refuses >1 entry for non-mergeable instances. | Build the shape now so nothing needs a migration later (additive rule); build the semantics only against a real, confirmed merge rule — guessing one for a production messenger is how data gets eaten. |
| D7 | **Dynamic DNS, platform-owned**: instances keep their hostnames as today (the hostname IS the routing unit); a DNS pass writes an **explicit per-hostname record** pointing at the instance's current region's edge IP, overriding the deployment wildcard (DNS specificity does the work: an explicit `A foo.bdf.oncarlos.com` beats `* → IE`). Low TTL (60s); relocation's record flip triggers the repoint. Country-prefixed hostnames (`us.oncarlos.com`…) remain operator plumbing — never tenant-visible (ask 6). Multi-location (D6) instances get one record per serving edge; **nearest-edge selection is provider-dependent**: native on Route53 (latency/geo policies — tito/Eleven's zone already lives there with `_acme-challenge` grants), plain round-robin on DNSimple (oncarlos.com) — moving that zone or fronting it is a named [Paul] decision, not assumed. | This is the "dynamic DNS" Eleven used, rebuilt on machinery that exists: the platform already stamps DNS and already issues per-box wildcard certs via DNS-01, so any box under a covered domain can terminate TLS for a repointed hostname. |
| D8 | **TLS reality check** (binding on D7): hostnames under a wildcard-covered domain work on any box holding that wildcard (live machinery). A CUSTOM apex (elevenmessenger.com) served multi-edge or repointed needs DNS-01 for its own cert on each serving box — a per-customer DNS delegation (CNAME `_acme-challenge`) documented in the relocation/Eleven path, not silently assumed. | A repointed hostname that can't terminate TLS is an outage with extra steps. |

## What this deletes / retires

The last cloud credential on fleet boxes; the per-box `CARLOS_HIBERNATE_*`
env as the *authority* on data location (it becomes the platform-box
fallback only); the fleets-console D6 warning's "data does not move"
clause — replaced by "data moves only when you relocate, explicitly" once
phase 3 lands.

## Phasing

1. **This branch (after #145 merges):** record field + set-shape validation
   (D1, D6 shape-only); data door scope + ACL (D2, D3); box-side selection;
   capability gate (D4); e2e: a fleet box hibernates/wakes an instance with
   zero cloud credentials; docs (BYO/runbook contracts shrink again).
2. **DNS pass** (D7): per-hostname records from instance records; repoint
   hooks; provider notes; [Paul] decision on oncarlos.com geo routing.
3. **Relocation spec + build** (D5) — separate spec.
4. **Mergeable multi-edge** (D6) — separate spec, gated on Eleven's merge
   rule being confirmed in writing.

## Open questions (named, not hidden)

- Eleven's merge rule (blocks phase 4; ask before designing).
- oncarlos.com nearest-edge: Route53 migration vs round-robin acceptance
  **[Paul]**.
- Wake-latency budget through the door on WAN fleet boxes — measure on the
  pi fleet during its #145 flip before Eleven's.
