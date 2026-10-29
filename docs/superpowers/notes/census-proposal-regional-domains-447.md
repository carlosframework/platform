# Census approval: regional-domains-447

Ruling `census-ruling-regional-domains-447`. The independent reviewer approves or rejects every change below, 11 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `cli.go` `runAdd` | body | unchanged (21) | #447 Task 6 (W12): after addRail, refuses a host a regional claim holds (log.Fatalf, before appRail and any registry write) through addRegionalCheck: the one new read is a single domains.GetClaim of domains/<host>.json by key (for *.Y the key is Y's; the host lower-cased and canonicalised by NormalizeAliasHost), through the store deploymentReadSeam returns (the deployment bucket, or the DirStore under CARLOS_DEPLOYMENT_DIR, whose path() refuses empty, dot and dot-dot segments), read only, nothing listed; the claim body decides only refuse or proceed (Claim.Regional()); no store, or a read error other than not-found, prints one stderr line and proceeds as before (the edge's Reload denies a regional key whatever the row says); the host is the operator's argument, as before; it only adds a refusal; read sites unchanged (21) |
| `internal/domains/aliases.go` `deriveInstanceAliases` | body | unchanged (28) | #447 Task 2: an instance catch-all whose parent claim is regional is inert (logged once, continue), as one whose parent is not held is; it only narrows what derives; no read added |
| `internal/edge/assetcatch.go` `Edge.serveAssetFar` | body | unchanged (4) | #447 Task 5: one call to observeRegional("asset-fill", host), a test hook that is a nil atomic pointer in production; no read added, no behaviour changed |
| `internal/edge/edge.go` `Edge.ServeHTTP` | body | unchanged (25) | #447 Task 5: straight after lookupUpstreamPath it calls regionalGate (regional.go), which for an entry built from a regional_domains row answers 503 to a hop or a deny entry before any arm that can leave the box (the exact-home backhaul, the far asset catch, the door dial, the miss backhaul), and lets a star match through only to the exact-home arm when ExactHome names another box for that distinct exact name; after the exact-home arm a regional deny entry the arm did not answer is refused (regionalRefuse, 503); refusals only, on the route map the edge already holds; read sites unchanged (25) |
| `internal/host/agent.go` `statusTick` | body | unchanged (4) | #447 Task 7 (ruling 5a): sets p.AliasesRead false, then true only when the existing reg.ListAliases succeeds, so the heartbeat tells no alias rows from a failed read; the caller's value is never trusted; no read added |
| `internal/status/snapshot.go` `CollectBox` | body | unchanged (28) | #447 Task 7: copies Probes.AliasesRead into BoxMetrics.AliasesRead (json aliases_read, omitempty) and counts it in the condition that builds Metrics; the same 28 sites, no read added |
| `internal/registry/registry.go` `Registry.Fingerprint` | sites | +file:Query | #447 Task 4: hashes regional_domains (host, target, account, app, region; created_at not) over the same fresh connection, with a section marker written only when a row exists, so a registry with no regional rows digests as before; the one added site is that SELECT (+file:Query) on the box's own registry database, as carlos; no file path read |
| `internal/registry/registry.go` `Registry.migrate` | sites | +file:Exec, +registry:sql | #447 Task 4: one more CREATE TABLE IF NOT EXISTS regional_domains (host TEXT PRIMARY KEY, target, account, app, region TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL DEFAULT 0), beside wildcard_domains; the added sites are that statement (+file:Exec, +registry:sql), an in-binary literal; additive, no existing statement changed |

