# Regional custom-domain placements (#447): design, rev 5

Status: design for agents, not member copy. Rev 5, author Claude Opus 5.5,
2026-10-29, branch `regional-domains-447` (origin/main merged at c6a5ba51).
Citations are at c6a5ba51 (the branch's later commits change only docs).
Round history: rev 1 (Astra/GPT-6, kept at
`docs/superpowers/reviews/custom-domain-placements-447-rev1.md`): zero
completed rounds. R1: the independent Opus read of rev 1
(`docs/superpowers/reviews/OPUS-REVIEW-regional-domains-447-R1.md`), NOT
READY, 2 P1, 7 P2, 8 P3, resolved in rev 2. R2: Astra on rev 2
(`docs/superpowers/specs/CODEX-FINDINGS-regional-domains-447-R2.md`), NOT
READY, 4 P1, 2 P2, 1 P3; stopping rule 2 applied (old-binary exclusion and
cross-region isolation, two rounds running), work stopped and the choice
went to Paul, who gave ruling 4 (§2). Rev 3 applies ruling 4 and the R2
P2/P3 fixes. R3: Astra on rev 3
(`docs/superpowers/specs/CODEX-FINDINGS-regional-domains-447-R3.md`), NOT
READY, 2 P1, 4 P2; the last authorised round, so work stopped and Paul gave
ruling 5 (§2) and a fourth round. Rev 4 applies ruling 5 and the R3 P2
fixes and changes nothing else. R4: Astra on rev 4
(`docs/superpowers/specs/CODEX-FINDINGS-regional-domains-447-R4.md`), NOT
READY, 1 P1, 1 P2; the final round, so work stopped and Paul gave ruling 6
(§2). Rev 5 applies ruling 6 and the R4 P2 fix and changes nothing else.
No further design round: the build's per-task Astra review of the edge and
routing task (§15 step 4) stands in for the design re-check.

Rev 5 changes, for a review scoped to them: header; §2 ruling 6; §3 D9;
§5 R4 table; §6.2 the opening paragraph, the "why it holds afterwards"
bullet and steps 3, 4, 5, 6, 8 and 9; §6.3 the attach, `SetClaimCapabilities`
and instance create bullets; §6.6; §6.7 the `Catchall` refusal bullet;
§7.2 the desired-rows bullet; §7.3 the `carlos add` bullet; §10.5 last
paragraph; §11 PUT and capability rows; §13 W5, W6, W11 and the new W14;
§15 steps 2 and 5. Each changed passage is marked "(rev 5)". Rev 4's marks
stay as they were.

Rev 4 changes: header; §2 ruling 5; §5 R3
table; §6.2 the evidence bullet, steps 4, 5, 6 and "why it holds
afterwards"; §6.3 instance create; §6.7 the `*.X` row, the skip rule and
the root-route bullet; §7.2 last bullet; §7.3 the `Reload` bullet and the
new `carlos add` bullet; §7.4; §8 `evidence-incomplete` and the limits
paragraph; §10.3; §10.5 last paragraph; §11 PUT, instance create and
`carlos add` rows; §13 W1, W5, W8, W11 and the new W12, W13; §14; §15
steps 3-5; §16. Each changed passage is marked "(rev 4)".

## 1. Invariant

**A regional name is never served from, or backhauled to, another region,
including after a restart, with the claim unreadable, or after a rollback.**
Concretely: a box holding the claim's entry answers the name only from the
instance bound to its own region and hosted on that box, judged against the
routes it is serving now, and otherwise answers 503 without backhauling,
asset-filling or dialling; a box that receives a hop for a regional name
answers 503; a box with no entry finds no dial target, because no box
publishes a regional name (§7.1) and no catch-all that covers one may exist
beside it (§6.7).

Enforced in one place: `Edge.regionalGate` in `internal/edge/edge.go`
`ServeHTTP`, called directly after `lookupUpstreamPath` (line 1675) and
before every arm that leaves the box: exact-home backhaul and far asset
catch (1689-1695), and the miss arm's door `Owner` dial, `serveAssetFar` and
`e.backhaul` (1696-1737). The gate is decided on the request's Host, before
any path is selected (§7.3). Structural rules cover a box with no entry:
regional names are never published under a dial-capable role (§7.1), no
covering catch-all may coexist with a regional name (§6.7), a name is
regional only if it never served as an ordinary alias (§6.2), and a binary
that predates the feature cannot read the claim (schema 2, §6.1). What the
floor cannot reach is stated as a limit (§10.5). Guard test: W1
`TestRegionalNameNeverLeavesItsRegion` with its mutation check (§13).

## 2. Rulings (fixed) and switch-on

Rulings 1-3 are Paul's of 2026-10-28.

1. The stable per-region address is each box's EIP as its edges file
   publishes it (`internal/edgesfile` `File.EIP`, from `aws_eip.host`,
   `infra/modules/region-host/main.tf:580`). The placements GET reports, per
   region, the EIPs of the boxes that serve the bound target (§8).
2. A release floor modelled on the rootfs floor keeps old binaries out
   (§10): while any regional claim exists, a system channel at or above the
   floor never moves below it without an explicit override; enabling
   regional mode refuses unless every fresh box is at or above the floor.
3. Scope is the platform capability. The #447 consumer's migration (its relay
   to socket instances, lifting H24 for it, its DNS) is a later, separate go.
4. Paul, 2026-10-29, relayed by the root session platform-17, after R2
   (stopping rule 2): option A plus two local fixes.
   - No live conversion. Regional mode only for a domain that has never
     served as an ordinary alias (§6.2).
   - Refuse overlap with ordinary catch-alls in both directions: a regional
     name under an ordinary catch-all parent is refused, and turning on a
     catch-all (or creating a catch-all claim or route) above a regional
     name is refused (§6.7).
   - Regional entries carry no path map (§7.3).
   - Reload rechecks each target with the derivation's own test: one shared
     eligibility predicate, applied in derivation and in edge `Reload`
     against the route snapshot `Reload` builds from; a failed check gives
     a deny entry (§7.2, §7.3).
   - The stale-box / old-binary gap is stated as a limit (§10.5).
5. (rev 4) Paul, 2026-10-29, relayed by platform-17, after R3 (the last
   authorised round): two fixes and a fourth, final round.
   - (a) The heartbeat says whether its alias read succeeded. A failed or
     missing read is incomplete evidence: the PUT refuses (§10.3) and the
     GET is not ready (§8). Field and wiring in §8; this replaces rev 3's
     "heartbeat alias-read gap" limit. Witness W13.
   - (b) A regional row beats a real route at its own key, apex and star
     alike: `Reload` gives a deny entry and logs it, throttled (§7.3).
     `carlos add` refuses a host a regional claim holds when it can read
     the claim, and proceeds when it cannot; the deny is the backstop
     (§7.3). Witnesses W1 leg (i), W12.
6. (rev 5) Paul, 2026-10-29, relayed by platform-17, after R4 (the final
   round, NOT READY, 1 P1, 1 P2). No further design round: the build's
   per-task Astra review of the edge and routing task (§15 step 4) stands
   in for the design re-check.
   - (a) A regional claim's `Wildcard` and `Catchall` are fixed when it is
     created: the PUT sets them from its body (§6.2 step 9). Every writer
     refuses to change them on a regional claim: `domains.SetClaimCapabilities`
     itself and its console caller `setDomainCapabilities` (§6.3); no
     browser door writes them. Changing them means detach and create again.
     A write of the same values is accepted and writes nothing (no audit,
     no serial bump). Consequence: a regional claim with `Catchall` has its
     `*.X` row from its first derivation, as the apex has its row, so R4
     P1's transition (a box that derived the apex before `Catchall` was on)
     cannot arise; a box lacking the star row is in the same
     never-read-the-claim class as one lacking the apex row (§7.2, §7.3,
     §10.5). Witness W14.
   - (b) The R4 P2 fix: the PUT refuses while `PendingForHost(host, "")` is
     nonzero, read under the host exclusion it already holds; a read error
     fails closed (§6.2 steps 5-6). Witness W11's failed-write leg.

Switch-on (rule 5). A member creates one custom domain in regional mode
(apex, plus its one-label catch-all if it has one), served in each chosen
region by that region's instance of the same app, never backhauled, with the
addresses to point latency DNS at. Asked for by #447. Usable as soon as the
release carrying it is rolled: regional mode is per claim, created by its
owner, and the PUT refuses until every fresh box runs the floor release.
There is no global switch and nothing dormant.

## 3. Decisions

- D1. Bind the domain explicitly to one ordinary instance per region, a
  `placements` list on the claim. Not `role=replica`, which has its own key
  rules (`internal/activator/instancekey.go:280`, `replicaKeyGate`) and no
  primary binding. Instances keep their own identity, storage and backups.
- D2. Schema 2 for a regional claim, with `Route` equal to one bound host
  from its first write. Schema 2 makes every reader that predates it skip
  the claim (`claims.go:449,705`), so an old binary never derives from it.
  A nonempty `Route` keeps every first-route branch off by construction:
  the attach short-cuts (`apidomains.go:446,502`) and the record-retiring
  detach branches (`apidomains.go:1034,1047`, `domainattach.go:374,386`).
  The readers that would misuse `Route` branch explicitly (§6.1, §6.4).
- D3. Every box derives an entry for every regional claim, in a new
  registry table `regional_domains`, naming this box's bound target or none.
  Not in `route_aliases`: every existing alias reader (edges-file writer,
  DNS readings, asset inputs, instance catch-all) then fails closed by not
  seeing it. In `route_aliases`, the writer's catch-all loop
  (`internal/host/edgesfile.go:711-766`) would publish `*.<host>` as a dial
  target.
- D4. Regional names are never published in edges files under a
  dial-capable role. The apex is not published at all; the star appears
  only as the cert-only `wildcard` entry (§7.1).
- D5. A box's region is the code its provisioning reconciler scopes by
  (`ReconcileConfig.Region`, `internal/provision/reconcile.go:44`, from
  `CARLOS_REGION`, `""` for the home), the value its edges file publishes as
  `placement`. Stored codes use it; the console normalises input with
  `homeRegionIn`.
- D6. One bound instance per region. Every other box, including another in
  the same region, answers 503. No same-region proxy.
