# Opus review: regional custom-domain placements (#447), design round 1

Reviewer: Claude Opus 5.5, 2026-10-28. Independent cross-family read of rev 1
(author Astra/GPT-6, zero completed rounds), now kept as history at
`docs/superpowers/reviews/custom-domain-placements-447-rev1.md`.
Code read: branch `regional-domains-447`, base main 803c6800.
Fixed and not re-argued: Paul's three rulings of 2026-10-28 (EIP addresses,
release floor, platform capability only). This read counts as round 1 of 3.

Every citation below was opened and checked at 803c6800. Rev 1's own
citations are accurate in substance; line numbers have drifted since its
base a9536235 (P3-6).

## P1

### P1-1. §6 and §9.1: no member-visible serving address, so the feature cannot be used

- Problem: rev 1 refuses to name any address a member may point latency DNS
  at ("if none exists, that is a blocking product gap") and leaves it as a
  prerequisite. Without it the #447 ask 3 has no answer and no customer DNS
  can be built, so a merged capability would serve nobody.
- Evidence: `internal/console/apiregions.go:42-48` returns code, armed,
  aws_region, name and label only. The address already exists in data the
  console reads: `internal/edgesfile/edgesfile.go:91` (`File.EIP`) and
  `internal/edgesfile/snapshot.go:31` (`PlacementView.EIP`), written by
  `internal/host/edgesfile.go:260` from `readPublicIP` (`internal/host/agent.go:3650`),
  which is the instance's associated `aws_eip.host`
  (`infra/modules/region-host/main.tf:580`).
- Failure: the branch merges and no member can route a region's traffic to
  the box that holds that region's instance.
- Fix: Paul's ruling 1. The placements GET reports, per region, the EIPs of
  the fresh boxes whose edges file publishes the bound target, read from the
  edges snapshot the console already reads. No AWS call, no infra read.
- Fault family: member-visible serving address contract.
- Resolved in rev 2 §8.

### P1-2. §7: no mechanism keeps old serving binaries out, and activation is told to refuse without one

- Problem: rev 1 requires "the deployment's supported admission mechanism"
  to stop an older binary arriving or rolling back while regional claims
  exist, names none, and says to refuse activation if it cannot be
  enforced. As written, regional mode is never enabled.
- Evidence: the mechanism exists for rootfs. `internal/console/rootfsfloor.go:49-72`
  (`rootfsFloorGate`, `rootfsFloorJudge`), its callers
  `internal/console/apisystemupdate.go:424` and `internal/console/hostactivation.go:204,259`,
  the activation-time barrier `internal/console/rootfs.go:188-250`
  (`rootfsReadyRefusal`, `status.LoadBoxesComplete`, missing release counts
  as below), and `internal/release/layoutintent.go:230,262-269`.
- Failure: the PUT can never pass its own activation rule; or, if an
  implementer drops the rule, an old binary that rolls back mid-life is
  unaccounted for.
- Fix: Paul's ruling 2, mirrored on the rootfs floor, plus schema 2 so an
  old binary that arrives anyway (stale box returning, override, the update
  gate's automatic `.prev` restore, which bypasses every floor) cannot read
  the claim and fails closed.
- Fault family: old-binary exclusion (mixed versions).
- Resolved in rev 2 §10.

## P2

### P2-1. §5.1: "refused at reconcile" on a real-route collision opens a backhaul arm

- Problem: rev 1 says a regional claim colliding with a real public route is
  refused at mutation AND reconcile. Refusal at reconcile, read as "derive
  nothing", leaves every box without a local entry for the name, while the
  box holding the real route publishes it as `home`. Every other box then
  backhauls the regional name to that box.
- Evidence: every route row publishes `Role: "home"`
  (`internal/host/edgesfile.go:592`); a miss takes `e.backhaul`
  (`internal/edge/edge.go:1732`), which dials `homeMap.Home`
  (`internal/edge/homemap.go:983-1031`).
- Failure: the #447 consumer's current first-route claim is exactly a real
  route under the apex. If any box still carries that route while the claim
  is regional, uk traffic is backhauled to the ie box.
- Fix: reconcile never drops the regional entry. Each box keeps its serve or
  deny entry; a real route wins only on the box that holds it (the Reload
  rule for aliases, `edge.go:1072-1075`), and the mutation door refuses the
  collision up front (`deploymentRouteTaken`, `internal/console/apidomains.go:1574`).
- Fault family: core invariant (no cross-region serving or backhaul).
- Resolved in rev 2 §7.2 and §6.2.

### P2-2. §5: the receiving side is not told to refuse a hop for a regional name

- Problem: rev 1 only stops senders. A verified hop that arrives at the box
  holding a region's target (sent by a box with a stale home map, or before
  it has read the regional claim) would be served there.
