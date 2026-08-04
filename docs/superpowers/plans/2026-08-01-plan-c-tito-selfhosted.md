# 🤖 Plan C: Tito Self-Hosted Deployment Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

> 🤖 Written by an LLM (Claude), per factor X.

**Goal:** Tito's own CARLOS deployment live in the Tito AWS account (665106592142) — IE region first — with titogo running on it as its tenant, and the Hetzner cutover staged.

**Architecture:** Per the Tito infra spec (`../specs/2026-08-01-tito-production-infra-design.md`): IE (eu-west-1) hosts the edge/control plane; v1 stands up IE only (the other four regions are later tofu instantiations of the same module). titogo adopts in two stages: (1) whole-app tenant behind the carlos edge (like Kass in Plan B — titogo keeps its own router+instances internally), then (2) full adoption where titogo's `internal/carlos` is replaced by the platform (that stage lives in the titogo repo and is planned there once stage 1 is verified).

**Tech Stack:** OpenTofu (aws ~> 6.0), AWS profile `titogo` (assumes role `titogo-infra` into 665106592142), Route53 zone `tito.io`, Debian arm64 t4g.medium, Gotenberg on t4g.small, `carlos` binary from Plan A.

---

## Status (updated 2026-08-04)

**C1–C4 are executed. The cutover completed 2026-08-02 ~06:21 UTC and the
CARLOS deployment IS production.** What stands today:

- `carlos-tito-ie` (`i-025a0b70f3d93304d`, 54.228.234.85) serves
  `go.tito.io` + `*.go.tito.io`; `carlos-tito-svc-pdf` runs Gotenberg.
  titogo runs in **stage-1 shape** (whole-app tenant: its own
  router+instances behind the edge, addr-backed routes).
- **Channel ladder is live**: `canary → edge → beta → stable`, ordered
  promotion, `-hotfix` bypass, and the `carlos route` verb assigning each
  route's channel. Build `ff61d3b-r2` on `stable`; all 18 routes follow
  `stable`. The pre-cutover `canary/platform-adoption` channel is retired.
- **The cutover restore drill was the real path**: 17 databases restored in
  16.4s, all integrity-ok. The Hetzner box is powered off, `/data`
  archived to `~/titogo-hetzner-data-2026-08-02.tgz` on Paul's machine,
  **not a rollback target**.