- D7. Placements are written by a person only. The team scope test treats a
  regional claim as out of scope (R1 P2-4).
- D8. The promotion floor applies only while a regional claim exists (the
  ruling's words), so rollback stays free until someone uses the feature.
  The activation barrier runs on every regional PUT.
- D9. Born regional (ruling 4). The PUT creates a regional claim, or
  replaces a pending one that never derived anything; it never converts a
  verified schema-1 claim, and nothing converts a regional claim back. To
  change mode a member detaches and creates again (§6.2). (rev 5, ruling 6)
  The same holds for a regional claim's `Wildcard` and `Catchall`: fixed at
  creation, changed only by detaching and creating again.
- D10. One eligibility predicate, `release.RegionalTarget`, decides a
  target in derivation and again in `Reload` (§7.2, §7.3).

## 4. Cuts

| Cut | Why |
|---|---|
| A new edges-file role for regional names, and the readers it forces to change (home-map fold, steering, `edgesfile` election and folds, served-by joins, asset publication) | Not publishing is safer and touches no reader (D4). |
| Digest, lifetime and revision columns; a digest returned to the client | A box's entry is a pure function of the claim and its own routes, rechecked at every reload (§7.3); safety does not need them. |
| Binding by judged lifetime | Needs the lifetimes cutover (`console/lifetimes.go:127`) or the door refuses everywhere (R1 P2-5). `Reload` rechecks tenancy, region and backend against the live route (§7.3), so a reused host under another owner is denied. |
| Authenticated per-region probe; observed-digest readiness | The GET reads readiness from edges files and heartbeats (§8). |
| Startup gate on public serving | Covered structurally (§7.5); rev 1's gate made every tenant wait on a claims listing at boot (R1 P2-6). |
| Refusing delete or move of a bound instance | A box serves only a local target bound to its own region, so a deleted or moved target makes that region 503, which the GET shows. Five delete and move doors stay untouched. |
| `--file`, `--wait`, client ETag | Repeated `--set REGION=HOST`; the server CASes on its own read. |
| Hand-run `carlos system apply` floor | An old binary cannot read the claim, and a box fresh at creation holds no ordinary row for the name (§10.4). |
| Same-region proxy; several instances per region | D6. |
| Cache key changes on repoint; far asset cache | Same as an alias repoint today; unpublished names have no far declaration. |
| A "region armed" check on the PUT | The target's record carries its region, accepted at create. |
| Paths, first-route, static, TCP, fleet, sidecar, tunnel and replica targets | Refused up front (§6.2) and by the predicate (§7.2). |
| Live single-to-regional conversion, and rev 2's `single_route` (regional back to single in place) | Ruling 4 (D9). Detach, then attach or create. |
| Path maps on regional entries | Ruling 4 (§7.3). |
| Refusing a root `carlos add '*.<parent>'` on a box | A root act on one box, outside every console door; bounded in §10.5. |

Kept on purpose: schema 2. It is cheap, and the only rule that keeps an old
binary from deriving anything from a regional claim.

## 5. Findings resolved

R1: P1-1 address: §8. P1-2 old binaries: §10, D2. P2-1 reconcile
collision: §7.2 (entries always written), §6.2 (refused up front). P2-2
hops: §7.3. P2-3 apex certificate: §9. P2-4 team scope: §6.4, D7. P2-5
lifetimes: §4, §7.3. P2-6 startup gate: §4, §7.5. P2-7 witness: §13 W1 legs
(c) and (d). P3-1 switch-on: §2. P3-2 tenant names: none here. P3-3
unreadable claim: §7.2. P3-4 cache keys: §4. P3-5 old-box incomplete
passes: §10.4. P3-6 citation drift: re-cited at c6a5ba51. P3-7 `""` as a
JSON key: §6.1 (list). P3-8 attach repoint: §6.3.

R2 (each through ruling 4):

| Finding | Resolution |
|---|---|
| P1-1 schema 2 does not undo persisted serving state | No conversion (D9, §6.2): the PUT refuses any claim that may have served, and refuses while any fresh box publishes or holds an ordinary row for the name; the GET waits for every fresh box to report after creation (§8). What still escapes is the stale old box, stated in §10.5. Witnesses W5, W8. |
| P1-2 inherited paths erase the marker | Regional entries are built with no path map and the gate reads the Host's own entry (§7.3). W1 legs (f), (g). |
| P1-3 an unpublished name still matches an ordinary wildcard | Overlap refused in both directions, with the exact one-label "covers" rule (§6.7). W5, W11, and W1 leg (h) for the hop backstop. |
| P1-4 retained rows bind a replacement or remote upstream | `release.RegionalTarget` in derivation and in `Reload` on the same route snapshot; a failed check is a deny entry (§7.2, §7.3). W10. |
| P2-1 `deploymentRouteTaken` exempts the owner | The PUT tests the snapshot directly, no exemption, incomplete evidence refuses (§6.2 step 6). W5. |
| P2-2 budget omits helper reads | One snapshot per PUT, shared; budget counts claim GETs, record bodies, update preflight and promotion separately (§11). |
| P3-1 wildcard publication wording | §7.1, D4, W2. |

R3 (rev 4; the two P1s through ruling 5):

| Finding | Resolution |
|---|---|
| P1-1 failed alias reads count as proof of no ordinary state | The heartbeat carries `aliases_read` (§8); false or absent refuses the PUT at the barrier (§10.3) and makes the GET `evidence-incomplete` (§8). The rev 3 limit is gone. W13. |
| P1-2 a hand route replaces the regional wildcard on a current binary | A regional row takes its own key from a real route, apex and star: a deny entry, logged (§7.2, §7.3, §7.4). `carlos add` refuses such a host when it can read the claim (§7.3). §6.7 and §10.5 reworded. W1 leg (i), W12. |
| P2-1 routes declared but not yet published | The PUT refuses any instance record at the host, provisioned or not, from a keys-only walk of every account's records (§6.2 steps 5-6). Instance create rechecks the claim under the host exclusion the PUT now always holds (§6.2 step 4, §6.3). W5, W11. |
| P2-2 `heldElsewhere` exceeds the one-snapshot budget | Not called. Its route half is step 6's snapshot test and its instance catch-all half is §6.7's `*.P` GET, both stricter (§6.2 step 4). §11 recounted. |
| P2-3 the path-map mutation cannot fail | W1 asserts the nil path map on the entry directly; the end-to-end mutation restores both the inherited map and path resolution for regional entries; leg (g) stays a signed hop through production wiring (§13). |
| P2-4 the parent-depth shortcut skips `*.X` | Only the two P-dependent GETs are skipped when P has no interior dot; `*.X` is always read, any state, any body (§6.7). W5 adds a two-label apex. |

R4 findings resolved (rev 5; the P1 through ruling 6, not through the
review's proposed persistent star deny):

| Finding | Resolution |
|---|---|
| P1-1 the wildcard deny is absent before a capability change converges | No capability change exists on a regional claim: `Wildcard` and `Catchall` are set by the PUT at creation and every writer refuses to change them (D9, §6.2 steps 4 and 9, §6.3). A catch-all regional claim has its `*.X` row from each box's first derivation, as the apex has its row, so the scenario (apex derived, `Catchall` later turned on, a hand route at `*.X` serving meanwhile) cannot arise; a box without the star row has never read the claim, the class §10.5 already bounds (§7.2, §7.3, §10.5). W14; W5 for capabilities at creation. |
| P2-1 pending lifetime allocations escape the ownership walk | The PUT reads `PendingForHost(host, "")` under the host exclusion (step 5) and refuses with the neutral 409 while it is nonzero (step 6); a read error is 503, nothing written. Instance create's claim recheck sits before `BeginAllocation`, so a create it refuses leaves no allocation behind (§6.3). §11 counts the read (the console's own SQLite, no bucket request). W11 adds a failed record write followed by recovery. |

## 6. Data shape, API and CLI

### 6.1 Claim (`internal/domains/claims.go`)

```json
{"schema": 2, "host": "example.com", "account": "<sqid>", "app": "shop",
 "route": "shop-ie.example.net", "wildcard": true, "catchall": true,
 "placements": [{"region": "", "host": "shop-ie.example.net"},
                {"region": "uk", "host": "shop-uk.example.net"}],
 "created_at": "...", "created_by": "..."}
```

- `type Placement struct{ Region, Host string }` and `Claim.Placements`
  (`json:"placements,omitempty"`), declared so every converge round-trips it
  (the rule at `claims.go:48-61`). `Regional()` is `len(Placements) > 0`;
  `PlacementFor(region) string`.
- `ValidPlacements`: 1 to 8 entries, unique regions, unique hosts, each host
  passes `NormalizeAliasHost` and is not under `.sidecar.internal`, `Route`
  is one of them, no `Paths`, not `Instances`, not `Pending`.
- Readers accept schema 1, and schema 2 only when `Regional()` and
  `ValidPlacements` hold; anything else is skipped as today. Above 2 is
  still refused. Single mode stays schema 1 with no placements.
- Every file that parses a Claim is audited ("Rules this repo has paid
  for"; 30 non-test files match
  `grep -rln 'domains\.Claim\b\|GetClaim\|ListClaims\|ClaimCache'`). Each
  ignores placements safely or branches on `Regional()` first. Known `Route`
  readers that must branch: `aliases.go:407` (plain alias), `aliases.go:619`
  (wildcard primary), `teamdoors.go:234`, `claim_alias.go`,
  `domaincatchall.go`, `apex.go:193` (`hostClaimHolder`, §6.3),
  `AttachClaimProven`'s converge.

### 6.2 PUT door (`internal/console`, new `apiplacements.go`)

`PUT /api/cli/apps/{account}/{app}/domains/{host}/placements` with
`{"placements":[{"region":"uk","host":"shop-uk.example.net"}, ...]}`, the
whole set. It creates a regional claim or replaces the set on the caller's
own regional claim. There is no other way into regional mode, and no way
out except detach. (rev 5, ruling 6) The body may also carry `wildcard`
and `catchall` (booleans, absent means false on create and unchanged on
update). They take effect only when the PUT creates the claim; the PUT is
the only writer that sets them on a regional claim, and nothing changes
them afterwards.

**Which claims it accepts (the never-served rule).** The console has no
record of where a name has served, and ruling 4 allows no new history
store. It has two things: the claim's own state, and the snapshot this door
already loads. The rule uses both.

- The claim. Accepted: no claim; the caller's own pending claim; another
  owner's pending claim that `AttachClaimProven`'s rule lets a proven
  caller take (`claims.go:510`, the rule at 551-566: expired, or the caller proves control
  now); the caller's own regional claim (update). Refused: a verified
  schema-1 claim, the caller's own included (it may have served as an alias
  or a first route, and nothing can show it did not; the member detaches
  and creates again), and another owner's verified claim (the attach door's
  neutral 409 bytes). A pending claim never derived a row on any binary
  since #215 (`aliases.go:400`), so replacing it is not a conversion. The
  write is a fresh body: nothing of a replaced pending claim survives.
