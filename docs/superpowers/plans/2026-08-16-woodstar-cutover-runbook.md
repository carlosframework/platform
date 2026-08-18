# Woodstar → Carloku Cutover Runbook (Plan D)

> **For agentic workers:** this is an OPERATIONAL runbook, not a code
> plan. Execute phases in order in a session with SSM (profile
> `keymail`) and SSH to the old box. Phases D0–D3 are safe any time;
> **D4 (cutover) is HELD for Paul's explicit go** — never start it on
> your own authority. Checkbox syntax tracks progress.

**Goal:** `woodstar.app`, `status.woodstar.app`, and working
`*.woodstar.app` TLS + routing serve from the Carloku flagship box,
per spec `docs/superpowers/specs/2026-08-12-woodstar-carloku-migration-design.md`
(§7 is the contract this runbook executes).

## Fixed values

| Thing | Value |
|---|---|
| Flagship box | `i-092c0c1eea75723cb` / `99.81.104.219` (aws profile `keymail`) |
| Old prod box | `ec2-user@52.30.232.124` (SSH only, no SSM; Route53-confirmed live 2026-08-16 — the Caddyfile's `34.241.196.33` is stale) |
| Devbox (NOT migrating) | `dev.woodstar.app` = `34.253.20.182` |
| woodstar.app zone | Route53 `Z07702842ZC4MUKZR07JB`, **keymail account** |
| Delegation zone | `acme.oncarlos.com` (oncarlos.com zone `Z04313755ASMHAWD536L`, Route53, keymail account — edge publishes TXT here via `CARLOS_DNS_PROVIDER=route53` suffix-walk) |
| Delegation CNAME | `_acme-challenge.woodstar.app` → `_acme-challenge.woodstar.app.acme.oncarlos.com` — **DONE 2026-08-16** (stale Caddy TXT leftovers deleted in the same change batch) |
| Old-box cert headroom | apex + wildcard both expire **2026-10-21**; old-box renewal is blocked by the delegation CNAME from its ~Sept 21 renewal window — cutover must land before then, rollback keeps existing certs |
| W0 build sha | **`e7406bb` — the last pre-#77 main commit** (SHIPPED + PROMOTED + ADOPTED 2026-08-17, superseding the first `1aa534e` ship). REHEARSAL CATCH: #77 moved the `/.well-known/atproto-did` handler out of apbridge into atbridge, so `1aa534e`'s six-service topology 404s every Bluesky handle verification — `e7406bb` keeps #66 (fan-out) + #76 and matches live prod behavior exactly. The PDS rollout (D5) re-ships newer main WITH atbridge |
| Account | `woodstar` = sqid **`bdm`** on console.carloku.com (Paul owner) — settled 2026-08-17 |
| Channel | `canary/woodstar` (the canary/keymail pattern; all seven apps ride it) |
| Old-box SSH | `ssh -i ~/.ssh/woodstar-canary.pem ec2-user@52.30.232.124` (key per woodstar `scripts/status-publish.sh`) |
| Ports (loopback only) | relay 8451, media 8452, indexer 8453, notify 8454, unfurl 8455, apbridge 8456 |
| Data | `/data/woodstar` 0700 owner `woodstar` (`/data` stays 0711) |
| App env file | `/etc/carlos/apps/woodstar.env` 0600 root: `WOODSTAR_APPLE_APP_ID=J5NDF5PCD8.app.woodstar.ios` — in place BEFORE the flip or iOS passkeys break |
| Backup prefixes | `s3://carlos-data-ie-271376211898/woodstar/{relay,indexer,apbridge,media}` (host role already RW); old bucket `woodstar-backups-271376211898` frozen as pre-migration history |
| Replicated DBs | relay.db, indexer.db, apbridge.db — **unfurl.db deliberately excluded** (cache, repo rule); `apbridge.seed` = federation identity flat FILE, copied not litestreamed |
| Apps (7) | `woodstar-relay/-media/-indexer/-notify/-unfurl/-apbridge` (kind binary, linux-arm64) + `woodstar-status` (kind static) |

## Bluesky-native (#77) ruling — 2026-08-17

woodstar #77 (merged the morning of 2026-08-17) added `atbridge`,
Woodstar's own AT Proto PDS, replacing Bridgy: a seventh service
(:7077), its own `atbridge.db` + `atbridge.seed`, a `pds.woodstar.app`
exact host, an apex `/at/*` leg, and wildcard
`/.well-known/atproto-did` moving apbridge→atbridge — **on the
devbox/canary only**. Probed live 2026-08-17:
`pds.woodstar.app/xrpc/_health` 302s to `woodstar.app/pds` (the
wildcard profile redirect), i.e. prod has NO pds host and NO atbridge;
prod's atproto-did still answers from apbridge (Bridgy-era did:plc).

**Ruling (spec §11 applied — parity with live behavior, no new
features ride the migration):** the cutover moves the SIX-service
topology exactly as prod runs it today. The W0 fan-out's
atproto-did→apbridge routing is therefore CORRECT parity, and no
`-atbridge-upstream` leg is needed for the migration. The PDS prod
rollout is woodstar's own post-migration work, done ON CARLOS through
the product surface (new app `woodstar-atbridge`, `pds.woodstar.app`
exact route, fan-out `-atbridge-upstream` + atproto-did repoint as a
woodstar PR, `atbridge.db` litestream + `atbridge.seed` backup) — see
D5. D1.1 verifies the six-unit assumption on the box.

## Standing constraints (spec §7, restated)

- No DNS A-record changes and no touching running woodstar services
  until D4; **the flip is Paul's explicit go**.
- Rehearsal reads COPIES only — never point litestream at the live
  `prod/` prefixes (lineage fork); never run old-box and flagship
  stacks against the same replication prefixes at once.
- No `carlos bootstrap` on the live flagship.
- **Founder trap:** never start units against an empty `/data/woodstar`
  reachable on the real hostname — first registrant becomes founder.
  Restore is explicit; there is no restore-on-boot.
- Public hostnames attach via the product surface (#82/#151 doors) —
  no `carlos add` over SSM for them.

---

## D0 — Platform preconditions (no prod impact beyond two unit restarts)

State at runbook time: track live (box binary `c42ec0c`, console
`3f28e9f`, both contain Plans B+C); delegation CNAME done.

- [x] **D0.1 — set the delegation zone on the flagship** — DONE
  2026-08-17 (Paul ran it; both units restarted `active`):

```bash
cd ~/github.com/carlosframework/platform-infrastructure && \
aws --profile keymail ssm send-command --instance-ids i-092c0c1eea75723cb \
  --document-name AWS-RunShellScript --parameters "$(jq -n '{commands: [
    "grep -q CARLOS_ACME_DELEGATION_ZONE /etc/carlos/host.env || echo CARLOS_ACME_DELEGATION_ZONE=acme.oncarlos.com >> /etc/carlos/host.env",
    "systemctl restart carlos-edge.service console.service",
    "sleep 2; systemctl is-active carlos-edge.service console.service"
  ]}')"
```

  Both `console.service` and `carlos-edge.service` source
  `/etc/carlos/host.env` (verified 2026-08-16), so the one line covers
  door and issuance. Inert until a claim opts in.

- [x] **D0.2 — verify:** DONE 2026-08-17 — console 200
  (`x-carlos-version: 5bef643`), edge boot line reads
  `wildcard certs on (static [], apps domain "oncarlos.com",
  delegation zone "acme.oncarlos.com")`, no invalid-zone line, all six
  existing `*.oncarlos.com` wildcards reloaded from cache.

## D1 — Old-box pre-flight (SSH, read-only, any time)

**EXECUTED 2026-08-17.** Results (the authoritative input to D2.4):

- **Units (six + one timer; NO atbridge — #77 ruling premise
  confirmed on the box). ExecStart verbatim, all `User=woodstar`,
  `WorkingDirectory=/opt/woodstar/data`:**
  - relay: `/opt/woodstar/bin/relay -addr 127.0.0.1:7071 -db /opt/woodstar/data/relay.db -name woodstar -media http://127.0.0.1:7072` + unit-level `Environment=WOODSTAR_APPLE_APP_ID=J5NDF5PCD8.app.woodstar.ios` (no -passkey-rp, no -imports — defaults)
  - media: `/opt/woodstar/bin/media -addr 127.0.0.1:7072 -dir /opt/woodstar/data/media`
  - indexer: `/opt/woodstar/bin/indexer -addr 127.0.0.1:7073 -db /opt/woodstar/data/indexer.db -relay http://127.0.0.1:7071`
  - notify: `/opt/woodstar/bin/notify -addr 127.0.0.1:7074 -relay http://127.0.0.1:7071`
  - unfurl: `/opt/woodstar/bin/unfurl -addr 127.0.0.1:7075 -db /opt/woodstar/data/unfurl.db`
  - apbridge: `/opt/woodstar/bin/apbridge -addr 127.0.0.1:7076 -db /opt/woodstar/data/apbridge.db -seed /opt/woodstar/data/apbridge.seed -domain woodstar.app -relay http://127.0.0.1:7071 -media http://127.0.0.1:7072` (NO Bridgy-era flags on prod)
  - `woodstar-media-backup.timer`: hourly root `aws s3 sync /opt/woodstar/data/media s3://woodstar-backups-271376211898/prod/media`
- **Sizes:** data 250M total; RSS relay 31M, apbridge 16M, others
  ≤7M (~63M total) — nano-scale verdict re-confirmed.
- **Data dir:** relay/indexer/apbridge DBs (+wal/shm+litestream
  dirs), apbridge.seed (64 B, 0600), unfurl.db, media/ (563 files),
  imports/ (empty, relay default). Nothing unexpected.
- **Litestream:** exactly relay/indexer/apbridge → `prod/{name}`,
  retention 72h; WAL uploads fresh (apbridge same-morning).
- **Caddy actuals:** live Caddyfile HAS the `/unfurl*` + `/img*`
  legs, NO pds block (sha256 64da1c56…) — matches W0 fan-out parity.
- **`apbridge.seed` had NO backup — FIXED 2026-08-17:** copied to
  `s3://woodstar-backups-271376211898/prod/apbridge.seed` (verified
  in-bucket, 64 B).
- **Media backup:** in sync — 563 files local = 563 in bucket, timer
  last ran 08:02Z same morning.

Original checklist (for a re-run; all over
`ssh -i ~/.ssh/woodstar-canary.pem ec2-user@52.30.232.124`):

- [x] **D1.1 — units:** `systemctl cat woodstar-*.service` (expect
  six). Capture EVERY ExecStart flag and Environment line verbatim —
  especially apbridge's `-domain`/`-seed` + Bridgy-era flags and any
  relay `-passkey-rp`/`-media`/`-imports` values. Six units are the
  target (the #77 ruling above: NO `woodstar-atbridge.service` on
  prod — if one appears, the ruling's premise is stale; stop and
  re-probe). Any other seventh unit or unspec'd flag is a FINDING —
  stop and record it before D2.4.
- [x] **D1.2 — sizes:** per-service RSS (`systemctl status`), total
  `du -sh /opt/woodstar/data` — re-confirm the t4g.nano-scale verdict.
- [x] **D1.3 — data dir:** `ls -la /opt/woodstar/data` — expect
  relay.db, indexer.db, apbridge.db, apbridge.seed, unfurl.db, media/.
  Anything else is a finding.
- [x] **D1.4 — Caddyfile actuals vs repo reference:** diff the box's
  live Caddyfile against `infra/prod-Caddyfile`; specifically whether
  `/unfurl*` and `/img*` handles exist live (repo copy lacks both —
  §0 said the repo copy is stale).
- [x] **D1.5 — litestream actuals:** `/etc/litestream.yml` — which DBs
  replicate, to which prefixes; **does `apbridge.seed` have ANY backup
  today?** If not: copy it to
  `s3://woodstar-backups-271376211898/apbridge/apbridge.seed` NOW as
  its own pre-flight fix (it is the federation identity), before
  anything else proceeds.
- [x] **D1.6 — backup freshness:** newest object timestamps under the
  old bucket's prefixes; note the media backup mechanism (script/timer)
  and cadence.

## D2 — Flagship tenant build-out (pre-flip, real hostnames NOT routed yet)

- [x] **D2.1 — account:** `woodstar` (`bdm`) on console.carloku.com,
  Paul owner — existed already, confirmed 2026-08-17.
- [x] **D2.2 — apps:** all seven created 2026-08-17 under `bdm`
  (six binary + `woodstar-status` static).
- [x] **D2.3 — build + ship:** DONE 2026-08-17 — six binaries + the
  repo's `status/` site, all at `1aa534e`, shipped and promoted to
  `canary/woodstar`.
- [ ] **D2.4 — box-side (SSM, root): SCRIPT STAGED, needs Paul's run**
  (classifier blocks remote mutations for the session — the D0.1
  pattern). The complete idempotent script is at
  `s3://carlos-flagship-271376211898/ops/woodstar/d24-setup.sh`:
  user + `/data/woodstar` 0700 + env file + six hardened units
  (keymail-relay pattern), installed but NOT enabled/started, with
  **ExecStartPre founder-trap guards** — relay refuses to start
  without `relay.db`, indexer without `indexer.db`, apbridge without
  `apbridge.seed` + `apbridge.db` — so no adoption restart or stray
  start can ever boot an empty registration-open relay. ExecStart
  binaries are the ADOPTED paths
  (`/opt/carlos/live/woodstar-<svc>.bdm.oncarlos.com` — symlinks
  already on the box, placed by adoption at `1aa534e`). Run:

  ```bash
  aws --profile keymail ssm send-command --instance-ids i-092c0c1eea75723cb \
    --document-name AWS-RunShellScript --parameters "$(jq -n '{commands: [
      "aws s3 cp s3://carlos-flagship-271376211898/ops/woodstar/d24-setup.sh /root/d24-setup.sh && bash /root/d24-setup.sh"
    ]}')"
  ```

  Unit stamping (`carlos route … -unit woodstar-<svc>.service`, run as
  carlos on the box, all six routes) moves to **D4.2** with the start
  sequence — stamping is safe earlier thanks to the guards, but it
  buys nothing before restore. Original spec text for reference:

  ExecStart flags = D1.1 verbatim, transposed: paths to
  `/data/woodstar`, ports to the 845x map, PLUS relay fan-out flags:

  ```
  -addr 127.0.0.1:8451 -db /data/woodstar/relay.db -name woodstar
  -media http://127.0.0.1:8452 -media-upstream http://127.0.0.1:8452
  -indexer-upstream http://127.0.0.1:8453 -notify-upstream http://127.0.0.1:8454
  -unfurl-upstream http://127.0.0.1:8455 -apbridge-upstream http://127.0.0.1:8456
  -domain woodstar.app
  ```

  **`-media` AND `-media-upstream` are BOTH required** (importer vs
  fan-out — final-review catch). apbridge keeps
  `-domain woodstar.app -seed /data/woodstar/apbridge.seed` plus
  whatever Bridgy-era flags D1.1 captured, verbatim. Units installed
  but **NOT started** (founder trap) — except as D3 rehearses on
  copies.
- [x] **D2.5 — routes via product surface: DONE 2026-08-17**, and the
  shape turned out fully member-facing — no bucket hand-writes at all:
  - Six `kind:service` records via `carlos instances enable` (domain
    pinned `bdm.oncarlos.com`, channel `canary/woodstar`) +
    `carlos instances create -host woodstar-<svc>.bdm.oncarlos.com
    -addr 127.0.0.1:845x`. Routes materialized in seconds; edge
    already terminates TLS for them (502 until units run); **adoption
    delivered all six binaries to
    `/opt/carlos/live/woodstar-<svc>.bdm.oncarlos.com` at `1aa534e`
    with zero hand-copying.**
  - `status.woodstar.app`: first-route static attach via the door
    (API POST `{"host":…,"kind":"static","channel":"canary/woodstar"}`
    — CLI attach has no `-kind` by design). Materialized AND
    **already Serving** the shipped status site. Precedence invariant
    (exact-host route before any wildcard alias) satisfied.
  - `woodstar.app` attached as alias →
    `woodstar-relay.bdm.oncarlos.com`; DNS honestly `elsewhere`
    (points at old box until D4).
- [x] **D2.6 — wildcard, pre-flip cert proof: DONE 2026-08-17.**
  Capabilities enabled through the attach door
  (`wildcard:true, catchall:true`); CNAME gate passed; list shows
  `WILDCARD yes / CATCHALL yes / DELEGATION delegated`; edge published
  the TXT at `_acme-challenge.woodstar.app.acme.oncarlos.com` and
  **`*.woodstar.app` ISSUED ~30 s after enable** — handshake-verified
  against 99.81.104.219: subject `CN=*.woodstar.app`, expires
  2026-11-15. Per-host certs for `woodstar.app`/`status.woodstar.app`
  correctly wait for post-flip HTTP-01 — do NOT TLS-probe those two
  hosts via `--resolve` pre-flip (each probe burns a doomed ACME
  order against the box-wide budget).

## D3 — Rehearsal (copies only, tear down after)

**FIRST RUN 2026-08-17 (at `1aa534e`):** restore 11 s + integrity `ok`
× 3 + relay serving in 1 s = **freeze-to-serving 12 s**. Loopback
probes: feed/`info`/AASA/real-media-file/search all 200; webfinger +
`/users/paul` 200 `application/activity+json`; `/subscribe` WS **101**;
`/img/x` 404 `text/plain` (unfurl service answering — NOT the SPA-HTML
failure shape); `/stream/` 401 (notify alive, auth-gated);
`/unfurl?url=…` curl-timeout — the loopback egress lock refusing the
external fetch, by design. Host behaviors: www → 301 apex ✓, paul →
302 `/paul` ✓, **atproto-did → 404 ✗ — THE RUN'S CATCH** (see the W0
build sha row: #77 removed the handler from apbridge; sha moved to
`e7406bb`, re-shipped + re-adopted). Rehearsal MUST re-run at
`e7406bb` and show atproto-did 200 before D4.

**SECOND RUN 2026-08-17 (at `e7406bb`) — ALL GREEN, D3 COMPLETE:**
teardown + fresh restore 10 s, integrity `ok` × 3, freeze-to-serving
12 s again. **atproto-did → 200 `did:plc:f53efijrjuwujt7ppnp5gzf3` —
the IDENTICAL DID live prod serves**; www 301 URI-preserved
(`/x?y=1` carried); paul 302; `/proc/<pid>/exe` confirmed
`/opt/carlos/versions/e7406bb/bdm/woodstar-apbridge`. **Edge-hop
probes via `rehearsal.bdm.oncarlos.com`** (route since deleted): feed
200 HTML, real media file 200, search 200, SSE endpoint answering
(401 auth-gate through two hops), **WebSocket `/subscribe` 101
THROUGH THE EDGE**, webfinger 200 `application/activity+json`.
**Catch-all + precedence proven through the live edge**:
`paul.woodstar.app --resolve` handshakes on the wildcard cert and
routes to the prod relay upstream (502 until D4 starts units, as
expected); Host `status.woodstar.app` returns the STATUS SITE's HTML,
not the SPA — exact-host beats wildcard. Deferred to D4.5: woodstar's
WebKit `console-check.mjs` (needs node+browser, devbox tooling) —
covered by Paul's browser pass. Cutover window estimate from two
rehearsals: **~15 s restore+start** + backup-freeze overhead (D4.1
dominates: final media pass + 30 s WAL wait).

- [x] **D3.1** server-side CopyObject of the old bucket's backups into
  `s3://carlos-data-ie-271376211898/woodstar-rehearsal/`.
- [x] **D3.2** on the flagship: `litestream restore` the three DBs from
  the rehearsal prefix + media sync + seed-file copy into
  `/data/woodstar-rehearsal`; `PRAGMA integrity_check` on all three.
- [x] **D3.3** transient units (systemd-run, rehearsal ports 8461-8466,
  same flags re-pathed); apbridge with `-bridgy` and `-bsky-api`
  pointed at throwaway values so rehearsal never dials the real
  federation; an sslip.io rehearsal route through the edge.
- [x] **D3.4 — the fan-out path check through the edge** (degraded-
  not-broken is the named failure shape; never skip): feed renders
  restored posts; `/media/*` images load; `/img/*` unfurl card images
  load (the leg the spec almost lost); `/api/search` returns;
  `/stream/*` SSE streams; `/subscribe` WS connects (SSE/WS through
  TWO proxied hops edge→relay→notify — verified, not assumed);
  `/unfurl` answers; webfinger + `/users/*` answer from the bridge;
  woodstar's own WebKit `console-check.mjs` passes.
- [x] **D3.5** verify exact-host-beats-wildcard precedence with the
  rehearsal routes; record freeze-to-serving time (the cutover window
  estimate); tear down units, data, routes.

## D4 — Cutover (**HELD: starts only on Paul's explicit go**; quiet hour; TTLs already 300)

**EXECUTED 2026-08-17 evening on Paul's "Go ahead with the full
transition." Timeline and catches:**

- **D4.1 freeze 18:26:15–18:26:52Z** (37 s): six units + media timer
  stopped, final media pass, 35 s WAL wait, `litestream.service`
  stopped. Losslessness proven by mtimes: every on-disk WAL write
  (relay/indexer 10:36:25, apbridge 18:13:05) matched its uploaded
  segment to the second; the 18:26:52 `.db` mtimes are litestream's
  shutdown checkpoint of those same frames.
- **CATCH 1 — old-bucket read denied:** `carlos-flagship-host` has no
  policy on `woodstar-backups-271376211898` (the spec's "host role
  already has RW" held only for carlos-data-ie). First restore attempt
  aborted cleanly at step one. Fix: session-side
  `aws s3 sync` of the frozen `prod/` into
  `carlos-data-ie…/woodstar-cutover/` (box-readable), restore
  repointed. No IAM change.
- **D4.2 restore run: 10 s, integrity `ok` × 3**, five units up —
  relay failed: its `EnvironmentFile=/etc/carlos/apps/woodstar.env`
  had been SWEPT (see catch 2). Unit stamps landed for all six routes
  (`try-restart` wiring confirmed by the verb's own output).
- **CATCH 2 — env-file sweep:** the route-scoped config-delivery pass
  (PR #206) owns `/etc/carlos/apps` and removed the hand-written
  `woodstar.env` (dir mtime 18:04). `carlos env set -app
  woodstar-relay WOODSTAR_APPLE_APP_ID=…` was set through the door
  (kept as the durable record) but did NOT render a file for this
  route shape — **follow-up gap to file**: config delivery for
  kind:service unit-stamped routes. Interim fix = unit-level
  `Environment=` line, which is exactly what the old box ran.
- **CATCH 3 — root-owned WAL sidecars:** with the relay down through
  catches 1–2, the litestream restart (root) opened `relay.db` first
  and minted root-owned `-wal`/`-shm`; the woodstar user then got
  SQLITE_CANTOPEN (14). Fix: re-chown `relay.db*` + restart. **Rule
  for any re-run: start ALL app units and see them active BEFORE
  restarting carlos-litestream.**
- **D4.3 smoke:** loopback info 200 + AASA + DID; edge smoke via
  `woodstar-relay.bdm.oncarlos.com` (feed 200) and the wildcard-cert
  catch-all (`paul.woodstar.app --resolve` → 302 + DID) — never a TLS
  probe of the two per-host names pre-flip.
- **D4.4 flip 21:05Z:** both A records UPSERTed → 99.81.104.219;
  INSYNC in ~10 s; per-host certs minted on first hit
  (`CN=woodstar.app` exp 2026-11-15). **Full public battery green:**
  feed/AASA/media/search 200, webfinger `activity+json`, WS 101,
  DID `did:plc:f53efijrjuwujt7ppnp5gzf3` identical, www 301
  URI-preserved, status page serving.
- Old box: units stopped, disk intact, frozen 30 days (spec §7
  rollback posture). Rollback script staged at
  `…/ops/woodstar/d4-rollback.sh` (flagship half) + two A records
  back — unused.

- [x] **D4.1** old box (SSH): stop the six `woodstar-*` units → one
  final media-backup pass → wait ~30 s for litestream's final WAL
  frames → stop litestream → copy `apbridge.seed` off-box → verify
  newest backup timestamps are post-stop.
- [x] **D4.2** flagship: litestream restore the three DBs from the OLD
  bucket's live prefixes + media sync + seed file into
  `/data/woodstar`; `chown -R woodstar`; `PRAGMA integrity_check`;
  start the six units; enable flagship litestream config + media timer
  against the **fresh `carlos-data-ie` prefixes** (order: stop-old →
  restore-new → start-new; the two stacks never share prefixes).
- [x] **D4.3** smoke BEFORE DNS: loopback `/info` 200; AASA correct at
  `/.well-known/apple-app-site-association`; webfinger answers from
  the bridge; `curl --resolve woodstar.app:443:99.81.104.219` through
  the edge.
- [x] **D4.4** flip Route53 zone `Z07702842ZC4MUKZR07JB`:
  `woodstar.app` A and `*.woodstar.app` A → `99.81.104.219`. Watch
  per-host certs for the two named hosts mint on first post-flip hit.
- [ ] **D4.5 — Paul's browser pass:** passkey sign-in, post, image
  upload + display, search, live notification, DM, link-card unfurl,
  iOS AASA validation, status page, a `paul.woodstar.app` profile
  redirect + its `/.well-known/atproto-did`, and federation (webfinger
  from a real Fediverse server / Bridgy Fed still resolving).

## Rollback (any point before Paul blesses D4.5)

Stop flagship units + its litestream; restart old-box units +
litestream; flip the two A records back to `52.30.232.124`. Writes
accepted by the flagship during the window live only in its lineage —
keep the window short. Old box afterwards: units stopped, disk intact,
frozen 30 days. (Old-box certs stay valid to 2026-10-21 regardless of
the delegation CNAME.)

## D5 — Post-cutover (spec §9 + the #77 ruling)

**DECOMMISSION EXECUTED 2026-08-18 on Paul's rulings** (browser pass
passed — "I seem to be able to do everything I need to on
woodstar.app" — so the 30-day freeze was collapsed; devbox + backups
bucket ruled replaceable by CARLOS's own dev workflow and backups):
old prod box `i-09e55d1b6c9598dff` + devbox `i-0c388ec47cf98067a`
TERMINATED (volumes auto-deleted); EIPs `52.30.232.124` +
`34.253.20.182` released; `woodstar-backups-271376211898` bucket
DELETED; `dev.woodstar.app` / `*.dev` / `_acme-challenge.dev` records
removed; `woodstar-canary` IAM role + instance profile + inline
policies (route53-dns01, s3-backups) deleted. Live site verified 200
throughout. **Safety net**: the cutover-moment full snapshot lives at
`s3://carlos-data-ie-271376211898/woodstar-cutover/` alongside the
live litestream replication. **Still standing**: Route53 zone (in the
keymail account — Paul: fine there; the account may become THE CARLOS
account later) and `woodstar-tfstate-271376211898` (tofu state, now
100% drift — delete together with the repo's `infra/` dir in the docs
cleanup below). NEW D5 ITEM: stand up the CARLOS-native dev workflow
(pipeline or `-dev` apps) that replaces the devbox — prerequisite for
the PDS rollout's canary.

- [ ] Promote the W0 sha to stable after the 72 h supply-chain bake.
- [x] **PDS prod rollout — EXECUTED 2026-08-17 late evening** (the
  woodstar session): sha `3445d51` on all seven apps; woodstar PRs #80
  (`-atbridge-upstream`, `/at/*` leg, atproto-did repoint with an
  apbridge fallback) and #81 (the pds host rides the fan-out leg
  wholesale — **no exact pds route needed**, the wildcard catch-all +
  relay carries it; an exact route can still take over later).
  atbridge = tenant unit on 8457 (real AT Proto network); litestream +
  seed backup in place; verified through the edge incl. firehose WS
  and the WebKit console check. TWO CATCHES for the platform: (a) the
  console-created instance materializes the managed socket shape
  (hibernate + socket, no addr/unit) and box-side remove+add is
  reconciled away while console `route -unit` refuses console-declared
  instances — the catch-2 config-delivery gap again, now for
  unit-backed tenant instances; (b) `carlos deploy`'s health watch
  reads a root-404 service (media & friends answer 404 at `/` by
  design) as "the app is failing" — needs a health path or a
  status-range option.
- [ ] Repoint status publishing: `carlos ship -kind static` + promote
  replaces `scripts/status-publish.sh`.
- [ ] Note woodstar `infra/` tofu drift; retire the old prod instance
  after the 30-day freeze; zone, bucket, devbox, IAM stay.
- [ ] Update woodstar's AGENTS.md "The boxes" section and the
  `infra/prod-Caddyfile` reference-copy header (describes a box that
  no longer serves).