- Evidence: an accepted hop that matches a local entry falls through to
  normal dispatch (`internal/edge/edge.go:1689` skips arm 1 for `hopped`,
  and the hop refusal at 1697 sits inside the `!ok` branch only).
- Failure: a write that landed in uk is executed by ie's instance.
- Fix: the edge's regional guard answers 503 to any verified hop whose host
  resolves to a regional entry, serve or deny.
- Fault family: core invariant.
- Resolved in rev 2 §7.3.

### P2-3. §6: certificate admission for the apex has no mechanism

- Problem: rev 1 publishes regional names under a new role "ignored by old
  readers" and says the apex can "qualify for the existing bounded
  certificate machinery". The issuer admits a name only through
  `deploymentHost` = `Allowed` (this box's map) or `KnownHost` (another box's
  file). The fold drops unknown roles and refuses cert-only roles on exact
  keys, so a housekeeper with no local target never orders the apex.
- Evidence: `internal/edge/edge.go:1291-1317,1346`; `internal/edge/homemap.go:809-828`
  (`default: continue`; exact-key cert-only refused); `internal/edge/certsync.go:197-210`;
  the warm reads `e.current()` (`internal/edge/certwarm.go:718-723`).
- Failure: the apex serves no certificate in any region unless the
  housekeeper happens to host a target.
- Fix: every box derives an entry for every regional claim (the bound target
  where it is local, a deny entry otherwise) in its own map, so `Allowed`
  and the warm admit the apex on the housekeeper with no edges-file change.
  The wildcard parent keeps the existing delegated path (cert-only
  `wildcard` role, `internal/host/edgesfile.go:748-766`).
- Fault family: certificate authority boundary.
- Resolved in rev 2 §9.

### P2-4. §4: keeping Route nonempty lets a team credential act on the whole regional claim

- Problem: rev 1 keeps `Route` as one of the targets "for compatibility" and
  denies team roles only on the new placements route. The existing team
  scope test admits a claim on its `Route` alone, and the detach and get
  doors are team-reachable.
- Evidence: `internal/console/teamdoors.go:229-242` (`inScopeClaim` checks
  `c.Route` only); `internal/console/authcli.go:866,868`
  (`svcrole.Allow(Publish, Instance)`, `scopeDomainHost`) and the attach
  door's team check `internal/console/apidomains.go:548-556`.
- Failure: a team credential scoped to the ie instance detaches the claim,
  taking every region down.
- Fix: `inScopeClaim` treats a regional claim as out of scope.
- Fault family: credential scope (team reach).
- Resolved in rev 2 §6.4.

### P2-5. §4: binding by judged lifetime makes the door depend on the lifetimes cutover

- Problem: "Bindings require lifetime support; refuse unjudged/legacy
  targets". Judged lifetimes exist only when the console unit is in
  `cutoverOn`, and route rows carry incarnations only with lifetimes on.
- Evidence: `internal/console/lifetimes.go:127-130`; `internal/host/edgesfile.go:593`.
- Failure: on any deployment not cut over, every PUT refuses: the feature is
  unusable there (P1 on such a deployment). Where it works it adds lifetime
  plumbing through the claim, registry and edge for no safety gain: a
  recreated instance under the same host is the same account and app, and a
  foreign reuse is refused by the reconcile's account/app check.
- Fix: bind by host; the box serves a binding only when the host is a local
  ready route of the claim's account and app in the box's own region.
- Fault family: binding identity.
- Resolved in rev 2 §4 (Cuts) and §7.2.

### P2-6. §5: gating all public serving at startup on the claim set widens the blast radius

- Problem: "Fresh startup with incomplete policy evidence must gate public
  serving until the applicable policy set is known." That makes every
  tenant on a booting box wait on a successful claims listing.
- Evidence: the edge serves from the persisted registry at the first
  `Reload` (`internal/edge/edge.go:713`), and the alias pass runs on its own
  loop (`internal/host/agent.go:1170-1182`).