- The evidence (step 6 below). The claim alone does not cover the name's
  history before its current claim: an ordinary claim detached minutes ago
  whose rows some box still holds, or the name derived as `<label>.<parent>`
  from an instance catch-all. So the door refuses while any fresh box's
  edges file publishes the host or `*.<host>` under role `home`, or any
  fresh box's heartbeat lists the host, `*.<host>` or `*.<parent>` among
  its `route_aliases` rows. `Metrics.Aliases` is every row on the box,
  published or not (`internal/host/agent.go:4480-4484`,
  `internal/status/snapshot.go:1058-1066`). (rev 4) It counts as evidence
  only when the same heartbeat says the read succeeded (`aliases_read`,
  §8); a fresh box whose heartbeat does not say so refuses the PUT at the
  barrier (§10.3).
- Why it holds afterwards. Once the regional claim exists, no ordinary row
  for its names can appear on a current binary: attach on it is a no-op or
  `ErrRegionalClaim` (§6.3); instance catch-all derivation skips a listed
  name (`aliases.go:197`) and treats a regional parent as not held (§6.7);
  no covering catch-all can be created (§6.7); instance create refuses the
  host (§6.3), (rev 4) rechecking the claim under the same host exclusion
  the PUT holds, so a create racing the PUT either is seen by the PUT's
  record walk or sees the regional claim; (rev 5, R4 P2-1) a create whose
  record write failed after its allocation was persisted is seen by the
  PUT's `PendingForHost` read (step 5), so no regional claim is written
  while recovery still owes a record at the host. So the evidence can only
  shrink, and the GET's settle rule (§8) waits until every fresh box has
  reported after `created_at`.

This is the simplest rule that is enforceable at one door from data already
read: one branch on the claim plus three lookups in a snapshot the door
needs anyway. Attach keeps setting `Route` on ordinary claims; a regional
claim is written only here.

**Order.** The steps run in attach's order: the evidence refusals come
after every gate that can refuse first (`apidomains.go:516-569`), and every
refusal in step 6 uses the attach door's neutral 409 bytes, so the door
reveals nothing about other tenants' names. The barrier's 409 (step 7) and
the `verify` answer (step 8) are as rev 2 and attach give them.

1. `domainsGate`; `apiPerson` (no service role); `refuseTemporary`,
   `refuseControlPlane`.
2. `NormalizeAliasHost`; refused unless `domainHostPolicy` is `hostOpen` and
   not `directAppsDomainHost` (platform and reserved names, and direct
   apps-domain aliases, which cannot carry capabilities).
3. Bindings: 1 to 8; region through `homeRegionIn`; the host is an
   instance record of this account and app (`listRecords`) with `Region`
   equal to the binding's, `KindOrDefault() == "instance"`, `Role == ""`,
   not fleet-placed. Unknown and foreign hosts get identical bytes.
   (rev 5) `catchall` without `wildcard`: 422 with
   `ErrCatchallNeedsWildcard`'s text, as the capability door answers.
4. (rev 4) `lockAppHost` (`lifetimes.go:174`: the app lock, then the
   hostname exclusion `lockHostname`, `lifetimes.go:160`) in every mode,
   not only when `lifetimesUnit`: instance create's claim recheck runs
   under that exclusion (§6.3), so the PUT must hold it in both modes.
   Then the console's regional mutex (§6.7). Read the claim with its ETag
   and apply the claim rule above. (rev 5, ruling 6) On update, a body
   naming a `wildcard` or `catchall` that differs from the claim's: 409
   with `ErrRegionalClaim`'s text, nothing written (the caller's own
   claim, so this reveals nothing); naming the same values is accepted.
   On create: `customDomainRefusal` (plan;
   it reads the console's own database, no bucket request). No
   `heldElsewhere` (`domaincatchall.go:146`, R3 P2-2): its route half
   (`deploymentRouteTaken`, a second deployment-wide fold,
   `apidomains.go:1575`) is step 6's snapshot test, which is stricter (no
   owner exemption, incomplete evidence refuses); its instance catch-all
   half (`catchallInstanceName`) refuses a name under another account's
   instance catch-all `*.P` only in some states, and §6.7's GET of
   `domains/*.P.json` refuses any claim there, whoever holds it. Neither
   half is needed and neither read is made.
5. One snapshot: `edgesfile.ReadSnapshot` and `status.LoadBoxesComplete`,
   joined by `edgesfile.JoinLive`. A read error, `!EvidenceComplete()`, no
   fresh box, or a fresh heartbeat with no `metrics` object: 503, nothing
   written. (rev 4) And the declared-ownership walk (R3 P2-1): new
   `provision.RecordHostDeclared(ctx, s, host) (bool, error)`, which lists
   record keys the way `readAllRecords` does (`knownAccounts`, then
   `listAppSubtree(…, "instances/")`, `internal/provision/reconcile.go:2619,
   2891`) and matches each key's host through `ParseRecordKey`, reading no
   record body: a key at the host is ownership whatever the body says,
   provisioned or not. Strict: a listing error, an account manifest that
   does not read cleanly or a partial app listing is an error, and an error
   is 503, nothing written. Records under an account with no live manifest
   are invisible to it, as they are to the provisioning pass that would
   mint their routes (`ListAllRecordsStrict`'s stated blind spot), so they
   never become a route. Record keys are `<label>.<domain>` hosts
   (`provision.ValidHost`), so no record sits at `*.X`; only the host is
   matched. (rev 5, R4 P2-1) And the pending-operation read:
   `s.store.PendingForHost(host, "")` (`lifetimes_store.go:345`), the count
   `admit` (`lifetimes.go:192`) reads, of pending allocations, retirements
   and migrations of the host. It runs under the host exclusion step 4
   took, which every create, retirement, migration and recovery of the
   host also takes, so no allocation can begin between this read and the
   claim write. It reads the console's own SQLite (the tables exist with
   lifetimes on or off, `store.go:425`), no bucket request. A read error:
   503, nothing written.
6. From that snapshot, with no owner exemption (R2 P2-1):
   - (rev 4) the walk found an instance record at the host, under any
     account and app, the caller's own included: 409;
   - (rev 5, R4 P2-1) `PendingForHost` is nonzero: 409. A create that
     persisted its allocation and then failed its record write has
     released the locks with no record for the walk to find, and recovery
     (`recoverAllocationLocked`, `lifetimes_recovery.go:161`) writes that
     record later without passing the claim recheck. Refusing while the
     operation is pending keeps the PUT from admitting a claim that
     recovery would then collide with; a retry after recovery meets the
     record in the walk, or, if recovery voided the allocation, passes;
   - any fresh file publishes the host or `*.<host>` under role `home`
     (route or alias): 409. This is the real-route collision test and the
     published half of the never-served test, unconditional and exact
     (the star is tested whether or not the claim has `Catchall`; (rev 5)
     ruling 6 leaves no later capability flip for it to meet, and the test
     stays unconditional because it costs nothing);
   - any fresh heartbeat lists the host, `*.<host>` or `*.<parent>` in
     `Metrics.Aliases`: 409;
   - the overlap tests of §6.7: 409, or 503 on an unreadable claim;
   - (rev 5, ruling 6) on create with `catchall`, the descendant scan
     `setDomainCapabilities` runs when it turns `Catchall` on (§6.7): any
     claim `<label>.<host>` regional or listed but unread, 409; a listing
     error, 503. Creation is now the only moment a regional claim's
     `Catchall` becomes true, so the scan moves here for it.
7. The activation barrier on the same heartbeats (§10.3).
8. Proof, whenever the write creates a claim or replaces a pending one:
   `domainProver` (`domainpolicy.go:275`), nil with proof off. Unproven
   with proof on: 409 carrying the `verify` record, as attach's answer
   does; nothing is written. The PUT never writes a pending claim.
   (rev 5, ruling 6) And, whenever the write creates a claim or replaces a
   pending one with `wildcard` true: the enabling gate
   `setDomainCapabilities` runs on a false-to-true transition
   (`apidomains.go:699-735`): no delegation zone, 422; a principal past
   the failure budget (`wildFailTripped`), 429; `delegationCNAMEDelegated`
   false, 422 (counted by `allowWildFail`). Nothing is written on any of
   them. Without it the PUT would be a way round the CNAME gate.
9. `domains.SetClaimPlacements` (new): create-only Put on no claim, CAS on
   the ETag otherwise; a conflict answers 409. Schema 2, `Pending` false.
   On create and on replacing a pending claim: `created_at` is now;
   (rev 5, ruling 6) `Wildcard` and `Catchall` from the body (absent is
   false), fixed for the claim's life. On update: `Route` kept if still
   bound, else the first host by region; capabilities and `created_at`
   kept (step 4 refused any change). Audit and `bumpSerial` only when
   bytes changed, so an update naming the same capabilities and the same
   set writes nothing.
10. The answer is the GET body, built from the step-5 snapshot and the
    claim just written. No further reads.

### 6.3 Other writers