- **Edge cache is live** for public pages (titogo PRs #353/#355/#356):
  instances emit `Carlos-Purge`, writes purge at the edge, expired events
  stop selling from cache.
- **Config delivery's third backing shape landed** (issue #18, titogo
  #357): carlos writes `/data/<host>.config.env`, titogo's controld
  watches mtime and try-restarts the one instance — carlos never bounces a
  process it doesn't own.
- **Known gaps, tracked**: (a) *binary unification* — the box's aux
  daemons (controld, relay, tunnel) run a parity build of `4b32918`
  because the shipped binary lacks those verbs; (b) `carlos ship`
  artifacts report `build:"dev"` at `/api/version` (ldflag not stamped) —
  verify deploys by channel/CAS version, not `/api/version`; (c) the
  wildcard dns-01 amendment (titogo CLAUDE.md, `relay.go.tito.io`
  node rule) still awaits sign-off.

**Measured instance economics (titogo sessions, 2026-08-01..04)** — these
numbers now drive the ordering of the remaining tasks:

- Binary: 29 MB. Instance disk: ~1 MB SQLite typical, 29 MB for a
  200k-attendee event. Neither matters.
- **Memory is the constraint**: ~55 MB RSS at boot, growing to a
  **~185 MB plateau** per instance under ambient internet traffic
  (every hostname is CT-logged, so even idle canaries get scanned to the
  same high-water mark). The 3.8 GB Hetzner box capped out around ~18
  resident instances.
- Interim lever: `GOMEMLIMIT=128MiB` per instance (~100 instances on a
  16 GB box). Real fix: **hibernation** — a parked instance is ~0, which
  is exactly the activator model of C5. The economics argument for
  finishing stage 2 is now empirical, not aesthetic.

Remaining work is C5–C7 below (C5 rewritten from a deferred pointer,
C6–C7 added 2026-08-04 — C6 folds in the office box / free-tier decision).

---

### Task C1: Tito tofu skeleton (spec slice 1) — ✅ DONE

**Files:**
- Create: `infra/tito/main.tf`, `infra/tito/region-ie.tf`, `infra/tito/svc-pdf.tf`, `infra/tito/dns.tf`, `infra/tito/host-init.sh`, `infra/tito/outputs.tf`

- [x] **Step 1:** Bootstrap `carlos-tfstate-665106592142` by hand (same three `aws s3api` commands as Plan B Step B1.1, profile `titogo`).
- [x] **Step 2:** `main.tf` — same shape as Plan B's but: backend bucket `carlos-tfstate-665106592142` key `tito/terraform.tfstate` profile `titogo`; no dnsimple provider; deployment bucket `carlos-tito-platform-665106592142`; data bucket `carlos-tito-ie-665106592142` (both versioned, encrypted, public-blocked, `prevent_destroy`).
- [x] **Step 3:** `region-ie.tf` — t4g.medium Debian arm64 + EIP + SG(80/443/22) + IAM role `carlos-tito-host-ie` scoped to the deployment bucket + the IE data bucket + `ssm:GetParameter` on `parameter/carlos/*`; same `host-init.sh` shape as Plan B. *(Amended post-plan by #38: a floating AMI can never replace a live host.)*
- [x] **Step 4:** `svc-pdf.tf` — t4g.small, Docker + Gotenberg pinned image behind Caddy basic-auth, SG ingress 443 only from the IE box's EIP. Live; Tito invoice work consumes it.
- [x] **Step 5:** `dns.tf` — `ie.go.tito.io` A → IE EIP.
- [x] **Step 6:** Applied; box + Gotenberg verified.

---

### Task C2: Bootstrap + titogo as whole-app tenant on a canary hostname — ✅ DONE

- [x] **Step 1:** `carlos bootstrap` on the IE box; Tito release keypair in SSM `/carlos/release-key` (665106592142). Separate deployment, separate trust root — read it inside scripts only, never print it.
- [x] **Step 2:** titogo ships arm64 via `carlos ship`, promoted through the ladder.
- [x] **Step 3:** titogo's own router + instances run as the app processes (stage-1 shape holds today).
- [x] **Step 4:** Canary hostname verified over HTTPS through the edge (full titogo canary checklist).
- [x] **Step 5:** litestream fleet config → `carlos-tito-ie-665106592142`; restore-verify green daily. The old `titogo-litestream-…/hetzner/` prefix is frozen source material; nothing writes there.

---

### Task C3: Rehearse the Hetzner restore (no production impact) — ✅ DONE

- [x] Full-fleet restore rehearsed onto the IE box from the hetzner
  litestream prefix; integrity-checked; timing recorded (the freeze
  window that C4 then hit: 17 databases, 16.4s).

---

### Task C4: Cutover — ✅ EXECUTED 2026-08-02 ~06:21 UTC

- [x] Freeze → final delta restore → smoke via `--resolve` → Route53 flip
  of `go.tito.io` + `*.go.tito.io` to the IE EIP.
- [x] Existing accounts carry residency `ie`; all routes later moved to
  channel `stable` (`ff61d3b-r2`, recorded hotfix promotion).
- [x] Hetzner box frozen, then powered off; `/data` archived. **It is not
  a rollback target**; rollback from here is bucket-restore, the path C3
  proved and the daily drill keeps proving.

---

### Task C5: Stage-2 adoption — titogo as a platform app (activator, hibernation)

*Rewritten 2026-08-04 (was a deferred pointer). The measured memory
plateau (~185 MB/instance resident, ~0 parked) makes this the highest-
leverage remaining task: it is simultaneously the fleet-economics fix,
the "placement is a data write" enabler, and the precondition for C6.*

Per titogo CLAUDE.md discipline, the app-side work (manifest, park/wake
conformance, retiring systemd-per-instance and the generated litestream
config, `internal/carlos` swap — spec open question 1: library vs
binary contract) **is planned and executed in the titogo repo**. This
task tracks the platform-side half and the gates:

- [ ] **Step 1 (interim, immediate):** ship `GOMEMLIMIT=128MiB` into the
  instance unit environment on the IE box — buys ~5× density while the
  activator work lands; drop it again once instances hibernate.
- [ ] **Step 2:** close **binary unification** — the shipped titogo binary
  carries the controld/relay/tunnel verbs so the `4b32918` parity build
  retires and one CAS version describes the whole box.
- [ ] **Step 3:** stamp the build identifier through `carlos ship` so
  `/api/version` stops reporting `dev` (or record permanently that
  channel/CAS version is the only truth).
- [ ] **Step 4:** titogo-as-app conformance plan written and executed in
  the titogo repo (`carlos vet` clean; instances are host-agent children
  under the object-store lease; hibernate after idle; due-time wakes
  cover scheduled sends and on-sale opens).
- [ ] **Step 5:** the IE fleet runs under the activator; systemd
  template units and `ops litestream` config generation retired; density
  and wake-latency numbers recorded here.

---

### Task C6: The HQ region — free instances live on a box in the office 🏠

*Added 2026-08-04. The pièce de résistance: a physically-present,
office-hosted, full-fledged fleet member — dual internet connections —
that is the **default placement for free instances**. Paid instances and
paid events relocate to network-resilient cloud regions. Free customers
cost electricity, not EC2.*

**Why this is sound, not just charming** (with the measured numbers):
hibernation (C5) makes a parked instance ~0; a single 64 GB mini PC
therefore holds *thousands* of parked free accounts and hundreds of
resident ones, for a marginal cost of roughly a light bulb. The free
tier stops renting anything. And it proves the self-hosted CARLOS claim
at its strongest: **a CARLOS host is anything that can reach the
deployment bucket** — cloud is an implementation detail of the paid
tier, not of the platform.

**Design decisions (extending the spec at its own joints):**

1. **`hq` is a region-registry entry** (spec §3 calls the table
   configuration): code `hq`, AWS data bucket
   `carlos-tito-hq-665106592142` in eu-west-1, role "free-tier instance
   region". The office is in Ireland, so the *jurisdiction* story is
   identical to `ie` — the residency promise ("your data rests in
   Ireland") is unchanged in kind; the free-tier ToS names the hosting
   arrangement plainly.
2. **Placement policy, not new machinery**: the instance record gains a
   tier; signup's provisioner defaults free → residency `hq`. Paid
   regions stay the customer-visible picker; `hq` never appears in it.
   Eligibility (pool ∩ residency at lease-claim, IAM-enforced) is
   untouched.
3. **Free → paid promotion IS relocation** (spec §10, verbatim): copy
   the instance's prefix `hq` → chosen region's bucket, flip residency,
   update DNS. Adding a Stripe key or publishing a paid event prompts
   the move (support-run at first, self-serve later). This promotes the
   relocation verb from slice-7 nicety to **launch requirement of C6**.
4. **Ingress: outbound-only, no port forwarding, no static IPs.** The
   office host establishes a persistent authenticated reverse channel to
   the IE edge (the quarry is titogo's proven `internal/tunnel`
   websocket transport — same dial-out shape that already runs
   `tunnel.go.tito.io`); the edge routes `hq`-resident hostnames over
   it. Buyer subdomains for `hq` instances resolve to the **edge**, not
   the box — and the edge cache (already live) keeps public event pages
   serving through a blip. **Dual WAN failover = the channel re-dials
   over the surviving link in seconds**, invisible at the DNS layer.
   *(Rejected: health-checked dual A records — needs static IPs on both
   links, inbound exposure into the office network, and fails over at
   TTL speed instead of re-dial speed.)*
5. **Fleet membership is bucket-mediated and already outbound-only**:
   heartbeats, lease claims, WAL streaming, release-channel adoption are
   all S3 API calls the box originates. The office host follows
   `stable` like any host; no inbound path to it exists at all.
6. **Credentials**: no instance role off-cloud — IAM Roles Anywhere (or
   a tightly-scoped access key, 0600, in the credentials dir) granting
   the deployment bucket + the `hq` bucket **and nothing else**, same
   wrong-region-fails-at-IAM property as every other host.
7. **The box is still disposable.** All durable state streams to the
   `hq` bucket; the office disk is a warm cache, LUKS-encrypted (real
   customer PII sits in a physical office — encryption at rest plus
   continuous offsite WAL makes theft or fire a non-event). DR: if the
   office is dark past a threshold, free instances wake on the IE host
   from the `hq` bucket (fallback eligibility for the free pool —
   degraded residency, restored when the box returns). The daily
   restore drill covers the `hq` bucket like every other.
8. **Physical runbook** (one page in `infra/tito/region-hq.md`): UPS,
   auto-power-on, LUKS with remote unlock, both WANs cabled, a spare
   box on the shelf. The tofu half of `hq` is only the bucket + IAM —
   hands rack the rest, and that asymmetry is the point.

**Steps:**

- [ ] **Step 1:** Tofu: `carlos-tito-hq-665106592142` bucket + IAM
  principal scoped per decision 6. No compute resources.
- [ ] **Step 2:** Platform: region-registry entry `hq`; tier field on
  instance records; provisioner defaults free → `hq`.
- [ ] **Step 3:** Edge: reverse-channel listener + `hq` route backing
  (a fourth backing shape: socket, addr, config-env exec — now
  tunnel); host agent dial-out with re-dial/backoff; fleet-token auth.
- [ ] **Step 4:** Hardware: spec and stage the box (64 GB mini PC class),
  LUKS, UPS, dual-WAN dial-out verified from the office network.
- [ ] **Step 5:** Relocation verb (spec §10) implemented and drilled
  both directions (`hq→ie`, `ie→hq`).
- [ ] **Step 6:** Canary: one throwaway free account placed on the office
  box end-to-end (signup → serving through the edge → hibernate → wake →
  relocate to `ie` → relocate back), then unplug WAN 1 mid-browse and
  watch the re-dial; then unplug the box and watch the IE fallback wake.
- [ ] **Step 7:** Flip the default: new free signups place on `hq`.
  Existing free instances migrate in batches (relocation, off-peak).

**Depends on C5** (the office box joins as an activator-model host; it
must never inherit the systemd-per-instance shape) and carries its own
Step 5 as a hard gate.

---

### Task C7: Remaining cloud regions

Unchanged from the spec (§3, §15 slice 4): `us`, `eu`, `ap`, `au` as
tofu instantiations of the region module **when paid demand warrants** —
each is a registry write + module instantiation + DNS alias. Signup's
region picker exposes them as they land. Nothing in C5/C6 blocks on
this; sequence it by customer pull, not architecture.

- [ ] Per-region: module instantiation, bucket, IAM, DNS alias, host
  bootstrap, restore-drill coverage, picker entry.

---

### Provenance note

C5–C7 rewritten/added 2026-08-04 from: the executed cutover (C1–C4), the
titogo memory-economics measurements (2026-08-01..04 session: ~185 MB
plateau, GOMEMLIMIT lever, hibernation as the real fix), and Paul's
office-box decision — free instances default to a dual-WAN box in the
office as a full fleet member, paid instances relocate to cloud regions.