- Failure: a bucket blip at boot keeps a box from serving any tenant.
- Fix: not needed once regional names are never published with a dial
  role. A box with no entry for the name finds no dial target and answers
  unknown host; the persisted table covers restarts.
- Fault family: availability at boot (over-built guard).
- Resolved in rev 2 §7.1 and §7.5.

### P2-7. §8: the counter witness cannot show that removing the guard dials anywhere

- Problem: rev 1's witness blocks the local target and asserts 503 with zero
  backhaul calls. Its own design publishes regional names under a non-dial
  role, so with the guard removed there is no dial target either: the
  witness fails on status only and never shows the guard stopping a dial.
- Evidence: `Home` and `ExactHome` require `h.dial`
  (`internal/edge/homemap.go:996-1031`).
- Failure: a later change that reorders the arms passes the witness.
- Fix: seed the fixture with an old-binary-shaped edges file that names the
  regional apex as `home`, and add a verified-hop leg to the target box.
  Removing the guard then moves a counter and records a dial.
- Fault family: witness strength.
- Resolved in rev 2 §13.

## P3

- P3-1. §1, §9.5: switch-on is tied to the consumer's migration and merge to
  "an agreed activation window". Ruling 3 makes the capability usable by any
  member once the release is rolled; it is per claim, not dormant. Rev 2 §2.
- P3-2. Tenant names, account code and hosts throughout rev 1 (§1-§3, §4
  example). House rule: neutral names. Rev 2 uses shop and example.com and
  "the #447 consumer".
- P3-3. §5: "stop serving uncertain bindings" on an unreadable claim turns a
  read blip into a 503 in every region. Keep the rows as they were, the
  `deriveInstanceAliases` precedent (`internal/domains/aliases.go`, its doc
  comment on a failed label count). Rev 2 §7.5.
- P3-4. §5: cache keys carrying lifetime and policy revision. The response
  cache keys on the requested host, as for an alias repoint today; a repoint
  between two local instances of one app is not a region crossing. Cut.
- P3-5. §7: does not say that an old box's alias pass reports incomplete on
  every pass while a schema-2 claim exists (`relevantDropped`,
  `internal/domains/aliases.go:305-311`), which withholds that box's
  asset-cache blocks (`internal/host/agent.go:1170-1182`). Acceptable under
  the floor; stated in rev 2 §10.
- P3-6. Citation drift: `aliases.go:372` is now the routes listing; the
  plain-alias half is at `aliases.go:407`. `edge.go:1675` is two lines above
  the lookup (1677). `claims.go:440,689` are the function heads; the schema
  checks are at 449 and 705.
- P3-7. §4: the placements map keyed by region code puts the home's code
  "" in a JSON key. Rev 2 stores a list of {region, host}.
- P3-8. §4: "Attach must refuse to silently repoint one". `carlos deploy`
  re-attaches on every run (`internal/domains/claims.go:585`), so a blanket
  refusal breaks deploys. An attach naming a bound host is a no-op; any
  other route refuses. Rev 2 §6.3.

## Simplification candidates (recommend cutting)

1. The edges-file publication of regional names under a new role, and the
   reader changes it forces (home-map fold, steering decoder, `edgesfile`
   election and route folds, console served-by joins, asset publication).
   Not publishing them at all is safer (no dial target can exist) and
   changes no reader.
2. The dedicated policy table's digest, lifetime and revision columns, and
   the desired-state digest returned to verification. A plain derived table
   (host, target, account, app) is enough.
3. The per-region authenticated probe and the observed-digest readiness
   protocol. Safety does not depend on convergence evidence; the GET reports
   readiness from edges files and heartbeats the console already reads.
4. The fresh-startup serving gate (P2-6).
5. Refusing member deletion and moves of a bound target. The box serves only
   a target that is local and bound to its own region, so a deleted or moved
   target makes that region 503, which the GET shows.
6. `--file` and `--wait` on the CLI; a client-supplied ETag. Repeated
   `--set REGION=HOST` and a server-side CAS on the server's own read cover
   it.
7. A hand-run `carlos system apply` floor. An old binary here cannot read
   the claim and leaves no state the new binary cannot repair.
8. Same-region proxying (rev 1 already excluded it; keep it out).

## Verdict

NOT READY. Two P1s (P1-1, P1-2), both resolved by Paul's rulings in rev 2.
Seven P2s, all resolved in rev 2's text. P3s are folded in where they cost a
line; none starts a round.