- `AttachClaimProven` on the caller's own regional claim: a route that is a
  bound host is a no-op (`carlos deploy` re-attaches every run); any other
  route returns `ErrRegionalClaim` (409). It never writes schema 2, so a
  schema-1 claim never gains placements. (rev 5, ruling 6) An attach
  naming a bound host with `wildcard` or `catchall` reaches
  `setDomainCapabilities` after the no-op (`apidomains.go:628`). Its other
  call site, the route-less own-claim branch (`:504`), takes only a claim
  whose `Route` is empty, which a regional claim never is (D2). There,
  right after its claim read (`:669`) and before the enabling gate, a
  regional claim whose resulting `(wildcard, catchall)` differs from the
  claim's (the wildcard-off cascade included) is refused with
  `ErrRegionalClaim` (409): no CNAME lookup, no `wildFail` count, no
  write. The same values pass on to `SetClaimCapabilities`, which returns
  `changed == false`, so no audit and no serial bump: accepted, nothing
  written. `carlos deploy` re-attaching with the flags it was created with
  keeps working.
- First-route attach on a regional host: every first-route path reads the
  claim and refuses `ErrRegionalClaim` before it declares a record (the
  plain path writes the claim at `domainattach.go:230` before the record at
  `:260`; `attachFirstRouteWithLifetime` and `attachClaimFirstRoute` are
  held to the same order).
- `SetClaimPaths` on a regional claim: `ErrRegionalClaim`.
- `SetClaimCapabilities` keeps schema and list (`next := *cur`). Its one
  console caller, `setDomainCapabilities` (`apidomains.go:663`, write at
  `:740`), runs the §6.7 scan when it turns `Catchall` on. (rev 5,
  ruling 6) It refuses itself too, so the rule holds for every writer and
  not only the HTTP door: in `claimRawSetClaimCapabilities`
  (`claims.go:776`), after the owner gate and after the existing
  same-values return (`:793`, `false, nil`, no write), a regional claim
  returns `ErrRegionalClaim` before building `next`. It is the only
  writer of the two fields on an existing claim (its doc comment,
  `claims.go:769`); `SetClaimPlacements` sets them once, at creation
  (§6.2 step 9). No browser door writes them: `appdomains.go` attaches and
  detaches hostnames and instance catch-alls with no capability field, and
  the host-claim paths refuse capabilities outright
  (`errClaimAliasCapabilitiesUnsupported`, `claim_alias.go:198`).
- `AttachInstanceCatchall`: refused when the parent is regional, and by the
  door's §6.7 scan.
- Instance create: `hostClaimHolder` (`apex.go:193`) refuses a host whose
  claim is regional, for every app including the claim's own, so no real
  route of a regional name is minted after the PUT.
  (rev 4, R3 P2-1) That check (`apiinstances.go:1507`) runs before any
  lock, and the record write (`:2101-2117`) comes later, so it is
  repeated under the hostname exclusion, immediately before the write:
  one claim GET, refused with the same bytes when the claim is regional.
  The existing per-host lock does not cover both today: the lifetime
  create holds it around the write only (`createRecordWithLifetime`,
  `lifetimes_create.go:47`, through `withAppHost`), and the legacy create
  holds only the app lock (`createRecordMarked`, `hostsused.go:561`). So
  the recheck goes in `createRecordWithLifetimeLocked` (both locks held;
  it also serves the seed door and the first-route attach, which §6.3
  already refuses) and in `createRecordMarked`, which takes
  `lockHostname(rec.Host)` after its app lock (the lock table's order;
  both its callers, `apiinstances.go:2117` and `apiinstanceseed.go:89`,
  hold neither lock). (rev 5, R4 P2-1) In `createRecordWithLifetimeLocked`
  the recheck sits before `BeginAllocation` (`lifetimes_create.go:128`),
  beside step 1's `admit` (`:81`), where nothing is yet durable: a refusal
  after that point would leave a pending allocation that recovery
  completes into the very record the recheck refused. With the PUT holding the same exclusion from its
  claim read to its write (§6.2 step 4), the two serialise per host: a
  record written first is in the PUT's walk (§6.2 step 6), (rev 5) an
  allocation persisted first whose record write failed is in the PUT's
  `PendingForHost` count (§6.2 steps 5-6), and a claim
  written first is seen by the recheck. The host-claim create branch
  (`beginClaimCreate`, `apiinstances.go:2068`) runs only with
  `cfg.HostClaim` on (the shelved host-lifecycle claim) and is not
  changed; a route it, or a
  store-mode operator writing records directly, would mint meets the
  `Reload` deny (§7.3).
- Detach unchanged: it deletes the claim only, never an instance.

### 6.4 Readers and scope

- `teamView.inScopeClaim` (`teamdoors.go:229`): a regional claim is out of
  scope, so a team credential gets not-found bytes on get, detach and attach.
- `domainItem` (`apidomains.go:1261`) adds `"mode":"regional"`; readiness
  for such a claim lives in the placements GET.

### 6.5 GET door

`GET /api/cli/apps/{account}/{app}/domains/{host}/placements`, registered
like `GET .../domains/{host}` (`authcli.go:866`), so a team sees a regional
claim as not found. Works for every alias claim:

```json
{"host": "example.com", "mode": "regional", "route": "shop-ie.example.net",
 "catchall": true,
 "placements": [
  {"region": "ie", "target": "shop-ie.example.net", "ready": true,
   "boxes": [{"box": "<label>", "eip": "203.0.113.10",
              "aws_region": "eu-west-1", "release": "v0.31.0"}]},
  {"region": "uk", "target": "shop-uk.example.net", "ready": false,
   "reason": "no-serving-box", "boxes": []}]}
```

The home region shows by its name. Single mode has one entry, the route's.
Reasons are JSON values, not copy: `no-serving-box`, `below-floor`,
`no-address`, `evidence-incomplete`, `settling`, `route-collision` (§8).

### 6.6 CLI (`domains_cli.go`; syntax only, copy goes in the deck)

```
carlos domains placements --app shop example.com
carlos domains placements --app shop --set ie=shop-ie.example.net --set uk=shop-uk.example.net example.com
```

`--set` gives the whole set and creates the claim if there is none.
`docs/site/cli.md` names the subcommand. (rev 5, ruling 6) `--wildcard`
and `--catchall`, the flags `carlos domains attach` already has, are sent
only when given (`fs.Visit`, as attach does) and take effect on create;
on an existing regional claim a differing value is refused (§6.2 step 4).

```
carlos domains placements --app shop --set ie=shop-ie.example.net --set uk=shop-uk.example.net --wildcard --catchall example.com
```

### 6.7 Overlap with catch-alls (ruling 4)

**Covers.** A key `*.Z` covers a name N exactly when N is one DNS label
followed by `.Z`. That is the rule both lookups apply: `lookupIn`
(`edge.go:1366-1376`) and `homeMap.lookupHome` (`homemap.go:1009-1023`)
try `"*" + host[i:]` with `i` the first dot. So `*.example.com` covers
`shop.example.com` but not `example.com` or `a.shop.example.com`. A regional
claim on X has the names X and, with `Catchall`, every one-label name under
X (key `*.X`), except names that have their own exact entry, which win by
precedence and are not regional (§7.4). With P the parent of X (X without
its first label), the only keys that can cover a regional name are `*.P`
(covers X) and `*.X` (covers the names under X).

**What may not coexist with a regional claim on X**, and how each is seen:

| Source of a covering key | Evidence |
|---|---|
| A claim on P with `Catchall` (any schema): its `*.P` row (`aliases.go:645`) | GET `domains/P.json` |
| An instance catch-all claim `*.P`: derived `<label>.P` names, X among them before X's own claim existed | GET `domains/*.P.json` (any state, any body) |
| An instance catch-all claim `*.X`: ordinary names in the regional star's namespace | GET `domains/*.X.json` (rev 4: any state, any body, and never skipped) |
| Anything else publishing `*.P` dial-capable, including a hand route | the snapshot: a fresh file with `*.P` under role `home` |
| A stale `*.P` row left by an earlier catch-all | the snapshot: a fresh heartbeat listing `*.P` |

(rev 4, R3 P2-4) When P has no interior dot (X has two labels, as
`example.com` with P `com`), only the two GETs that depend on P are
skipped, `domains/P.json` and `domains/*.P.json`, since no claim can exist
at either (`NormalizeAliasHost`). The GET of `domains/*.X.json` depends only
on X and is made on every PUT: `*.example.com` is a valid instance
catch-all key (`claims.go:303`), and a body there that does not parse
refuses like any other. The two snapshot rows cost no request and are
never skipped. A GET error other than not-found refuses (503). A regional
claim on P with `Catchall` counts too: one rule, whatever the mode.

**Where each refusal sits.**

- The PUT, step 6 (§6.2): every row of the table, on every PUT.
- Turning `Catchall` on for any claim P (`setDomainCapabilities`, the false
  to true transition only): refused when any claim `<label>.P` is regional
  or listed but unread. Evidence: `s.claims.ListWithUnread`, the console's
  `ClaimCache` (`claimcache.go:95`); a listing error refuses. (rev 5,
  ruling 6) This path now serves schema-1 claims only: a regional claim's
  `Catchall` cannot be turned on after creation (§6.3), so for a regional
  P the same scan runs in the PUT when it creates the claim with
  `catchall` (§6.2 step 6).
- Instance catch-all attach on `*.P` (`attachInstanceCatchall`,
  `domaincatchall.go:80`, both the API door `apidomains.go:403` and the
  browser door `appdomains.go:60`): refused when P's claim is regional
  (`claimRawAttachInstanceCatchall` already reads it, `claims.go:293`) and
  when any claim `<label>.P` is regional or unread (the same scan).
- Box side, for a race or a hand-written claim: `deriveInstanceAliases`
  treats a regional parent as not held (`aliases.go:158`), so the catch-all
  is inert.
- No console door creates a deployment route named `*.<anything>`: instance
  hosts are `<label>.<domain>`. Only a root `carlos add` on a box can; the
  PUT sees it in the snapshot. (rev 4, ruling 5b) Afterwards: at the
  regional claim's own keys, X or `*.X`, `carlos add` refuses it when it
  can read the claim, and a current binary makes that key a deny entry
  whether or not the route exists (§7.3), so the route never serves; at
  `*.P` it does not cover X on a current binary (X's exact entry wins,
  §7.4) and is §10.5's limit on an old one.

Races between these doors and the PUT are closed by one in-process mutex
held from evidence to write (the console is one process per deployment).
If two writes did interleave, current binaries still keep the name in
region: a box with the regional entry answers the name by exact precedence
before any star, and a hop that reaches it is refused (§7.3).

