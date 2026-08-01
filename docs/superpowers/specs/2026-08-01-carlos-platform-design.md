# 🤖 The CARLOS Platform — Design

> 🤖 This document was written by an LLM (Claude), on the ideas, instruction,
> and editing of humans, per [factor X](https://11factor.org/#x).

**Status:** Concept spec, approved in brainstorming 2026-08-01.
**Relationship to CARLOS:** the framework (carlosframework.com) defines the
shape of an app; this document defines the substrate apps run on — the way
Heroku stood beside the twelve factors.

## 1. Purpose

A black-box deployment platform for CARLOS apps. An app author ships
**releases** — immutable, content-addressed artifacts — and the platform
places them on **instances**, routes to them through a **mesh**, and
surrounds them with platform-level glue: relays, proxies, shared services,
orchestration. Creating a canary is near-instant; shipping a release that
instances adopt on their own schedule is trivial; and instances from many
apps (Eleven, Keymail, Kass, Tito, a stranger's new app) run side by side on
the same fleet, sharing the same blind infrastructure.

The platform holds itself to the promises it hosts. It is Cost-efficient
(hosts do nothing for parked instances), Available (a wake is a request away),
Replicated (no host is authoritative), Lightweight (one static binary), Open
(see §2), and Secure (the control plane passes the publish-the-database test).

## 2. Operator model

Like the apps, the platform is **software first, service second**. There is
one flagship deployment, operated by the CARLOS authors and hosting the
flagship apps — and the platform is entirely open, and trivially
self-hostable: a stranger stands up their own deployment on their own
hardware. "Anyone can create a CARLOS app" means anyone can build one and run
it on any deployment.

A **deployment** is the unit of the platform:

> **one object-store bucket + N hosts running the `carlos` binary + DNS.**

That sentence is the entire self-hosting story, and keeping it one sentence
is a design constraint on everything below.

**Tenancy is operator-curated.** Each deployment's operator chooses which
apps it hosts. Apps on a deployment trust the operator; isolation between
apps is hygiene (separate OS users, directories, sockets), not a defense
against hostile code. Nothing in the manifest or mesh design precludes hard
sandboxing later, but **untrusted multi-tenancy is an explicit non-goal of
v1** (§10). Until then, placement is the isolation knob (§6).

## 3. Architecture overview

There is no control-plane server. All durable platform state — apps,
releases, channels, environment profiles, placement pools, instance records,
leases — lives in the object store as immutable or lease-guarded objects,
the same way instance databases already park there. Hosts converge by
watching the bucket; the mesh's routing table is derived state, rebuildable
from the bucket; a host can burn down and be replaced by pointing a fresh
box at the bucket. The platform makes about itself the promise instances
already make: the box is disposable, the bucket is not.

One static `carlos` binary plays every role, selected by configuration:

- **Edge** — the mesh's front door. Terminates TLS, owns identity and
  sessions (the blind router, promoted to platform level), routes requests
  to instances anywhere in the deployment. Knows *where* things are, never
  *what* they contain.
- **Host agent** — spawns, hibernates, parks, and wakes instances on its
  box; watches the bucket for channel advances and rolls instances onto new
  releases; enforces placement and residency at the lease-claim (§6).
- **CLI** — what an app author holds: `carlos ship`, `carlos canary`,
  `carlos promote`, `carlos graduate`, `carlos vet`. Talks to the bucket,
  not to a server.

Two derived components, both ordinary CARLOS apps hosted *on* the
deployment and never sources of truth: a **console** (dashboard — a
read-model of the bucket) and the shared services (§7).

State hierarchy in the bucket:

    deployment
    ├── apps
    │   ├── releases        (immutable, content-addressed)
    │   ├── channels        (lease-guarded pointers to releases)
    │   └── instances       (records, leases, streams, parked databases)
    ├── environment profiles (glue binding sets: sandbox, production, …)
    ├── region registry      (registered regions: code, location, buckets)
    └── placement pools      (shared, dedicated pools; hosts tagged by region)

## 4. Apps, releases, and channels

### The manifest

An **app** is a name plus a **manifest** — the entire contract between
author and platform. It declares:

- **Processes**, each with a serving class (§5): `routed`, `replicated`,
  `sidecar`, or `static`.
- **Storage**, per process: ownership (`exclusive` | `mergeable`) and
  engine (`embedded` | `attached`) (§5).
- **Placement**: tier (`shared` | `dedicated`), and optional residency
  constraints (§6).
- **Service needs**: which shared services it consumes, each tagged with
  the class it requires (`blind` | `seeing`), and each marked `required` or
  `degradable` (§7, §8). A dependency on a seeing service is visible in the
  manifest, not discovered in traffic.
- **Routing keys**: how the edge maps a request to an instance (hostname,
  path prefix, invite-token namespace).

### Releases

A **release** is immutable and content-addressed: one static binary per
platform target, the manifest, and a build attestation (commit, builder).
`carlos ship` uploads it under its hash. Releases are never modified; every
environment running release `abc123` runs byte-identical code.

### Channels

A **channel** is a per-app named pointer to a release: `stable`, `beta`,
and ephemeral `canary/*` channels. Advancing a channel is one lease-guarded
pointer write. Instances subscribe to a channel; host agents see the pointer
move and roll instances onto the new release **at their next natural
boundary** — wake from hibernation, or a drain-and-restart sweep for
long-running instances. Rollback is the same operation backwards.

Because instances adopt on wake and CARLOS migrations are additive-only, a
fleet with three releases live at once is a normal, safe state.

**Dev and prod are not separate systems.** A dev canary is an ephemeral
channel with one subscriber. The flow, from a worktree:

    carlos canary   →  build → ship → create channel canary/<branch>
                       → spawn one instance subscribed to it,
                         bound to the sandbox environment profile
                       → return its URL          (seconds, not minutes)

    carlos promote  →  republish the same hash to a wider channel
                       (canary → beta → stable; no rebuild, ever)

The dev pipeline *is* the prod pipeline, exercised on every push.

### Environment profiles

Environments are configuration, not architecture. An **environment
profile** is a named binding set resolving each declared service need to a
concrete endpoint: canaries bind to sandbox glue (throwaway bucket
partition, test OAuth relay), stable instances bind to production glue.
One baked-in guard rail: profiles are isolated — a canary cannot reach
production glue by accident, enforced at binding resolution, not by
convention.

## 5. Serving and storage

### Serving classes

- **`routed`** — one sticky instance per routing key; the CARLOS shape.
  Blast radius of one; hibernates; parks.
- **`replicated`** — N interchangeable copies. Two cases the manifest
  distinguishes: *stateless* processes (edge round-robins, scaled by simple
  demand rules) and *read replicas* (tail the writer's WAL stream from the
  bucket; serve reads; every write routes to the writer).
- **`sidecar`** — a headless client the platform happens to host; §5.4.
- **`static`** — no process at all: the release artifact is a
  content-addressed file tree, and the edge serves it directly from
  local cache backed by the bucket. Static sites ride the full release
  machinery — `carlos ship` a file tree, canary channels give per-branch
  preview URLs, promotion and rollback are pointer writes — with zero
  runtime cost and nothing to hibernate. Routing keys and custom-domain
  certs work exactly as for routed apps. In AWS deployments an optional
  CDN binding (CloudFront over an S3 origin) can front a static app via
  its environment profile; it is an optimization, never a requirement —
  a self-hoster's edge serves the same tree unaided. This replaces
  GitHub Pages for the platform's own sites (carlosframework.com,
  11factor.org) and the apps' marketing/status sites.

### Storage: ownership

- **`exclusive`** — one database under the single-writer lease: a lease
  object beside the replica data, taken and renewed by conditional
  writes (ETag compare-and-swap), so a takeover can never read a torn
  state — leadership is lost loudly, never split. (Implementation
  reality per Eleven: the lease is `lock.json` + CAS, not literally
  lock-and-manifest-in-one-object.) Replication never touches this invariant: read replicas
  are read-only, and there is no multi-writer mode for mutable stores.
- **`mergeable`** — for append-only-style apps (Eleven's shape).
  "Multi-writer" is structured as **many single-writer streams plus a
  deterministic merge**: each instance owns its own append-only stream in
  the bucket; visible state is the merge of all streams — union of events
  under a causal/lamport ordering, platform-default or app-supplied. Every
  stream still has exactly one writer, so leases, parking, and takeover
  are unchanged; there are just N leased streams per dataset. This yields
  **write-anywhere replication**: several live instances of one dataset,
  each appending locally, all converging — conflict-free by construction
  rather than by coordination. The manifest only accepts `mergeable` for
  processes declaring an append-only write model, and the platform never
  merges an `exclusive` store.

### Storage: engine, and the graduation path

- **`embedded`** — SQLite compiled into the binary, parked to the bucket
  when idle. The default; the only engine a fresh app needs.
- **`attached`** — a server database (Postgres/MySQL) provisioned by the
  platform and bound via the environment profile. An attached database is
  **leased infrastructure inside the app's trust domain** — it holds
  plaintext app data, so it is emphatically not shared blind glue: it runs
  in the app's placement pool, one database per instance, never
  multi-tenant across apps.

**Graduation** is per-instance: `carlos graduate <instance>` drains the
instance, exports the embedded database, provisions the attached one,
replays the additive migration history onto the new engine, imports, and
restarts bound to it. The cost stays honest and with the author: their code
must run against every engine the manifest declares, enforced by a test
gate (`carlos vet`, §9), not a paragraph. Graduated instances become
**resident**: no parking — the database server, with its own
platform-managed replication and backups, is now the durability story —
though hibernating the process while the database idles remains available.

The platform covers the whole scale curve, and an app moves along it by
changing declarations, not architecture:

    parked (zero) → embedded (one process) → replicated/mergeable (out)
                  → attached (up) → dedicated pool (isolated)

### Sidecars

A **sidecar** is not routed (nothing routes to it) and not a service (it
holds a private key and sees plaintext for conversations it was invited
to). It is a headless client:

- **Outbound-only.** No routing keys, no listening socket, unreachable
  from the mesh. It *dials* the edge as its member identity and receives
  over that connection. Because the contract is "dials out, nothing dials
  in," the identical artifact runs off-platform — a laptop behind NAT, a
  home server — with zero protocol difference. Platform hosting is a
  convenience, never a requirement: an agent's key never *has* to touch
  platform hardware.
- **Own trust domain.** When platform-hosted, it runs in the app's
  placement pool as app code, its key material provisioned by the operator
  through the vault, sealed so only that sidecar's instance can open it.
- **Hibernated by default; every wake has a named reason.** Wake sources:
  **delivery** (the edge sees — metadata only — ciphertext queued for the
  sidecar's identity and signals the host agent), **schedule** (timers
  registered with the host agent before sleeping, or a cron line in the
  manifest), or **operator command**. A bot receiving three messages a day
  costs three wakes a day.

The class is also the general home for any worker that consumes a stream
but serves no requests: digest senders, indexers, schedulers.

## 6. Placement: pools, tiers, residency

Hosts belong to **pools**: the `shared` pool and named dedicated pools.
Hosts carry a **region** attribute.

**Regions are deployment configuration, never platform constants.** A
deployment's **region registry** lives in the bucket: each entry declares
a customer-visible code (`ie`, `au`, …), its provider location, and its
region-scoped bucket (or bucket partition). Adding a region to the mesh
is registration plus capacity — write the registry entry, create the
regional bucket, point hosts at the deployment — and everything
downstream derives from the registry: the residency choices offered at
signup, wake eligibility, relocation targets. Which region (if any)
homes the edge/control plane is likewise a registry attribute, not a
platform assumption. A single-region deployment is simply a registry
with one entry; the flagship, Tito, and Eleven each carry their own
region sets.

- **Shared tier** — instances co-reside with other apps' instances on
  fleet hosts. The default; fine for E2EE apps, whose hosts hold only
  ciphertext regardless.
- **Dedicated tier** — the app's instances, parked data, and wake path
  only ever touch hosts reserved for it, at whole-VPS cost. This is the
  isolation story for apps that are not E2EE and hold real personal or
  payment data (the Titogo case): until hard sandboxing exists, such an
  app should not share a kernel with other tenants' code, even curated.
  A dedicated pool may also use **its own bucket**, so the app's data
  never rests in shared object storage — while still riding the shared
  edge, channels, CLI, and services.
- **Residency** — an app, or a single instance (a tenant-level choice:
  one customer may demand EU while another doesn't care), declares a
  residency constraint (`residency: eu`). It binds both halves of the
  instance's life:
  - *Execution:* a host agent whose region is outside the constraint will
    not claim the lease. The wake protocol is the enforcement — there is
    no code path where an EU instance runs elsewhere "just this once
    during a failover." No eligible host up ⇒ the wake fails loudly.
  - *Rest:* the parked database, WAL stream, and blobs live in a
    region-scoped bucket partition or separate regional bucket. Residency
    covers data at rest, not just compute.

  The edge stays global — routing metadata is not resident data — but
  request bodies for a constrained instance terminate only at in-region
  hosts. Residency composes with pools by intersection:
  `pool: titogo, residency: eu`.

**Scheduling is deliberately dumb.** An instance wakes on whichever
eligible host answers first, weighted by load. No bin-packing optimizer:
hibernation makes placement mistakes cheap — the instance parks and can
wake elsewhere next time.

## 7. Shared services

Shared services are how "focus mainly on the app" becomes true. Every
service carries a declared **class**, visible in the manifest of every
consumer:

**Blind services** — may hold data, but only data they cannot read:

| Service | Holds | Never sees |
|---|---|---|
| Object store (mediated bucket) | parked DBs, releases, blobs | plaintext of E2EE apps |
| Secret storage / vault | sealed blobs | the keys, which live client-side or in app instances |
| Push relay | device tokens, timing | notification content (opaque payloads to APNs/FCM/WebPush) |
| OAuth relay | redirect plumbing | retained tokens — tokens are sealed to the requesting instance's key on arrival, relayed, not stored |

**Seeing services** — process plaintext, therefore forbidden to hold it:

| Service | Does | Guarantee |
|---|---|---|
| Unfurler | fetches a URL, returns preview metadata; also the audited egress choke point (instances need no arbitrary outbound network) | stateless |
| PDF / render | takes plaintext content, returns a document | stateless, forgets it |
| Mail (`svc/mail`) | relays outbound email to AWS SES, multi-tenant: one SES tenant + configuration set + verified sending identities per app, so reputation, quotas, and suppression are isolated per tenant | stateless in the service; honest caveat: SES itself retains delivery metadata (bounces, complaints, suppression addresses) in the platform account, scoped per tenant |

The enforceable line: **nothing that sees may store.** A seeing service is
stateless *by construction* — the platform grants it no database binding,
no bucket write access, no persistent volume. The property is imposed, not
promised. Blind services may store; what makes them blind is falsifiable
the CARLOS way: publish their state and see what leaks.

**Mechanics.** Services are CARLOS apps in a reserved namespace (`svc/*`),
shipped through the same channels — a service canary works exactly like an
app canary. Apps consume services through their environment profile: the
manifest names the need, the profile binds the endpoint, and the mesh
attaches the calling instance's identity to each call — so services
rate-limit per tenant, and dedicated-tier apps can bind to dedicated
service replicas when even transient co-processing is unacceptable.

Anyone can publish a service — it is an app with a class declaration — but
the class claim is reviewed at adoption like any curated tenant, and for
seeing services, mechanically enforced regardless.

## 8. Failure handling

Every failure resolves by re-deriving state from the bucket, and every
recovery path is the normal path — wake, adopt, re-lease — exercised
thousands of times a day, not a dusty runbook.

- **Host dies.** Its leases expire; the next request or scheduled wake
  finds them free and the instances wake elsewhere from their last parked
  state. The exposure window is writes since the last stream flush — the
  window CARLOS already accepts, kept small by continuous WAL streaming.
  Mergeable datasets fare better: other instances keep accepting writes
  throughout.
- **Edge dies.** Edges are replicated and share nothing not derived from
  the bucket; DNS/anycast shifts traffic. Sessions ride with identity, not
  with an edge process.
- **Bucket unreachable.** The one true dependency, chosen deliberately —
  object storage is the most durable commodity available. Degradation is
  honest: running instances keep serving from their local working set but
  the platform refuses transitions (no park, wake, graduate, or ship)
  rather than guessing. Bucket *loss* is deployment loss, so the bucket is
  the one place redundancy is bought: cross-provider replication as a
  platform feature. The box is disposable; the bucket is not.
- **Bad release.** The blast pattern is the rollout pattern: adopt-on-wake
  makes a poisoned release hit gradually; channel rollback (pointer to the
  previous hash) stops the bleed, and adopters re-adopt backwards on next
  wake. Data damage is bounded by additive-only migrations (old data stays
  readable) and by parked snapshots, which are point-in-time copies that
  exist by construction.
- **Attached database fails.** The standard managed-database story —
  per-engine replication and backups — provisioned by the platform,
  explicitly not reinvented by it.
- **Shared service down.** `required` needs fail the request; `degradable`
  needs fail fast and the app runs without (no unfurls today; messages
  still flow). Seeing services, being stateless, are restart storms at
  worst.

## 9. Testing and guard rails

Assertions that fail builds, not paragraphs:

- **The platform is a CARLOS app.** One repo, one static binary, line-cap
  tests, no build step for the console front end, additive-only migrations
  for anything stateful.
- **The bucket schema is the API — contract-tested.** A versioned suite
  pins the object layout: binary N reads a bucket written by N−1 and
  refuses, loudly, one written by N+1. This is what makes "point a fresh
  binary at an old bucket" safe forever.
- **Invariants get adversarial tests.** Lease exclusivity under concurrent
  takeover; mergeable convergence (N writers, randomized interleavings,
  one final state); residency (a wrong-region wake attempt must fail);
  seeing-service statelessness (the harness checks: no volume, no DB
  binding, no bucket write grant).
- **Every platform change ships through the platform.** Worktree → canary
  channel → a miniature canary deployment (three hosts, own bucket) →
  the headless-browser gate failing on any console error. Review happens
  on something deployed, never localhost. The release machinery is tested
  by being the only way anything ships, including itself.
- **`carlos vet` — the app conformance suite.** Runs an artifact against
  the platform contract: manifest validity; engine claims (boots against
  every engine it declares); additive-migration check between its last two
  releases; park/wake round-trip. Passing vet makes an app's promises
  checkable before adoption rather than discovered in production.
- **The fleet status page is contract-tested the same way.** Allowlisted
  JSON schemas and a `carlos status -dry-run` leak self-check pin the
  privacy boundary shut — see [Fleet status page — design](2026-08-01-fleet-status-page-design.md).

## 10. Non-goals (v1)

- **Untrusted multi-tenancy.** No sandboxing story for hostile code;
  tenancy is operator-curated. The manifest and mesh must not preclude
  hard sandboxing later, but it is not built now.
- **Multi-writer mutable stores.** `mergeable` is for append-only models
  only. No CRDT-general merging of mutable rows, no consensus layer.
- **Reinventing managed databases.** Attached engines use their native
  replication and backup machinery; the platform provisions and binds,
  nothing more.
- **Bin-packing schedulers.** Dumb placement is a feature; hibernation
  makes it cheap.
- **Cross-deployment federation.** A stranger runs their own deployment;
  deployments do not (yet) share services or identity with each other.

## 11. Open questions

1. **Eleven's merge rule.** Does Eleven's existing multi-write design
   match the per-writer-stream-plus-union shape, and is its ordering rule
   simple enough to be the platform default, or does it stay app-supplied?
2. **Graduation reversibility.** Is `carlos graduate` one-way in v1, or is
   de-graduation (attached → embedded, for a tenant that shrank) worth its
   complexity?
3. **Naming.** ~~The flagship deployment~~ — resolved 2026-08-01: the
   flagship's control-plane surface lives at
   **`platform.carlosframework.com`**, and tenant apps get
   region-neutral addresses at **`<sqid>.oncarlos.com`** (Eleven's
   `<sqid>.11ch.at` pattern, platform-wide: the address never encodes
   region or host, so relocation and placement stay invisible to it;
   custom domains ride on top as aliases). Still open: the `carlos`
   binary's role names and whether `svc/*` services get their own brand.

## 12. Deployment topology and rollout (added 2026-08-01)

The end state is **three deployments**, one per trust-and-billing
boundary, each an instance of the same open platform:

| Deployment | AWS account | Tenants | Role in the program |
|---|---|---|---|
| **Tito** | 665106592142 (Tito's, existing) | Tito Go only | Self-hosted use-case #1. Spec: [Tito production infra](2026-08-01-tito-production-infra-design.md). |
| **Eleven** | Eleven's own account | Eleven only | Self-hosted use-case #2 — and the code quarry: the platform's edge, host agent, channels, and mergeable stores are extracted from Eleven's proven activator/updater/mesh. |
| **Flagship cloud** | 271376211898 (adopted from Keymail — see below) | Keymail, Woodstar, Slopbox, Kass | The shared multi-tenant platform; first four customers. |

**Tito and Eleven are the self-hosted story.** The Open promise ("bucket
+ N hosts + DNS", §2) is not a brochure claim to verify later — it is
proven from day one because the platform's first two production users
*are* self-hosters. Anything the flagship needs that a self-hoster
cannot have is a design error, caught immediately.

**The four apps are the flagship's first customers.** Keymail, Woodstar,
Slopbox, and Kass each run dedicated infrastructure in three AWS
accounts today (Keymail + Woodstar already share 271376211898; Slopbox
in 051457670018; Kass in 640012953448). All of it rolls into the
flagship: one deployment, one account, four tenants in the shared pool
(all four are CARLOS-shaped; none needs the dedicated tier). After
migration, the Slopbox and Kass accounts wind down.

**The flagship adopts Keymail's account (271376211898)** rather than
starting fresh — confirmed 2026-08-01. Production SES access is the
scarce, slow-to-acquire resource, and all three candidate accounts have
it (50k/day, healthy, verified 2026-08-01) — but Keymail's account
already hosts two of the four tenants (only Slopbox and Kass migrate
across accounts), and Keymail's existing SES multi-tenant work is the
direct quarry for `svc/mail`. As the account becomes platform property,
its root email moves off Keymail to a platform address
(carlosframework.com or carlosplatform.com — operator task, no
deadline). Tito and Eleven keep their own SES footprints in their own
deployments (Tito's 265k/day quota stays where it is).

**Outbound email is a platform service** (`svc/mail`, §7): apps send
through the platform's multi-tenant SES rather than each owning an
email pipeline — per-app SES tenants, configuration sets, and verified
identities keep reputation and suppression isolated per tenant.

Rollout, coarsely: (1) extract the platform from Eleven's and titogo's
code; (2) prove it on the Tito deployment (slices in the Tito infra
spec); (3) stand up the Eleven deployment; (4) stand up the flagship in
271376211898 and migrate Keymail and Woodstar in place, then Slopbox
and Kass across; (5) wind down the vacated accounts. The tofu modules
in `infra/` are written once and instantiated three times — the
deployments differ in variables (account, regions, pools, DNS zones),
never in shape.

## 13. Provenance

Extracted from the systems that keep rebuilding this shape — Eleven,
Keymail, Woodstar, Slopbox, Kass, Tito — and designed in conversation on
2026-08-01. The framework's promises live at
[carlosframework.com](https://carlosframework.com); the factors it keeps at
[11factor.org](https://11factor.org).
