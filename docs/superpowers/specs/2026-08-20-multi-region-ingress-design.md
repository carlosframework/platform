# Multi-region ingress — TLS termination at every edge (#238)

Status: designed with Paul in-session 2026-08-20; each section approved as
presented. Successor to the HA ladder's rung-2 sketch
(`2026-08-12-ha-posture-and-multi-upstream-routes-design.md` Part I) — this
is the "distribution, not just recovery" half. Closes the design half of
issue #238; the #158 fix ships inside stage 1.

## Decisions (Paul, 2026-08-20)

- **Ordering**: multi-region ingress designs and ships BEFORE UK/SE tito
  fleet members. Placing instances regionally while every client routes
  through Dublin delivers capacity, not latency; the tito capacity crisis
  was solved separately (t4g.xlarge resize, same day).
- **Traffic model: any edge, any app.** Every edge terminates TLS for
  every route. Per-app regional homing alone was rejected; "homing now,
  any-edge later" was rejected in favour of doing the invariants once.
- **Certs: one elected issuer, distributed via the control bucket.**
  Every-edge-mints and hybrid were rejected (shared ACME account budget,
  order-state collisions, two validation paths forever).
- **Backhaul: edge-to-edge over public 443.** Tunnel-hub transport and
  VPC peering rejected (hub hops for publicly-addressable boxes; cloud
  coupling that breaks customer-boxes-anywhere).