Platform zones. Platform and reserved names are refused (step 2). The
platform's own wildcard parents are certificate parents only
(`currentHosts`, `edge.go:1235`; `CARLOS_WILDCARD_DOMAINS`): the upstream
map and edges files hold platform routes by exact name, so no platform zone
is a lookup key. A `*.<zone>` key that did exist would be a claim or a
route, and the table above catches it.

## 7. Serving

### 7.1 Never published under a dial-capable role

The edges-file writer (`internal/host/edgesfile.go`) reads `routes`,
`route_aliases` and `wildcard_domains`, never `regional_domains`. The apex
has no publication under any role. `*.<apex>` has no dial-capable (`home`)
publication: `catchallServed` (711-718) reads only `route_aliases`. Where a
box holds a target and the claim has `Wildcard`, `*.<apex>` is published as
the cert-only `wildcard` entry (719-766), which the fold reads as not
dialable (`homemap.go:829`, `dial: h.Role == edgeRoleHome`); that entry is
required for certificate distribution (§9). The target's own instance host
is published as today. An old binary skips the schema-2 claim and derives
nothing. So `Home`, `ExactHome`, `Owner` and `AssetsFor`
(`homemap.go:983-1110`) never return a dial target for a regional name
through its own key, and §6.7 keeps every covering key away. Guard test: W2.

### 7.2 Derivation (`internal/domains/aliases.go`, `internal/registry`)

- Table `regional_domains(host TEXT PRIMARY KEY, target TEXT NOT NULL
  DEFAULT '', account, app, region, created_at)`, created like
  `route_aliases` (`registry.go:760-765`), wholly pass-owned, hashed by
  `Fingerprint` so the edge reloads, with list, upsert and delete on the
  remote registry too. `region` is the deriving box's region (D5).
- The shared predicate, `release.RegionalTarget(rt registry.Route, account,
  app, region string) bool`, in `internal/release` beside `RouteAccount`
  (`adopt.go:1363`), which it uses. `internal/release` already imports
  `internal/registry`, and both `internal/domains` and `internal/edge`
  import `internal/release`, so neither gains a cycle. True only when:
  `rt.Status == "ready"`; `RouteAccount(rt) == account` and
  `rt.App == app`; `rt.Kind` is `""` or `"instance"`; `rt.Provisioned`;
  not `IsSidecar()`; not `Replica`; not fleet-placed
  (`registry.FleetPlacement(rt.Region)`); `rt.Tunnel == ""`;
  `rt.Socket != ""`; `rt.Region == region`.
- `ReconcileAliasesReport` takes the box's region, passed by
  `aliasPassReporting` (`internal/host/agent.go:1172`). In the claims loop,
  right after the `Pending` skip (`aliases.go:400`), a regional claim is
  handled and `continue`s: the plain-alias, paths and instance catch-all
  halves never see it.
- `t := PlacementFor(boxRegion)` stays only if
  `release.RegionalTarget(byHost[t], c.Account, c.App, boxRegion)`;
  otherwise `t = ""`. Desired rows: `host -> t`, and `*.host -> t` with
  `Wildcard && Catchall`, each carrying the claim's account and app and
  `boxRegion`. Every box writes rows for every regional claim. A `Wildcard`
  regional claim derives its `wildcard_domains` row only where `t != ""`
  (same per-box cap of 32). (rev 5, ruling 6) `Wildcard` and `Catchall`
  never change on a regional claim, so the set of keys a claim desires is
  fixed from its creation: a box's first derivation of a catch-all claim
  writes `host` and `*.host` together, and no later pass adds or removes
  the star. A box holding the apex row of a catch-all claim holds its star
  row too. (rev 5.1, ruling 7) A claim's rows are written as one set, in one SQLite transaction on the local or remote registry (`ReplaceRegionalSet`), so a failed write leaves the claim's previous rows exactly as they were and the pass incomplete: a box whose write failed has not derived the claim (§10.5).
- Undesired rows are deleted, except rows whose claim is listed but
  unreadable this pass (dropped, not not-found): they stay as they were and
  the pass reports incomplete (the `deriveInstanceAliases` rule). A kept row
  is a hostname and the identity it was judged with, nothing more: `Reload`
  judges it again (§7.3).
- A real route of the same name on this box: the row is still written, and
  (rev 4, ruling 5b) `Reload` gives that key a deny entry over the route,
  logged (§7.3); unlike an alias, a regional row is never shadowed. §6.2,
  §6.3 and `carlos add` (§7.3) keep such a route from being created.

### 7.3 Edge (`internal/edge/edge.go`)

- `upstream` (413-456) gains `regional` (`regionalServe` or
  `regionalDeny`) and `regionalKey` (the row's host, a bounded log key).
- `Reload`, after the alias fold (1067-1084), reads `ListRegional` (an
  error aborts the reload, as every registry read there does). For each
  row: (rev 4, ruling 5b) if `m[row.Host]` is a route entry (present, not
  `alias`), the regional row beats it: the key gets a **deny** entry, for
  the apex and the star alike, and `e.logThrottled("regional-over-route
  "+row.Host, …)` (`edge.go:1193`: the first occurrence and every 300th,
  one counter per key, and the keys are bounded by the regional rows)
  names the host. The route's registry row is untouched; only its key in
  the upstream map is taken, so a request for X, or for a name the star
  `*.X` matches, never reaches the route's upstream, TCP or socket.
  Otherwise the entry is **serve** only if all hold:
  `row.Target != ""`; the route `rt` for `row.Target` is in the `routes`
  slice this same `Reload` read (714); `release.RegionalTarget(rt,
  row.Account, row.App, row.Region)`; `up := m[row.Target]` is present and
  is neither `alias`, `platformAlias` nor `viaTunnel`. A serve entry is a
  copy of `up` with `paths = nil`, `alias = true`, `platformAlias = false`,
  `regional = regionalServe`. Anything else is a **deny** entry (zero
  route, nil proxy, `regional = regionalDeny`). The entry replaces any alias
  entry of the same key: a stale alias row never outranks a regional row.
  Because every route change moves `Fingerprint` and reloads, the recheck
  runs on the routes being served, whether the claim is readable or not
  (R2 P1-4).
- No path map. A serve entry never inherits the target's `paths`, which
  the path fold (1009-1025) put on `m[row.Target]`. `lookupUpstreamPath`
  returns early for a regional entry (its `up.paths == nil` test at 1448
  becomes `up.paths == nil || up.regional != 0`), so the entry
  `regionalGate` sees is always the Host's own, before any path is
  selected. The login re-resolution (1790) calls the same function and gets
  the same entry back. A prefixed request, hopped or not, is judged as the
  regional host and never reaches an unmarked upstream.
- `regionalGate(w, r, host, up, ok, hopped)`: not ok or not regional, no-op.
  A star match (`!servesExactly(host)`), not hopped, for which
  `ExactHome(host)` names another box: no-op, so arm 1 serves that distinct
  exact name, which is never regional (§7.1). A hop: 503, serve or deny.
  Deny: 503. Serve: no-op, then the normal path (gate, meter, cache, wake,
  upgrades) on the target's upstream. Door callers get the same answers.
- The 503 has `Retry-After: 2`, as `staleHopRefusal`, and a log throttled
  by `regionalKey`.
- (rev 4, ruling 5b) `carlos add` (`runAdd`, `cli.go:158`) refuses a host
  a regional claim holds, right after `addRail` (`cli.go:180`) and before
  the registry is opened: for a host `X`, the claim at `X`; for a host
  `*.Y`, the claim at `Y`. It refuses when that claim is regional
  (`Regional()`), and for `*.Y` whether or not the claim has `Catchall`,
  as the PUT tests the star (§6.2 step 6); (rev 5) ruling 6 leaves no
  later capability flip, and the refusal stays because a route at `*.Y`
  under a regional claim has no use. How it reads: one `domains.GetClaim` of
  that key (claims are keyed by host, `ClaimKey`, so one object answers,
  no listing), through the store `deploymentReadSeam` returns
  (`cli.go:2004`): the deployment bucket from `CARLOS_DEPLOYMENT_BUCKET`
  with the default AWS credential chain, which on a box is its instance
  role, the role its alias pass lists `domains/` with; or
  `CARLOS_DEPLOYMENT_DIR`. It is the seam the same verb's nested-layout
  and daemon checks already use (`cli.go:241, 289`). When it cannot read:
  the seam gives no store (the variables unset, as in a root shell that
  has not loaded `host.env`, or no `CARLOS_RELEASE_PUBKEY`), or the GET
  fails other than not-found, it prints one line saying the check was
  skipped and proceeds, as those checks proceed on "no store". That is
  safe because a route at X or `*.X` never serves on a current binary
  that holds the regional row: `Reload` denies the key above. Every box
  derives the row on its first alias pass after the claim's creation
  (§7.2), and the row persists, so the only current box without it is one
  whose claim listing has failed on every pass since, the bucket-unreadable
  box §10.5 already bounds. (rev 5, ruling 6) For `*.X` the same holds,
  which R4 P1 showed rev 4 could not claim: a catch-all regional claim had
  `Catchall` from its creation, so a box that derived the apex derived the
  star in the same pass (§7.2), and a box without the star row has never
  read the claim, the apex's class. The case R4 P1 built, a box that
  derived the apex while `Catchall` was off and serves a hand `*.X` route
  until it reads the change, needs a change that no writer makes. The
  refusal saves an operator a route that would only 503.

### 7.4 Precedence

`lookupIn` is unchanged: exact first, then the one-label star. A local exact
route or alias beats a regional star; another box's exact name beats a local
regional star (arm 1); a regional exact entry beats any local star above it.
A regional apex cannot collide with another claim (one claim per host); a
real route of that name is refused at the PUT and at instance create, and
the GET reports `route-collision` if one appears anyway (§8). (rev 4,
ruling 5b) "Beats" above is between different keys. At the same key a
regional row beats a real route, apex and star alike: `Reload` makes the key
a deny entry (§7.3). So a hand route at `*.X` never answers a name under a
regional catch-all, and a route at X never answers X.

### 7.5 Restart, unreadable claim, rollback, mode change

- Restart: rows persist in SQLite; the first `Reload` (at construction,
  `edge.go:479`) judges each row against the routes it reads (§7.3).
- Fresh box, empty registry: a miss, and no dial target exists (§7.1,
  §6.7): the unknown-host answer.
- Unreadable claim: rows kept (§7.2) and rechecked at every reload. Detach:
  rows deleted on every box.
- One box rolled back below the floor: it skips the claim and ignores the
  table. It holds no ordinary row for the name (§10.4), so it answers
  unknown host and publishes nothing; other boxes are unaffected. On
  re-upgrade its next pass reconciles the table.
- No mode change in place (D9). Detach removes the regional rows on each
  box's next pass; until then those boxes answer 503 for the name, which is
  no longer regional.

## 8. Addresses (ruling 1) and readiness

The GET makes one edges read (`edgesfile.ReadSnapshot`) and one heartbeat
load (`status.LoadBoxesComplete`), joined as `edgesfile.JoinLive` joins
them. A placement's serving boxes are the fresh boxes whose file `placement`
equals the region code and whose `hosts` holds the target under role
`home`. A box counts when its heartbeat release is at or above the floor
and its `eip` is nonempty; `ready` means at least one counts. `boxes` lists
each with `eip`, the file's `region` as `aws_region` (the key
`apiregions.go` uses) and release. No region's readiness stands in for
another's.