Envelopes re-pinned: `.`, `internal/domains`, `internal/edge`, `internal/host`, `internal/provision`, `internal/registry`, `internal/release`, `internal/status`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `cli.go` `runAdd`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1,J4;basis=route-and-input;rev3=census-ruling-rootfs-apps-3;basis=rootfs Plan 3 Task 2: carlos add refuses a host whose existing row has a runtime (refuseAddRootfs) and writes through addWrite (Registry.UpsertUnlessRootfs, which refuses in the same statement if a rootfs row appeared meanwhile); addBeforeWrite is a nil test seam; adds refusals only
- `internal/domains/aliases.go` `deriveInstanceAliases`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-self-serve-moves-1;basis=root-route; the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): rev3=J1's body; a stale body under a retired lifetime no longer makes a label shared, and a label with a record that cannot be judged keeps its existing alias row of the catch-all's own account and app (reading that row's Account and App) only once the derived name has passed every precedence check a derived name answers to (validity, an exact claim, a local real route, a deployment route, the per-box cap), and derives no new one; a report-only conservative keep, never a new route
- `internal/edge/assetcatch.go` `Edge.serveAssetFar`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-edge-asset-cache-3;basis=in the edge inside the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): new (asset cache plan 3 Task 6): the far catch on a box with no route row for the host. It answers from this box's asset store, or fills over the backhaul from the home box under a signed fill assertion (carlos-asset-fill-v1) and stores only an acknowledged response. Its three sites are one synthetic row, registry.Route{Host, Account, App, Kind: instance}, built from the request host and the owner the home box's edges file publishes, passed to the usage meter and to the account throttle (planThrottleAdmit), so a far delivery is metered and throttled under the published owner (drift D8). No registry row is read; nothing local is dialled; no root decision. Since then: runs the hard and probe checks before the store is read, as ServeHTTP runs them (final review F1): edgeguard.Check, a pure in-memory matcher on r.URL.Path and RawQuery, through guardDecide, unless protection is off or the request came over a tunnel; a block is answered with the block page and metered under the synthetic row; a matched request is recorded through observeRecords(rt, false, r, ...) whenever this edge wrote the answer itself: a hit, the block page, a throttle refusal, or any answer written before a hop reached the home (a backhaul refusal, the no-key 503, a failed dial's 502; arrival is seen by an httptrace WroteHeaders hook on the request's context, a callback that reads nothing); a request a hop delivered to the home is judged and recorded there under the home's own mode, as for any backhauled request (fix waves 4 and 5: ordinary-backhaul parity); refusals and forwards write through the counting writer so the record carries the client's status; the one added site is that observeRecords pass of the same synthetic registry.Route{Host, Account, App, Kind: instance} (+whole:Route); no new kind of read
- `internal/edge/edge.go` `Edge.ServeHTTP`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-seeded-instances;basis=the edge inside the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): main's body with the import gate checked after the door's scope and a gated row left out of the response cache; serving only;rev3=census-ruling-edge-request-records;basis=one more call in the observer defer, observeRecords(up.route, ...), passing on the route the defer already holds; no new kind of read;rev3=census-ruling-design-edge-rate-limit-358;basis=calls rateAdmit twice, and an admitted request holds a slot on both paths: on the upgrade path before the activator or proxy (the handshake holds its slot through slotWriter, given back at the first final answer or at the reverse proxy's hijack on a 101, so an open WebSocket is not counted; released by a defer), and on the ordinary path after the response-cache check and before the activator and proxy (an admitted request holds a slot through slotWriter, released by a defer); a refusal is a 429 written there and returns; the upgrade path's comment now names slotWriter as its one wrapper; one comment on the door mark reworded; read sites unchanged (22: main's 21 plus edge-request-records' observeRecords pass of the route), offsets moved; no read added;rev3=census-ruling-plans-4c-box-throttle;basis=calls planThrottleAdmit before the response cache, and on an upgrade trackUpgrade then planUpgradeAdmit (plans 4c, Astra findings 1 and 2); the new reads live in those units (plans-4c-units decision). The same read sites here.;rev3=census-ruling-plans-4d-lapse;basis=calls planDisabledAdmit right after the import gate, passing the final upstream's route and the request host; a turned-off route gets the fixed disabled page before the meter, gate, cache and activator (plans 4d). The new read lives in that unit (plans-4d-units decision); one more whole-row pass here.;rev3=census-ruling-edge-protection-2;basis=runs the guard, a pure in-memory matcher on r.URL.Path and RawQuery (internal/edgeguard), once per request after the meter and observer defer and before the password gate, the upgrade branch, the cache and the activator, for a request that is not a door call, a backhauled door hop or a tunnel delivery; a matched block answers a 404 itself through guardDecide; the two new sites are one expression, up.route.Kind == "static" (a static route this box serves checks only the hard tier here and leaves the probe tier to serveTree), a read of the route row the edge already resolved; no new kind of read;rev3=census-ruling-edge-asset-cache-3;basis=the asset cache's three hooks (asset cache plan 3): the request's reserved asset headers are deleted at entry (the fill assertion kept only beside a verified hop); on the exact-remote and lookup-miss branches the far catch (serveAssetFar) is tried before backhaulTo and backhaul; after the observer defer and main's hard and probe checks, a verified hop with a valid fill assertion is answered by serveAssetFillForHop; after the upgrade branch and before gzip and the shared cache, the local catch (serveAssetLocal); the observer defer skips only the usage meter for an acknowledged home fill (out.unbilled); the new reads live in the new units of the edge-asset-cache-3-decisions overlay; the same route row and read sites (25); no read added
- `internal/host/agent.go` `statusTick`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route;rev3=census-ruling-regional-box-names;basis=after the label override, sets box.Name = status.DisplayName(box.Label, p.NameRegion) when NameRegion is set; a pure hash over the label; no read added
- `internal/status/snapshot.go` `CollectBox`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route;rev3=census-ruling-rootfs-apps-2;basis=copies Probes.RootfsReady and RootfsBlocked into BoxMetrics (private, like Layout); the same 28 sites, no read added;rev3=census-ruling-instance-egress-sizes-328-329;basis=#328 plan 2 Task 11 and #329 plan 3 Task 7: copies Probes.Egress and Probes.SizeCommittedMiB into BoxMetrics (private, like Layout) and counts them in the condition that builds Metrics; the same 28 sites, no read added.;rev3=census-ruling-rootfs-apps-3;basis=rootfs Plan 3: comment only, the Hibernate count is left as is (display)
- `internal/registry/registry.go` `Registry.Fingerprint`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-self-serve-moves-1;basis=the registry's SQLite side, as carlos: in the agent (/opt/carlos/carlos agent, carlos-edge.service) and in the registry child (carlos __registry-child, which a root pass forks as the service user); the remote arm, unchanged, in the process that holds a remote handle: census-ruling-seeded-instances's body with the row's lifetime pair (incarnation, serving_seq) folded into the edge's change poll, each only when non-zero, so a registry with no pair digests as before; self-serve moves 1 Task 7
- `internal/registry/registry.go` `Registry.migrate`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-self-serve-moves-1;basis=the registry's SQLite side, as carlos: in the agent (/opt/carlos/carlos agent, carlos-edge.service) and in the registry child (carlos __registry-child, which a root pass forks as the service user), on every registry open; a box CLI verb that opens the registry directly runs it as whoever runs the verb: census-ruling-seeded-instances's body with two more columns added to routes (incarnation and serving_seq, INTEGER NOT NULL DEFAULT 0, idempotent through the duplicate-column rule); self-serve moves 1 Task 7;rev3=census-ruling-rootfs-apps-2;basis=one more ALTER TABLE, routes ADD COLUMN runtime TEXT NOT NULL DEFAULT '', beside main's rate_limit, assets_off, asset_gen, incarnation and serving_seq (the last four from the merges of origin/main 3c33f2eb and 953b9fda); the same sixteen sites, no read added;rev3=census-ruling-instance-egress-sizes-328-329;basis=#328/#329 plan 1 Task 4: three more ALTER TABLE statements in the existing loop, routes ADD COLUMN egress_allow, size and policy_expires_at, each TEXT NOT NULL DEFAULT '' and idempotent through the duplicate-column rule; the same sixteen sites, no read added.;rev3=census-ruling-region-ha-p1a;basis=one more ALTER TABLE in the existing loop: routes ADD COLUMN ha INTEGER NOT NULL DEFAULT 0, idempotent through the duplicate-column rule; the same sixteen sites, no read added;rev3=census-ruling-ha-p1a-433;basis=the registry's SQLite side as carlos (agent, registry child; a box CLI verb that opens the registry directly runs it as whoever runs it), on every registry open: the ALTER TABLE routes statements are now built from the one migration definition routeAddedColumns (addedColumn name, type, default; review r1 P2): for each entry without the Claim mark, "ALTER TABLE routes ADD COLUMN " + spec(), byte for byte the statements main runs, in main's order, under the same duplicate-column rule. +registry:Claim is that mark, +whole:addedColumn the struct. Every name, type and default is an in-binary literal; no statement added, removed or changed; no read added.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/domains/aliases.go:deriveRegional`: reads +whole:RegionalDomain, +whole:Route ×2; written legacy, accepted-legacy, frozen
- new `internal/domains/aliases.go:regionalSetEqual`: reads +registry:Account ×2, +registry:App ×2, +registry:Host ×2, +registry:Region ×2, +registry:Target ×2, +whole:RegionalDomain ×8; written legacy, accepted-legacy, frozen
- new `internal/domains/aliases.go:writeRegional`: reads +registry:Host ×6, +whole:RegionalDomain ×21; written legacy, accepted-legacy, frozen
- new `internal/edge/regional.go:Edge.foldRegional`: reads +registry:Account, +registry:App, +registry:Host ×11, +registry:Region, +registry:Target ×3, +whole:RegionalDomain ×2, +whole:Route ×6; written legacy, accepted-legacy, frozen
- new `internal/registry/registry.go:Registry.ListRegional`: reads +file:Query, +registry:Account, +registry:App, +registry:CreatedAt, +registry:Host, +registry:Region, +registry:Regional, +registry:Target, +registry:remote ×2, +registry:sql, +whole:RegionalDomain ×5, +whole:remoteClient ×2; written legacy, accepted-legacy, frozen
- new `internal/registry/registry.go:Registry.ReplaceRegionalSet`: reads +file:Exec ×2, +registry:Account, +registry:App, +registry:CreatedAt, +registry:Host ×7, +registry:Region, +registry:Target, +registry:remote ×2, +registry:sql, +whole:RegionalDomain ×4, +whole:remoteClient ×2; written legacy, accepted-legacy, frozen
- new `internal/release/regionaltarget.go:RegionalTarget`: reads +registry:App, +registry:Kind ×2, +registry:Provisioned, +registry:Region ×2, +registry:Replica, +registry:Socket, +registry:Status, +registry:Tunnel, +whole:Route; written legacy, accepted-legacy, frozen
- other `changed registry schema`: closed only if it is the registry schema (re-pinned)
- reads `internal/domains/aliases.go:ReconcileAliasesReport`: +registry:Account ×3, +registry:App ×3, +registry:Host ×6, +registry:Region, +registry:Target ×2, +whole:RegionalDomain ×8, +whole:Route ×3, +whole:WildcardDomain ×5; keeps legacy, task accepted-legacy
- reads `internal/edge/edge.go:Edge.Reload`: +whole:RegionalDomain, +whole:Route; keeps legacy, task accepted-legacy
- reads `internal/registry/remote_dispatch.go:Registry.dispatchRemote`: +registry:Host, +registry:RDs, +registry:Regional, +whole:RegionalDomain ×2; keeps hint, task E2

Seal: `e085917e271ee26877974461133f393ccc5d63add91d7aad2afe10b30977914e` → `1de834976c615fed28567ca0a9ae7526eaa35341e07898feb112f4e1b0ddee8d`.

Overlay: `internal/provision/testdata/plan14-root-reads-regional-domains-447.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.

## Branch context

Branch `regional-domains-447` adds regional custom-domain placements
(#447; design `docs/superpowers/specs/2026-10-28-regional-domains-447-design.md`).
A regional claim names, per region, the instance that serves the domain
there, and a regional name is never served from, or backhauled to, another
region. The console writes the claims (the PUT placements door, the
capability and catch-all doors). The floor judge (`regionalFloorJudge`,
`internal/console/regionalfloor.go`) is a claim reader, not a writer: it
lists the claims only to decide whether a system channel may move below
the regional floor, and refuses, logs or lets the move through.
`internal/console` is out of the census's scope. The CLAIMS this card was written from are committed
beside it: `docs/superpowers/notes/census-regional-domains-447-claims.md`.

Where the new reads are, and who runs them:

- The box agent's alias pass (`/opt/carlos/carlos agent`,
  `carlos-edge.service`, user carlos), not root. `ReconcileAliasesReport`
  reads the claims exactly as before (the listing and one GET per claim it
  already does), and for a regional claim derives `regional_domains` rows
  for this box's region (`deriveRegional`, with `release.RegionalTarget`, a
  pure predicate over the routes the pass already holds) and writes each
  claim's apex and star rows as one set in one SQLite transaction
  (`writeRegional`, `Registry.ReplaceRegionalSet`, ruling 7). The new read
  is the box's own `regional_domains` rows (`Registry.ListRegional`). The
  region comes from the agent's own config (`aliasPassReporting`'s new
  `region` argument, `cfg.Region`).
- The edge, inside the same agent. `Edge.Reload` reads `regional_domains`
  (`ListRegional`) and folds each row into a serve or deny entry
  (`foldRegional`), judging the target again with `RegionalTarget` against
  the routes the same reload read. `ServeHTTP` calls `regionalGate` right
  after the lookup: a hop or a deny entry gets a 503 before any arm that
  can leave the box. These are refusals on the route map the edge already
  holds.
- The registry (`migrate`, `Fingerprint`, `dispatchRemote`): one new table
  created by an in-binary literal, hashed into the edge's change poll, and
  two more methods on the existing remote transport.
- `carlos add` (`runAdd`, `addRegionalCheck`): one `domains.GetClaim` of
  `domains/<host>.json` by key (for `*.Y` it is Y's claim), through the
  store `deploymentReadSeam` already returns to this verb (the deployment
  bucket, or the DirStore under `CARLOS_DEPLOYMENT_DIR`, whose key check
  refuses empty, `.` and `..` segments). It reads only, lists nothing, and
  the answer can only refuse the add; no store or a failed read proceeds as
  before. The host is the operator's own argument.
- `statusTick` and `CollectBox` carry one boolean, `aliases_read`, that says
  the existing alias read succeeded; no read added.
- Other in-scope changes the scanner sees no read in (covered by the
  re-pinned envelopes): `internal/domains/claims.go` (the claim shape and
  its writers), `internal/provision/recordhost.go` (`RecordHostDeclared`,
  a store listing only the console's PUT calls), `internal/release` (the
  regional floor and its override flag in `layoutintent.go`, whose floor
  comment the final fix wave corrected, comment only, one more
  override field on `SystemPointer` and `SystemPromoteOptions`),
  `apimode.go`, `domains_cli.go`
  and `system.go` (CLI verbs that talk to the console API), and the edge's
  `homemap.go`, `assetcatch.go` and `backhaulTo` test-hook calls
  (`observeRegional`, a nil atomic pointer in production).

Why no unit lets root open, run, query or follow anything new from a path a
tenant, an app or a box agent can create: the new reads above run in the
agent as carlos, not as root, and touch only the box's own registry
database and the claims the agent already read. The one read in a verb
root may run, `carlos add`, is a key read in the deployment store the verb
already used, keyed by the operator's argument, and it can only add a
refusal. No unit gains an exec, a file path from data, or a weakened check.

The reviewer decides every class on this card (body, sites, reads, new and
the registry schema), per AGENTS.md "The census" and Paul's #280 ruling of
2026-10-26; nothing escalates to Paul.