- **First target: flagship** (au/uk/us boxes exist, idle since 2026-08-11;
  a steering or cert mistake burns nobody's ticket sales). Tito UK/SE is
  the second, boring deployment of a proven pattern.
- **Steering is per-route opt-in; serving capability is automatic.**
  Default = today's single-region DNS. `steering` is a string field
  (`"latency"` in v1), never a bool.
- **Bucket topology: one control bucket per deployment, forever; data
  buckets are regional.** CAS/leases/serial demand a single linearizable
  home; instance data lives in its region's data bucket.
- **Anticipated, not built** (shapes committed now, features later):
  read-local/write-home routing; per-instance residence choice with
  data-following moves.

## Vocabulary

- **Edge / platform box**: a box converging the deployment bucket and
  terminating TLS. After this spec, a deployment has N of them (the
  original box plus armed region hosts). Distinct from fleet members,
  which reach the bucket only through the store door and never terminate
  deployment TLS.
- **Home**: the box where a home-boxed route's process lives. Exactly one
  per route, unchanged.
- **Steered**: a hostname whose DNS answers with latency records across
  all armed edges.
- **Housekeeper**: the single lease-elected box performing
  deployment-global duties (cert issuance, releases prune).

## Part 1 — the writer map

Rule: **data that is per-box gets per-box keys; duties that are
deployment-global get a lease.** The status publisher's CAS-lease is the
one election mechanism, reused; no second election pattern may be
introduced.

**Implementation status (2026-08-20): implemented, dormant.** Per-box
snapshot keys (commits `b466af4`, `02f449a`) close #158 and retire the
pinfra #15 blocker. The housekeeper lease (commits `45a2ea6`..`aadd18e`)
moves retention prune behind a single elected holder, reusing
`internal/lease.Acquire` — no second election mechanism was introduced.
Both are inert on today's single-box deployments. Full bucket-writer
audit: `docs/superpowers/specs/2026-08-20-bucket-writer-audit.md`
(commits `3f88049`..`a4bb6d6`). Old fixed snapshot keys remain live in
both deployment buckets until both run this build — deletion commands are
in the plan's rollout notes, not code.

| Prefix | Writer today | Ruling |
|---|---|---|
| `apps/**`, `domains/*`, `control/serial`, restart-gen | console | unchanged — console stays the single control-plane writer, homed on one box; remote edges backhaul console traffic to it |
| `control/registry-snapshot*` (fixed keys) | any platform box — **#158** | **per-box keys**: `control/registry-snapshot/<box>.db` + `<box>.json`; generations `control/registry-snapshots/<box>/<stamp>.db`. Every box snapshots its own registry. Closes #158; retires the pinfra #15 blocker. **Implemented, dormant** (`b466af4`, `02f449a`) |
| `status/**` | lease-elected publisher | unchanged; verify the lease is deployment-scoped (it is bucket-scoped, which is the same thing). **Audited**: `internal/lease`'s `status-lease` election confirmed deployment-scoped (bucket-writer audit §1) |
| `releases/**` retention prune | every box | moves behind the **housekeeper lease** — five concurrent pruners racing a promote is a bug class we refuse to have. **Implemented, dormant** (`45a2ea6`..`aadd18e`) |
| usage metering day objects | the (single) edge | **audit**: if day-object keys are not box-scoped, they become `…/<box>/…` in the same shape as snapshots. **Confirmed already box-scoped** (`usage/edge/<box>/days/`, bucket-writer audit) |
| `control/certs/**` (new; carries HTTP-01 tokens as `<token>+http-01` and tls-alpn-01 token certs as `<host>+token` — no separate acme-challenges prefix) | housekeeper | Part 2 — **implemented, dormant** (`7eff14b`..`f7e67fe`) |
| `control/edges/<box>.json` (new) | each box, own key only | Part 3 — **implemented, dormant** (`23a2b0c`..`e964df3`) |
| `control/edge-mesh-key` (new) | housekeeper mints if absent (create-only CAS) | Part 3 — **implemented, dormant** (`fc2bad7`, `0c07490`) |

Stage-1 audit deliverable: an enumerated list of EVERY bucket writer in
the codebase with its ruling from the table above, checked into the spec's
plan; anything discovered outside this table gets a ruling before stage 2.
**Done**: `docs/superpowers/specs/2026-08-20-bucket-writer-audit.md`
(2026-08-20). One writer found outside this table —
`control/restore-verify.json` — is RULED per-box keys, deferred to issue
#241 (must land before a second platform box arms the verify timer).

**Snapshot key migration** is a storage-shape change; the consumer list is
what PARSES it: the DR runbook (teamtito/carlos-infrastructure
`RUNBOOK-edge-failover.md`) and nothing else — flagship has no DR runbook
today, a gap this migration's PR records rather than hides. New keys and runbook updates land in the same PR; the old fixed
keys are deleted only after both deployments run the new binary. While
both key shapes exist the runbooks name the new keys only.

**Bucket topology.** One control bucket per deployment, in the
deployment's home region, forever: serial bumps, leases, create-only
claims and record CAS are linearizable only within one bucket, and
cross-region S3 replication is async — leases across replicas are broken
by construction. The control plane is never on the request path (edges
serve from local converged state), so remote boxes pay ~150ms on a 2s
background poll, which is irrelevant. Accepted consequence: a control-
bucket-region S3 outage freezes the control plane globally (no
converges, no cert renewals) while every edge keeps serving
last-converged state. Cross-region control-bucket replicas are an
explicit non-goal of this spec.

Regional **data** buckets already exist (flagship `carlos-data-{ie,au,uk,us}`)
and keep their role: a box's litestream/instance-data replication and
region-homed object stores write to the box's own region's data bucket.
Tito's UK/SE boxes get `carlos-tito-{uk,se}` data buckets when they
arrive. One deliberate cross-over: **registry snapshots go to the control
bucket, not the regional data bucket** — the AU box's snapshot exists to
rebuild the AU box after an AU-region failure and must not be stored in
the blast radius it insures against. Certs never appear in data buckets.

## Part 2 — certificates

**Implementation status (2026-08-20): implemented, dormant.**
Housekeeper-gated issuance publishing certs and tokens to the bucket
(commits `7eff14b`, `7187b4d`); the edge cert mirror, `GetCertificate`
layering and challenge-anywhere serving (commits `eea3f60`, `eb6332a`);
the door ACL tripwire proving cert material never transits the fleet
door (`8e43989`); the two-edge e2e proving mint-on-one/serve-on-the-other
plus challenge-anywhere over http-01 (`f7e67fe`). Single-box deployments:
the one box always holds the housekeeper lease, so behaviour is identical
to today. Residual: tls-alpn-01 (autocert's PREFERRED challenge type) is
NOT end-to-end proven — only http-01 is; tls-alpn-01 has real unit
coverage (`TestMirrorAnswersAnotherEdgesALPNValidation`,
`TestMirrorALPNReadThroughOnlyForServedOrRemoteHomedHosts`,
`TestMirrorNeverServesATokenCertToAnOrdinaryHello`,
`TestALPNTokenCertIsReadLiveNotFromTheSnapshot` in
`internal/edge/certsync_test.go`) but not the e2e proof — tracked as a
residual, not a blocker (see the plan's rollout notes).

**Issuer.** The housekeeper runs today's issuance machinery unmodified:
per-host ACME HTTP-01, DNS-01 wildcards, the delegation zone
(`CARLOS_ACME_DELEGATION_ZONE`), and the HostPolicy rulings from PR #180
(EXACT-only per-host orders; a catch-all never enables per-host issuance).
One ACME account, one order stream — the shared-account blast-radius
rulings hold by construction.

**Distribution.** Minted and renewed certs publish under
`control/certs/` (autocert cache-key naming: per-host PEM, the account
key, and HTTP-01 tokens). Cert writes do NOT bump `control/serial` —
the serial stays console-written per the writer map; edges refresh a
local certs mirror on their own 30-second list-poll, and
`GetCertificate` serves from that mirror. Renewals run ~30 days early,
so a 30s propagation cadence is never on a deadline.

*Amendment 2026-08-25 (#291).* Publish-on-Put alone left everything
minted BEFORE the gate armed out of the bucket (the flagship roll found
4 objects against ~50 live certs, and region edges served nothing until
renewal). The issuer therefore also **backfills**: after every
successful mirror poll, the box holding the gate walks its on-disk
cache and publishes every live cert-shaped entry the bucket lacks or
holds an older leaf for; account keys publish only when the bucket has
none (the deployment's ACME identity is whichever key landed first, and
a takeover issuer's own key never displaces it); challenge tokens,
expired and unparseable entries never publish; nor does anything the
deployment does not own — a per-host entry must pass the registry's
exact-host check, a wildcard PEM must cover the parent it is named for
(a long-lived box's disk holds every route ever detached, and DirCache
temp files a kill left behind). The switch is the strict housekeeper
gate, re-read per entry — an ungated hand-run edge never publishes.
Converges in one tick; steady state on the issuer is one directory
listing plus a stat per entry per poll.

**Keys in the bucket — the trust statement.** Any box with deployment-
bucket read already serves this deployment's traffic and reads its
releases; holding TLS keys does not extend what a compromised box can
do. Hard guards: the fleet store door's ACL is an allowlist that never
includes `control/certs/**` or `control/edge-mesh-key` (fleet members and
their tokens can never read keys — this gets a permanent test), and
certs never replicate to data buckets.

**HTTP-01 under latency DNS** — the one new mechanism. LE's validators
hit whichever edge is nearest to them, not the issuer. Before answering
an order, the issuer writes each active token to
`control/certs/<token>+http-01` (the autocert cache-key naming — no
separate acme-challenges prefix); EVERY edge serves
`/.well-known/acme-challenge/*` from its mirror of that key space. Tokens
are deleted from the bucket by the issuer after validation. There is no
TTL stamp on them: a crashed order can leave a spent token behind, but
the litter is bounded — one small object per abandoned order, under a
prefix already listed and read on every mirror poll — and is left for a
later sweep rather than solved here; tracked as issue #243 (filed). The
issuer remains the only box that talks to the CA.

**Amendment (2026-08-24, #277): the three cert-adjacent host gates admit
exact home-map names, not only this box's own routes.** As shipped, the
HTTP-01 challenge read-through, the tls-alpn-01 read-through and
`issuerHostPolicy`'s order gate all bounded on `Edge.Allowed` — this
box's registry. That was the right anti-stranger bound for a world where
every box's registry named every host it could be validated for, and
home-boxed routes falsified it the moment a second edge armed: DNS for
such a route may point at ANY edge, that edge backhauls to the home box
with the real SNI, the home box (as issuer) orders — and the CA then
validates against the box DNS names, whose registry has never heard of
the host. Every authorization failed, each client retry re-triggered
another through the backhaul, and five failures burned the name's LE
per-hostname budget in minutes while the route was down (#277, observed
in the dev topology).

All three gates now admit a host when it is in this box's registry
(`Allowed`, unchanged) **or** is an **EXACT** key of the mirrored home
map (`homeMap.KnownHost`, folded from the same `control/edges/**` objects
Part 3 already mirrors, read on the reader's 30s poll) — bridged in one
place, `Edge.deploymentHost`. Both halves stay registry-backed and
deployment-controlled: edges files are written by each box's own loop
from its own registry, so a stranger cannot add a name without a control-
bucket write, which Part 2's trust statement already treats as
game-over. The widened set is exactly-named registry **routes**:
`edgesFilePass` publishes `reg.List()`, which is the routes table and
nothing else.

**The one-label wildcard rule stays excluded, and that is load-bearing.**
The home map carries `*.<parent>` catch-all rows verbatim, and `Home()`'s
one-label fallback makes labels under them dialable. Admitting the
fallback here would let a stranger's SNI or Host of
`<anything>.<remote-parent>` drive fresh per-host ACME orders against the
deployment's single shared account and rate-limit bucket, and spend the
read-through budgets on invented names — exactly what PR #180's
exact-registry `Allowed` rule exists to refuse. That rule therefore
survives verbatim, merely widened from "this box's routes" to "this
deployment's exactly-named routes"; coverage for labels under a catch-all
remains the wildcard cert's job, as on a single box. Exact-only loses
nothing: an order only ever exists for a name that passed the exact gate,
so a challenge only ever needs answering for an exact name. Refusals are
pinned by test on all three surfaces
(`TestHostPolicyRefusesWildcardLabelUnderRemoteCatchAll`,
`TestALPNReadThroughRefusesWildcardLabelUnderRemoteCatchAll`,
`TestChallengeReadThroughStillRefusesStrangers`).

*Residuals, filed rather than fixed.* Three, none of them blocking.

**The order trigger stays on the issuer.** autocert orders lazily out of
`GetCertificate`, so in a 3-plus-edge deployment where DNS points at
neither the home box nor the issuer, no hello ever reaches the issuer and
the name simply stays certless — **failing closed, with zero LE spend** (a
non-issuer answers `errNotIssuer` before autocert's cache lookup, so
backhauled hellos there order nothing). Steering heals the steered case
(its latency records include the issuer edge) and the custom-domain CNAME
guidance covers the rest; a proactive issuer-side order nudge for exact
home-map names is the natural fix and is a follow-up, not an overnight
change.

**Attached custom domains are NOT covered.** A custom domain attached to
an app that already has a ready route lands in `route_aliases`
(`internal/console/domainattach.go`'s alias branch,
`internal/domains/aliases.go`), never in the routes table — so it appears
in no edges file and `KnownHost` is false for it on every box. Such a name
is admissible only where it is an alias in that box's OWN registry
(`Allowed` already resolves alias rows), which is unchanged from today.
Publishing aliases into edges files is the obvious extension and is a
follow-up issue, with one constraint stated in advance: an alias whose
host is a `*.<parent>` catch-all must stay wildcard-cert-only if it is
ever published — the same #180 bound this amendment refuses to widen.

*Amendment 2026-08-26 (#305).* Delegated customer wildcard parents
(`wildcard_domains` rows — a claim with the Wildcard capability, primary
homed here) publish as `"*.<parent>": {wildcard: true}` with role `home`
when this box serves the catch-all (a Catchall claim, alias row at a
served primary) and role `wildcard` — the cert half alone, no dial
target — otherwise; never `platform`. Every edge folds them: the fold
MERGES classes on a cross-box collision and picks one dial target
(route beats alias, any beats none), `Home` dials only entries with a
dial half, and the wildcard manager unions `WildcardParents()` into its
delegated set, capped at the per-box table's 32 fleet-wide (local rows
first, overflow logged) — a non-issuer loads the parent's mirrored PEM,
the issuer minted it — so `pds.customer.example` terminates on a region
edge exactly as on the home box. Precedence is unchanged: a static or
apps-domain parent still beats a delegated one. `CARLOS_ACME_DELEGATION_ZONE`
is therefore fleet-wide env: a box without it logs when remote parents
exist, since it could win the issuer lease.

*Amendment 2026-08-26 (#287).* The publisher writes each exact alias
whose primary is a served row AND whose DNS the sweep has stamped
`pointing` under the alias's own name (`role: "home"`, `alias: true`,
never `platform`), so `Home` backhauls it and `KnownHost` admits it on
every edge — any edge answers its validations. Bounds: the `pointing`
gate keeps the issuer's orderable set to names that actually resolve
here (attach needs no DNS proof, so the raw alias set is tenant-chosen
and unbounded); the fold lets a route beat an alias on a cross-box name
collision, whatever the boxes' sort order; a `*.<parent>` catch-all
alias is NOT published from the alias table — its dial target comes from
the wildcard entry below. Two residuals stay
as they were: an ORDER still only starts from a hello reaching the
issuer (#286), so a steered custom domain whose hellos never land there
stays certless; and nothing purges `control/certs/` on detach. Net for
#299: a customer subdomain `CNAME → edge.<apps-domain>` works through
any edge with steering and failover; an apex needs the current edge-IP
set.

**Order amplification, accepted.** The set of names a stranger can induce
a fresh ACME order for at the issuer grows from one box's routes to every
box's routes. Each such order for a name whose DNS is dead burns that
hostname's LE failed-validation budget and a slot of the shared account's
new-order rate. This is a pre-existing class — any routed name has always
been inducible on the box that homes it — amplified by deployment size
rather than introduced here, and it is inside this ruling's accepted
envelope: the alternative is leaving home-boxed routes unable to mint at
all.

Issue #277 carries this ruling and all three residuals.

*Rollout.* Read-side only — no wire or storage shape, no new writer, no
knob — and dormant on single-box deployments, where the fold is empty and
every gate reduces to `Allowed`. Must be rolled to EVERY edge of a
deployment before its second edge arms: a not-yet-rolled edge is exactly
the refusing validator #277 describes. Until then, do not point real DNS
at a non-home edge for a home-boxed name; that hour-long rate-limit has
already been paid once.

*A new route is not admissible instantly, and that is safe.* The 30s
figure is the READER's poll; the publisher is `edgesFileLoop`'s 5min +
up-to-1min jitter (`internal/host/edgesfile.go`), so a freshly created
route can take ≈6.5 minutes worst case to become admissible on remote
edges. During that window `Home()` misses the name too — the two read the
same fold — so a non-home edge does not backhaul it: it answers the
ordinary `unknownHost` 302 (or 404), no hello reaches the home box, and
no order starts. The cost is a routing wait, not an LE burn. The one
exception is a hello that reaches the issuer another way (a steered
client, an operator's `--resolve`) while the issuer's own registry
already has the row — which is simply today's single-box behaviour.

**Issuer death**: the lease expires and the next box's housekeeper takes
over with identical machinery. Distributed certs keep every edge serving
through the gap; a dead issuer costs nothing until the earliest renewal
window ~30 days out.

**The serving chain, and the last layer's boot-outage rationale.**
`GetCertificate` on a non-issuer edge tries, in order: the wildcard
handler, then this mirror, then the box's own local autocert manager,
then — last — a direct read of that box's own on-disk autocert cache
(`internal/edge/certsync.go`, `localCertificate`). That last layer exists
because it is not redundant with the mirror: it is what a box serves when
the bucket is unreachable at boot (an empty mirror) but its own disk
still holds yesterday's certs, and what covers the ~20 minute window
after a boot or a crash while the housekeeper election has not yet
resolved. **Amendment (2026-08-22, T7):** that last-resort read is
negatively memoized for `localCertTTL` (30s) — a name whose disk lookup
comes back empty is not re-read from disk for 30s. Harmless in practice:
the mirror is consulted first and answers ahead of this layer whenever it
has anything, so a memoized nil here only matters in the narrow window
where BOTH the mirror and this box's own disk have nothing for the name —
it cannot cost a handshake the mirror could have served. Recorded because
Task 6's two-edge e2e (`67de75f`) is the first thing to demonstrate the
negative memoization directly (its P1 subtest), not because it changed
behaviour.

## Part 3 — serving classes and backhaul

**Implementation status (2026-08-22): implemented, dormant.** The per-box
edges file (commits `23a2b0c`..`e964df3`) and the housekeeper-minted,
dual-accept mesh key (`fc2bad7`, `0c07490`) are Part 1's writer-map rows
above. The home-map mirror and one-hop request-path acceptance
(`42844ae`..`67c2034`), backhaul dialing with a real TLS hop and a
per-home-box cached transport (`bdcf6f6`..`0193912`), everywhere-class
adoption for static/bake routes plus the paired `:80` remote-homed
redirect (`15c3673`..`af006be`), and the two-edge e2e proving one
marker-body backhaul, the poisoned-map 502, the stale-map 503 with no
re-dial, and a tampered-auth hop degrading to an ordinary client
(`67de75f`) are Part 3's own rows above. Single-box deployments: the home
map holds only the local box, `Home()` never offers a backhaul target,
the mesh key mints once and sits unused, and everywhere-class adoption
outcomes are byte-identical to today's (see each task's single-box
inertness note). Residual: nothing in this branch has run across two
REAL boxes — the e2e is in-process with edges files written directly into
a fake store — tracked as a rollout gate, not a blocker (see the plan's
rollout notes). Egress attribution for backhauled bytes is an open
ruling, not a defect: see the plan's rollout notes, T7 egress ruling
request.

**Amendment (2026-08-24): the T7 egress ruling landed — backhaul is
contained and hops are attributed.** The open ruling above is closed in
two halves, both dormant on a single-box deployment.

*Containment, on the SENDING edge.* At most
`CARLOS_BACKHAUL_MAX_INFLIGHT` (default **64**; unset, unparseable or
≤ 0 all mean the default, and there is deliberately no "off" value)
backhauled requests may be in flight toward any ONE home box. At the
limit the sender answers **503 + `Retry-After: 2`** itself — no dial, no
cross-region bytes — and logs on the throttled per-home-box key
`"backhaul-saturated "+box`. A concurrency bound rather than a rate,
because cross-region egress is (concurrent streams × per-stream
bandwidth): short requests flow at full rate forever and only sustained
streams pile into the cap. A slot is held for the LIFE of the hop's
response, streams and upgrades included — that IS the sustained egress
being bounded. Sender-side because every backhauled byte crosses both
legs, so one cap bounds both boxes at once; the home box needs no twin.

*Attribution, on the HOME box.* The single existing meter site keeps
counting every hop-served exchange exactly once, and on a verified hop it
additionally records the same request and the same wire bytes into two
new additive, `omitempty` fields on `usage.EdgeRow` — `hop_requests` /
`hop_bytes_out`. They are a **subset annotation inside** `requests` /
`bytes_out`, never an addition to them: a consumer that sums `bytes_out`
has already counted every backhauled byte and must never add the hop
fields on top. `EdgeDay.V` stays 1 (old objects parse, old binaries
ignore the new keys, single-region objects stay byte-identical). The
sending edge stays meterless by design — it has no route row for the
host, so no account or app to attribute to.

*Pricing stays with Paul.* The counters ship dormant: `backhaul_gb` is
reserved in the meter vocabulary and wired into nothing — no rate-card
line, no statement — so bills are byte-identical to before and the
decision (price backhauled bytes, or absorb them as a platform cost of
any-edge serving) can be made later on real data. Default taken tonight:
**absorbed**.

*Amendment 2026-08-26 (#284 ruled, #288 built).* Paul's ruling: absorb,
keep the data on what it costs us. The counters are no longer dormant:
the usage sweep folds the hop subset into `backhaul_gb` and
`backhaul_requests_1k`, which ride in every account statement as data;
`RateCard.InterRegionGBUSD` prices the extra home→edge leg (the home
box's metered bytes are already egress) as a model line on the
economics page, in the model total and in NO account's cost, revenue or
bill — `PriceAccount` ignores both meters, pinned by test. Read via the
economics pages, `GET /api/economics/backhaul` and `carlos economics
backhaul`.

*Rollout.* Must be rolled to every box of a deployment BEFORE that
deployment arms a second edge — the home box needs the new binary to
annotate hops, the senders need the cap. It slots ahead of the steering
plan's arming checklist step 0. Mixed versions are safe in both
directions: an old-binary home box writes rows without hop fields
(under-annotated, never wrong), and an old-binary sender is simply
uncapped until rolled, which is today's behaviour.

| Class | Kinds | Behaviour on a non-home edge |
|---|---|---|
| Everywhere | static, bake-served | adopt and serve locally from converged artifacts — zero backhaul |
| Everywhere, probed | addr routes with publicly-reachable upstreams (incl. #152 multi-upstream) | each edge runs its own prober and dials upstreams directly; per-edge live sets are per-edge by design. Loopback/link-local addrs classify as home-boxed (another box's 127.0.0.1 is not dialable) |
| Home-boxed | exec, unit, socket-activated, tunnel-backed | backhaul to the home edge. The process exists on exactly one box — unchanged invariant |

**Home resolution.** Each box maintains `control/edges/<box>.json`: its
EIP and a map `host → {role}` for the routes it homes. v1 writes only
`role: "home"`. **Amendment (2026-08-22):** written by each box's own
loop (the registry snapshot loop's arming site and cadence, 5min +
jitter), change-gated — a same-content refresh with only a new
timestamp writes nothing. Edge writes do NOT bump `control/serial` —
the serial stays console-written per the writer map, matching Part 2's
certs ruling; edges mirror the `control/edges/` prefix on their own
30-second poll, the same cadence the certs mirror uses. Every edge
folds these files into a deployment-wide host→home map. **Amendment
(2026-08-26, #300):** each host object also carries `platform: bool`
(additive, always written) — the publisher's class mark for
platform-minted rows (registry Platform or Provisioned). Every edge
derives its wildcard-parent set from the DEPLOYMENT's marked names
(its own routes ∪ the home map's marked hosts), not the box's own
routes, so a region edge serves the account wildcard of an app it only
backhauls to. Fail closed: a file without the key (pre-mark publisher)
contributes no parents until its box republishes, so home boxes roll
before region edges. The file
doubles as the DR runbook's explicit statement of what a dead box was
serving. **Keys are registry row hosts verbatim, including `*.parent`
catch-all rows** — this writer performs no wildcard expansion, so a
reader that needs exact-host answers must apply `lookupUpstream`'s
one-label wildcard rule (`internal/edge/edge.go`) itself: an exact
match wins, and on a miss the first label's leading dot is swapped for
`*` before trying again.

**Amendment (2026-08-22, T8, on Task 1's stage-5 gate):** the file
gained an additive `region` field (commit `07a41eb`) — the AWS region
(e.g. `eu-west-1`) IMDS reports at loop arm
(`/latest/meta-data/placement/region`), overridden by
`CARLOS_AWS_REGION` for testing/non-EC2. Deliberately NOT `CARLOS_REGION`
(the CARLOS placement code, e.g. `ie`) — an earlier plan sketch
conflated the two, caught on Task 1's own review before it shipped.
Empty on a non-EC2 box, which correctly leaves that edge unarmed for
steering (Part 4's latency records route by AWS region); Task 4's fold
additionally validates the AWS-region pattern
(`^[a-z]{2}(-[a-z]+)+-\d$`) before treating a region as present, never
just non-empty.

**Part 4's steering converger deliberately does NOT read `Hosts`/`role`
from this file** — its own `edgesFileView`
(`internal/steering/steering.go`, a separate declaration from this
section's reader) carries only box/EIP/region, because steering is
any-edge-any-app and never needs to know which hosts a box homes. The
`role: "home"` over-claim on adopted static/everywhere-class hosts
(every box that adopts a static route publishes it as `"home"`,
harmless today because static routes never backhaul — recorded in the
`2026-08-22-multi-region-backhaul` plan's rollout notes) is therefore
unaffected by and irrelevant to Part 4. It stays live for the
read-local anticipation below (§"Anticipated, not built"), which WILL
need a `"replica"` role added before it can trust this map — restated
here as the still-open pointer, not solved by this plan.

**The hop.** A remote edge dials `home-EIP:443` with ordinary SNI — the
home edge presents the same bucket-distributed cert. Two headers make it
a trusted hop: an HMAC over (host, timestamp) keyed by
`control/edge-mesh-key`, and `X-Carlos-Hop: 1`. A receiving edge with a
valid HMAC serves the route locally, honours the appended
`X-Forwarded-For`, and hard-refuses to forward again — **one hop, ever**.
If its map says the host homes elsewhere (stale map mid-move), it
answers 503 + `Retry-After: 2` and lets converge heal it; it never
re-forwards. Invalid or absent HMAC → the request is an ordinary client:
forwarded headers stripped, normal serving rules. Timestamp skew bound
±30s (boxes run NTP). Key rotation: dual-accept window, old + new both
verify until every edge converges the new key.

**Amendment (2026-08-22):** Task 3 shipped verbatim-restore, not append —
on a verified hop the receiving edge replaces its own computed
`X-Forwarded-For` with the sending edge's inbound chain unchanged (the
last element stays the client); the sending edge's own address is never
appended (`internal/edge/homemap.go`'s `setForwarded`).

**Hibernation** composes unchanged: the home edge owns wake (wake-once
singleflight, #199), and a backhaul hop is just another first client.

**Steering opt-in.** New additive record field `steering` (string;
`"latency"` is the only v1 value; absent = today's single-region DNS).
Member-settable via console and CLI like any record field; rides the
#137 record shape. Serving capability exists on every edge regardless —
steering only controls whether DNS sends anyone there.

**Amendment (2026-08-22, T8, correcting "fingerprint-covered" above, on
Task 2's review ruling):** `SnapshotFingerprint` rides the full
registry column set and DOES cover `steering`, like every other column.
The edge-relevant `Fingerprint` set does NOT — it is a hand-curated
reload-relevance list, and steering has no edge consumer to reload for
(the converger is a HOST duty reading bucket records directly, below,
never something an edge watches for a config change).
`shapeMismatch` does not compare it either, for the same reason
Channel/Environment are excluded: it is a record-owned column, and
comparing it would let a route carrying a stale registry-cached value
refuse adoption forever — the exact case adoption exists to fix. Both
exclusions are deliberate (`internal/provision/reconcile.go`,
`internal/registry/registry.go`), recorded there as such, not a gap.

**Amendment (2026-08-22, T8, v1 pool rail, from the plan-2 ledger):**
the console door and CLI REFUSE `steering:"latency"` on a route whose
`Pool != ""` (409, naming the constraint) — a pool-scoped route's
latency records would point at edges that cannot structurally serve it,
since only the boxes configured for a pool ever serve it. The
desired-state fold (Part 4) also excludes any pool-carrying steered
route defensively, with a loud log, in case one ever reaches the bucket
by a path other than the door. Per-pool record scoping — steering a
pool-scoped route to only the edges that serve its pool — is a recorded
future (§"Anticipated, not built"), not v1.

Consequences stated honestly:
- an opted-in addr route is probed by N edges — N× probe cadence on the
  member's health endpoint. Trivial at our N; documented for members
  (Eleven).
- **#170's blast-radius statement updates**: member-stated upstreams are
  dialled from every edge, not one. The trust ruling that gates the
  member addrs door gates steering of member addr routes identically.

## Part 4 — steering mechanics, failure, rollout, testing

**Implementation status (2026-08-22): implemented, dormant.** The
per-route `steering` field and its 4-place registry column
(`76c4482`..`15377fb`); the console door + CLI setter with the pool
rail (`02222c5`, `35ce275`); the desired-state fold — steered hosts ×
armed edges, case-fold dedupe, the synthetic `edge.<apps-domain>`
steering hostname (`8623687`..`ac2e728`); the Route53 converger — the
managed-set boundary, latency records, health checks, the shrink guard,
plain/CNAME/policy conflict handling (`7ca22b1`..`39b36ec`); the
housekeeper duty wiring, reading bucket records rather than the local
registry (`08e134d`, `dc30c28`); and the IAM surface, custom-domain CNAME
guidance, and the steering health-probe's cert coverage plus 200 handler
(`e83dc6f`..`460ac9b`) are all merged. Every box today has
`CARLOS_STEERING_ZONE_ID` unset, so the duty logs once at arm and calls
no AWS API — this is the stage-4 code drop; stage 5 (arming a real
deployment) has not run anywhere, see the plan's rollout notes for the
sequence.

**DNS.** Route53 latency records — **Route53-only in v1**: no DNSimple
path for steering exists or is planned near-term; both production zones
are already Route53, so this is a stated scope boundary, not a gap. A
steered apps-domain hostname gets one latency A record per armed edge
(TTL 60), `SetIdentifier` = the box label, `Region` = the edge's AWS
region (the `region` edges-file field, Part 3's amendment above), bound
to a Route53 health check on that edge's EIP.

**Amendment (2026-08-22, T8, dated correction — the plan's Global
Constraints flagged this before Task 6 shipped, and this spec's original
wording ["Console-driven through the existing zone machinery"] is
corrected here rather than left standing):** the console SETS the
`steering` field (member-settable, per Part 3's amendment above) — it
never touches Route53. The elected HOUSEKEEPER converges the zone, on
its own
5-minute-plus-jitter loop, and reads the desired set from **bucket
records** (`provision.ListAllRecords`), never the lease-holder's local
registry: routes are not uniformly provisioned (an exec/unit/socket
route is homed to exactly one box and is therefore absent from every
other box's registry), so a registry-sourced desired set would flap a
home-boxed steered host to NXDOMAIN on every housekeeper lease
migration — a real defect Task 6's review caught and fixed (`dc30c28`),
not a hypothetical. "Never tofu-per-app" stands unchanged: tofu only
ever provisions the zone-scoped IAM grant (Part 4's IAM below), never a
per-route record.

**The health check**, corrected from an earlier sketch that only said
"HTTPS + SNI": `FullyQualifiedDomainName` and the TLS SNI are the
synthetic steering hostname `edge.<apps-domain>` — never a member's own
hostname — port 443, `GET /`. That hostname is one label SHALLOWER than
the per-account wildcard parents an edge otherwise holds, so answering
it needed its own mechanism, both halves verified in code rather than
assumed: with steering armed, `*.<apps-domain>` itself joins the elected
issuer's wildcard parent set (DNS-01 is the only path that can work
here — the sole client that ever sends this SNI is the health checker,
so a per-host order triggered lazily by the handshake would be
cancelled with it, and a per-host exception would breach the
exact-registry `Allowed` rule from PR #180 in two places); and every
edge answers a dedicated 200 for `GET /` on that host, placed ahead of
all other routing, because the hostname is not a registry route and
would otherwise 404 — or, on a `-fallback` edge, 302, which Route53
scores as healthy either way, a false-healthy check that never
withdraws anything and explains nothing in the journal. Disclosed cost,
the same property every per-account wildcard parent has had since it
existed: a stranger's unknown one-label host under the apps domain now
completes the TLS handshake before reaching the ordinary 404/302, where
before arming it failed at the handshake. Non-issuer edges cannot answer
the check until the wildcard reaches them — the cert mirror's 30s poll
is the normal path, an hourly stand-down pass is the fallback if that
wake is ever missed — so confirm per-EIP before treating steering as
live; see the plan's rollout notes for the exact sequence.

Custom domains: CNAME to the steering hostname (`edge.<apps-domain>`,
itself latency-routed) gets full steering; apexes cannot CNAME, so apex
guidance remains A-records-to-all-EIPs — round-robin without latency
bias, documented as such in attach guidance. Edge death: health checks
withdraw its records in ~90s globally — steered routes thereby get most
of rung-2 warm standby for free, **provided an operator has also deleted
the dead box's `control/edges/<box>.json`**: nothing else ever retires
that file, so a terminated box's EIP is contributed to every fold
forever and the health check is the only withdrawal (of the answer, not
the record) — see the plan's rollout notes.

**Failure modes.**
- Edge dies: steered → fails away via health checks; unsteered routes
  homed there are down until rung-1 recovery (unchanged today). Full
  retirement is a two-step operator action (stop the box, then delete
  its edges file) — see the DNS paragraph above.
- Issuer dies: Part 2 — costs nothing for ~30 days.
- Control-bucket region outage: global control freeze, edges serve
  last-converged state. Accepted.
- Stale home map during a move: one 503 + Retry-After, healed in
  seconds; the hop guard makes loops structurally impossible.
- Mesh-key rotation: dual-accept window.
- **A genuine withdrawal of more than half the managed records** (a real
  multi-box retirement) is refused by the converger's shrink guard on
  EVERY tick, forever, with no override flag — by design, the same
  refusal that protects against a short/truncated read. Recovery is an
  operator deleting the records by hand, or withdrawing boxes in batches
  under the limit. The housekeeper duty reports success (nil) on a
  refused pass regardless — both safety refusals log loudly and return
  nil, deliberately, so a five-minute error cadence does not bury the
  one line that says what happened — so the operator surface for
  steering health is the JOURNAL (`journalctl -g steering` — unanchored:
  the armed line is `agent: steering loop armed...` and a duty failure
  is `agent: housekeeper: steering converge: ...`, so an anchored
  `^steering:` grep matches neither; skip `-u <unit>` too, or confirm
  the agent's actual unit name on the box first), never the
  housekeeper's own error log.

**Rollout.** Stages 1–4 land dormant on single-box deployments
(one-candidate elections; per-box keys with one box; no steered routes):
1. Writer map: per-box snapshot keys (+ runbooks), prune behind
   housekeeper lease, usage-key audit, full bucket-writer enumeration.
2. Issuer election + cert distribution + challenge-anywhere.
3. Backhaul: edges files, mesh key, hop serving + guard.
4. Steering: record field, console/CLI setter, Route53 latency records +
   health checks — tofu provisions the IAM scaffolding only; the elected
   housekeeper converges per-host records, never the console (corrected
   2026-08-22, T8; see the DNS paragraph's dated amendment above).
   **Implemented, dormant** (this Part's implementation-status block
   above).
5. Arm flagship AU alone; steer one static site and one exec app;
   verify from real vantage points; then UK/US. **Not started — this is
   the next operator action**, detailed in the plan's rollout notes
   (tofu apply → env on both units → per-EIP wildcard verification →
   guinea-pig host → vantage-point dig).
6. Tito UK/SE: new region hosts + `carlos-tito-{uk,se}` data buckets in
   teamtito/carlos-infrastructure; second deployment of a proven
   pattern. (This is where the original UK/SE member request lands —
   as edges, not door-joined members.)

**Testing.** In-process two-edge harness (pattern: `fleet_e2e`,
`tunnel_e2e`): fake bucket + fake ACME prove cert distribution,
challenge-served-anywhere, HMAC + hop guard (including the
stale-map-503 and never-double-forward cases), home-map convergence, and
the door-ACL-never-reads-certs guard. Steering verified live per edge
with `curl --resolve` and geo vantage checks; the Route53 record shape
gets a tofu-plan golden. Every stage keeps the full `go build/vet/test`
gate green with stages dormant.

**Amendment (2026-08-22, T8):** the steering sentence above describes
the STAGE-5 ROLLOUT verification, not automated test coverage that
exists today — stated plainly so Part 4's claims match what actually
shipped. The automated coverage is Task 5's fake-Route53-API suite
(`internal/steering/route53_test.go`) and Task 7's steering-probe suite
(`internal/edge/steeringprobe_test.go`); there is no tofu-plan golden —
the region-host module has no test harness at all (stated at Task 7;
`tofu validate`/`tofu fmt` are the only automated tofu checks) — and the
`curl --resolve`/geo-vantage checks are manual, operator-run steps, not
CI. See the plan's rollout notes for the exact arming and verification
sequence.

## Anticipated, not built

Committed shapes so neither feature requires unwinding this spec:

1. **Read-local / write-home** (per-app opt-in, never inferred): the
   home map's `{role}` object grows a `read` role; edges route safe
   methods (GET/HEAD/OPTIONS) to a near `read` box and mutating methods
   to `home`. Deferred with it: replica materialization off
   `replication`/`backing`, read-your-writes (sticky-to-primary window
   after a mutation), and the honesty problem that GET-is-read-only is
   an app contract. v1 routes ALL methods to `home`; the role field and
   the string-typed `steering` field are the anticipation.
2. **Per-instance residence** (titogo customers choosing regions): an
   instance IS a route, and every mechanism here is route-scoped —
   stated as invariant: *residence is a property of a route; an app is
   just the default its instances inherit* (instance beats app,
   precedence fixed now). The registry/record `region` field is the
   residence carrier. Deferred to its own spec: the member-facing
   residence door, data-following moves (litestream-assisted replicate-
   then-cutover — the opposite of fleet-placement's D6
   state-does-not-follow ruling, deliberately), and region-aware unit
   economics.
3. **Per-pool steering** (added 2026-08-22, T8): v1 refuses
   `steering:"latency"` outright on any route whose `Pool != ""` (Part 3's
   pool-rail amendment) rather than scoping its latency records to the
   armed edges that actually serve that pool. Scoping the desired-state
   fold by pool membership is the natural extension — the fold already
   carries `Pool` on every candidate route — deferred because no
   pool-scoped deployment steers yet, not because it is hard.

## Non-goals

- Anycast. DNS latency records are the steering mechanism; revisit only
  if measured DNS behaviour fails real users.
- Cross-region control-bucket replicas.
- Multi-writer console.
- Method-aware routing and residence moves (anticipated above).
- Latency-aware upstream selection within an addr route's `Addrs` set
  (round-robin stands; tags/filters are the fleets-v2.1 lane).

## Issue map

Closes the design half of #238. Stage 1 closes #158 and unblocks pinfra
#15. Updates #170's blast-radius statement. Touches #207's runbook text
(generation-window note survives per-box keys). The UK/SE tito request
resolves as stage 6 edges, not fleet members.