Three conditions apply to every region at once, for a regional claim:

- `evidence-incomplete`: the snapshot is not `EvidenceComplete()`, or
  (rev 4, ruling 5a) a fresh box's latest heartbeat has no `metrics` or
  does not say its alias read succeeded (`metrics.aliases_read` false or
  absent, below).
- `route-collision`: a fresh file publishes the host or `*.<host>` under
  role `home` without the alias mark.
- `settling`: a fresh box's latest heartbeat was generated before the
  claim's `created_at`, or lists the host or `*.<host>` in
  `Metrics.Aliases`, or a fresh file publishes either under role `home` as
  an alias. This is the end of the never-served rule (§6.2): the member
  points DNS once every fresh box has reported after creation with no
  ordinary row for the name. It costs at most one `SnapshotPeriod` (5
  minutes, `status/fleet.go:120`) after creation. It compares box clocks
  with the console's; NTP skew is far below the period.

Limits, stated not solved: a box under region HA publishes its own current
public address, and none once the region's EIP has moved to the load
balancer (`internal/host/awsaddr.go:12-17`, A1-12), so that region shows
`no-address`. A replaced box has a new EIP, which the GET shows.

(rev 4, ruling 5a) The alias read is reported, not assumed. Rev 3 stated
a limit here: a heartbeat whose alias read failed omits the map
(`agent.go:4480-4482` logs and leaves it nil), which read as no rows, while
the edges file omits an alias whose DNS reading is not `pointing`
(`internal/host/edgesfile.go:648`). That limit is gone:

- Field. `status.BoxMetrics.AliasesRead bool`, JSON key `aliases_read`,
  `omitempty`, beside `Aliases` (`internal/status/snapshot.go:641`), and
  `status.Probes.AliasesRead bool` beside `Probes.Aliases` (`:150`).
- Set. `statusTick` (`internal/host/agent.go:4480-4484`) sets
  `p.AliasesRead = true` in the branch where `reg.ListAliases()` returned
  no error, together with `p.Aliases`; the error branch leaves it false.
  Every box's heartbeat goes through it (a group box's too:
  `groupStatusTick`, `boxreference.go:124`, calls it).
- Carried. `CollectBox` copies `p.AliasesRead` into `Metrics.AliasesRead`
  and adds `p.AliasesRead` to the condition that attaches `Metrics`
  (`snapshot.go:1119`), so a box whose only known fact is a successful
  read with no rows still publishes `"metrics":{"aliases_read":true}`.
  `BuildFleet` never copies `Metrics`, so the public feed is unchanged.
  `loadBoxesReport` (`status/fleet.go:303`) decodes it like any field.
- Read. Evidence that a fresh box holds no ordinary row needs
  `b.Metrics != nil && b.Metrics.AliasesRead`. False, and absent (a
  failed read omits the key; a binary that predates the field never
  writes it; both decode to false), are incomplete evidence: the PUT
  refuses at the barrier (§10.3) and the GET reports
  `evidence-incomplete`. A box that fails the read every tick holds every
  regional PUT at 503 until it reads again, as an unreadable heartbeat
  does today.

## 9. TLS

- Apex: every box holds an entry (serve or deny), so `Allowed`
  (`edge.go:1291`) admits it on the housekeeper too, and the warm
  (`certwarm.go:718`) orders it after its DNS gate (every answer in the edge
  set). The CA's HTTP-01 request reaches whichever box DNS names, which
  answers through the existing read-through. No edges-file change.
- Catch-all: the existing delegated DNS-01 wildcard. Target boxes derive the
  `wildcard_domains` row and publish the parent cert-only (§7.1); every box
  loads the mirrored PEM through `WildcardParents`. `Allowed` refuses `*.`
  keys and invented one-label names, so they drive no orders.
- No new issuance authority: entries exist only for verified claims.

## 10. Floor (ruling 2)

### 10.1 Constant

`release.RegionalDomainsFloor` in `internal/release/layoutintent.go`, beside
`RootfsLifecycleFloor` (230); `RegionalFloorAllows(installed, candidate)`
shaped like `RootfsFloorAllows` (262); `RegionalFloorOverrideFlag =
"allow-below-regional-floor"`. The value is assigned at the end of the
build: v0.31.0 unless main has moved. Pinned by
`TestRegionalDomainsFloorIsPinned`.

### 10.2 Promotion gate (console)

`regionalFloorJudge` beside `rootfsFloorJudge` (`rootfsfloor.go:62`), called
wherever the rootfs floor is: the door's preflight
(`apisystemupdate.go:424`), promotion (`hostactivation.go:204`) and
rollback (`hostactivation.go:259`). Both judges run on the one pointer
read, so the returned ETag covers exactly what was judged. The claims are
read only when `RegionalFloorAllows` is false (installed at or above the
floor, candidate below it or unparseable); it applies only while a regional
claim exists, read through `s.claims.ListWithUnread`: a listing error
refuses, and an unread claim counts as regional. The override
(`allow_below_regional_floor` on system update and rollback; CLI flags at
`system.go:295,576`) is logged.

### 10.3 Activation barrier

`regionalReadyRefusal(boxes, complete)` on every PUT, mirroring
`rootfsReadyRefusal` (`rootfs.go:188`) but judging the heartbeats the PUT
already loaded (§6.2 step 5) instead of loading its own. An error,
incomplete evidence or no fresh box: 503. A fresh box below the floor (a
missing or unparseable release counts as below): 409 naming the first by
label, with its release. (rev 4, ruling 5a) Then, with every fresh box at
or above the floor: a fresh box whose heartbeat does not say its alias read
succeeded (`metrics.aliases_read` false or absent, §8): 503, as other
incomplete evidence, nothing written. The floor test runs first so that a
box on a binary that predates the field, which never sends it, is named by
the 409. Steps 6 and 7 only refuse, so the PUT admits nothing until both
pass, and step 6's alias-row test passing on a failed read admits nothing.
Every
platform box counts, not one region: every
edge must hold the deny entry. Fleet boxes are out: a fleet-placed target is
refused, and an old fleet box fails closed through schema 2.

### 10.4 What escapes the floor, and why that is safe

The override, the update gate's automatic `.prev` restore and a hand-run
apply each put an old binary on a box that was fresh when the claim was
created. That old binary cannot read the claim and ignores the table. It
also holds no ordinary row for a regional name: the PUT refused while any
fresh box listed or published one (§6.2), and none can be created since
(§6.2 "why it holds afterwards", §6.7). So it misses the name, dials
nothing (no box publishes it or a covering key), and fails closed. While a
schema-2 claim exists, its alias pass reports incomplete on every pass
(`relevantDropped`, `aliases.go:305-341`), which withholds its asset-cache
blocks until it is upgraded.

### 10.5 Limit: a stale box on an old binary

The case. A box is offline (no fresh heartbeat) when the regional claim is
created. Before that, it held an ordinary row for the name: an alias row
from an earlier claim on the same host, detached since, or a `*.<parent>`
row from a catch-all turned off since. It returns running a binary below
the floor.

Why the floor does not reach it. The barrier and the PUT's evidence count
fresh boxes only, so an offline box contributes nothing, and nothing can
refuse a box for being absent without refusing every deployment that has
one. The promotion gate stops the channel moving below the floor; it does
not change a binary already installed on a box that was not running. On
return, `New` reloads (`edge.go:479`) and serves persisted `route_aliases`
rows (1067-1084) before any pass; the old binary skips the schema-2 claim,
and a pass whose claim listing fails returns before cleanup
(`aliases.go:369`). Its edges file may republish the row
(`internal/host/edgesfile.go:641-678`, only while its DNS reading is
`pointing`).

The bound. The box serves the name only from an instance on itself, for
requests that reach it. A cross-region path needs a box with no regional
entry to backhaul to it: a current box with the entry answers the name by
exact precedence and never backhauls it (§7.4), and refuses hops for it, so
only a box without the entry yet (an empty registry, or a current box
before its first pass since the claim was created) or another stale old box
can. It ends at whichever comes first: the old binary's first successful
alias pass, which deletes the row because no claim desires it
(`aliases.go:686-692`), or the box's first adoption, which moves it to the
channel head, at or above the floor while the claim exists. In practice
seconds to minutes; at worst, as long as the box can neither list claims
nor adopt, which is a box that cannot read its bucket. A fleet box (not
counted by the barrier, §10.3) is in the same class. A root
`carlos add '*.<parent>'` on a box after the PUT is a route, which no alias
pass deletes: a current binary outranks it by exact precedence, so it
matters only on an old binary and ends at that box's first adoption.
(rev 4, ruling 5b) A root route at the regional claim's own key, X or
`*.X`, is refused by a current `carlos add` that can read the claim and
is a deny entry on every current binary holding the row (§7.3), so it
matters only on an old binary (which ignores the table) or a box that has
not successfully derived the claim: its claims unreadable since creation,
or (rev 5.2, ruling 7) its per-claim set write failing, which writes
neither row (§7.2). (rev 5, ruling 6) For a box that has successfully
derived the claim, this holds for the star as for the apex, because a
regional claim's capabilities are fixed at creation and its rows are
written as one set (§7.2): no current box that has successfully derived
the claim lacks a `*.X` row the claim desires. Changing capabilities is a
detach and a fresh PUT, which makes a new claim. A box that holds rows
kept from the old claim (listed but unreadable, §7.2) and has not derived
the new one is in the same class. (rev 5.2) The end of this class, for
every case in it: a restart or an adoption reloads the rows the box
already holds (§7.5), and `Reload` judges only those rows, so neither can
add a key the claim desires and the box lacks. The residual ends when a
successful derivation installs the claim's rows, or when the conflicting
route is removed; adoption alone is insufficient.

