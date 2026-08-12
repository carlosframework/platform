# Woodstar → Carloku migration

**Date:** 2026-08-12 · **Status:** draft (design approved in conversation
2026-08-12; amended same day after re-recon — see §0) · **Requested by:**
Paul

**Supersedes:** the plan half of
`docs/superpowers/plans/2026-08-02-plan-woodstar-flagship.md` (its recon
remains the authoritative description of where Woodstar lives today; its
task list is replaced by the plan that follows this spec).

**Builds on:** route records (#137), route hostnames/aliases (#151),
domain attach (#82), wildcard certs (2026-08-05 — the DNS-01 machinery
this spec extends), and the kass/keymail platform-tenant migrations
(the playbook).

## 0. Amendment — the 2026-08-02 recon is stale (re-recon 2026-08-12)

Read from woodstar main `b61409a` (`infra/prod-Caddyfile`,
`infra/devbox-init.sh`, `cmd/`, `web/public/lib/api.js`); prod-box
actuals still owed to the §7 pre-flight:

- **Six services, not four.** Added since the old plan: `unfurl` (:7075,
  link-card fetcher; SQLite `unfurl.db` is a disposable cache,
  deliberately outside litestream) and `apbridge` (:7076, the
  ActivityPub/Bluesky bridge: webfinger, host-meta, `/users/*`,
  `/inbox`, `/ap/*`, and `/.well-known/atproto-did` on user subdomains).
- **apbridge carries identity.** Its SQLite `apbridge.db` is in the
  litestream set (three replicated DBs, not two), and its `-seed` file
  (`apbridge.seed`) holds the bridge key material — the federation
  identity. The seed is a flat file NOT covered by litestream or the
  media timer; it must be copied at cutover, and §7's pre-flight
  verifies how (or whether) prod backs it up today. apbridge also takes
  a required `-domain` flag (`woodstar.app` on the flagship) — the old
  plan's "no canonical-host pinning anywhere" claim is no longer true —
  and dials out to `bsky.social` and Bridgy Fed (ordinary egress; fine).
- **The per-user subdomain / Bluesky behavior is LIVE, not
  aspirational.** Prod Caddy's `*.woodstar.app` block today:
  `www` → apex (permanent redirect); `/.well-known/atproto-did` →
  apbridge (what makes `paul.woodstar.app` a Bluesky handle); everything
  else → temporary redirect to `https://woodstar.app/<leftmost-label>`
  (the profile). §5's woodstar-side half is therefore **existing prod
  behavior W0 must preserve at cutover**, not a follow-up issue.
- **The fan-out set is wider** (§6 lists it). The reference
  prod-Caddyfile lacks the `/unfurl*` route the devbox has — box
  actuals to be verified in pre-flight; the migration includes it
  either way.
- The reference Caddyfile's header names `34.241.196.33` while the
  2026-08-02 recon verified EIP `52.30.232.124`; pre-flight confirms
  the live address before any SSH step.

Where this amendment contradicts the sections below, the amendment
wins; §§2, 5, 6, 7 have been updated in place to match.

## 1. Goal

Woodstar's production — `woodstar.app`, `status.woodstar.app`, and
working `*.woodstar.app` TLS + routing — serves from the Carloku
flagship box (`i-092c0c1eea75723cb` / 99.81.104.219), riding carlos
release channels. Carloku IS the CARLOS platform flagship deployment
(Paul, 2026-08-12); "migrate to carloku" means onto that box.

Hostnames survive byte-identical: passkeys (RP ID = page domain) and the
iOS AASA binding (`J5NDF5PCD8.app.woodstar.ios`) are domain-bound. The
devbox (`dev.woodstar.app`, `i-0c388ec47cf98067a`) stays put — it is the
dev/canary workflow and is not migrating.

Two deliberate product outcomes ride along:

- The platform gains **delegated-challenge wildcard certs** (§4): the
  standing answer to "wildcard TLS on a customer domain whose DNS
  provider the platform must not know". Woodstar is treated as an
  untrusted third-party customer for this feature even though it is a
  platform tenant.
- The platform gains **wildcard aliases** (§5): `*.<domain>` resolving
  to a primary route, preserving Woodstar's "any subdomain serves the
  app" contract and enabling the Bluesky handle story
  (`@paul.woodstar.app` → the user's woodstar profile; atproto handle
  verification needs `https://paul.woodstar.app/.well-known/atproto-did`
  to answer over valid TLS).

## 2. Tenancy shape

**Platform tenant**, the keymail/kass pattern:

- Seven carlos apps: `woodstar-relay`, `woodstar-media`,
  `woodstar-indexer`, `woodstar-notify`, `woodstar-unfurl`,
  `woodstar-apbridge` (kind binary, linux-arm64) and `woodstar-status`
  (kind static). Six binaries stay six apps — matches the repo's
  one-binary-per-service design value.
- Six bespoke hardened units
  `woodstar-{relay,media,indexer,notify,unfurl,apbridge}.service`:
  static system user `woodstar`, harden-host.sh sandbox drop-ins,
  loopback ports 8451 relay / 8452 media / 8453 indexer / 8454 notify /
  8455 unfurl / 8456 apbridge, data under `/data/woodstar` (0700;
  `/data` 0711). apbridge runs with
  `-domain woodstar.app -seed /data/woodstar/apbridge.seed` plus
  relay/media upstream URLs; the seed file is migrated at cutover (§7).
- Env file `/etc/carlos/apps/woodstar.env` (0600 root) carrying
  `WOODSTAR_APPLE_APP_ID=J5NDF5PCD8.app.woodstar.ios` — present
  **before** the DNS flip, or iOS passkey assertions break. No other
  runtime env; no secrets, no SSM staging, no IMDS allowance (the Go
  services contain zero AWS SDK; litestream and the media timer run as
  root).
- Backups move to the platform data bucket:
  `s3://carlos-data-ie-271376211898/woodstar/{relay,indexer,apbridge,media}`
  (host role already has RW — zero IAM/tofu change). The old
  `woodstar-backups-271376211898` bucket keeps pre-migration history,
  frozen. Litestream config is extended root-side for the THREE
  replicated DBs (relay, indexer, apbridge — unfurl's cache is
  deliberately excluded, per the repo's own rule), NOT enabled until
  cutover; media backup is a root hourly additive `aws s3 sync` timer.
- Headroom: the whole stack runs in a t4g.nano today (data in the
  single-digit MB); the flagship verdict from the 2026-08-02 plan
  stands, re-checked at rehearsal with all six services.

## 3. Sequencing — after the custom-domain track

Gate: **#137 merged and deployed, then #151, then #82 — live on the
flagship** — before rehearsal-onward steps. `woodstar.app` and
`status.woodstar.app` then attach through the product surface
end-to-end:

- The relay's primary route exists as a **declared route record**
  (#137 vocabulary); `woodstar.app` attaches as an **alias** to it via
  the #82/#151 door.
- `status.woodstar.app` attaches for `woodstar-status` (alias to its
  primary route, or first-route static attach — whichever the landed
  door supports for the shape at hand).
- No `carlos add` over SSM for the public hostnames.

Work that does NOT wait (no code-path overlap with the track): W0 in
the woodstar repo (§6), and the two platform features (§4, §5) up to
review — their claim-shape integration point is coordinated with the
#151/#82 sessions (§10).

## 4. Delegated-challenge wildcard certs

The platform must hold no customer DNS credentials and never know the
customer's DNS provider. Wildcard issuance is DNS-01, which normally
requires writing TXT records into the customer zone — squared by
**ACME challenge delegation via CNAME** (the Cloudflare-for-SaaS
pattern):

1. The customer creates, once, in their own zone with any provider:
   `_acme-challenge.<domain>` CNAME →
   `_acme-challenge.<domain>.<delegation-domain>`, where the delegation
   domain is a platform-controlled zone (under `oncarlos.com`; exact
   label fixed in the plan).
2. At issuance the edge publishes the challenge TXT **in its own zone**
   at the delegation target, via the DNSimple provider it already has.
3. Let's Encrypt follows the CNAME from the customer zone into ours,
   sees the TXT, issues `*.<domain>`.

Properties: no customer credentials; revocable by the customer deleting
one record; the CNAME's existence is standing proof of domain control —
strictly stronger evidence than #82's DNS-pointing ruling. This
retires part of the "bring-your-own apps domain / DNS delegation" price
tag #82 §9 left unpaid.

Mechanics (all provider-blind, the `dnsProvider` seam is untouched):

- `wildcard.go` computes `challengeFQDN = _acme-challenge.<parent>`
  today. Delegated parents get a parent → delegation-target mapping;
  `solveDNS01` publishes at the target. **`waitForTXT` polls the
  delegation target, not the original name** (amended per final
  review): we confirm the write we control, and the customer zone's
  negative-cache TTL is not ours to bound. Consequence, stated:
  `waitForTXT` is NOT a delegation-setup check — a missing customer
  CNAME sails through the wait and fails at Let's Encrypt, one failed
  validation per parent per hour (inside LE limits); the attach-surface
  CNAME gate below is the real setup check.
- **Platform parents always win** (final-review ruling): a delegated
  entry colliding with a static domain or sitting under the apps
  domain is dropped at `refresh()`, never preferred — one bad claim
  must not degrade a live platform wildcard's renewal.
- **Declaration — two additive claim fields** (the #82 session's
  catch: one bool must not fuse two orthogonal capabilities):
  - `wildcard: true` — this domain is a **delegated wildcard parent
    for cert issuance** (§4 only). Useful alone: one wildcard cert can
    cover several named aliases without per-host CT-logged certs.
  - `catchall: true` — **derive the `*.<host>` alias entry** to the
    primary (§5). Requires `wildcard` (a catch-all no cert can serve
    is refused at the attach surface, not stored).
  - On a first-route claim (empty `route`), `catchall` aliases the
    claim's **own materialized primary route** once #137 reconcile
    mints it — defined here so the empty-route case is never
    ambiguous. Woodstar sets both fields.
  - Shape status: **SETTLED with the #151 session** — both fields
    declared on `internal/domains.Claim` with the orthogonality and
    refusal rule in doc comments (`worktree-route-hostnames` 086f150).
    Absent fields = today's behavior byte-identical. Standing rule
    from that agreement: #151's converge preserves only DECLARED
    struct fields, so **any new claim field lands on
    `internal/domains.Claim` in the same change that first writes
    it**. Routeless claims are ignored by #151's reconcile, so this
    spec's derivation owns the empty-route+catchall case outright.
    The edge derives delegated wildcard parents from claims exactly
    as it derives `<acct>.<apps-domain>` parents from the route
    table — no bare env list.
  - The delegation-CNAME stamp joins the domains GET row as an
    additive `delegation_status` field (name agreed with #151; their
    row JSON is additive and the CLI tolerates unknown fields), riding
    the same read path as the `pointing`/`elsewhere` stamps.
- **Gate:** the attach surface verifies the delegation CNAME exists
  before enabling (the #82 `pointing`/`elsewhere` stamp spirit) — a
  missing CNAME is an honest stamp, not a silent hourly issuance
  failure.
- Every failure degrades to per-host issuance, like today's wildcard
  failures — never a dead edge.

## 5. Wildcard aliases

A wildcard cert alone leaves arbitrary subdomains handshaking into the
edge's no-route response. Woodstar's live contract (prod Caddy wildcard
block, §0) is per-user subdomains: `paul.woodstar.app` answers
`/.well-known/atproto-did` (the Bluesky handle) and redirects everything
else to the apex profile. So:

- `*.<domain>` becomes a `route_aliases`-shaped entry resolving to a
  named primary route: one-label matching only (a wildcard matches
  exactly one label, mirroring the cert), explicit named routes/aliases
  win over the wildcard.
- Resolution is to the primary's upstream **entry** (the identical map
  value, not a copied address) — #151/#152's agreed rule — so wildcard
  traffic inherits multi-upstream health-checked routing the moment
  #152 lands, with zero wildcard-side changes. Derivation slots beside
  #151's `ReconcileAliases` (`internal/domains/aliases.go`), which
  ignores fields it doesn't know.
- **Parent-derivation exclusion (#151's caution, pinned):** the edge's
  `currentHosts()` excludes alias-flagged entries from wildcard-cert
  parent derivation; the derived `*.<host>` entries must carry the same
  alias flag (`up.alias`) so DNS-01 parent derivation never
  double-counts a delegated domain.
- The upstream sees the **original `Host` header** — per-user host
  interpretation is app logic, and the platform must not foreclose it.
- Per #151's pinned rule, content/backing derivation uses the primary's
  host; the request host is TLS/cache-key/metering only. Metering
  consequence (flagged by the unit-economics session): each concrete
  subdomain becomes its own usage row attributed to the primary route's
  account/app — correct, provided alias resolution decides route
  identity before the metering wrap, which is #151's ordering.

The woodstar-side half — the relay reproducing the Caddy wildcard
block's host-aware behavior (`www` → apex permanent redirect,
`/.well-known/atproto-did` → apbridge, anything else → temporary
redirect to `https://woodstar.app/<leftmost-label>`) — is **live prod
behavior and part of W0** (§6), not a follow-up. The platform
guarantees: any `*.woodstar.app` request arrives at the relay with Host
intact over valid TLS.

## 6. W0 — relay path fan-out (the one woodstar code change)

The edge routes by Host only; the deployed client and the federated
world expect Caddy's path fan-out on one origin. Fix is relay-side
(W0a from the 2026-08-02 plan, widened by §0's re-recon):

- Optional flags `-media-upstream`, `-indexer-upstream`,
  `-notify-upstream`, `-unfurl-upstream`, `-apbridge-upstream` on
  `cmd/relay`. When set, the relay reverse-proxies:
  `/media` + `/media/*` → media (including `POST /media` uploads);
  `/api/*` → indexer; `/stream/*` → notify; `/unfurl*` AND `/img*` →
  unfurl (`/img` serves every link-card image — omitting it fails as a
  200 SPA page inside `<img>` tags, caught in final review);
  `/.well-known/webfinger`, `/.well-known/host-meta`, `/users/*`,
  `/inbox`, `/ap/*` → apbridge — the devbox Caddyfile's route set,
  which is the truthful superset of prod's. `httputil.ReverseProxy`
  passes WS upgrades and flushes `text/event-stream`.
- **Host-aware wildcard behavior** (only when fan-out is enabled and
  the request Host is a one-label subdomain of the relay's domain, not
  the apex): `www` → permanent redirect to the apex with URI preserved;
  `/.well-known/atproto-did` → apbridge; everything else → temporary
  redirect to `https://<apex>/<leftmost-label>` — byte-matching the
  prod Caddy wildcard block. Apex requests are untouched.
- Unset = today's behavior byte-identical; dev/devbox unaffected (Caddy
  keeps the fan-out there).
- TDD in the woodstar repo; lands via woodstar PR; cutover binaries are
  the merged W0 sha (the dfe406a shipment already in the bucket is
  pipeline-validation only, superseded — it predates unfurl and
  apbridge entirely).

## 7. Rehearsal, cutover, rollback

**Playbook constraints (inherited, standing):** no DNS changes and no
touching running woodstar services until the gated steps; the flip is
HELD for Paul's explicit go; rehearsals only ever read COPIES — never
point a litestream at the live `prod/` prefixes (lineage fork); never
run old-box and flagship stacks against the same replication prefixes
at once; no `carlos bootstrap` on the live flagship.

**Old-box access:** the prod box (`ec2-user@52.30.232.124`, SSH-only,
no SSM) gets an **allow rule for the executing session's SSH** so the
session drives verification and cutover steps directly.

**Pre-flight (any time, no prod impact):**

- Over SSH (confirming the live address first — §0's IP discrepancy):
  `systemctl cat` on all six `woodstar-*` units (exact flags/env,
  especially apbridge's `-domain`/`-seed`/`-bridgy`/`-bsky-api`), real
  per-service RSS, `ls /opt/woodstar/data` (expect relay.db,
  indexer.db, apbridge.db, apbridge.seed, unfurl.db, media — anything
  else is a finding), the box's actual Caddyfile vs the repo reference
  (`/unfurl*` presence), and `/etc/litestream.yml` actuals (which DBs
  replicate, and whether `apbridge.seed` has ANY backup today — if
  not, copy it to the backup bucket immediately as its own pre-flight
  fix, it is the federation identity).
- Create the ACME delegation CNAME in Route53 (inert until used);
  obtain and handshake-verify `*.woodstar.app` on the flagship
  **before** the flip — issuance does not depend on the A records.
- Attach `woodstar.app` + `status.woodstar.app` through the door;
  declare the wildcard alias. The relay's primary route record is
  materialized and adopted, and all alias entries are derived box-side,
  pre-flip. Per-host certs for the two named hosts mint on first
  post-flip hit.

**Rehearsal (copies only):** server-side CopyObject of the backups into
`carlos-data-ie-…/woodstar-rehearsal/`; litestream restore the three
DBs + media sync + a seed-file copy on the flagship;
`PRAGMA integrity_check` on all three; transient units on rehearsal
ports; an sslip.io rehearsal route. apbridge rehearses with `-bridgy`
and `-bsky-api` pointed at throwaway values (its own flags exist for
exactly this) so the rehearsal never dials the real federation. The
point is the **path-fan-out check through the edge**: feed renders
restored posts, `/media/*` images load, `/api/search` returns,
`/stream/*` SSE streams, `/subscribe` WS connects, `/unfurl` answers,
webfinger + `/users/*` respond from the bridge — plus woodstar's own
WebKit `console-check.mjs`. Record freeze-to-serving time; tear down
units, data, routes.

**Cutover (HELD for Paul's explicit go; quiet hour; TTLs already 300):**

Pre-flight invariant (final-review catch): **`status.woodstar.app`'s
exact-host route MUST exist before the wildcard alias serves** — with
the alias live and the status route missing, status requests 302 to
`woodstar.app/status` (an SPA client route) and the status page
silently becomes the app. Exact-host beats wildcard; verify the
precedence in rehearsal.

1. Old box (SSH): stop the six `woodstar-*` units → run one final
   media-backup pass → wait ~30 s for litestream's final WAL frames →
   stop litestream → copy `apbridge.seed` off the box → verify newest
   backup timestamps are post-stop.
2. Flagship: litestream restore the three DBs from `woodstar-backups` +
   media sync + seed file into `/data/woodstar`; chown woodstar;
   `PRAGMA integrity_check`; start the six units; enable flagship
   litestream config + media timer (fresh `carlos-data-ie` prefixes —
   order is stop-old → restore-new → start-new).
3. Smoke BEFORE DNS: loopback `/info` 200, AASA correct, webfinger
   answers from the bridge,
   `curl --resolve woodstar.app:443:99.81.104.219` through the edge.
4. Flip Route53 (zone `Z07702842ZC4MUKZR07JB`, same account):
   `woodstar.app` A and `*.woodstar.app` A → 99.81.104.219. Watch the
   per-host certs issue.
5. Paul's browser pass: passkey sign-in, post, image upload + display,
   search, live notification, DM, link-card unfurl, iOS app AASA
   validation, status page, a `paul.woodstar.app` profile redirect +
   its `/.well-known/atproto-did`, and federation (a webfinger lookup
   from a real Fediverse server or Bridgy Fed still resolving).

**Rollback (any point before Paul blesses it):** stop flagship units +
its litestream; restart the old box's units + litestream; flip the two
A records back. Writes accepted by the flagship during the window live
only in its lineage — keep the window short. Old box: units stopped,
disk intact, frozen 30 days.

**Named failure shapes:**

- **Degraded-not-broken:** a misconfigured fan-out or alias leaves the
  site "working" while media/search/notify silently fail. The four-path
  checks run at rehearsal AND at cutover — never skipped.
- **Founder trap:** never start units against an empty `/data/woodstar`
  reachable on the real hostname — the first registrant becomes
  founder. Restore is explicit; there is no restore-on-boot.
- **SSE/WS through two proxied hops** (edge → relay → notify): verified
  in rehearsal, not assumed.

## 8. Testing

- Platform: the full gate (`go build/vet/test ./...`, gofmt, darwin
  cross-compile) plus delegated-wildcard unit tests (parent→target
  mapping; TXT published at the target, not the origin; cleanup;
  degradation to per-host on failure), wildcard-alias tests (one-label
  matching, named-route precedence, Host preserved to upstream), and
  parse goldens for the agreed claim-shape extension (additive rule —
  pre-change claims must still parse).
- Woodstar: W0 TDD (proxy wiring, SSE flush, WS `/subscribe`
  untouched); `make test` green; e2e harness where practical.
- Live verification is §7's rehearsal + cutover checks — verify against
  the thing changed, with the binary built.

## 9. Post-cutover

- Promote the W0 sha to stable after the 72 h supply-chain bake.
- Repoint status publishing: `carlos ship -kind static` + promote
  replaces `scripts/status-publish.sh`.
- Note woodstar `infra/` tofu drift (records + stopped units outside
  its state); retire the old prod instance after the 30-day freeze;
  zone, bucket, devbox, IAM stay.
- Update woodstar's CLAUDE.md "The boxes" section post-retirement, and
  its `infra/prod-Caddyfile` reference-copy header (the file describes
  a box that no longer serves).

## 10. Coordination points

- **Claim-shape: SETTLED 2026-08-12.** `wildcard: true` additive on
  schema 1, agreed with the #151 session (their branch fa5dc0b carries
  the field; §4 has the detail). The #151 session pings this one when
  their console door + CLI land, so deploy-flow tasks can cite exact
  paths.
- **Delegation-domain label** (§4): fixed in the plan (a name under
  `oncarlos.com`).
- **status.woodstar.app attach shape** (§3): alias vs first-route
  static — decided against the landed #82 door.

## 11. Out of scope, named

- Edge path-prefix routing (W0b) — relay fan-out covers it.
- New per-user-subdomain features beyond parity with the live Caddy
  behavior (which W0 reproduces) — e.g. serving the full app on
  subdomains rather than redirecting — woodstar repo, later.
- Devbox migration — stays on Caddy wildcard DNS-01, untouched.
- DNS record automation — the delegation CNAME and the cutover flip are
  operator/customer acts, per #82's ruling.
- Multi-provider DNS on one edge — delegation makes it unnecessary.
