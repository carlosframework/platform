# Probe-burst limit, shared across the platform

Status: revision 2, APPROVED by Paul 2026-10-31 ("Sounds good"). Branch `design-probe-burst-491`.

Builds §5.5 of the edge request protection spec
(`docs/superpowers/specs/2026-10-24-edge-request-protection-design.md`, "the
protection spec") and amadan #491 (platform-wide probe bans). The protection
spec's rulings stand; this document only adds what §5.5 left open and the
platform-wide part.

## 1. What this is for

Paul, 2026-10-31, on honeypots: "if they try to exploit them, we shut them
down". The conversation settled on no fake vulnerabilities on tenant domains,
and instead:

1. the probe-burst limit the protection spec designed but nobody has built:
   a client that works through a list of attack paths is refused further
   attack paths for a while; and
2. sharing that verdict, so a client caught on one app is refused on every
   app on the platform (#491).

Evidence: on 2026-10-31 at 03:58Z one /24 tried about 30 PHP and WordPress
paths in 5 seconds against paulca-com. Today those are only recorded.

## 2. Goals, non-goals, anti-goals

Goals:
1. Count, per app and per client, the "not found" answers the edge gives or
   passes on, and trip a cool-down when a client crosses the threshold.
2. During a cool-down, refuse that client's requests to catalogue paths the
   app is not known to serve, on every app on the box.
3. Tell every other platform edge, so the cool-down applies platform-wide
   within seconds.
4. Watch first, like every other protection: record "would have refused"
   until Paul approves blocking.
5. Show it: refusals and would-be refusals count on the Protection tab and
   the operator page, and every refusal carries a reference code.
6. A developer can stop a misfire on their app within seconds, without a
   deploy: a per-app "record only" switch (§5a). Paul, 2026-10-31. Nothing
   blocks for real until it exists. It covers the probe-burst limit and the
   protection spec's hard and probe tiers when they are promoted to block.

Non-goals:
- Refusing anything but catalogue paths. A client in cool-down still gets
  every ordinary page (protection spec §5.5; #358's ruling that a shared
  address is never limited pre-emptively).
- Long-lived bans or reputation lists (protection spec ruling 1; recon: lists
  blocked ~22% of real visitors).
- Fake vulnerabilities, tarpits, honeypot responses.
- Rate limiting in general (#358's).
- Per-app tuning of the threshold in v1.

Anti-goals (a failure even if it works):
- **A real visitor refused a real page.** Never refuse a path the app is
  known to serve.
- **A tenant able to block other people's visitors.** Only platform edges may
  start a platform-wide cool-down; a fleet box (tenant hardware) cannot.
- **A flood turned into load.** Tripping and sharing must stay cheap under a
  scan: no storage writes, bounded memory, bounded messages.
- **Silent blocking.** A refusal nobody can explain.

## 3. The limit on one box

Decided in the protection spec §5.5 (unchanged):
- Threshold 60 not-founds in 60 s, cool-down 10 minutes. The builder checks
  both against request records before blocking ships (§6).
- Client key: the request's `clientIP` truncated as #358 does: /32 for IPv4,
  /64 for IPv6.
- During a cool-down, refuse requests to paths in the probe catalogue
  (every group, including admin panels) whose existence on the app is
  unknown or known absent. Answer `429` with `Retry-After` set to the
  cool-down's remaining seconds and a reference code. Other requests pass.

Added here:
- **What counts as a not-found.** A response the edge sends or passes on with
  status 404, plus any hard or probe tier match (watch or block) whatever the
  status. A burst-mode rule match (`probe/admin`) counts only if the answer
  was a 404, since real admins use those paths. *My call.* A plain 404 for a
  missing site icon (`favicon.ico`/`.png`/`.svg`, `favicon-*.png`,
  `apple-touch-icon*.png`) never counts (Paul, 2026-11-14, from the #491
  calibration review).
- **Browsers never count** (builder check 1). A request carrying a
  `Sec-Fetch-Mode` header, which every current browser sends on every request
  and scanners do not, never counts toward a trip. *My call:* this stops a
  tenant's page from making its visitors' browsers fetch 60 missing URLs and
  so getting those visitors refused across the platform, and it keeps real
  people's stray 404s out of the count. A scanner that forges the header
  avoids the limit, and still meets every per-request rule.
- **Counting is per app, the cool-down is per client.** A client trips by
  collecting 60 not-founds on one app; the cool-down then covers every app.
  *My call:* per-app counting keeps one busy shared address from tripping on
  ordinary 404s spread over many apps, and a scanner works one host at a
  time anyway.
- **Known to exist** means, today: a static site's file tree has the path (the
  probe tier's existing check, protection spec §5.3). The other sources §5.3
  lists (route lists, technology switches, learned exemptions, allow rules)
  plug in when they are built. Until then, a non-static app's catalogue paths
  are unknown and are refused during a cool-down, as §5.5 already accepts.
- **Where.** The check runs where the hard and probe checks run: before the
  activator and the cache (protection spec §5.3), so a refused request never
  wakes an instance. The counting happens in the observer defer, where the
  final status is known, on the box that answered (the rule the Protection
  tab's counts already follow: never twice for a tunnelled request).
- **Memory.** Per-app-per-client counters live in a bounded map with a
  sliding window; the cool-down set is bounded too. *My call:* 100,000
  counters and 50,000 cool-downs per box, oldest evicted first; an eviction
  is counted, never silent.

## 4. Sharing across the platform (#491)

When a box trips a client, it tells every other platform edge, which applies
the same cool-down, expiring at the same moment.

- **Who.** Only boxes that hold the deployment's mesh key
  (`control/edge-mesh-key`, `internal/edge/mesh.go`). Fleet boxes do not get
  that key (the store door refuses it to them), so they can neither send nor
  accept a notice. Fleet apps are still covered: the hub checks their
  requests before forwarding them (the Protection tab's counting rule).
  *My call (builder check 2):* in v1 a fleet app's requests are never refused
  by the burst limit, only recorded as "would have refused". The hub cannot
  see a fleet box's static files, so it cannot tell a real fleet `/admin` from
  a missing one. Refusing for fleet apps waits for a way to know.
- **Where to.** The other edges' dial points from the published edges files
  (`control/edges/<box>.json`, read by `internal/edge/homemap.go`). No new
  polling: the edge already mirrors those.
- **What.** A small notice: the client key, the absolute expiry, the box that
  tripped it and the reference code of the trip. Signed with the mesh key
  under its own label (*my call:* `carlos-burst-notice`, a distinct domain in
  `hopMAC`'s sense so a notice can never pass as a hop or a door call), with
  a timestamp checked against `hopSkew` (30 s), and bound to the receiving
  box's name so it cannot be replayed at another box.
- **Acceptance.** A receiver accepts a notice only if the signature checks,
  the expiry is in the future and no more than one cool-down (10 minutes)
  ahead, and the client key is a valid /32 or /64. It then applies the
  cool-down exactly as if it had tripped locally, and records which box it
  came from.
- **Bounds.** A box does not re-send for a client already cooling. *My call:*
  at most 120 notices sent per box per minute; past that, trips stay local
  and the overflow is counted. A receiver accepts at most 600 per minute from
  all senders, and counts what it drops.
- **Failure.** A notice that fails to send is not retried: the scanner will
  trip the other box on its own if it gets there. Sending never blocks
  serving.

## 5. What people see

- **Visitor.** A refused catalogue request gets `429`, `Retry-After`, and a
  short plain body with the reference code. *My call (builder check 4):* the
  refusing edge mints the code for each refusal, as for any block, so the
  code finds that refusal's own record in that app's logs. The record says
  whether the cool-down started on this app or "on another app on the
  platform", with its expiry, and never names the other app: that is
  another tenant's business. A real person almost never sees
  this (they would have to share an address with an active scanner and ask
  for a catalogue path the app does not declare).
- **Logs.** Each trip and each refusal (or would-be refusal in watch mode)
  is a request record in the app's own logs: tier `burst`, with the
  reference code, within the existing per-minute record caps. *My call
  (builder check 5):* a notice received from another edge belongs to no app,
  so it goes to the box's own operator log (one line per notice, counted,
  with the per-minute cap of §4), never to any tenant's logs.
- **Protection tab and operator page.** Refusals count as blocked, would-be
  refusals as recorded, under a new group (`burst/probe-burst`) with a plain
  name. The group needs a name in the copy deck and in
  `protectiongroups.go`.
- **Reference codes.** `carlos explain` and the console decode a burst code
  like any other: which box tripped it, when, and that the fix for a real
  route is to declare it.

All visitor-facing and console text goes through copy review before it is
written into the code.

## 5a. The record-only switch (Paul, 2026-10-31)

A per-app setting, "protection records only": when on, nothing the
protection layer decides is refused for that app (hard, probe and burst
alike); every match is still recorded and counted as "recorded". Off by
default.

- **Who.** The app's owners, from the console (the Protection tab) and the
  CLI. *My call:* the same people who can change the app's analytics
  setting.
- **Live within seconds.** It rides the per-app settings file and pass the
  analytics switch already uses (`telemetry.json` app scope,
  `internal/host/telemetry_pass.go`, gated by the change index), so it
  reaches every edge serving the app without new polling and without a
  deploy.
- **Shown.** The Protection tab says when the switch is on, and the
  headline uses "recorded", never "blocked", for that app.
- **Not a platform-wide escape.** It only affects the app it is set on; a
  platform-wide cool-down still covers that client on other apps.
- Its words go through copy review.

## 5b. The block-probes switch (discussion 2177, 2026-12-27)

A per-app setting, off by default, in which the owner says the app serves
none of the pages the probe rules name. The edge then answers a match on a
watching probe rule as it answers a hard one: the 404 block page with its
own reference code.

- **Why.** The edge can't tell whether an app that isn't a static site has a
  `/wp-login.php`, so the probe tier only records. The burst limit never
  refuses for a fleet app (§4), for the same reason. The owner knows.
- **What it covers.** Probe rules whose mode is watch. Burst-mode rules
  (`probe/admin`) are untouched: real admins open those pages. A static
  site's own files are still served, by the existing check.
- **Fleet apps.** Covered, at the hub: this rests on the owner's word, not on
  the hub's view of the files. The burst limit's own exemption stands.
- **What beats it.** Record only (§5a), and a box whose
  `CARLOS_EDGE_PROTECT` is `watch` or `off`.
- **Stored apart from record only**, as `protection.probes` beside
  `protection.mode`, so record only turned on and off again leaves it as it
  was. In the PUT it is a key of its own, `protection_probes`, beside
  `protection`, whose absent mode has always meant record only off. So a
  console from before this refuses a PUT naming only the new switch and
  changes nothing, and the CLI says that console is too old. A box from
  before this ignores the stored key.
- **Who, and how fast.** As §5a: the app's owners, on the same settings file
  and pass, within seconds. An unreadable file keeps the last known value.

## 5c. Exceptions to block probes (discussion 2177, 2026-12-27)

A list of addresses block probes (§5b) leaves alone, per app.

- **Why.** An app can have a real page at an address a probe rule names. One
  whose customers choose the first segment of the address has a live
  `/wordpress`, which the switch would refuse.
- **What it covers.** The address and everything under it, whole segments
  only, read as the rules read a path. A path that leaves the address once
  decoded or cleaned is not covered. An image resize goes by its source.
- **What it doesn't.** Only what the switch itself would refuse. Hard rules,
  the burst limit's cool-down and a box set to `block` are as before. An
  excepted match is still recorded, as `watch`.
- **Stored** as `protection.probes_except`, comma separated, and kept while
  the switch is off. At most 20, of 100 bytes each; `/` is refused.
- **A box or console from v0.73.0** knows block probes and not exceptions.
  With exceptions, `protection.probes` is `block-except`, a value that box
  doesn't know, so it lets every probe through until it is updated. With the
  switch off it is `off-except`.
- **If the list is lost.** That console drops the list when it rewrites the
  file and keeps the value, so `-except` with no list means the exceptions
  are missing. It blocks nothing, and the console and the CLI refuse to turn
  the switch on or off until somebody names them again or says there are
  none.
- **The order of a change.** That console refuses the new key,
  `protection_probes_except`, when sent alone, so the CLI sends the exceptions
  in a PUT of their own: after whatever blocks less, before whatever blocks
  more.
- **What is left.** On a platform rolled back to v0.73.0, a v0.73.0 CLI can
  still turn the switch on, and that console writes a plain `block`. Both are
  the older version doing what it does, and no value stored for it could stop
  a v0.73.0 box from acting on it.

## 6. Rollout

1. **Watch.** Ship with the limit counting, tripping, sharing and recording
   "would have refused", refusing nothing (catalogue default). Dev only:
   `CARLOS_EDGE_PROTECT=block` refuses for real, so the 429 can be seen end to
   end.
2. **Calibrate.** Fold into the protection spec's step-3 calibration report
   (§8 there): how many clients would have tripped, how many of them also got
   real pages (a sign of a shared address), whether any trip came from a
   known crawler, and whether 60 in 60 s and 10 minutes hold up.
3. **Block.** Paul approves turning it on, with any changed numbers, once the
   record-only switch (§5a) is live on the flagship. Then the flagship
   refuses for real.

Roll dev first, then the flagship, as always.

## 7. Constraints

- **No storage writes** on the request path or per trip; no new polling.
  Notices travel edge to edge.
- **Provider-neutral.** Nothing AWS-specific.
- **Census.** New edge code on the serving path and a new signed message
  between edges: run `make census-card`; the cross-model reviewer decides.
- **No tenant names** in code, fixtures, copy or docs.
- **Production-wired tests:** through a real Edge with the real catalogue, and
  two real edges exchanging a real signed notice.

## 8. Left to the builder

- The notice's transport (a reserved path on the edge's own listener, or a
  header on an ordinary request to the receiving box), within §4's rules.
- Data structures for the counters and the cool-down set, within §3's bounds.
- Where the burst checks sit in the code, within §3's ordering.
- The record field names for trips and notices.

## 9. Builder check (Astra, revision 1) and what it changed

1. A tenant could get its visitors refused platform-wide by making their
   browsers fetch missing URLs. Requests with `Sec-Fetch-Mode` never count
   (§3).
2. The hub cannot see fleet apps' static files. Fleet apps are only recorded,
   never refused, in v1 (§4).
3. The parent spec promises a fix within seconds without a deploy; nothing
   delivers it yet. Paul chose a per-app record-only switch, required before
   anything blocks (§2 goal 6, §5a).
4. Whose reference code a refusal carries. Each refusal gets its own code
   from the refusing edge; the record never names another tenant's app (§5).
5. Where a received notice is recorded. The box's operator log, never a
   tenant's (§5).

This was review round 1 of at most three (AGENTS.md stopping rules).