## 11. Request budget

No new per-box polling and no new objects. Per box per pass: zero new
requests; a regional claim is one more key in the `domains/` ListMod every
box already makes, read once per change. Edges files are byte-identical;
(rev 4) each heartbeat gains one key, `aliases_read` (§8), in the object it
already writes. With B the edges files listed, H the heartbeats listed (at
most 200, `status/fleet.go:217`), R the app's instance records, and (rev 4)
A the deployment's accounts and K their apps:

| Act | Reads | Writes |
|---|---|---|
| PUT (rev 4, recounted for R3 P2-1 and P2-2) | (1) claim GET with ETag (step 4). (2) Overlap GETs (§6.7): `domains/*.X.json` always, plus `domains/P.json` and `domains/*.P.json` when P has an interior dot: 1 or 3. (3) Binding records (step 3): 1 LIST + R bodies, as `listRecords` makes them (plus each record's lifetime slot when lifetimes are on). (4) Declared-ownership walk (step 5): 1 LIST of `accounts/` + A manifest GETs, then 1 ListDirs of `apps/` + A ListDirs + K LISTs of `instances/`, keys only, no record bodies (on a store without bucket ListDirs, `listAppSubtree`'s fallback: the `apps/` listing). (5) One snapshot: edges 1 LIST + B GETs, heartbeats 1 ListMod (or LIST) + H GETs; collision, never-served, overlap, `aliases_read`, barrier and the response all read it. (6) On create, one DNS TXT lookup. (7) (rev 5, R4 P2-1) `PendingForHost`: one query on the console's own SQLite, no bucket request. (8) (rev 5, ruling 6) On create with `wildcard`: one DNS CNAME lookup (the enabling gate's); with `catchall`: the descendant scan, one `domains/` ListMod through `s.claims` plus a GET per key whose mod time moved (cold cache: one per claim). Nothing else: no `heldElsewhere`, so no `DeploymentRoutes` fold, no `ForeignInstanceCatchall` GET and no catch-all app's records; `customDomainRefusal` reads the console's own database. (9) (rev 5.3) The barrier's channel check: one system pointer GET per distinct channel the fresh heartbeats follow (stable, canary, a sub-channel such as `canary/paul`): one per distinct channel fresh boxes follow, at most the number of fresh boxes, under `regionalMu` | claim PUT and the existing serial bump, only when bytes change |
| GET | claim GET; one snapshot as above | none |
| `Catchall` turned on; instance catch-all attach | as today, plus one `domains/` ListMod through `s.claims`, and a GET per key whose mod time moved (cold cache: one per claim in the deployment) | as today |
| (rev 5) A capability write on a regional claim | the claim GET the door already makes (`apidomains.go:669`), then `SetClaimCapabilities`' own claim GET only for the same values; refused changes make no DNS lookup | none |
| Instance create | as today (`hostClaimHolder` already reads the claim), (rev 4) plus one claim GET for the recheck under the host exclusion (§6.3) | as today |
| `carlos add` on a box (rev 4) | 0 or 1 claim GET per run (§7.3); no polling | as today |
| System update crossing the floor | door preflight: one ListMod through `s.claims` (+ GETs as above); promotion: another; (rev 5.3) without the override and with no regional claim found, one more under `regionalMu` just before the pointer write | as today |
| Rollback crossing the floor | one ListMod (+ GETs as above); (rev 5.3) without the override and with no regional claim found, one more under `regionalMu` just before the pointer write; a retry that meets its own unpublished reservation: one pointer GET, then that ListMod when it crosses | as today |
| Update or rollback not crossing the floor | none | as today |

## 12. Provider boundary

The core reads `eip`, `region` and `placement` from edges files, which each
box writes from its address source (the IMDS adapter, or `CARLOS_PUBLIC_IP`
in host.env), and releases and alias rows from heartbeats. No AWS SDK call,
no read of `infra/`, no DNS change. `aws_region` is relayed as published, as
`apiregions.go` does. DNS is the member's.

## 13. Witnesses

Production wiring throughout: the real edge, registry, reconcile pass,
edges-file writer, home-map fold and console server; listeners on 127.0.0.1.

- W1 `TestRegionalNameNeverLeavesItsRegion`. Box A (home, named ie) and box
  B (uk) on one DirStore bucket, each with a counting target (Tie, Tuk);
  `shop.example.com` regional with a catch-all. Hooks count `backhaulTo`
  dials, far asset fills and dial targets returned by `Home` and
  `ExactHome`. (a) GET and POST to `shop.example.com` and
  `alice.shop.example.com`: at A only Tie moves, at B only Tuk. (b) Tuk not
  ready, then removed: B answers 503, zero dials and fills, Tie unchanged.
  (c) B's home map seeded with an old-binary-shaped A file naming
  `shop.example.com` and `*.shop.example.com` as `home`: still 503, zero
  dials. (d) A correctly signed hop to A for both names: 503, Tie
  unchanged. (e) B restarted from the same registry with the claim
  unreadable: still 503. A fresh B (empty registry) with (c)'s map dials A,
  and A refuses: Tie unchanged. (f) A's registry carries a `route_paths`
  row on Tie's host (`api` to Tother, a ready route of the same account on
  A): `GET shop.example.com/api/x` at A moves Tie, never Tother, and a
  login POST with `next=/api/x` resolves to the regional entry. (g) A
  signed hop to A for `shop.example.com/api/x`: 503, Tie and Tother
  unchanged. (h) A fresh B (empty registry) whose home map holds an
  old-binary-shaped file publishing `*.example.com` as `home` on A dials A
  for `shop.example.com`, and A refuses: Tie unchanged. (rev 4, ruling 5b)
  (i) The exact-key collision on a current binary: B's registry gets a
  hand route at `*.shop.example.com` with `Addr` a counting TCP backend
  (the row `carlos add` writes when it cannot read the claim), and a hand
  route at `shop.example.com` the same way; after B reloads,
  `alice.shop.example.com` and `shop.example.com` at B answer 503 with
  zero accepts on the backend, zero dials and fills, Tuk unchanged, and
  B's log names each host once.
  (rev 4, R3 P2-3) Path-map assertion, direct: after A reloads with (f)'s
  row, A's upstream map has `paths == nil` on the `shop.example.com` entry
  while Tie's own entry still carries the `api` prefix.
  Mutation check: with the `regionalGate` call removed, (c) records a dial
  or (d) moves Tie; (rev 4) with both the serve entry keeping its target's
  path map and `lookupUpstreamPath`'s regional early return removed (the
  1448 test back to `up.paths == nil`), (g)'s signed hop, still through
  production wiring, moves Tother (the kept map alone fails the direct
  assertion; the early return alone is redundant while the map is nil, so
  (g) stays 503); with `Reload`'s rev 3 "route
  wins" branch restored, (i) records an accept. Each watched to fail once,
  noted in the task's review notes.
- W2 `TestEdgesFileNeverPublishesRegionalNames`: a box serving a bound
  target publishes the target host; never the apex under any role; never
  `*.apex` under role `home`; and, with `Wildcard`, `*.apex` as the
  cert-only `wildcard` entry, which must be present.
- W3 derivation: no `route_aliases` or `route_paths` row from a regional
  claim; a row on every box; a target only where `RegionalTarget` holds; an
  unreadable claim keeps rows; detach deletes them; an instance catch-all
  under a regional parent derives nothing.
- W4 scope: `inScopeClaim` refuses a regional claim; a team credential
  scoped to a bound instance gets not-found bytes on DELETE.
- W5 PUT: unknown and foreign targets give identical bytes; region mismatch;
  replica, fleet, static and sidecar targets; platform hostname; service
  credential; CAS conflict; an unchanged write bumps no serial. Claim
  states: no claim creates; own pending is replaced; own verified schema 1
  (alias, and first route) 409s; proof on and no TXT gives 409 with
  `verify` and writes nothing. Evidence: an already-owned regional claim
  with a real route at the host, and at `*.<host>`, published by another
  box: 409 (no owner exemption); a heartbeat listing the host as an alias
  row: 409; one edges file unreadable, one heartbeat unreadable, a fresh
  heartbeat with no edges file, a fresh heartbeat with no `metrics`: 503
  and nothing written. Overlap: a parent claim with `Catchall`; an
  instance catch-all `*.<parent>`; an instance catch-all `*.<host>`; a
  file publishing `*.<parent>` as `home`; a heartbeat listing
  `*.<parent>`: 409 each; an unreadable parent claim: 503. (rev 4) Declared
  ownership (R3 P2-1): an instance record at the host, committed and not
  yet provisioned (no route on any box, nothing in any edges file), under
  another account, and again under the caller's own app: 409 each; an
  account manifest that will not read during the walk: 503 and nothing
  written. Two-label apex (R3 P2-4): a PUT for `example.com` makes the
  `domains/*.example.com.json` GET and not the two at `com`; an instance
  catch-all claim at `*.example.com` in any state, and an object there that
  does not parse: 409 each; a GET error there: 503. (rev 5, ruling 6)
  Capabilities at creation: a create with `wildcard` and `catchall` writes
  both true, and one with neither writes both false; `catchall` without
  `wildcard`: 422, nothing written; `wildcard` with no delegation zone, or
  with no delegating `_acme-challenge` CNAME: 422, nothing written; a
  create with `catchall` while a claim `<label>.<host>` is regional, or
  listed but unread: 409, and a failed listing 503.
- W6 wire: today's reader skips a schema-2 body; schema 1 round-trips
  byte-stable; `SetClaimCapabilities` keeps schema and list on a schema-1
  claim, and (rev 5) on a regional claim writes nothing (W14); attach naming
  a bound host is a no-op and another route 409s; a first-route attach on a
  regional host 409s with no record written.
- W7 floor, mirroring `rootfsfloor_test.go`, `rootfs_test.go:317` and
  `layoutintent_test.go:143,157`: `TestRegionalFloorAllows`,
  `TestRegionalFloorRefusesBeforeReservation`,
  `TestRegionalFloorLeavesAChannelAloneWithoutRegionalClaims`,
  `TestRegionalFloorLeavesAChannelBelowItAlone`,
  `TestRegionalFloorOverrideIsPartOfTheRequest`,
  `TestRegionalFloorBindsTheJudgedPointer`,
  `TestRegionalFloorUnreservedRollbackKeepsTheOverride`,
  `TestRegionalFloorCountsAnUnreadClaim`,
  `TestRegionalFloorReadsNoClaimsWhenNotCrossing`,
  `TestSystemDoorsRefuseBelowTheRegionalFloor`, and
  `TestPlacementsRefusesWithABoxBelowTheFloor` (409 names the box; a missing
  release counts as below; incomplete heartbeats 503; a stale box ignored).
- W8 GET: ready only from a fresh box in that region, at the floor,
  publishing the target and an EIP; one ready region never makes another
  ready; incomplete evidence makes none ready; a fresh heartbeat older than
  `created_at`, or listing the host as an alias row, gives `settling`
  everywhere; a published real route at the host gives `route-collision`.
  (rev 4) A fresh heartbeat with `aliases_read` false, and one without the
  key, give `evidence-incomplete` everywhere.
- W9 TLS: `Allowed` is true for the apex on a box with only a deny entry,
  false for `*.apex` and an invented one-label name; the housekeeper's warm
  set includes the apex.
- W10 `TestRegionalEntryRechecksItsTarget`: A serves `shop.example.com`
  from Tie; the claim's GET then fails, so the pass keeps the row. Each leg
  rewrites Tie's route row and reloads, and expects 503 with Tie unchanged:
  (a) another account's route at Tie's host; (b) `Tunnel` set; (c) fleet
  placement; (d) another region; (e) `Replica`; (f) `Socket` empty with an
  addr. Restoring the row serves again. Mutation check: with
  `RegionalTarget` replaced by a presence test in `Reload`, (a) serves.
- W11 `TestCatchallRefusedOverARegionalName`: with `shop.example.com`
  regional, turning `Catchall` on for `example.com` 409s; with a claim
  under `example.com` listed but unread, it refuses; a failed listing 503s;
  instance catch-all attach on `*.example.com` and on `*.shop.example.com`
  409s from the API and browser doors; instance create at
  `shop.example.com` by the claim's own app 409s. (rev 4, R3 P2-1) The
  concurrent create, with lifetimes off and on: a hook holds an instance
  create at `shop.example.com` after its first claim check (no claim yet)
  and before its record write; the PUT runs to completion; the create then
  resumes and 409s at the recheck with no record written. Reversed: the
  hook holds the create inside the host exclusion after its record write;
  the PUT blocks on the exclusion, then 409s on the walk with no claim
  written. Lock-order checker (`lifetimeLockHook`) clean in both.
  (rev 5, R4 P2-1) A failed record write followed by recovery, lifetimes
  on: a hook fails the record write of an instance create at
  `shop.example.com` after `BeginAllocation`, so the create returns with
  the allocation pending and no record at the host. A regional PUT for
  `shop.example.com`: 409 with the attach door's neutral bytes, no claim
  written. Recovery (`recoverLifetimes`) then runs and writes the record;
  the same PUT again: 409, now on the walk, no claim written. With
  `PendingForHost` made to fail: 503, nothing written. And the recheck's
  place: with the regional claim written first, an instance create at the
  host 409s at the recheck and leaves `PendingForHost` at 0, and a
  recovery run afterwards writes no record. Mutation check: with the
  pending test removed, the first PUT writes the claim and recovery then
  writes the colliding record; with the recheck moved after
  `BeginAllocation`, the last leg's recovery writes a record.
- W12 (rev 4, ruling 5b) `TestAddRefusesARegionalHost`: with a DirStore
  holding the regional claim on `shop.example.com` (no `Catchall`) and
  `CARLOS_DEPLOYMENT_DIR` and `CARLOS_RELEASE_PUBKEY` set, `carlos add`
  refuses `shop.example.com` and `*.shop.example.com` and writes no row;
  it adds `alice.shop.example.com` and `*.example.com`. With the
  variables unset, and with the claim object unreadable, it prints the
  skipped-check line and adds the row, which W1 leg (i) shows is denied.
- W13 (rev 4, ruling 5a) `TestFailedAliasReadIsIncompleteEvidence`,
  through the real `statusTick`, `CollectBox`, heartbeat store and console
  server: box B, current, holds a retained `route_aliases` row for
  `shop.example.com` whose DNS status is not `pointing` (so B's edges file
  omits it) and an alias read made to fail. B's heartbeat names a current
  release and has no `aliases_read`. A regional PUT for
  `shop.example.com`: 503, nothing written. With the read healthy the same
  PUT 409s on the listed row. With the claim written directly to the
  store, and B still holding the row, its read failing, reporting after
  `created_at`: the GET gives `evidence-incomplete`, never ready. A heartbeat decoded from a pre-field
  binary's JSON (no key) is judged the same as a failed read. Mutation
  check: with `aliases_read` ignored by the barrier, the first PUT writes
  the claim.
- W14 (rev 5, ruling 6) `TestRegionalClaimCapabilitiesAreFixed`, through
  the real console server and DirStore: two regional claims made by the
  PUT, `shop.example.com` with neither capability and `shop2.example.com`
  with both, a counting resolver behind `delegationCNAMEDelegated`. Every
  change is refused, both directions, at every writer: (a) the attach door
  naming a bound host, with `wildcard:true` and with `wildcard:true,
  catchall:true` for the first (on), and with `catchall:false` and with
  `wildcard:false` (the cascade) for the second (off): 409 with
  `ErrRegionalClaim`'s text, zero CNAME lookups, no `wildFail` count;
  (b) the PUT update naming the same changes: 409; (c)
  `domains.SetClaimCapabilities` called directly with each changed pair:
  `ErrRegionalClaim`. After every refusal the claim object's bytes and
  ETag are unchanged, the serial has not moved and no audit row is
  written. The same values through each of (a), (b) and (c): accepted
  (200, or `false, nil`), nothing written, no serial bump, no audit. The
  route-less own-claim branch (`apidomains.go:504`) is shown unreachable
  for a regional claim (its `Route` is never empty). Mutation check: with
  `SetClaimCapabilities`' regional refusal removed, (c) writes; with the
  door's early refusal removed, (a) makes a CNAME lookup for the first
  claim before `SetClaimCapabilities` refuses. Each watched to fail once.

Locally, only touched packages with `-run`; CI runs the full gate.

## 14. Census expectation

Likely in the root binary's scope (`go list -deps .`): `internal/edge`
(`Reload`, `regionalGate`, `lookupUpstreamPath`), `internal/domains` (claim
shape, derivation, instance catch-all parent rule), `internal/registry`
(table, fingerprint, remote methods), `internal/release` (floor constant,
`RegionalTarget`), `internal/host` (the region into the alias pass; rev 4:
`statusTick` sets `aliases_read`), `internal/status` (rev 4: the
`AliasesRead` probe and metrics field, which rev 3 expected not to
change), and the root package (`domains_cli.go`, `system.go`; rev 4:
`cli.go`'s `carlos add` claim check, which reads the bucket object
`domains/<host>.json` through the existing deployment-store seam, not a
local path). `internal/provision` gains `RecordHostDeclared`, called only
by the console. `internal/edgesfile` should not
change; `internal/console` is out of scope. No
new root read of an agent- or tenant-writable path is intended; the reviewer
decides each class (AGENTS.md "The census").

## 15. Build order

1. The GET and the CLI read, for every existing alias claim: region, serving
   box, EIP. The first change anyone can see (rule 6).
2. Claim shape, the reader audit, writer rules (§6.3, instance create
   included; rev 5: the recheck before `BeginAllocation`, and the
   capability refusal in `SetClaimCapabilities` and `setDomainCapabilities`),
   team scope (§6.4). W4, W6.
3. `release.RegionalTarget`, `regional_domains` and the derivation, with
   the instance catch-all parent rule; (rev 4) the heartbeat's
   `aliases_read`. W2, W3.
4. Edge entries, the recheck, no path map and `regionalGate`; (rev 4) the
   deny over a real route at the same key and `carlos add`'s claim check.
   W1 with its mutation checks, W9, W10, W12. Its own Astra review
   (routing, backhaul, certificates; rule 3).
5. PUT door with the never-served and overlap evidence, (rev 4) the
   declared-ownership walk and instance create's recheck under the host
   exclusion, the reverse-door scans, activation barrier, CLI write, GET
   readiness; (rev 5) the `PendingForHost` refusal, and capabilities at
   creation with their enabling gate and descendant scan. W5, W8, W11, W13,
   (rev 5) W14 (its claims are made by the PUT), the barrier half of W7.
6. Promotion floor and override flags. W7.
7. Copy deck (help, refusals, docs page) and its Luna pass;
   `docs/site/cli.md`; assign the floor constant; census.

The branch merges once, after the whole-branch review.

## 16. Out of scope

The #447 consumer's migration (relay to socket instances, H24, DNS);
same-region proxy or failover; several instances per region; replica wording
and semantics (#447 ask 4: placements use ordinary instances, so no replica
rule changes); paths on regional names; static, TCP, fleet, sidecar, tunnel
and replica targets; converting a claim between modes in place; publishing a
region HA load balancer's address; automatic DNS; far asset cache and purge
for regional names; refusing delete or move of a bound instance; refusing a
root hand route on a box, (rev 4) beyond `carlos add`'s check of a regional
claim's own keys (§7.3).
