# Rootfs apps Plan 5: the egress allow, Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A nested instance on the customer's own boxes can reach the private destinations (CIDRs and hostnames) its build declares and its app's grant names (granted by an owner of the account that owns the fleet, or on a single-tenant deployment by the platform operator, ruling R8), rendered as `IPAddressAllow=` on the instance's slice, and never IMDS, the box's loopback or the box's own addresses.

**Architecture:** A pure package (`internal/egress`) owns the destination grammar, the never-allowed set, intersection, CIDR subtraction and rendering. The build declares `egress` in the closed caps vocabulary; an owner of the fleet's owning account (or, on a single-tenant deployment, the platform operator) grants per app through the console, whose database is the authority and which publishes a root-signed record at `apps/<sqid>/<app>/egress.json` (the door-key pattern). The agent mirrors the records, resolves hostnames, computes each qualifying row's allow and sends the box's whole desired state to the root control service, which re-checks C6 against the box's own addresses and runs `systemctl set-property --runtime carlos-instances-<iid>.slice IPAddressAllow=...`.

**Tech Stack:** Go 1.26, `net/netip`, systemd 257 BPF firewall (`IPAddressAllow=`), ed25519 root release key, the existing console claim gates.

**Spec:** `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` rev 4, §5.9 and C6 (also §5.7, §7, §10). Series map and shared contract: `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md`. Context: `docs/superpowers/specs/2026-10-21-fleet-internal-engines-design.md` (grant records, revision floors, the loopback residual in `internal/caps/render.go:58-67`).

**Built against:** `main` at 64a002c8. Depends on Plans 1, 2 and 4 merged (index dependency table): Plan 2 for `OwnBoxAllowed`, the agent's facts, the rootfs templates and drop-ins S16 checks, and the box-own-address deny on `carlos-instances.slice` (Astra R1 finding 3); Plan 1 for the rootfs shape rule Task 2a widens; Plan 4 for `console.Config.DeploymentSingleTenant`, which decides who may grant (R8).

---

## Review dispositions (Astra R1)

Reviewed against `CODEX-FINDINGS-ROOTFS-PLANS-R1.md` and the code at 3dff2214. Findings 1, 2 and 5 to 13 name other plans; nothing changes here for them.

| # | Disposition | What changed, or why |
|---|---|---|
| R8 | accepted (Paul's ruling) | Grant (the only widening path) is owners only on a shared deployment: a member gets 403 RFS-5-C44. Revoke is open to any member, whatever the app's placement, because it can only close and a member can already close egress by shipping a build without it (F3, a call to review). Single-tenant is unchanged. Task 8 tests a member refused for a grant, a wider grant and a repeat grant, and accepted for a revoke; copy rows C36, C40, C41 and C42 changed, C44 added. |
| 3 | accepted (verified: `carlos-instance@.service:142` denies no global IPv6 and no public IPv4; `localPrefixes` reads both) | The deferral is gone. Plan 2's fixer installs and refreshes `IPAddressDeny=` for the box's local addresses on `carlos-instances.slice`. This plan keeps subtracting them from every allow, because an allow on the instance slice beats that deny (F1), and never writes the parent slice. New: `TestEgressNeverRendersBoxPublicOrGlobalAddresses`, `TestEgressNeverTouchesTheParentSlice` (Task 4), and a public IPv4 and global IPv6 target in the witness, with and without a containing grant (Task 10). |
| 4 | accepted (verified: Task 4 step 4 deleted a failed host from state; Task 7 sent an empty state once) | Root keeps a failed host's last applied list and marks it `pending`. A pending host matches no request, so it stays in the state file until a reset or set on it succeeds. A state file that cannot be written opens nothing. The agent resends until a push settles, including an all-empty state. New: `TestEgressFailedRevokeIsRetried`, `TestEgressFailedResetOfAnUnnamedHostIsRetried`, `TestEgressFailedSetNeverMatchesLater`, `TestEgressStateWriteFailureOpensNothing` (Task 4) and `TestEgressPassRetriesAFailedEmptyPush` (Task 7). |
| 14 | accepted (verified: `carlos-instance-gen@.service` has no `Slice=`; `GenDropIn` supplies it, `gen.go:47`, checked at `gen.go:157`) | S16 now checks three things. Ordinary templates carry a literal `Slice=carlos-instances-%i.slice`. Composite-name templates (gen, rootfs-gen, worker) carry none, and their drop-ins name `SliceName(host)`. The three composite start paths refuse a wrong effective slice before `start`. |

## Cross-plan changes

Names this plan needs from Plan 2 (its review-fix round owns them; if Plan 2 picks other names, change them here, nothing else):
- **The box-own-address deny (finding 3).** A fixer step in the control service that runs `systemctl set-property --runtime carlos-instances.slice IPAddressDeny=` and then `IPAddressDeny=<every prefix of s.localPrefixes()>`, from the same `localPrefixes` read this plan's `PUT /egress` uses. It runs before the first nested start and refreshes on the probe's cadence (or faster). It writes only `IPAddressDeny=` on `InstancesSlice` and never `IPAddressAllow=`, which `allowResolvers` owns. If the addresses cannot be read, the last deny stays in place. Proposed name: `(*Server).denyLocalAddrs(ctx) error`. Plan 2's probe checks it from inside. Task 10 here assumes it.
- **Composite drop-ins and start paths (finding 14).** `RootfsGenDropIn(host string, n uint64, tier cgroup.Limit) string` and `WorkerDropIn(host, name string, tier cgroup.Limit) string` (Plan 2 Task 5), each with exactly one `Slice=<SliceName(host)>` line. The rootfs gen and worker start paths check `show -p Slice --value` against `SliceName(host)` before `start` (Plan 2 Task 5 step 5). Templates `carlos-instance-rootfs@`, `-rootfs-cmd@` carry `Slice=carlos-instances-%i.slice`; `-rootfs-gen@` and `-rootfs-worker@` carry no `Slice=`; `carlos-instance-rootfs-probe.service` carries `Slice=carlos-instances.slice` (Plan 2's per-template table).
- Unchanged from before: `host.OwnBoxAllowed`, `RootfsBoxFacts`, `(*agentRootfs).facts()`.

Copy deck (`2026-10-24-rootfs-apps-copy.md`, not edited here): rows RFS-5-C36, C40, C41 change text and RFS-5-C42 changes its "Where" column (R8). RFS-5-C44 is new. All were `pending` and are now `approved` (by delegation, 2026-10-24).

## Review dispositions (Astra R2)

Findings from `CODEX-FINDINGS-ROOTFS-PLANS-R2.md` that touch this plan, checked against Plans 2 and 3 and the code first.

- **Finding 4: accepted.** Checked: Task 7 hooked `EgressReady` only into `spawnUnitFrom` (`backend_exec.go:2464`) and the nested seed (`:1567`); a rootfs `web` starts through Plan 2's `startRootfs`, and `release` runs before `web` through Plan 3's `StartRelease` and `CmdRootfs`, so a deploy introducing a grant could run its migration before the periodic pass opened the database and record a good build as failed. Task 7 now calls one helper before every rootfs launch (web and generations, workers, `release`, `carlos run`), each before the exec gate and root's call. Tests `TestEveryRootfsLaunchWaitsForEgressReady` (activator: each launch's root call comes after `EgressReady`, with no loop to open anything else) and `TestEgressReadyAppliesAFreshGrantWithThePeriodicPassDelayed` (host: with the periodic pass an hour away, `Ready` applies the new grant before it returns).
- **Finding 5 (consumer): taken in.** Task 2a marks RFS-1-C15 `struck` under the gate's rule (Plan 1 Task 1) instead of deleting it.

String IDs added or changed: none.

## Contract deviations

1. **The ownership half has its own name, settled (index decision 3).** Plan 2 exports `host.OwnBoxAllowed(f RootfsBoxFacts, rt registry.Route) error` (single-tenant, or a fleet box whose owner record names the row's account) beside `host.RootfsBoxReady(f) error`, and `RootfsPlacementAllowed` is the two in order. Egress calls `OwnBoxAllowed` alone: §5.9 covers binary nested rows too, and a box that is nested-ready but has not passed the rootfs probe must still be able to give a binary instance its database. The agent's facts are Plan 2's `(*agentRootfs).facts() RootfsBoxFacts` (no error), passed to this plan's pass as `Facts: rf.facts`.
2. **The index's citation `internal/instancectl/server.go:840`** for "an armed box refuses legacy launches" has moved. On 64a002c8 the refusal is `claimAwareLegacy` (`internal/instancectl/server.go:1066-1074`, applied at `:323-330`) on the root side and `ErrClaimIsolationUnavailable` (`internal/activator/containment.go:328-331`) on the agent side. No name changes; the citation only.

3. **Rootfs releases may declare `egress`, and nothing else** (Plan 1 deviation 3 said this plan lifts its refusal for `egress` only). Task 2a widens Plan 1's `validateRootfsShape`, the ship door's rootfs branch and `carlos ship --rootfs`'s flag rule so a capability set whose only declaration is `egress` is accepted on a rootfs release; any other capability still refuses, now with RFS-5-C43.
4. **Who grants is Paul's ruling R8, not a platform operator everywhere** (F3): owners of the fleet's owning account on a shared deployment, the operator on a single-tenant one. Revoke is open to any member of the account (F3's call).

No other contract name changes. `egress` is the capability name, the build declares it, the app's grant names it, and the box renders the intersection, as the index says.

## Facts this plan rests on (read before any task)

**F1. systemd's allow-beats-deny, stated precisely.** For every *leaf* unit (a service), systemd compiles one BPF program whose allow set is the union of `IPAddressAllow=` of the unit and of every ancestor slice, and whose deny set is the union of `IPAddressDeny=` of the same chain (`systemd.resource-control(5)`, "The access lists ... are implicitly combined with any lists configured for any of the parent slice units"; `src/core/bpf-firewall.c`: "In inner nodes we only do accounting ... leaf nodes will incorporate all IP access rules set on all their parent nodes. This has the benefit that they can optionally cancel out system-wide rules."). Per packet, by destination on egress and source on ingress: if the address matches the allow set the packet passes; otherwise if it matches the deny set it is dropped; otherwise it passes. Slices do no access control of their own. Changing a slice's lists recompiles every unit under it (`unit_invalidate_cgroup_bpf` walks `UNIT_ATOM_SLICE_OF`), so `set-property --runtime` on a slice takes effect on running units. Consequences this plan relies on:
- An allow on `carlos-instances-<iid>.slice` reopens, for exactly that instance's units (run, generation, seed, cmd, legacy sidecar, and Plan 2's rootfs units, which all run in that slice: `carlos-instance@.service:33`, `instancectl/gen.go:47`), any address the template's `IPAddressDeny=` (`carlos-instance@.service:142`) closes, and any box address Plan 2's deny on `carlos-instances.slice` closes (finding 3).
- **No deny anywhere can narrow an allow.** So C6 can only be kept by never rendering an allow that covers IMDS, loopback or a box address. This plan enforces it at render time, twice (agent and root), and tests the rendered bytes by address containment, not by string search.
- The resolver allow on the parent `carlos-instances.slice` (`instancectl/hardening.go:244-266`) and this per-instance allow compose by union. Neither can remove the other.
- An allow opens an address **in both directions and on every port and protocol**. `IPAddressAllow=` matches addresses and prefix lengths only; it cannot name a port. `SocketBindAllow=` limits `bind()` only. **Port scoping is not possible**: a grant of a database's address also opens every other port on that address, and lets that address send packets to the instance. The database's own firewall (a security group) is the port fence. The docs say so (Task 9).
Task 10 proves F1 on a dev box's systemd.

**F2. The grant mechanism: why a signed console record, not `carlos route --grant`.** `routes.caps` (`internal/caps/grants.go`) is per route per box, written only by `carlos route --grant` on the box, and `grantRail` (`cli.go:1432-1450`) refuses every row that is not `kind=instance, backing=unit`. Egress is per app (spec §5.9, index), applies to exec-backed nested rows, must reach fleet boxes the operator has no shell on, and must survive an instance moving between boxes; AGENTS.md also rules out box commands for day-to-day work. So the console's database is the authority, as for door keys (`internal/console/apidoorkeys.go`, `doorkeys_store.go`), and boxes read a root-signed projection. The object lives at `apps/<sqid>/<app>/egress.json`, not under `control/`, because the fleet door already lets a fleet box **read** `apps/<sqid>/**` of its own account and **never write** it outside `logs|errors|analytics` (`internal/edge/storedoor.go:432-447`, `:530-575`); `control/door-keys/` is not readable through the door at all. The signature (domain `carlos egress v1\n`) is what stops a platform box or any other bucket writer from widening a grant. Instance records (`apps/<sqid>/<app>/instances/<host>.json`) are unsigned, which is why the grant does not ride on them.

**F3. Who may grant (Paul's ruling R8, 2026-10-24).** It depends on the deployment (`console.Config.DeploymentSingleTenant`, Plan 4 Task 1):
- **A shared deployment** (Carloku): an **owner** of the account that owns the fleet grants egress for its own apps, on its own fleet boxes. Within that account it is owners only: a member cannot grant, and so cannot widen a grant. Both write doors take a person who belongs to the app's account (`apiAccountApp`, the authority the fleet doors use; never a service credential: the doors are in `closedDoors`). After that:
  - **Grant** also needs `acct.Role == RoleOwner`. `Account.Role` is the caller's role, which `AccountsFor`'s join fills for a person (`store.go:1123`). It is the same comparison as `apiOwnerAccountFor` (`apiservices.go:114-122`), which has no app half, so it is not reused. A member who is not an owner gets 403 RFS-5-C44. This is checked after `apiAccountApp`'s 404, since a member already knows the app exists, and before placement and body parsing. So a member's answer does not depend on what is granted, what is placed or what was sent: a repeat, a narrower or a wider grant are the same 403. Then the app must be placed on a fleet that account owns (`appPlacement`, `registry.FleetPlacement`, `GetFleet(f).Account == acct.Sqid`); any other app answers 409 RFS-5-C42.
  - **Revoke** is open to **any member**, owner or not, for any app of the account, wherever it is placed. **Call (review it).** A revoke can only close. A member can already close egress by shipping a build that drops the `egress` declaration (`handleAPIShip` takes `apiAccountApp` alone, `apicli.go:1812-1813`), and the box opens only the intersection. So a member's revoke adds no power the member lacks, and a member who sees a wrong grant during an incident need not wait for an owner. The cost: a revoke persists and only an owner can grant again. That is the split Plan 6 uses for interactive sessions (an owner turns them on, any member turns them off, RFS-6-C38 and C60). A revoke needs no placement because closing never needs a fleet: an app re-placed off its fleet since the grant must still be revocable.
  - Nothing else widens a grant. The grant door is the store's only caller of `EgressGrantContext`. A ship that declares more opens nothing new, because the box renders declared AND granted. Every write is audited with the person's address (`egress-grant`, `egress-revoke`).
  - A platform operator who is not a member of the account cannot grant or revoke there: on a shared deployment a private range is the customer's network, and the customer decides. The box still opens a grant only on a fleet box whose owner record names the row's account (`OwnBoxAllowed`), so a grant can never reach another account's box or a shared box.
- **A single-tenant deployment** (unchanged by R8): the platform operator grants and revokes: an ops-account owner or an address on `CARLOS_SYSTEM_OPERATORS` (`Server.platformOperator`, `internal/console/domainpolicy.go:117-139`), as a person (`principalPlatformOperator`), on any account (the `accounts plan` shape: `apiaccountplan.go:44-74`). Members who are not operators get the door's `http.NotFound` on both write doors.

In both, members of the account may read the grant and its per-instance state.

**F4. The box's own addresses** are what `instancectl.localPrefixes` reads (`internal/instancectl/localaddrs.go:39-62`): every IPv4 LOCAL route in `/proc/net/fib_trie` (each interface address as a /32, and whole local ranges such as 127.0.0.0/8 or an operator's `ip route add local`), and every address in `/proc/net/if_inet6` as a /128. It is read as root, in the control service, at every egress request, because the control service is the only process that can neither be fed a forged list by a tenant nor skip the read (`RestrictAddressFamilies=AF_UNIX` rules out netlink, hence procfs). If the read fails, every instance's allow is reset to empty (the resolver allow's rule, `hardening.go:236-266`). The same set, public IPv4 on an interface and global IPv6 included, is what Plan 2's fixer denies on `carlos-instances.slice` (Cross-plan changes; finding 3). That deny does not narrow this plan's allow, because an allow on the instance slice beats it (F1). So subtraction here stays the only thing that keeps a box address out of a granted range, and the two read one source so they can never disagree about which addresses are the box's. A public address that is not on an interface (an AWS Elastic IP, which is NAT) is not a box address in this sense. Traffic to it leaves the box and comes back through the cloud's NAT and the box's security group, so an instance reaches it only as the internet does; neither plan denies it.

**F5. Hostnames.** `IPAddressAllow=` takes addresses, and RDS and ElastiCache endpoints change address on failover (their records carry a 5 s TTL). The agent resolves each granted-and-declared hostname every `egressEvery` (5 s) with `net.DefaultResolver.LookupNetIP(ctx, "ip", name)` (A and AAAA), 2 s per lookup, at most 8 parallel. Go's resolver does not expose TTLs, so TTLs are not read: the fixed 5 s cadence is at or below the TTL these endpoints use, and a longer TTL only means repeated identical answers. Rules:
- Each answer keeps at most `egress.MaxAddrsPerAnswer` (8) addresses, sorted; addresses in the never-allowed set (F6) are dropped first.
- An address stays allowed for `egress.AddrRetention` (10 min) after the last answer that contained it, so a failover adds the new primary at once and the old one ages out, and endpoints that rotate one address per query (an RDS reader endpoint) converge to the union. At most `egress.MaxAddrsPerName` (16) are retained per name; the least recently seen goes first.
- **Fail closed:** a name never resolved contributes nothing; a failed lookup adds nothing, and the name's addresses age out 10 min after its last good answer. NXDOMAIN is an answer with no addresses.
- An app that resolves an address the agent has not seen yet is blocked until the agent sees it (at most 5 s for a stable answer). For endpoints that rotate many addresses, granting the database subnet's range is the reliable form, and the docs say so.
- Each change reaches the slice through the next push (live update via `set-property --runtime`); nothing restarts.

**F6. The never-allowed set** (`egress.NeverAllowed`), box-independent, refused at ship, at grant, in DNS answers and again at root: `0.0.0.0/8`, `127.0.0.0/8`, `169.254.0.0/16` (with `169.254.169.254/32` named too), `224.0.0.0/4`, `240.0.0.0/4`, `::/128`, `::1/128`, `::ffff:0:0/96`, `64:ff9b::/96`, `64:ff9b:1::/48`, `2001::/32`, `2002::/16`, `fe80::/10`, `fd00:ec2::/32` (with `fd00:ec2::254/128` named too), `ff00::/8`. A destination that **overlaps** any of them is refused (so `0.0.0.0/0`, `128.0.0.0/1` and `fd00::/8` are refused, not trimmed). Width bounds: IPv4 at least /8, IPv6 at least /32. Provider boundary (§10): link-local covers every cloud's IPv4 metadata address; the one provider-specific entry is AWS's IPv6 metadata range, and this list is where another provider's would go.

**F7. Freshness.** The console re-signs every record every 12 h with a 72 h expiry, and publishes plus bumps `control/serial` on every change. A box re-reads the records of the apps it renders for on every serial move (the fast tick sees it within 2 s) and every 10 min. A record absent from a successful read removes the grant at once; a read error keeps the last verified record until its own `expires_at`; an expired record grants nothing. The highest admitted revision per app, and the verified record bytes, persist in the agent's data dir (`egress-grants.json`), so a restart neither forgets a revoke nor needs the bucket to restore a grant. **Call (review it):** a box that cannot read the bucket keeps a revoked grant for at most 72 h after that record was signed. The alternative, the engines spec's 10-minute staleness, would cut every customer's database connection whenever a fleet box's door (the console) is down for 10 minutes. C6 and the shared-box refusal never depend on freshness: they are enforced locally on every push.

**F8. Host lifecycle claim control armed.** On such a box legacy verbs answer 503 (`claimAwareLegacy`) and the activator refuses legacy launches (`containment.go:328-331`); instances start through `POST /claim/launch` (`instancectl/claimunit.go`), in the same template and slice. The egress verb is **not** a lifecycle verb (it starts and stops nothing and touches no claim state), so `PUT /egress` is registered outside `claimAwareLegacy` and behaves identically on armed and unarmed boxes. The claim's effective-unit check reads the unit's own `IPAddressAllow`/`IPAddressDeny` (`internal/host/claimunit_effective.go:142-160`), not its slice's, so a slice allow neither trips nor is vouched for by that check; the resolver allow is already outside it in the same way. A claim-bound unit's own connect filter (`claimnetwork_linux.go`) still refuses loopback whatever the slice says. On an armed box the activator's pre-start hook (Task 7) is not on the claim path, so a claim launch may run up to one loop period (5 s) before a just-changed grant reaches its slice; the slice holds the last settled push, and an unsettled one is retried every loop until it settles (Task 4 step 6, Task 7 step 5).

**F9. Residuals, stated.** (a) A box address added after a push is subtracted at the next push (at most 5 s), and denied for everything else by Plan 2's next refresh. Inside a granted range it is open to that instance until the next push. (b) A hostname grant trusts that name's DNS: whoever controls the name chooses, within F6 and the box-address subtraction, which addresses open. (c) Ingress from a granted address is allowed too (F1). (d) The 72 h revoke bound of F7 when a box cannot read. (e) During a generation overlap both generations get the live build's declaration (one slice per instance).

**F10. The box's public and global addresses (Astra R1 finding 3; no longer deferred).** The instance template denies private ranges but not the box's own *public* or global addresses when they are on an interface (a non-AWS fleet box with a public IPv4 on eth0, or any box with a global IPv6). Without a deny, an instance reaches every listener the box binds to all addresses through such an address, past the box's firewall, because traffic to a local address never leaves the box. The work is split:
- **Plan 2** closes it for every nested instance, binary and rootfs. Its fixer installs and refreshes `IPAddressDeny=<s.localPrefixes()>` on `carlos-instances.slice` before the first nested start, and its probe checks the result from inside (Cross-plan changes).
- **This plan** keeps the deny from being undone. An allow on `carlos-instances-<iid>.slice` beats that deny (F1), so `PUT /egress` subtracts every box address, private, public and global, from every allow (Tasks 1 and 4). It also never writes `carlos-instances.slice`, so it can clobber neither the deny nor the resolver allow (`TestEgressNeverTouchesTheParentSlice`). Task 10 checks both on real systemd: a public IPv4 and a global IPv6 listener are unreachable with no grant and with a grant that contains them.

## Global Constraints

- R1: "Rootfs apps run only on boxes the customer owns: a customer fleet or a dedicated pool on a shared deployment, or any box of a single-tenant deployment." For egress (§5.9, index): valid only where `OwnBoxAllowed` holds, "for binary and rootfs nested rows alike". Pools never qualify in v1 (§5.7, B1-1).
- §5.9: "On a shared box a private range is the platform's own network, so the grant refuses there. The box's own addresses, IMDS and the box's loopback stay denied whatever the list says."
- C6: "The egress allow (§5.9) can only add the listed destinations; it never reopens IMDS, the box's loopback or the box's own addresses."
- §10: "The egress allow takes CIDRs and hostnames, not AWS resource IDs."
- Wire shapes are additive (AGENTS.md). `capabilities.egress` is a new capability name: an older binary's strict decoder refuses a manifest declaring it ("unknown capability ... update the platform binary", `internal/caps/caps.go:206-213`), which refuses the version on that box. Deploy order: boxes, then console, then releases that declare `egress`.
- Copy: every user-facing string is in this plan's string table (RFS-5-C01 onward) and lands verbatim from the approved series deck (`2026-10-24-rootfs-apps-copy.md`, Plan 1 Task 1's gate). No em dashes; a full stop then a lower-case sentence (house style, `doorKeyReadOnlyMsg`); neutral names only (`shop`, `example.com`).
- Console census: new tables in `claimSQLTables` (`internal/console/store_gate.go:183`); new routes in `internal/console/testdata/claim-routes.txt` with a fixture in `claim_invariant_fixtures_test.go`; new workers in `claim_workers.go` with a fixture; person-only doors in `closedDoors` (`svcroutes_test.go:95`); a door a caller may not use answers `http.NotFound` (on a single-tenant deployment, the grant doors to every non-operator; on a shared one, `apiAccountApp`'s 404 to a non-member). A member who may see the app but not grant (a shared deployment's non-owner) gets 403 RFS-5-C44 instead, the console's existing owner-refusal shape (`apiOwnerAccountFor`).
- Never name a function `RecordKey`. The object key function is `egressgrant.ObjectKey`.
- `internal/caps` must not import `internal/release` (`caps.go`, `neutrality_test.go`); `internal/egress` imports only the standard library.
- CI cross-compiles darwin and windows: nothing here uses a Linux-only syscall (procfs reads are file reads).
- Tests: locally only touched packages, `go test ./internal/<pkg>/... -run <Name>`; leave `GOCACHE` at its default; CI runs everything. New `internal/host` tests call `t.Parallel()` unless they set env, cwd, umask, log output or package vars.
- Production-wired witnesses: refusal and render tests go through the real `instancectl.Server` over a real unix socket, a real registry and real signed records, with only `Systemctl`, `LocalAddrs`, the clock and the DNS lookup faked.
- If `TestPlan14RootReadCensus` (`internal/provision/plan14_root_reads_test.go:587`) reports drift for a file this plan touched, follow the census overlay recipe (dump digests, `@legacy` fp, seal, proposal on #280); do not edit seals by hand.

## Review Focus

1. **An RDS reader or ElastiCache endpoint that answers one random address per query.** The app may connect to an address the agent has not seen yet. Expected: it works once the agent has seen it, and the union converges within a few loops; docs steer such endpoints to a subnet range. Test: Task 6 `TestEgressNamesUnionOfRotatingAnswers`.
2. **The box gains an address inside a granted range** (an ENI attach, an IPv6 address). Expected: excluded at the next push even though the desired state did not change. Test: Task 4 `TestEgressReRendersWhenBoxAddressesChange`.
3. **The agent restarts after a revoke, or boots with the bucket unreachable.** Expected: the persisted floor refuses a replayed older record, and the persisted verified record is applied without the bucket. Tests: Task 5 `TestEgressMirrorFloorSurvivesRestart`, Task 7 `TestEgressPassBootAppliesPersistedWithoutBucket`.
4. **The control service restarts, or the box reboots.** Expected: the state file and systemd's runtime properties agree (both under `/run`); a missing state file with a non-empty desired state re-applies. Test: Task 4 `TestEgressStateSurvivesRestart`.
5. **A host leaves the box** (move, delete, purge). Expected: its slice allow is reset at the next push and its row leaves the state file. Tests: Task 4 `TestEgressResetsHostsNoLongerNamed`, Task 7 `TestEgressPassResetsRemovedRoute`.
6. **A revoke whose reset fails** (systemd busy, the control service's `systemctl` erroring). Expected: the host stays `pending` in root's state, and the agent resends the same (possibly all-empty) request until it settles. The slice closes on the first retry that succeeds, and nothing ever reads a failed reset as done. Tests: Task 4 `TestEgressFailedRevokeIsRetried`, Task 7 `TestEgressPassRetriesAFailedEmptyPush`.

## Security properties and the test that pins each

| # | Property | Test (task) |
|---|---|---|
| S1 | No rendered prefix contains any never-allowed address, for any input | `TestRenderNeverContainsForbidden` (1) |
| S2 | No rendered prefix contains any box address, private, public IPv4 or global IPv6 | `TestEgressRendersOnInstanceSlice`, `TestEgressNeverRendersBoxPublicOrGlobalAddresses`, `TestEgressReRendersWhenBoxAddressesChange` (4); Task 10 Steps 2 and 6 on real systemd |
| S3 | Box addresses unreadable: every allow reset | `TestEgressLocalAddrsUnreadableClosesEverything` (4) |
| S4 | Root refuses a forbidden prefix even if the agent sends one | `TestEgressNeverOpensForbiddenEvenIfAsked` (4) |
| S5 | Not an own box: nothing opens (agent) | `TestEgressPassRefusesSharedBox` (7) |
| S6 | Not an own box per host.env: root opens nothing | `TestEgressRefusedOffOwnBox`, `TestEgressBoxFromHostEnv` (4) |
| S7 | Fleet box, row of another account: nothing opens | `TestEgressPassRefusesOtherAccountOnFleetBox` (7) |
| S8 | Flat, foreign, unit-backed and platform rows get nothing | `TestEgressPassSkipsRowsThatAreNotNested` (7) |
| S9 | Only the intersection of declared and granted opens | `TestEffectiveIsIntersection` (1), `TestEgressPassAppliesIntersectionOnOwnBox` (7) |
| S10 | A forged, mis-filed, expired or future-dated record grants nothing | `TestEgressRecordVerify*` (3), `TestEgressMirrorRefuses*` (5) |
| S11 | A replayed older record is refused, across restarts | `TestEgressMirrorFloorSurvivesRestart` (5) |
| S12 | A revoke or a deleted record closes at the next pass | `TestEgressPassRevokeCloses` (7) |
| S13 | DNS answers in the never-allowed set are dropped; failures never add | `TestEgressNamesDropsForbiddenAnswers`, `TestEgressNamesFailureNeverAdds` (6) |
| S14 | Armed claim control: egress still applies, legacy verbs still 503 | `TestEgressServedWithClaimControlArmed` (4) |
| S15 | Grant and revoke follow R8: on a shared deployment only the owning account's owners grant, for an app on that account's own fleet, and any of its members revokes; on a single-tenant deployment only platform operators do either; credentials never | `TestEgressGrantAuthority`, `TestEgressMemberCannotGrantOrWiden` (8) |
| S16 | Every instance unit runs in the host slice the allow is set on: a literal `Slice=` for ordinary templates, the drop-in's for composite names, checked effective before `start` | `TestEveryInstanceTemplateRunsInTheHostSlice`, `TestCompositeDropInsNameTheHostSlice`, `TestCompositeStartsRefuseAWrongEffectiveSlice` (4) |
| S17 | `egress` with `doc_engine` is refused at ship | `TestEgressContradictsDocEngine` (2) |
| S18 | A fleet box can read but never write its app's egress record | `TestFleetDoorReadsButNeverWritesEgressRecord` (3) |
| S19 | A failed reset or set is never recorded as done: the host stays pending at root and the agent resends, an all-empty state included, until it settles | `TestEgressFailedRevokeIsRetried`, `TestEgressFailedResetOfAnUnnamedHostIsRetried`, `TestEgressFailedSetNeverMatchesLater`, `TestEgressStateWriteFailureOpensNothing` (4), `TestEgressPassRetriesAFailedEmptyPush` (7) |
| S20 | Egress never writes `carlos-instances.slice`, so Plan 2's box-address deny and the resolver allow stand | `TestEgressNeverTouchesTheParentSlice` (4) |

---

### Task 1: `internal/egress`, the destination grammar and the renderer

**Files:**
- Create: `internal/egress/egress.go`
- Test: `internal/egress/egress_test.go`

**Interfaces:**
- Consumes: nothing (standard library only).
- Produces:
  ```go
  const (
      MaxDestinations   = 16
      MinBitsIPv4       = 8
      MinBitsIPv6       = 32
      MaxAddrsPerAnswer = 8
      MaxAddrsPerName   = 16
      MaxRendered       = 256
      AddrRetention     = 10 * time.Minute
  )
  // Class words (closed; the console maps them to copy RFS-5-C04).
  const (ClassThisHost = "this-host"; ClassLoopback = "loopback"; ClassLinkLocal = "link-local";
         ClassMetadata = "metadata"; ClassMulticast = "multicast"; ClassReserved = "reserved";
         ClassTranslated = "translated")
  var (ErrMalformed, ErrForbidden, ErrTooWide, ErrTooMany, ErrDuplicate error) // sentinels, wrapped
  type Dest struct { Prefix netip.Prefix; Name string } // exactly one set
  func (d Dest) IsName() bool
  func (d Dest) String() string                 // canonical: masked prefix ("10.0.1.5/32") or lower-case name
  func ParseDest(s string) (Dest, error)
  func ParseDests(list []string) ([]Dest, error) // bound, canonical, duplicates refused, sorted by String()
  type Never struct { Prefix netip.Prefix; Class string }
  var NeverAllowed []Never                      // F6, in that order
  func Forbidden(p netip.Prefix) (Never, bool)  // first entry p overlaps
  func Effective(declared, granted []Dest) (prefixes []netip.Prefix, names []string)
  func Subtract(allow, holes []netip.Prefix) []netip.Prefix
  func Render(allow, local []netip.Prefix) ([]netip.Prefix, error)
  ```

- [ ] **Step 1: Write the failing tests**

```go
func TestParseDest(t *testing.T) {
    t.Parallel()
    ok := map[string]string{
        "10.0.0.0/16": "10.0.0.0/16", "10.0.1.5": "10.0.1.5/32",
        "2600:1f18::/56": "2600:1f18::/56", "DB.Example.com": "db.example.com",
        "100.64.0.0/10": "100.64.0.0/10", "10.0.0.0/8": "10.0.0.0/8",
    }
    for in, want := range ok {
        d, err := ParseDest(in)
        if err != nil || d.String() != want { t.Errorf("%q: %v %q", in, err, d.String()) }
    }
    refuse := map[string]error{
        "10.0.1.5/24": ErrMalformed, "127.0.0.1": ErrForbidden, "169.254.169.254": ErrForbidden,
        "fd00:ec2::254": ErrForbidden, "fd00::/8": ErrForbidden, "::ffff:10.0.0.1": ErrForbidden,
        "64:ff9b::a00:1": ErrForbidden, "0.0.0.0/0": ErrForbidden, "128.0.0.0/1": ErrForbidden,
        "10.0.0.0/7": ErrTooWide, "2600::/24": ErrTooWide, "localhost": ErrMalformed,
        "db.localhost": ErrMalformed, "db.example.com.": ErrMalformed, "*.example.com": ErrMalformed,
        "1.2.3": ErrMalformed, "fe80::1%eth0": ErrMalformed, "shop": ErrMalformed, "": ErrMalformed,
    }
    for in, want := range refuse {
        if _, err := ParseDest(in); !errors.Is(err, want) { t.Errorf("%q: got %v, want %v", in, err, want) }
    }
    if _, err := ParseDest("10.0.1.5/24"); err == nil || !strings.Contains(err.Error(), "10.0.1.0/24") {
        t.Errorf("host-bits refusal must name the masked form: %v", err)
    }
}

func TestParseDestsBoundsAndDuplicates(t *testing.T) {
    t.Parallel()
    var many []string
    for i := 0; i <= MaxDestinations; i++ { many = append(many, fmt.Sprintf("10.%d.0.0/16", i)) }
    if _, err := ParseDests(many); !errors.Is(err, ErrTooMany) { t.Fatal(err) }
    if _, err := ParseDests([]string{"db.example.com", "DB.example.com"}); !errors.Is(err, ErrDuplicate) { t.Fatal(err) }
    if _, err := ParseDests([]string{"10.0.0.5", "10.0.0.5/32"}); !errors.Is(err, ErrDuplicate) { t.Fatal(err) }
}

func TestEffectiveIsIntersection(t *testing.T) {
    t.Parallel()
    d, _ := ParseDests([]string{"10.0.0.0/16", "db.example.com", "cache.example.com", "172.16.5.0/24"})
    g, _ := ParseDests([]string{"10.0.1.0/24", "192.168.0.0/16", "db.example.com", "172.16.0.0/12"})
    p, n := Effective(d, g)
    // want: 10.0.1.0/24 (granted narrower), 172.16.5.0/24 (declared narrower); db only.
    if fmt.Sprint(p) != "[10.0.1.0/24 172.16.5.0/24]" || fmt.Sprint(n) != "[db.example.com]" { t.Fatal(p, n) }
    if p, n := Effective(d, nil); len(p)+len(n) != 0 { t.Fatal("granted nothing must open nothing") }
    if p, n := Effective(nil, g); len(p)+len(n) != 0 { t.Fatal("declared nothing must open nothing") }
}

func TestSubtract(t *testing.T) {
    t.Parallel()
    out := Subtract([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/16")}, []netip.Prefix{netip.MustParsePrefix("10.0.3.17/32")})
    if len(out) != 16 { t.Fatalf("%d prefixes", len(out)) }
    for _, a := range []string{"10.0.0.0", "10.0.3.16", "10.0.3.18", "10.0.255.255"} {
        if !containedBy(out, netip.MustParseAddr(a)) { t.Errorf("%s lost", a) }
    }
    if containedBy(out, netip.MustParseAddr("10.0.3.17")) { t.Fatal("hole still open") }
    // a hole covering the whole allow removes it; holes of the other family change nothing
}

// S1: property over seeded random inputs. Sentinels checked by containment, never by string.
func TestRenderNeverContainsForbidden(t *testing.T) {
    t.Parallel()
    sentinels := []string{"0.0.0.0", "127.0.0.1", "127.255.255.254", "169.254.169.254", "169.254.169.253",
        "169.254.169.123", "224.0.0.1", "255.255.255.255", "::", "::1", "::ffff:127.0.0.1",
        "::ffff:169.254.169.254", "64:ff9b::a9fe:a9fe", "fd00:ec2::254", "fd00:ec2::253", "fe80::1"}
    r := rand.New(rand.NewPCG(1, 2))
    for i := 0; i < 5000; i++ {
        allow, local := randomPrefixes(r), randomLocals(r) // biased toward F6 neighbourhoods
        out, err := Render(allow, local)
        if err != nil { continue }
        for _, p := range out {
            for _, s := range sentinels { if p.Contains(netip.MustParseAddr(s)) { t.Fatalf("seed %d: %s opens %s", i, p, s) } }
            for _, l := range local { if p.Overlaps(l) { t.Fatalf("seed %d: %s opens box address %s", i, p, l) } }
        }
    }
}

func TestRenderRefusesWholeListOnForbidden(t *testing.T) {
    t.Parallel()
    out, err := Render([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/16"), netip.MustParsePrefix("169.254.169.254/32")}, nil)
    if !errors.Is(err, ErrForbidden) || out != nil { t.Fatal(out, err) }
    if _, err := Render(manyHosts(MaxRendered+1), nil); !errors.Is(err, ErrTooMany) { t.Fatal(err) }
    if _, err := Render([]netip.Prefix{netip.MustParsePrefix("10.0.1.5/24")}, nil); !errors.Is(err, ErrMalformed) { t.Fatal(err) }
}
```

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test ./internal/egress/... -run 'TestParseDest|TestEffective|TestSubtract|TestRender'`
Expected: FAIL, package does not compile (`undefined: ParseDest`).

- [ ] **Step 3: Implement `internal/egress/egress.go`**

`ParseDest`: `netip.ParsePrefix` first, then `netip.ParseAddr` (a bare address becomes its /32 or /128); refuse a zone, `p != p.Masked()` (message names `p.Masked()`, copy RFS-5-C02), `Forbidden(p)` (RFS-5-C03), and `Bits() < MinBitsIPv4/6` (RFS-5-C05). Anything not an address is a name: lower-cased; 1 to 253 bytes; at least two labels; each label `[a-z0-9-]{1,63}`, not starting or ending with `-`; last label not all digits; not `localhost` and not under `.localhost`; no trailing dot, no `*`. Errors wrap the sentinels with `%w` and carry the RFS-5-C01..C07 text (the `capabilities: egress:` prefix is added by caps, not here).

`Subtract` (the algorithm the signature leaves open):
```
out := allow
for each hole h:
    next := nil
    for each p in out:
        switch {
        case !p.Overlaps(h):          next = append(next, p)
        case h.Bits() <= p.Bits():    // h covers p: drop p
        default:                      // split p into its two halves at p.Bits()+1; recurse each against h
        }
    out = next
return out sorted (Addr().Compare, then Bits()), with prefixes covered by another removed
```
`Render`: refuse the whole list (return `nil, err`) on any malformed, forbidden or too-wide prefix; then `Subtract(allow, local)`; refuse if the result is longer than `MaxRendered`.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/egress/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/egress
git commit -m "egress: destination grammar, never-allowed set, intersection and rendering (#366 plan 5)"
```

### Task 2: the `egress` capability in the caps vocabulary

**Files:**
- Modify: `internal/caps/caps.go:104-113` (`knownCapability`), `:119-131` (`Set`), `:190-306` (`UnmarshalJSON`), `:341-397` (`ValidCapabilities`)
- Modify: `internal/host/caps_pass.go:148-208` (`buildPlans` advisories)
- Modify: `README.md:837-990` (App capabilities: the `egress` paragraph, copy RFS-5-C40)
- Test: `internal/caps/caps_test.go`, `internal/caps/render_test.go`, `internal/host/caps_pass_test.go`

**Interfaces:**
- Consumes: `egress.ParseDests`, `egress.MaxDestinations` (Task 1).
- Produces: `caps.Set.Egress []string \`json:"egress,omitempty"\``. Raw strings as declared; consumers canonicalize with `egress.ParseDests`. `ValidCapabilities` refuses invalid lists and `egress` with `doc_engine`.

- [ ] **Step 1: Write the failing tests**

```go
func TestEgressDecodeAndValidate(t *testing.T) {
    var s Set
    if err := json.Unmarshal([]byte(`{"v":1,"egress":["10.0.0.0/16","db.example.com"]}`), &s); err != nil { t.Fatal(err) }
    if !slices.Equal(s.Egress, []string{"10.0.0.0/16", "db.example.com"}) { t.Fatal(s.Egress) }
    if err := ValidCapabilities("shop", &s); err != nil { t.Fatal(err) }
    bad := Set{V: 1, Egress: []string{"169.254.169.254"}}
    if err := ValidCapabilities("shop", &bad); err == nil || !strings.HasPrefix(err.Error(), "capabilities: egress: ") { t.Fatal(err) }
}

func TestEgressDecodeBoundsBeforeAllocating(t *testing.T) {
    raw := `{"v":1,"egress":[` + strings.Repeat(`"10.0.0.0/16",`, egress.MaxDestinations) + `"10.1.0.0/16"]}`
    var s Set
    if err := json.Unmarshal([]byte(raw), &s); err == nil { t.Fatal("17 destinations decoded") }
}

func TestEgressContradictsDocEngine(t *testing.T) { // S17
    s := Set{V: 1, DocEngine: true, Egress: []string{"10.0.0.0/16"}}
    if err := ValidCapabilities("shop", &s); err == nil { t.Fatal("egress with doc_engine accepted") }
}

func TestRenderServiceIgnoresEgress(t *testing.T) { // render_test.go
    a := Set{V: 1, Command: "relay", Children: true}
    b := a; b.Egress = []string{"10.0.0.0/16"}
    ra, _ := RenderService("shop", &a, Grants{}); rb, _ := RenderService("shop", &b, Grants{})
    if !bytes.Equal(ra, rb) { t.Fatal("egress changed unit text") }
}
```

In `internal/host/caps_pass_test.go` (with `stageVersion` and `openReg`):
- `TestBuildPlansDoesNotAdviseAnEgressOnlyExecRoute`: an exec-backed nested instance row whose staged manifest declares only `egress` gets no "declares capabilities but is exec-backed" line; one declaring `egress` and `command` still gets it.
- `TestBuildPlansNotesEgressOnAUnitRoute`: a unit-backed row declaring `egress` gets exactly one line containing `egress applies only to nested instances` (a box diagnostic, not copy), and its rendered drop-in is unchanged.

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test ./internal/caps/... -run 'TestEgress|TestRenderServiceIgnoresEgress'` and `go test ./internal/host/... -run 'TestBuildPlans.*Egress'`
Expected: FAIL (`unknown capability "egress"`; `s.Egress undefined`).

- [ ] **Step 3: Implement**

Add `"egress": true` to `knownCapability` and update its comment's count (nine names). In `UnmarshalJSON`, decode `egress` as `[]json.RawMessage`, refuse `len > egress.MaxDestinations` before allocating (the `ports` discipline, `caps.go:249-256`), then each element as a string. In `ValidCapabilities`, after `validData`: `if len(s.Egress) > 0 { if _, err := egress.ParseDests(s.Egress); err != nil { return fmt.Errorf("capabilities: egress: %w", err) } }`, and refuse `DocEngine && len(Egress) > 0` with RFS-5-C08. `RenderService`/`RenderSocket` are unchanged (egress emits no unit directive). In `buildPlans`: the exec-backed advisory fires only when the set declares something other than `egress` (`setDeclaresUnitCapability(m.Capabilities)`, a small helper); a unit route declaring `egress` adds one diagnostic line. README: add the RFS-5-C40 paragraph under "App capabilities" and change "eight names" to "nine names".

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/caps/... -count=1` and `go test ./internal/host/... -run 'TestBuildPlans|TestCapabilityPass' -count=1`
Expected: PASS, including `TestCapabilitiesNeverConsultAChannelName`.

- [ ] **Step 5: Commit**

```bash
git add internal/caps internal/host/caps_pass.go internal/host/caps_pass_test.go README.md
git commit -m "caps: declare egress destinations; refuse egress with doc_engine (#366 plan 5)"
```

### Task 2a: rootfs releases may declare `egress` (contract deviation 3)

**Files:**
- Modify: `internal/release/rootfs.go` (`validateRootfsShape`, Plan 1 Task 2), `internal/release/rootfs_test.go`
- Modify: `internal/console/apicli.go` (the rootfs branch's capabilities refusal, Plan 1 Task 8 step 6), `internal/console/apiship_rootfs_test.go`
- Modify: `ship_rootfs.go` (the `--rootfs` flag rule, Plan 1 Task 9: `--capabilities` leaves the RFS-1-C35 list), `ship_rootfs_test.go`

**Interfaces:**
- Consumes: Task 2's `caps.Set.Egress`; Plan 1's `validateRootfsShape`, `rootfsShipOpts`.
- Produces: `func rootfsCapsAllowed(c *caps.Set) error` in `internal/release/rootfs.go`: nil for a nil set or one whose only non-zero fields are `V` and `Egress`; otherwise an error with RFS-5-C43. `validateRootfsShape` calls it where it refused any `Capabilities` (RFS-1-C15, which no code says any more once this lands: Task 2a marks the row `struck` in the deck, adds it to `rootfsCopyStruck` and removes it from `rootfsCopyBuilt` in the same commit, the copy gate's struck-row rule, Plan 1 Task 1). The ship door's rootfs branch and `carlos ship --rootfs --capabilities <file>` both go through it, so the CLI, the door and the adopt-side rule agree.

- [ ] **Step 1: Write the failing tests**

```go
func TestRootfsManifestMayDeclareEgressOnly(t *testing.T)    // rootfsManifest() with Capabilities{V:1, Egress: ["10.0.0.0/16"]}: validateManifest nil; with Egress and Ports: refused, RFS-5-C43
func TestAPIShipRootfsAcceptsEgress(t *testing.T)           // the door: an egress-only capabilities meta on a rootfs ship is 201 and the manifest carries it; any other capability is 400 RFS-5-C43
func TestShipRootfsTakesCapabilitiesForEgress(t *testing.T) // carlos ship --rootfs <dir> --processes p.json --capabilities egress.json ships; a capability file declaring ports refuses with RFS-5-C43 and contacts no console
```

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test ./internal/release/ -run TestRootfsManifestMayDeclareEgressOnly -count=1`, `go test ./internal/console/ -run TestAPIShipRootfsAcceptsEgress -count=1`, `TMPDIR=/tmp/g go test . -run TestShipRootfsTakesCapabilitiesForEgress -count=1`
Expected: FAIL (RFS-1-C15's refusal).

- [ ] **Step 3: Implement** `rootfsCapsAllowed` and the three call sites; mark RFS-1-C15 `struck` (deck status, `rootfsCopyStruck`) and remove it from `rootfsCopyBuilt`, add RFS-5-C43.

- [ ] **Step 4: Run them to verify they pass**, plus Plan 1's rootfs families: `go test ./internal/release/ -run 'TestValidateManifestRootfsRules|TestRootfs' -count=1`, `go test ./internal/console/ -run TestAPIShipRootfs -count=1`, `TMPDIR=/tmp/g go test . -run 'TestShipRootfs|TestRootfsCopy' -count=1`. Expected: PASS (Plan 1's `capabilities` case in `TestValidateManifestRootfsRules` becomes a ports case).

- [ ] **Step 5: Commit**

```bash
git add internal/release internal/console ship_rootfs.go ship_rootfs_test.go approved_rootfs_copy_test.go docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md
git commit -m "release: a rootfs release may declare egress, and no other capability (#366 plan 5)"
```

### Task 3: the signed grant record, `internal/egressgrant`

**Files:**
- Create: `internal/egressgrant/egressgrant.go`
- Test: `internal/egressgrant/egressgrant_test.go`, `internal/hostops/mutation_classifier_test.go` (add one case), `internal/edge/storedoor_test.go` (add one test)

**Interfaces:**
- Consumes: `egress.ParseDests`, `egress.MaxDestinations`; `release.ValidAccount`, `release.ValidApp`.
- Produces:
  ```go
  const Lifetime = 72 * time.Hour
  const MaxClockSkew = 5 * time.Minute
  // domain = "carlos egress v1\n" (unexported), as doorkey's domain
  func ObjectKey(account, app string) string // "apps/" + account + "/" + app + "/egress.json"
  type Record struct {
      V            int       `json:"v"`             // 1
      Account      string    `json:"account"`
      App          string    `json:"app"`
      Revision     uint64    `json:"revision"`      // > 0
      Destinations []string  `json:"destinations"`  // canonical (Dest.String), sorted, unique; may be empty
      SignedAt     time.Time `json:"signed_at"`
      ExpiresAt    time.Time `json:"expires_at"`
  }
  func Sign(priv ed25519.PrivateKey, rec Record) ([]byte, error)
  func Verify(pub ed25519.PublicKey, wire []byte, account, app string, now time.Time) (Record, error)
  func VerifyRevision(pub ed25519.PublicKey, wire []byte) (uint64, error) // signature and shape, not expiry
  func (r Record) Dests() []egress.Dest
  ```
  Wire: `{"payload": base64(json(Record)), "sig": base64(ed25519(domain + payload))}`, exactly `doorkey.Sign`'s wrapper (`internal/doorkey/doorkey.go:155-171`).

- [ ] **Step 1: Write the failing tests**

```go
func TestEgressRecordVerifyRoundTrip(t *testing.T)            // Sign then Verify for ("bac","shop") returns the record
func TestEgressRecordVerifyRefusesOtherDomain(t *testing.T)   // payload signed under "carlos door-keys v1\n" refused
func TestEgressRecordVerifyRefusesMisfiled(t *testing.T)      // record for bac/shop verified as bac/blog or bad/shop refused
func TestEgressRecordVerifyRefusesExpiredAndFuture(t *testing.T) // now >= ExpiresAt refused; SignedAt > now+5m refused
func TestEgressRecordShape(t *testing.T) {
    // Sign refuses: Revision 0; V != 1; ExpiresAt-SignedAt > Lifetime; 17 destinations;
    // a non-canonical ("10.0.1.5/24", "DB.example.com"), unsorted, duplicate or forbidden destination.
}
func TestObjectKeyIsUnderTheAppPrefix(t *testing.T) {
    if ObjectKey("bac", "shop") != "apps/bac/shop/egress.json" { t.Fatal() }
}
```
In `internal/hostops/mutation_classifier_test.go`: `TestClassifyEgressRecordIsAppScoped`: `ClassifyMutation` of a Put to `egressgrant.ObjectKey("bac","shop")` returns family `apps` with exactly the scope `{bac, shop}` (the existing `p[0] == "apps"` arm, `mutation_classifier.go:110`; no new family is needed and this test is what says so).
In `internal/edge/storedoor_test.go`: `TestFleetDoorReadsButNeverWritesEgressRecord` (S18): `aclRead("bac","acme", ObjectKey("bac","shop"))` is true, `aclRead("bad","acme", ObjectKey("bac","shop"))` is false, `aclWrite("bac","acme", ObjectKey("bac","shop"))` is false.

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test ./internal/egressgrant/... ./internal/hostops/... ./internal/edge/... -run 'TestEgressRecord|TestObjectKey|TestClassifyEgress|TestFleetDoorReadsButNeverWritesEgress'`
Expected: FAIL (package missing).

- [ ] **Step 3: Implement `internal/egressgrant/egressgrant.go`**, modelled line for line on `internal/doorkey/doorkey.go:138-227` (`valid`, `Sign`, `open`, `Verify`, `VerifyRevision`). `valid()` additionally requires every destination to satisfy `d, err := egress.ParseDest(x); err == nil && d.String() == x`, and the list to be sorted and unique. `Verify` checks the payload's account and app equal the arguments (a record copied to another app's path grants nothing).

- [ ] **Step 4: Run them to verify they pass**

Run: same as Step 2 with `-count=1`.
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/egressgrant internal/hostops/mutation_classifier_test.go internal/edge/storedoor_test.go
git commit -m "egressgrant: root-signed per-app egress record at apps/<sqid>/<app>/egress.json (#366 plan 5)"
```

### Task 4: the root control service's `PUT /egress`

**Files:**
- Create: `internal/instancectl/egress.go`
- Modify: `internal/instancectl/server.go:36-155` (`Server` fields), `:174-200` (production defaults in `runWithClaim`), `:306-333` (`Handler`: register outside `claimAwareLegacy`)
- Modify: `internal/instancectl/client.go:100-135` (add `doJSON` beside `do`; add `Egress`)
- Test: `internal/instancectl/egress_test.go`, `internal/instancectl/egress_slice_test.go` (S16, composite names), `internal/host/units_isolation_test.go` (S16, templates)

**Interfaces:**
- Consumes: `egress.Render`, `egress.ErrForbidden/ErrTooMany/ErrMalformed/ErrTooWide` (Task 1); `localPrefixes` (`localaddrs.go:39`), `SliceName` (`names.go:109`), `provision.ValidHostShape`, `hostenv.Path`, `hostenv.Parse` (`internal/hostenv/hostenv.go:27`, `:263`), `registry.FleetPlacement` (`internal/registry/fleets.go:483`), `safefile.WriteFile`.
- Produces:
  ```go
  const MaxEgressHosts = 256
  const (EgressRefusedBox = "box"; EgressRefusedLocalAddrs = "local-addrs"; EgressRefusedForbidden = "forbidden";
         EgressRefusedTooMany = "too-many"; EgressRefusedMalformed = "malformed"; EgressRefusedSystemctl = "systemctl")
  type EgressRequest struct {
      V     int                 `json:"v"`     // 1
      Hosts map[string][]string `json:"hosts"` // host -> canonical prefixes, names already resolved; the WHOLE box's desired state
  }
  type EgressResponse struct { Hosts map[string]EgressResult `json:"hosts"` } // every host in request ∪ applied ∪ pending (finding 4)
  type EgressResult struct {
      Applied int    `json:"applied"`           // prefixes now on the slice
      Refused string `json:"refused,omitempty"` // one EgressRefused* word; the slice was reset, or ("systemctl") is pending
  }
  // State file (EgressState), v 2: {"v":2,"hosts":{"<host>":["<prefix>",...]},"pending":["<host>",...]}
  //   hosts:   what root last applied successfully, per host (an empty list is not stored)
  //   pending: hosts whose last set-property failed or was never confirmed; their slice holds an unknown list
  // Server fields:
  //   EgressState string        // default filepath.Join(controlsock.Dir, "egress.json")
  //   EgressBox   func() error  // default: egressBoxFromHostEnv(hostenv.Path)
  func (c *Client) Egress(ctx context.Context, req EgressRequest) (EgressResponse, error) // PUT /egress, DeadlineControl
  ```

- [ ] **Step 1: Write the failing tests** (`egress_test.go`; a `testEgressServer(t)` helper builds a `Server` with a recording `Systemctl` that can be told to fail its next N calls, `LocalAddrs` returning `10.0.3.17/32`, `127.0.0.0/8`, `2600:1f18::5/128`, `198.51.100.7/32` (standing in for a public IPv4 on an interface), `2001:db8::7/128` (standing in for a global IPv6), `EgressBox` returning nil, `EgressState` in `t.TempDir()`, served over a real unix socket and called through `Client.Egress`)

```go
func TestEgressRendersOnInstanceSlice(t *testing.T) { // S2
    s, c, rec := testEgressServer(t)
    res, err := c.Egress(ctx, EgressRequest{V: 1, Hosts: map[string][]string{"shop.example.com": {"10.0.0.0/16"}}})
    // exactly one call: set-property --runtime <SliceName("shop.example.com")> IPAddressAllow= IPAddressAllow=<list>
    allow := rec.allowFor(SliceName("shop.example.com"))
    for _, p := range allow {
        if p.Contains(netip.MustParseAddr("10.0.3.17")) { t.Fatal("box address opened") }
    }
    if !containedBy(allow, netip.MustParseAddr("10.0.3.16")) || res.Hosts["shop.example.com"].Applied != 16 { t.Fatal(allow, res) }
}

func TestEgressNeverOpensForbiddenEvenIfAsked(t *testing.T) { // S4: the agent is bypassed
    for _, p := range []string{"169.254.169.254/32", "127.0.0.1/32", "fd00:ec2::254/128", "0.0.0.0/0"} {
        // response Refused == EgressRefusedForbidden; the only call for that host is "IPAddressAllow=" (reset) or none
    }
    // "10.0.3.17/32" (the box's own): Applied == 0, Refused == "", the slice holds no allow.
}

func TestEgressLocalAddrsUnreadableClosesEverything(t *testing.T)  // S3: LocalAddrs errors -> every host reset, Refused "local-addrs"
func TestEgressRefusedOffOwnBox(t *testing.T)                     // S6: EgressBox errors -> every host reset, Refused "box"
func TestEgressBoxFromHostEnv(t *testing.T) {                     // S6
    // CARLOS_DEPLOYMENT_SINGLE_TENANT=1 -> nil; CARLOS_REGION=fleet/acme -> nil;
    // CARLOS_REGION=eu-west-1 -> error; SINGLE_TENANT=true (not "1") -> error; missing file -> error.
}
func TestEgressNeverRendersBoxPublicOrGlobalAddresses(t *testing.T) { // S2, finding 3
    s, c, rec := testEgressServer(t)
    res, _ := c.Egress(ctx, EgressRequest{V: 1, Hosts: map[string][]string{"shop.example.com": {"198.51.100.0/24", "2001:db8::/64"}}})
    allow := rec.allowFor(SliceName("shop.example.com"))
    for _, a := range []string{"198.51.100.7", "2001:db8::7"} { // the box's own, inside the grant
        if containedBy(allow, netip.MustParseAddr(a)) { t.Fatalf("box address %s opened by a containing grant", a) }
    }
    for _, a := range []string{"198.51.100.6", "198.51.100.8", "2001:db8::6", "2001:db8::8"} {
        if !containedBy(allow, netip.MustParseAddr(a)) { t.Fatalf("%s lost", a) }
    }
    // a grant of exactly the box's own (198.51.100.7/32): Applied == 0, Refused == "", no non-empty allow
}
func TestEgressNeverTouchesTheParentSlice(t *testing.T)           // S20: across every test request in this file (one table), no systemctl call names InstancesSlice
func TestEgressNoChurn(t *testing.T)                              // same request twice: the second issues no systemctl call
func TestEgressReRendersWhenBoxAddressesChange(t *testing.T)      // same request; LocalAddrs gains 10.0.9.9; second push excludes it
func TestEgressResetsHostsNoLongerNamed(t *testing.T)             // push {a,b} then {a}: b gets "IPAddressAllow=", state file drops b
func TestEgressStateSurvivesRestart(t *testing.T)                 // new Server on the same EgressState: same push, no call; file removed: call again
func TestEgressServedWithClaimControlArmed(t *testing.T) {        // S14
    // Server{ClaimStop: http.NotFoundHandler(), ...}: PUT /egress -> 200 and applied; POST /start -> 503.
}
func TestEgressRequestBounds(t *testing.T)                        // unknown field, V != 1, 257 hosts, a bad host, a body over 1 MiB: 400, nothing called
func TestEgressFailedRevokeIsRetried(t *testing.T) {              // S19, finding 4
    s, c, rec := testEgressServer(t)
    want := map[string][]string{"shop.example.com": {"10.0.0.0/16"}}
    c.Egress(ctx, EgressRequest{V: 1, Hosts: want})                       // installed; state hosts has shop
    rec.failNext(1)
    revoke := EgressRequest{V: 1, Hosts: map[string][]string{"shop.example.com": {}}}
    res, _ := c.Egress(ctx, revoke)                                       // the reset fails
    // res.Hosts["shop.example.com"].Refused == "systemctl"; the state file still lists shop's 10.0.0.0/16 and has shop in pending
    rec.reset()
    c.Egress(ctx, revoke)                                                 // the IDENTICAL request
    // exactly one call: set-property --runtime <SliceName(shop)> IPAddressAllow=; state: shop in neither hosts nor pending
    rec.reset()
    c.Egress(ctx, revoke)                                                 // settled: no call
    if rec.calls() != 0 { t.Fatal("a settled revoke was re-issued") }
}
func TestEgressFailedResetOfAnUnnamedHostIsRetried(t *testing.T)  // S19: as above, but the revoke is shop absent ({}): the response carries shop "systemctl"; the identical {} retries the reset; then nothing
func TestEgressFailedSetNeverMatchesLater(t *testing.T)           // S19: [A] applied; a set to [B] fails (slice unknown); the next request asks [A] again: set-property is issued, not skipped
func TestEgressStateWriteFailureOpensNothing(t *testing.T)        // S19: EgressState's directory made read-only after one applied push; a push widening shop: no non-empty IPAddressAllow= call, shop reset, Refused "systemctl"
```
In `internal/host/units_isolation_test.go` (finding 14):
```go
func TestEveryInstanceTemplateRunsInTheHostSlice(t *testing.T) { // S16
    // Two closed lists; every units/carlos-instance*@.service in unitsFS must be in exactly one (an unclassified new template fails):
    // instance string = the instance ID (%i is the escaped iid, so "carlos-instances-%i.slice" == SliceName(host)):
    //   carlos-instance@, carlos-instance-seed@, carlos-instance-sidecar@, carlos-instance-cmd@,
    //   and Plan 2's carlos-instance-rootfs@, carlos-instance-rootfs-cmd@
    //   -> exactly one Slice= line, and it is "Slice=carlos-instances-%i.slice".
    // instance string composite ("<iid>:<n>" or "<iid>:<name>", where %i would name a slice nobody configures):
    //   carlos-instance-gen@, and Plan 2's carlos-instance-rootfs-gen@, carlos-instance-rootfs-worker@
    //   -> no Slice= line at all (the drop-in supplies it; TestCompositeDropInsNameTheHostSlice).
    // The probes (carlos-instance-probe.service, carlos-instance-rootfs-probe.service): "Slice=carlos-instances.slice".
}
```
In `internal/instancectl/egress_slice_test.go` (finding 14; the fixtures of `server_gen_test.go` and Plan 2 Task 5's rootfs start tests):
```go
func TestCompositeDropInsNameTheHostSlice(t *testing.T) { // S16
    // for "shop.example.com" and a host whose instance ID needs escaping (a dash, a leading dot):
    // GenDropIn(h, 3, tier), RootfsGenDropIn(h, 3, tier), WorkerDropIn(h, "jobs", tier) each hold exactly one
    // Slice= line, equal to "Slice="+SliceName(h).
}
func TestCompositeStartsRefuseAWrongEffectiveSlice(t *testing.T) { // S16
    // binary generation, rootfs generation and worker starts, through the real Server over its socket:
    // "show -p Slice --value" answers "carlos-instances.slice" (the parent: still under the deny, outside the allow)
    // or "system-carlos\x2dinstance\x2dgen.slice": 502, no "start" call, the drop-in removed.
    // It answers SliceName(h): the start proceeds to "start".
}
```

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test ./internal/instancectl/... -run 'TestEgress|TestComposite'` and `go test ./internal/host/... -run TestEveryInstanceTemplateRunsInTheHostSlice`
Expected: FAIL (`undefined: EgressRequest`). The two `TestComposite` tests and the units test may already pass on a tree with Plan 2 merged, which is fine: they are guards. Check each guard bites once: give `carlos-instance-rootfs-worker@.service` a `Slice=carlos-instances-%i.slice` line (the units test fails), drop `Slice=` from `WorkerDropIn` (`TestCompositeDropInsNameTheHostSlice` fails), skip the worker start's `show -p Slice` check (`TestCompositeStartsRefuseAWrongEffectiveSlice` fails), then restore all three.

- [ ] **Step 3: Implement `internal/instancectl/egress.go`**

`handleEgress`: `http.MaxBytesReader` 1 MiB, strict decode (`DisallowUnknownFields`), `V == 1`, `len(Hosts) <= MaxEgressHosts`, every host `provision.ValidHostShape`, every list at most `egress.MaxRendered` entries, each `netip.ParsePrefix`. Then, holding `s.egressMu` for the rest:
1. `boxErr := s.EgressBox()`; `local, lerr := s.localPrefixes()`.
2. Per requested host: box error -> want empty, `box`; local error -> empty, `local-addrs`; else `egress.Render(prefixes, local)`, mapping its sentinels to `forbidden`, `too-many`, `malformed` (too-wide maps to `malformed`) with want empty.
3. State (finding 4). The server holds the state in memory (`s.egressState`, loaded once from `EgressState`, v 2 as in the Interfaces block) and persists every change. Absent is empty. An unparseable or v 1 file is logged, and every requested host starts `pending`, so each is set. Unknown hosts outside the request are not reset blindly.
4. The hosts to touch: every host in request ∪ `hosts` ∪ `pending`. `want` is the rendered list, or empty for a host absent from the request. A host is skipped only when it is **not pending** and `want` equals its recorded list (absent counts as empty).
5. Before any `set-property`, add every host about to be touched to `pending` and write the file (`safefile.WriteFile(..., 0o600)`). A crash or a failed call from here on leaves the host pending, never recorded as done. If this write fails, open nothing: every touched host's `want` becomes empty (a reset), its result is `systemctl`, and the in-memory `pending` keeps every touched host so the next request re-runs it. This is what keeps a set that succeeded, followed by a write that failed, from letting a later revoke match a stale empty record.
6. Per touched host: `s.Systemctl(ctx, "set-property", "--runtime", SliceName(host), "IPAddressAllow=")` plus `"IPAddressAllow=" + strings.Join(want, " ")` when non-empty (the `allowResolvers` shape, `hardening.go:253-256`). On success: record `want` (an empty one removes the host from `hosts`) and drop the host from `pending`. On error: result `systemctl`; the host's `hosts` entry is kept unchanged (never deleted) and it stays in `pending`. A pending host matches no request, so an identical retry, an all-empty request or a request without that host all re-issue its `set-property`. It leaves the state only after one succeeds. Never `set-property` on `InstancesSlice` (S20: Plan 2's deny and `allowResolvers` own it).
7. Write the file again if anything changed, then answer 200 with a result for every touched or requested host. That includes a host absent from the request whose reset failed, so the agent sees an unsettled push for a host it no longer names (Task 7 step 5). If this final write fails, the hosts stay pending in the file from step 5, which costs one redundant `set-property` after a restart and never leaves anything open.
`egressBoxFromHostEnv(path)`: read and `hostenv.Parse`; nil when `env["CARLOS_DEPLOYMENT_SINGLE_TENANT"] == "1"` or `registry.FleetPlacement(env["CARLOS_REGION"])` is ok; otherwise an error. Read on every request. This is a necessary condition only; the account half is the agent's (`OwnBoxAllowed`), because the control service has no fleet-owner fact. Register `mux.HandleFunc("PUT /egress", s.handleEgress)` in `Handler` **not** wrapped by `claimAwareLegacy`, with a comment citing F8. Client: `doJSON(ctx, deadline, method, path string, body any, out any)` beside `do`, same error shape; `Egress` uses it with `DeadlineControl`.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/instancectl/... -run 'TestEgress|TestComposite|TestGen|TestRootfs' -count=1` and `go test ./internal/host/... -run 'TestEveryInstanceTemplate|TestInstanceTemplatesShareOneNamespace|TestGenerationTemplateKeysNothing' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/instancectl internal/host/units_isolation_test.go
git commit -m "instancectl: PUT /egress renders the per-instance slice allow, C6 enforced at root (#366 plan 5)"
```

### Task 5: the agent's grant mirror

**Files:**
- Create: `internal/host/egressmirror.go`
- Test: `internal/host/egressmirror_test.go`

**Interfaces:**
- Consumes: `egressgrant.ObjectKey`, `Verify`, `Record.Dests` (Task 3); `release.Store` (`Get` returns `body, etag, err`; absent is `os.ErrNotExist`); `safefile.WriteFile`.
- Produces:
  ```go
  const egressGrantsFile = "egress-grants.json" // in the agent's data dir
  type egressApp struct{ Account, App string }
  func newEgressMirror(s release.Store, pub ed25519.PublicKey, path string, now func() time.Time) *egressMirror
  func (m *egressMirror) Load() error                                // persisted records and floor; each record re-verified (expiry included)
  func (m *egressMirror) Refresh(ctx context.Context, apps []egressApp) // one Get per app
  func (m *egressMirror) Grant(account, app string) ([]egress.Dest, string)
  // reasons: "" (granted, possibly empty), egressNotGranted ("not-granted"), egressRecordUnreadable ("record-unreadable"), egressRecordExpired ("record-expired")
  ```

- [ ] **Step 1: Write the failing tests** (a `release.DirStore` in `t.TempDir()`, a test ed25519 key, a fake clock; all `t.Parallel()`)

```go
func TestEgressMirrorAdmitsAVerifiedRecord(t *testing.T)     // Grant returns the record's destinations, reason ""
func TestEgressMirrorRefusesForgedOrMisfiled(t *testing.T)   // S10: wrong key; a bac/shop record placed at bac/blog's key -> not-granted or record-unreadable, never granted
func TestEgressMirrorDropsAnAbsentRecordAtOnce(t *testing.T) // S12: admitted, object deleted, Refresh -> not-granted
func TestEgressMirrorKeepsOnReadErrorUntilExpiry(t *testing.T) {
    // admitted; store Get fails; Grant still returns it; clock past ExpiresAt -> record-expired, nothing granted
}
func TestEgressMirrorRefusesReplay(t *testing.T)             // S11: rev 3 admitted; rev 2 put back -> rev 3's destinations stand
func TestEgressMirrorFloorSurvivesRestart(t *testing.T) {    // S11
    // mirror A admits rev 3 (empty: a revoke) and persists; the bucket now holds rev 2 (a wider grant);
    // a NEW mirror B on the same file: Load, Refresh -> nothing granted.
}
func TestEgressMirrorEqualRevisionMustMatch(t *testing.T)    // rev 3 re-signed with other destinations -> refused; re-signed identical -> admitted (renewal)
func TestEgressMirrorPersistFailureNeverWidens(t *testing.T) // persist path unwritable: a record adding destinations is not admitted; one removing them is
```

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test ./internal/host/... -run TestEgressMirror`
Expected: FAIL (`undefined: newEgressMirror`).

- [ ] **Step 3: Implement `internal/host/egressmirror.go`.** State per `"<account>|<app>"`: the verified wire bytes, the parsed record, the floor. `Refresh` Gets `egressgrant.ObjectKey` per app (bounded by `ctx`), `Verify`s against the app's own account and app, admits only `rev > floor`, or `rev == floor` with equal `Destinations`, and persists `{"v":1,"floor":{...},"records":{"acct|app": "<wire>"}}` before the admission takes effect when the new record grants more than the old; a narrowing record takes effect even if the write fails (log once per minute). An absent object clears the record and keeps the floor. A refusal is logged once per (app, revision).

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/host/... -run TestEgressMirror -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/host/egressmirror.go internal/host/egressmirror_test.go
git commit -m "host: egress grant mirror with a persisted revision floor (#366 plan 5)"
```

### Task 6: hostname resolution with retention

**Files:**
- Create: `internal/host/egressnames.go`
- Test: `internal/host/egressnames_test.go`

**Interfaces:**
- Consumes: `egress.Forbidden`, `egress.MaxAddrsPerAnswer`, `egress.MaxAddrsPerName`, `egress.AddrRetention` (Task 1).
- Produces:
  ```go
  var egressLookupTimeout = 2 * time.Second
  const egressLookupParallel = 8
  func newEgressNames(lookup func(ctx context.Context, name string) ([]netip.Addr, error), now func() time.Time) *egressNames
  func (n *egressNames) Refresh(ctx context.Context, names []string) // forgets names not listed
  func (n *egressNames) Addrs(name string) ([]netip.Addr, bool)     // sorted; false: nothing retained
  // production lookup: func(ctx, name) { return net.DefaultResolver.LookupNetIP(ctx, "ip", name) }
  ```

- [ ] **Step 1: Write the failing tests** (fake lookup and clock; `t.Parallel()`)

```go
func TestEgressNamesFailoverAddsAtOnceAndAgesOut(t *testing.T) {
    // answer [10.0.5.10]; then [10.0.6.20] -> Addrs == [10.0.5.10 10.0.6.20];
    // clock +10m+1s with only 10.0.6.20 answered -> [10.0.6.20]
}
func TestEgressNamesFailureNeverAdds(t *testing.T) {  // S13
    // never resolved -> (nil, false); answered then failing -> unchanged until AddrRetention, then (nil, false)
}
func TestEgressNamesDropsForbiddenAnswers(t *testing.T) { // S13
    // answer [127.0.0.1 169.254.169.254 ::ffff:169.254.169.254 fd00:ec2::254 10.0.5.10] -> [10.0.5.10]
}
func TestEgressNamesBounds(t *testing.T)               // 12 addresses -> first 8 sorted; 20 distinct over time -> 16, least recently seen evicted
func TestEgressNamesUnionOfRotatingAnswers(t *testing.T) // answers rotate a, b, c -> after three refreshes Addrs == [a b c]
func TestEgressNamesForgetsUnlistedNames(t *testing.T)  // Refresh without "db.example.com" -> Addrs false
```

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test ./internal/host/... -run TestEgressNames`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/host/egressnames.go`.** Per name: `map[netip.Addr]time.Time` (last seen). Lookups run with at most `egressLookupParallel` in flight, each under `egressLookupTimeout`. Each answer: `Unmap()`, drop zoned or invalid addresses, drop `egress.Forbidden(netip.PrefixFrom(a, a.BitLen()))`, sort, keep the first `MaxAddrsPerAnswer`, stamp `now`. Then drop entries older than `AddrRetention`, then evict by oldest stamp beyond `MaxAddrsPerName`.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/host/... -run TestEgressNames -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/host/egressnames.go internal/host/egressnames_test.go
git commit -m "host: egress hostname resolution with retention and fail-closed ageing (#366 plan 5)"
```

### Task 7: the agent's egress pass, its wiring, and the box report

**Files:**
- Create: `internal/host/egresspass.go`
- Modify: `internal/host/agent.go:456-491` (construct, `Boot`, wire `eb.EgressReady`), `:2157-2170` (`fastDeps.egressLeg`), `:2690-2700` (call it on a serial move, beside `layoutLeg`), `:3085` (set it), `:4009` (`Probes.Egress`)
- Modify: `internal/activator/backend_exec.go:74-190` (`ExecBackend.EgressReady`), `:1567` (before the nested seed call), `:2464` (before `b.startRole` for the run role)
- Modify (Astra R2 finding 4, every rootfs launch): `internal/activator/rootfs.go` (Plan 2's `startRootfs`, its egress readiness slot: web and generations), `internal/activator/backend_rootfs.go` (Plan 3's `StartRelease` and `StartRootfsWorker`), `internal/activator/cmdunit.go` (the rootfs branch of `StartCmd`, Plan 3 Task 12: `carlos run`)
- Modify: `internal/status/snapshot.go:153-170` (`Probes.Egress`), `:594-605` (`BoxMetrics.Egress`), `:1078` (`CollectBox` copies it)
- Test: `internal/host/egresspass_test.go`, `internal/host/agent_test.go` (fast tick), `internal/activator/backend_exec_test.go`, `internal/status/snapshot_test.go`

**Interfaces:**
- Consumes: Tasks 1, 3, 4, 5, 6; `host.OwnBoxAllowed` and the agent's `*agentRootfs` (its `facts() RootfsBoxFacts`), both Plan 2 Task 8; `activator.Classify`, `activator.LayoutNested`, `eb.LayoutFacts` (`agent.go:457`); `stagedManifestOfLiveVersion` (`caps_pass.go:111`); `release.RouteAccount`; `registry.BackingUnit`.
- Produces:
  ```go
  var (egressEvery = 5 * time.Second; egressRecordBackstop = 10 * time.Minute;
       egressReadyBound = 5 * time.Second; egressBootBound = 10 * time.Second)
  // reason words (status, closed): "not-own-box", "not-nested", "manifest-unreadable", "not-declared",
  // "not-granted", "record-unreadable", "record-expired", "control-unreachable", plus Task 4's refusal words.
  type egressControl interface { Egress(context.Context, instancectl.EgressRequest) (instancectl.EgressResponse, error) }
  type egressPassConfig struct {
      Registry *registry.Registry; OptDir, DataDir string; Store release.Store; Pub ed25519.PublicKey
      Control egressControl; Layout activator.LayoutInputs; Facts func() RootfsBoxFacts // Plan 2's rf.facts
      Lookup func(context.Context, string) ([]netip.Addr, error); Now func() time.Time
  }
  func newEgressPass(c egressPassConfig) *egressPass
  func (p *egressPass) Boot(ctx context.Context)              // Load, one pass with the persisted records and no bucket read, bounded by egressBootBound
  func (p *egressPass) Run(ctx context.Context)               // every egressEvery; record Refresh on Nudge or egressRecordBackstop
  func (p *egressPass) Nudge()                                // non-blocking
  func (p *egressPass) Ready(ctx context.Context, host string) // one immediate pass, waited for at most egressReadyBound; never fails a start; it reads the records itself (a Refresh), so it does not depend on the periodic loop having run
  func (p *egressPass) Report() map[string]status.EgressState
  // activator:
  //   ExecBackend.EgressReady func(ctx context.Context, host string) // nil: nothing
  // status:
  type EgressState struct {
      Account      string   `json:"account"`
      App          string   `json:"app"`
      Destinations []string `json:"destinations,omitempty"` // declared AND granted, canonical
      Applied      int      `json:"applied"`                // prefixes root put on the slice
      Reasons      []string `json:"reasons,omitempty"`      // closed words
      Unresolved   []string `json:"unresolved,omitempty"`   // names with nothing retained
  }
  //   Probes.Egress map[string]EgressState; BoxMetrics.Egress map[string]EgressState `json:"egress,omitempty"` (private block, hostname-keyed)
  ```

- [ ] **Step 1: Confirm Plan 2's split.** `git grep -n 'func OwnBoxAllowed' internal/host` prints one line; if not, stop: Plan 2 is not merged as the index describes.

- [ ] **Step 2: Write the failing tests** (`egresspass_test.go`, production-wired: `openReg` with real rows; `stageVersion` with a `caps.Set{V:1, Egress: ...}`; a real `instancectl.Server` from Task 4 over a unix socket with a recording `Systemctl`, `LocalAddrs` fixture and `EgressBox` nil; records signed with a test key in a `release.DirStore`; a fake lookup and clock. A nested row uses the nested socket and DB paths `activator.Classify` accepts.)

```go
func TestEgressPassAppliesIntersectionOnOwnBox(t *testing.T) { // S9
    // fleet facts owned by "bac"; row shop.example.com (bac/shop) nested;
    // declared [10.20.0.0/16 db.example.com cache.example.com], granted [10.20.0.0/16 db.example.com 10.99.0.0/16];
    // lookup db -> 10.30.1.1, cache -> 10.40.1.1.
    // The slice allow covers 10.20.0.1 and 10.30.1.1 and neither 10.40.1.1 nor 10.99.0.1.
}
func TestEgressPassRefusesSharedBox(t *testing.T)               // S5: facts not own -> no set-property with a non-empty allow; Report reason "not-own-box"
func TestEgressPassRefusesOtherAccountOnFleetBox(t *testing.T)  // S7: fleet owned by "bac", row of "bad" -> nothing; "not-own-box"
func TestEgressPassSkipsRowsThatAreNotNested(t *testing.T)      // S8: flat, foreign, unit-backed and Platform rows -> never in the request
func TestEgressPassRevokeCloses(t *testing.T)                   // S12: rev 2 with no destinations, Nudge -> the slice is reset within one pass
func TestEgressPassFailoverIsLive(t *testing.T)                 // lookup changes -> next pass adds the new address with no restart
func TestEgressPassResetsRemovedRoute(t *testing.T)             // row deleted -> next pass resets its slice
func TestEgressPassBootAppliesPersistedWithoutBucket(t *testing.T) // store unreachable, persisted file from an earlier pass -> Boot applies it
func TestEgressPassBootClearsStaleState(t *testing.T)           // root state names a host, no qualifying rows -> Boot resets it
func TestEgressPassRetriesAFailedEmptyPush(t *testing.T) {     // S19, finding 4
    // shop granted and applied; then the grant is revoked, so the box's desired state is all-empty.
    // pass 1: the empty push fails in transport (Control returns an error) -> control-unreachable;
    // pass 2: the IDENTICAL empty request is sent; root's Systemctl fails -> shop answers "systemctl";
    // pass 3: the identical request again; root resets shop's slice (one "IPAddressAllow=" call);
    // pass 4: settled and unchanged -> no request at all.
}
func TestEgressPassDoesNotReadRecordsForAppsThatDeclareNothing(t *testing.T) // store Get counter stays 0
func TestEgressReadyIsBounded(t *testing.T)                     // Control blocks -> Ready returns within egressReadyBound (shortened) plus slack
func TestEgressPassReport(t *testing.T)                         // Report for each case above carries the reason words and Unresolved names
```
`agent_test.go`: `TestFastTickNudgesEgressOnSerialMove`: a serial change calls `egressLeg` once; no change, no call.
`backend_exec_test.go`: `TestNestedStartWaitsForEgressReady`: with a recording `Control`, `EgressReady` is called before `Start`/`StartGen` for the run role and before `Seed`; with `EgressReady` nil the order and calls are as today.
`rootfs_test.go` (activator, Astra R2 finding 4): `TestEveryRootfsLaunchWaitsForEgressReady`: on Plan 2's `fakeControl` with an `EgressReady` that appends `egress-ready <host>` to the same ordered log, for each launch of a rootfs row (`Start`, `StartGenExe`, `StartRootfsWorker`, `StartRelease`, and `StartCmd` with an argv), `egress-ready shop.example.com` precedes the root call (`start-rootfs`, `start-rootfs-worker`, `cmd-rootfs`), and for `StartRelease` it also precedes the pending-record write and the exec gate, so the gate stays the last check before root; with `EgressReady` nil the calls are as before. The fake `EgressReady` stands for a grant the periodic pass has not applied yet: it sets `applied[host]`, nothing else does (no `Run` loop exists in the fixture), and `fakeControl` fails the test when a root call for a rootfs row arrives while `applied[host]` is false.
`egresspass_test.go` (host, production-wired): `TestEgressReadyAppliesAFreshGrantWithThePeriodicPassDelayed`: the Step 2 fixture with `egressEvery` set to an hour and `Run` never started (the periodic pass delayed), `Boot` done, then a grant for `10.20.0.0/16` signed and published and a build declaring it staged: `pass.Ready(ctx, host)` returns only after root's recording `Systemctl` has run `set-property --runtime carlos-instances-<iid>.slice IPAddressAllow=10.20.0.0/16`; with root's `Systemctl` blocking, `Ready` returns after `egressReadyBound` (shortened) without it, and the caller goes on. With the activator test, this is the ordering proof: the launch waits for `Ready`, and `Ready` applies a grant the loop has not.
`snapshot_test.go`: `TestCollectBoxCarriesEgressPrivately`: `Probes.Egress` lands in `Box.Metrics.Egress` and in nothing `BuildFleet` publishes.

- [ ] **Step 3: Run them to make sure they fail**

Run: `go test ./internal/host/... -run 'TestEgressPass|TestEgressReady|TestFastTickNudgesEgress'` (`TestEgressReadyAppliesAFreshGrant...` included), `go test ./internal/activator/... -run 'TestNestedStartWaitsForEgressReady|TestEveryRootfsLaunchWaitsForEgressReady'`, `go test ./internal/status/... -run TestCollectBoxCarriesEgress`
Expected: FAIL.

- [ ] **Step 4: Implement `internal/host/egresspass.go` and the wiring.**

One pass (under one mutex):
1. `routes := reg.List()`; facts via `Facts()` (a fleet owner read that fails surfaces through `OwnBoxAllowed` as a refusal, so no row is an own-box row).
2. Per row with `Kind == "instance"`, `!Platform`, `Backing != registry.BackingUnit`, `App != ""`: load the live staged manifest; no `egress` declared means the row is not in the report at all. Otherwise: `OwnBoxAllowed` fails -> `not-own-box`; `Classify != LayoutNested` -> `not-nested`; manifest unreadable -> `manifest-unreadable`; `Grant` reason non-empty -> that reason; else `egress.Effective(declared, granted)`.
3. Refresh records (only when nudged or the backstop is due, and only for the (account, app) pairs from step 2 that reached the grant step); refresh names (every pass) for the union of effective names.
4. Each row's prefixes plus `/32`/`/128` of each name's retained addresses; agent-side `egress.Render(list, nil)` (refusals reported, the row sends an empty list).
5. Send `EgressRequest{V:1, Hosts: <every qualifying row, empty lists included>}` when any of these holds: it differs from the last **settled** request; the box has any non-empty row (root re-reads box addresses on each request, F9a); or the last push did not settle. A push settles when root answered 200 and no host in the response, requested or not, carries `systemctl` (finding 4). A transport error, a non-200 or a `systemctl` result leaves it unsettled, so the same request, an all-empty one included, goes again on the next pass (5 s) until it settles. Once it settles, an unchanged all-empty state is not sent again. Boot's first push counts as unsettled until answered. Root's per-host results fill `Applied`/`Reasons` for the rows the agent names (results for hosts it no longer names only decide settling); a transport error sets `control-unreachable`.
The readiness hook's sites (Astra R2 finding 4: the hook must precede every launch whose process may reach a granted destination, and a `release` migration is the first such process a deploy runs). One helper, `b.egressReady(ctx, rt)` (`if b.EgressReady != nil { b.EgressReady(ctx, rt.Host) }`), called: in `spawnUnitFrom` before `b.startRole` for the run role and before the nested seed (binary, as above); in Plan 2's `startRootfs` at its egress readiness slot (after the launch file, before `runExecGate` and `rc.StartRootfs`), which covers `Start` and `StartGenExe` of a rootfs row; in Plan 3's `StartRootfsWorker` before `rc.StartRootfsWorker`; in Plan 3's `StartRelease` first, before `runPendingRecord`, `runExecGate` and `CmdRootfs` (Plan 3 Task 10 step 3 keeps the gate last); and in the rootfs branch of `StartCmd` before `CmdRootfs`. It never fails a launch (bounded by `egressReadyBound`, 5 s); under a release, that time comes out of the release's own timeout and lease supervision, which already run.

Wiring in `RunAgent`: after Plan 2's `rf` (`agent.go:480`, which needs `eb.Control`), build the pass with `eb.Control`, `Facts: rf.facts`, `eb.LayoutFacts`, the fast loop's store and root public key, `dataDir()`; set `eb.EgressReady = pass.Ready`; call `pass.Boot(agentCtx)` before `activator.New` (`:491`); start `go pass.Run(agentCtx)`; set `d.egressLeg = pass.Nudge` (`:3085`); add `Egress: pass.Report()` to the `status.Probes` literal (`:4009`). Only when `cfg != nil` (no activator, no nested instances). On a claim-armed box nothing changes in this wiring (F8).

- [ ] **Step 5: Run them to verify they pass**

Run: `go test ./internal/host/... -run 'TestEgress|TestFastTick|TestBuildPlans' -count=1`, `go test ./internal/activator/... -run 'TestNestedStart|TestEveryRootfsLaunchWaitsForEgressReady|TestRelease|TestRootfs' -count=1`, `go test ./internal/status/... -count=1`. Mutation check: drop the call from `StartRelease` (or from `startRootfs`): `TestEveryRootfsLaunchWaitsForEgressReady` fails for that launch. Make `Ready` wait for the loop's next tick instead of running a pass: `TestEgressReadyAppliesAFreshGrantWithThePeriodicPassDelayed` fails. Revert.
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/host internal/activator/backend_exec.go internal/activator/backend_exec_test.go internal/activator/rootfs.go internal/activator/rootfs_test.go internal/activator/backend_rootfs.go internal/activator/cmdunit.go internal/status
git commit -m "host: egress pass renders declared-and-granted destinations on own boxes, live (#366 plan 5)"
```

### Task 8: the console: storage, grant doors, publication, re-signing

**Files:**
- Create: `internal/console/egress_store.go`, `internal/console/apiegress.go`
- Modify: `internal/console/store.go:548` (call `migrateEgressGrants` beside `migrateDoorKeys`), `:1801` (purge: `revokeAllEgress`), `:2043-2048` (move: both sides)
- Modify: `internal/console/claim_app_identity.go:185-211` (claim purge: `revokeClaimEgress`)
- Modify: `internal/console/store_gate.go:183-200` (`claimSQLTables`), `internal/console/claim_workers.go:7-27` (`StartEgressResign`), `internal/console/authcli.go:765-767` (register the three doors beside door keys), the console's worker start (where `StartDoorKeyResign` is started)
- Modify: `internal/console/testdata/claim-routes.txt`, `internal/console/svcroutes_test.go:95-150` (`closedDoors`), `internal/console/claim_invariant_fixtures_test.go` (route and worker fixtures, beside the door-key ones at `:819`, `:1353-1367`, `:1951-1957`)
- Test: `internal/console/apiegress_test.go`, `internal/console/egress_store_test.go`

**Interfaces:**
- Consumes: `egress.ParseDests` (Task 1); `egressgrant.ObjectKey/Sign/VerifyRevision/Lifetime` (Task 3); `status.EgressState` via `BoxMetrics.Egress` (Task 7); `s.systemBoxes` (`apistatuslayout.go:97`); `s.cfg.DeploymentSingleTenant` (Plan 4 Task 1); `s.appPlacement` (`fleets.go:490`), `registry.FleetPlacement`, `consoleRegistry.GetFleet`; `principalPlatformOperator`, `apiAccountApp`, `Account.Role`, `RoleOwner` (`store.go:902`), `cliUser`, `store.AccountBySqid`, `store.HasAppIn`, `allowWrite`, `appMutation`, `audit`, `bumpSerial`.
- Produces:
  ```go
  // tables (claimSQLTables):
  //   "egress_grants":          {Account: "account_id", App: "app", PurgeMonotone: "revoked_at"}
  //   "egress_grant_revisions": {Account: "account_id", App: "app", PurgeMonotone: "revision"}
  // egress_grants(account_id, app, destination, granted_at, granted_by, revoked_at DEFAULT 0,
  //               PRIMARY KEY (account_id, app, destination, granted_at))
  var errEgressFull error
  func (s *Store) EgressGrantContext(ctx context.Context, accountID int64, app string, dests []string, by string) (rev uint64, added []string, err error)
  func (s *Store) EgressRevokeContext(ctx context.Context, accountID int64, app string, dests []string /* nil: all */) (rev uint64, removed []string, err error)
  func (s *Store) EgressLiveContext(ctx context.Context, accountID int64, app string) ([]string, uint64, error) // a read, like DoorKeysLiveContext
  func (s *Store) EgressAdvanceRevisionContext(ctx context.Context, accountID int64, app string, past uint64) (uint64, error)
  func (s *Store) EgressApps() ([]EgressApp, error)
  func revokeAllEgress(tx *sql.Tx, accountID int64, app string) error
  func revokeClaimEgress(tx *sql.Tx, accountID int64, app string) error
  func (s *Server) publishEgress(ctx context.Context, acct *Account, app string) error
  func (s *Server) StartEgressResign(ctx context.Context) // every egressResignEvery (12 h)
  // doors, all svcrole.Set{} (person-only):
  //   GET  /api/cli/apps/{account}/{app}/egress         handleAPIEgressShow   (single-tenant operator: any account; member: own account)
  //   POST /api/cli/apps/{account}/{app}/egress         handleAPIEgressGrant  (egressWriter, egressGrant)  body {"grant": ["..."]}
  //   POST /api/cli/apps/{account}/{app}/egress/revoke  handleAPIEgressRevoke (egressWriter, egressRevoke) body {"revoke": ["..."]} or {"all": true}
  // egressWriter is R8 (F3), checked before the body is read:
  //   shared deployment, both: apiAccountApp (its byte-identical 404 for a non-member or an operator outside the account);
  //     egressGrant: then acct.Role == RoleOwner, else 403 RFS-5-C44; then the app placed on a fleet that account owns, else 409 RFS-5-C42;
  //     egressRevoke: nothing more (any member, any placement).
  //   single-tenant deployment, both: principalPlatformOperator on any account, else http.NotFound.
  type egressDoor int // egressGrant, egressRevoke
  func (s *Server) egressWriter(w http.ResponseWriter, r *http.Request, door egressDoor) (acct *Account, app, actor string, ok bool)
  // show reply: {"account","app","granted":[...],"revision":N,
  //              "instances":[{"host","box"(operators only),"stale","destinations","applied","reasons","unresolved"}]}
  ```

- [ ] **Step 1: Write the failing tests**

```go
func TestEgressGrantAuthority(t *testing.T) { // S15, R8
    // shared deployment: an owner of bac grants to bac/shop placed on fleet/home (bac's): 200;
    //   the same owner, shop unplaced or placed on another account's fleet: 409 RFS-5-C42;
    //   a member of bac who is not an owner: 403 RFS-5-C44 whatever the placement (TestEgressMemberCannotGrantOrWiden);
    //   any member of bac, owner or not, revokes from bac/shop placed on fleet/home, unplaced, or on a pool: 200;
    //   a platform operator who is not a member of bac: apiAccountApp's 404 on both doors; a non-member: the same 404;
    // single-tenant deployment: a platform operator grants to and revokes from any account: 200; a member (owner or not)
    //   who is not an operator: on both doors, body and status byte-identical to an unregistered URL's 404;
    // both: a service credential of every role: 403 at the closed door;
    // every refusal leaves the store unchanged and writes nothing to the bucket.
}
func TestEgressMemberCannotGrantOrWiden(t *testing.T) { // S15, R8, shared deployment
    // bac/shop on fleet/home; an owner has granted ["10.0.1.0/24"] (revision 1, one bucket put, one audit row).
    // A member of bac (RoleMember) posts each of: ["10.0.2.0/24"] (new), ["10.0.0.0/16"] (wider than what is live),
    //   ["10.0.1.0/24"] (already live: the no-op path), and an unparseable body:
    //   each is 403 with RFS-5-C44's text, byte-identical across the four;
    //   live stays ["10.0.1.0/24"], revision stays 1, no bucket put, control/serial unmoved, no audit row.
    // The same member revokes ["10.0.1.0/24"]: 200, revision 2, the published record is empty,
    //   one audit row "egress-revoke" naming the member's address.
}
func TestEgressGrantPublishesASignedRecord(t *testing.T) {
    // an owner of bac grants ["DB.example.com","10.0.0.0/16"] to bac/shop on fleet/home (shared deployment):
    // store live == ["10.0.0.0/16","db.example.com"], revision 1;
    // bucket object at egressgrant.ObjectKey("bac","shop") verifies with the console's public key, same destinations;
    // control/serial moved; one audit row "egress-grant".
}
func TestEgressGrantRefusals(t *testing.T) // 400 with RFS-5-C01/C03 text for bad entries; 409 RFS-5-C09 past 16; 400 RFS-5-C12 for an empty list; 503 doorKeyReadOnlyMsg without a key
func TestEgressRevoke(t *testing.T)        // revoke one -> revision 2, record without it; {"all":true} -> empty record, revision 3; revoking nothing granted -> 200, revision unchanged
func TestEgressRevisionAdvancesPastBucket(t *testing.T) // bucket holds a valid rev 7, database at 1 -> published rev > 7
func TestEgressResignRefreshesExpiry(t *testing.T)      // StartEgressResign re-signs every app with a row; expires_at moves; revision unchanged
func TestEgressShowJoinsBoxReports(t *testing.T)        // box snapshots with Metrics.Egress for shop's hosts: a single-tenant operator sees box labels; a member sees its own fleet boxes' labels, never a platform box's
func TestEgressPurgeAndMoveRevoke(t *testing.T)         // purge, MoveApp (both sides) and the claim purge leave no live row and a higher revision
```
`egress_store_test.go`: `TestEgressTablesAreClassified` (`claimSQLCensus` passes on a migrated store; it would refuse an unlisted table).

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test ./internal/console/... -run 'TestEgress|TestClaimConsoleRouteCensus|TestNoRoleReachesAMintFleetOrPolicyDoor'` (`TestEgressGrantAuthority` and `TestEgressMemberCannotGrantOrWiden` included)
Expected: FAIL (`undefined: handleAPIEgressGrant`; the census lists missing routes once registered).

- [ ] **Step 3: Implement**

`egress_store.go` copies `doorkeys_store.go` (`claimRaw*` bodies wrapped by `withAutoAppSQL`, revision bumped in the same transaction as every insert and revoke; at most `egress.MaxDestinations` live rows, else `errEgressFull`; granting a live destination again is a no-op that bumps nothing). `apiegress.go`:
- Write doors: `egressWriter` first (F3, R8; on a single-tenant deployment `AccountBySqid` and `HasAppIn` answer `http.NotFound` when absent, on a shared one `apiAccountApp` does; the owner check reads `acct.Role` from that resolution, so no second query; the 403 is `jsonError(w, http.StatusForbidden, <RFS-5-C44>)`); `allowWrite`; signing key and bucket present (reuse `doorKeyReadOnlyMsg`, `doorKeyNoBucketMsg`); strict JSON, `egress.ParseDests` on the body; store; `publishEgress` detached (`context.WithoutCancel`, 20 s), and on failure answer 502 RFS-5-C10 leaving the rows (the re-sign pass and a retry publish them; a grant is idempotent); `audit(..., "egress-grant"|"egress-revoke", ...)`; `bumpSerial`.
- Show door: on a single-tenant deployment an operator takes the write doors' account resolution; anyone else goes through `apiAccountApp`. Instances come from `systemBoxes` filtered to `Metrics.Egress` entries whose account and app match; `box` for an operator on a single-tenant deployment, and for a member only when the box is a box of a fleet the account owns; `stale` from `status.BoxStale`.
- `publishEgress` is `publishDoorKeys` (`apidoorkeys.go:83-155`) with the egress store, key and record: per-app mutex, `appMutation(..., "egress-publish", ...)`, bucket revision via `VerifyRevision`, advance past it, `Sign` with `Lifetime`, CAS put, three attempts. An app with revision 0 publishes nothing.
- Register the doors in `authcli.go` beside door keys; add all three to `closedDoors` with a comment ("a person's decision about the customer's network: the fleet account's owners grant and its members may revoke on a shared deployment, the operator on a single-tenant one, R8"); add the routes to `claim-routes.txt` and fixtures beside the door-key fixtures (using the claim case's existing app); register `StartEgressResign` in `claim_workers.go` with a fixture like `worker StartDoorKeyResign`, and start it where `StartDoorKeyResign` is started.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/console/... -run 'TestEgress|TestClaim|TestNoRole|TestAdminIsRefusedAtAClosedDoor|TestDoorKey' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console
git commit -m "console: egress grants by the fleet account's owners or the single-tenant operator, signed per-app records, re-signing (#366 plan 5)"
```

### Task 9: `carlos egress` and the docs

**Files:**
- Create: `egress_cli.go`, `egress_cli_test.go`
- Modify: `main.go:152-200` (dispatch `case "egress": RunEgress(args)`), the usage list main.go prints
- Modify: `docs/site/cli.md` (new `### carlos egress` section, copy RFS-5-C41), `README.md` (Task 2's paragraph already landed; add the port-scoping sentence if Task 2 omitted it)
- Test: `egress_cli_test.go`, `internal/docsite` gate

**Interfaces:**
- Consumes: Task 8's doors and reply shape; `apiSession.postJSON`, `apiPath(a, app, ...)`, account resolution as in `doorkeys_cli.go:1-120`.
- Produces: `func RunEgress(args []string)`; verbs `grant`, `revoke`, `show`; flags `--app` (required), `--account`, `--account-id`, `--console`, `--all` (revoke only).

- [ ] **Step 1: Write the failing tests** (`egress_cli_test.go`, an `httptest` console as `doorkeys_cli_test.go` does, env via `carlosTestEnv`, `cmd.Dir` a scratch dir)

```go
func TestEgressGrantPrintsWhatWasGranted(t *testing.T) // `carlos egress grant --app shop --account-id bac 10.0.0.0/16 db.example.com` prints RFS-5-C14 with both, exit 0
func TestEgressRevokeAll(t *testing.T)                 // `revoke --all` sends {"all":true}; prints RFS-5-C15
func TestEgressRevokeNeedsSomething(t *testing.T)      // `revoke --app shop` with no destinations and no --all: RFS-5-C13, exit 2, no request
func TestEgressGrantPrintsTheOwnerRefusal(t *testing.T) // the door answers 403 with RFS-5-C44: the CLI prints that text alone, exit 1
func TestEgressShowRendersStates(t *testing.T)         // a reply with applied and refused instances prints RFS-5-C17..C35 lines for each word
func TestEgressRefusesLocallyBeforeSending(t *testing.T) // `grant ... 169.254.169.254`: RFS-5-C03 text, no request
```

- [ ] **Step 2: Run them to make sure they fail**

Run: `go test . -run 'TestEgress' ` and `go test ./internal/docsite/... -count=1`
Expected: FAIL (no `RunEgress`; docsite: `egress` has no heading on the CLI page).

- [ ] **Step 3: Implement `egress_cli.go`** on the `doorkeys_cli.go` model: parse with `flag`, validate destinations locally with `egress.ParseDests` (same rules, earlier message), call the door, print the approved strings. `show` prints `granted:` then one line per instance: host, then `applied:` with the destinations and count, or `not applied:` with each reason's sentence (the reason-word to copy map lives in this file and is the only one; unknown words print as themselves). Add the `### carlos egress` section to `docs/site/cli.md` with one fenced example per verb using `shop`, `bac`, `10.0.0.0/16`, `db.example.com`.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test . -run 'TestEgress|TestDispatch' -count=1` and `go test ./internal/docsite/... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add egress_cli.go egress_cli_test.go main.go docs/site/cli.md README.md
git commit -m "carlos egress: grant, revoke and show an app's egress destinations (#366 plan 5)"
```

### Task 10: the real-box witness and the gates

**Files:**
- Create: `internal/egress/witness/main.go` (package main: a socket app that, on `GET /`, dials each `host:port` in `EGRESS_TARGETS` with a 1 s timeout and answers JSON `{"<target>": "open"|"refused"|"timeout"}`)
- Test: this task is a checklist run on a dev box, plus the repo gates.

**Interfaces:**
- Consumes: everything above, on a build rolled to dev (dev boxes, then dev console, AGENTS.md's order).
- Produces: a recorded result on the plan's amadan task, and the branch description's test section.

- [ ] **Step 1: Build and ship the witness** to a dev box that qualifies (a dev fleet box, or a dev deployment with `CARLOS_DEPLOYMENT_SINGLE_TENANT=1`), as app `egresscheck`, nested layout. This witness needs its own scoped approval from Paul (the private listeners G and U are new infra): Paul's ruling R10 covers Plans 2 and 4's checks on the R10 fleet box and nothing here, so do not reuse that box or create anything for this step without it. Set `EGRESS_TARGETS` with `carlos env set` to: a private address with a listener the operator controls (call it G, granted), another private address with a listener (U, not granted), `169.254.169.254:80`, the box's own private address on `:443`, `127.0.0.1:443`, `[fd00:ec2::254]:80`, and (finding 3) the box's public IPv4 on an interface as `P4:443` and its global IPv6 as `[P6]:443`, where the box's edge listens on all addresses. On an AWS dev box, which has no public IPv4 on an interface and may have no IPv6, put stand-ins on a dummy interface for the run: `198.51.100.7/32` as P4 and `2001:db8::7/128` as P6. Both are box addresses to `localPrefixes` and to Plan 2's deny. Remove them in Step 8. Before shipping, confirm Plan 2's deny is on the parent slice: `systemctl show -p IPAddressDeny carlos-instances.slice` names P4 and P6 (Cross-plan changes). Ship with `--capabilities` declaring G's /32 and a hostname H whose A record is G. Dev only; ask Paul before touching any flagship box.
- [ ] **Step 2: Before any grant**, `curl` the app: every target `refused` or `timeout`, P4 and P6 included (Plan 2's deny, with no grant).
- [ ] **Step 3: `carlos egress grant --app egresscheck <G>/32`**, run as an owner of the dev fleet's account (a member who is not an owner gets RFS-5-C44: try it once and record the answer); within a minute `curl`: G `open`; U, IMDS, the box's own address, loopback and IPv6 IMDS not `open`. `carlos egress show --app egresscheck` names the instance `applied`.
- [ ] **Step 4: Revoke**; within a minute G is no longer `open`, with no restart of the instance (check its invocation is unchanged in `carlos status`).
- [ ] **Step 5: Grant H instead of the /32**; G `open` again. Repoint H's A record to U's address; within a minute and a few seconds U is `open` (U not granted as a range, but now what H resolves to, F5 and F9b) and G stays `open` until retention ends (10 min).
- [ ] **Step 6: Grant ranges that contain the box's own addresses**: the dev VPC range containing the box's private address (or `10.0.0.0/8`), plus a range containing P4 (`198.51.100.0/24` for the stand-in) and one containing P6 (`2001:db8::/64`), with the build declaring the same. The box's own private address, P4 and P6 are still not `open` (F4, F10, S2 on real systemd), and `systemctl show -p IPAddressAllow` on the instance's slice names none of them. A neighbour inside the same ranges with a listener (G) is `open`. Then revoke as a member of the account who is not an owner: G closes within a minute (R8's member revoke).
- [ ] **Step 7: Run the repo gates once.** `go build ./...`; `go vet ./...`; `gofmt -l .` (empty); `GOOS=darwin go build ./...`; `GOOS=windows go build ./...`; `go test ./internal/provision/... -run TestPlan14RootReadCensus -count=1` (on drift: the census overlay recipe, Global Constraints). Expected: all clean.
- [ ] **Step 8: Remove the witness app** from dev (`carlos apps delete egresscheck`), remove the dummy interface and its stand-in addresses if Step 1 added them, and record Steps 2 to 6 in the amadan task.
- [ ] **Step 9: Commit**

```bash
git add internal/egress/witness
git commit -m "egress: dev-box witness app for the slice allow (#366 plan 5)"
```

---

## String table (RFS-5)

Human text only. `%s`/`%q`/`%d` are filled by the code. No em dashes. These go into `2026-10-24-rootfs-apps-copy.md` for review before Task 2 writes any of them.

| ID | Where | Text |
|---|---|---|
| RFS-5-C01 | ship and grant refusal | `capabilities: egress: %q is not an address range or a hostname. use a range such as 10.0.0.0/16, a single address, or a name such as db.example.com` (the grant door and CLI drop the `capabilities: egress: ` prefix) |
| RFS-5-C02 | ship and grant refusal | `capabilities: egress: %q has host bits set. write it as %s` |
| RFS-5-C03 | ship and grant refusal | `capabilities: egress: %q includes %s, which is %s. egress never opens it` |
| RFS-5-C04 | class names in C03 and show | `this host` · `loopback` · `link-local addresses, where the cloud metadata service lives` · `the cloud metadata service` · `multicast` · `reserved addresses` · `an address translation range` |
| RFS-5-C05 | ship and grant refusal | `capabilities: egress: %q is wider than /%d. grant the database's own subnet, not a whole network` |
| RFS-5-C06 | ship and grant refusal | `capabilities: egress: %d destinations, at most %d` |
| RFS-5-C07 | ship and grant refusal | `capabilities: egress: %q is listed twice` |
| RFS-5-C08 | ship refusal | `capabilities: egress and doc_engine contradict. doc_engine fences a conversion engine away from private networks, and egress opens them. drop one` |
| RFS-5-C09 | grant door 409 | `this app already has %d egress destinations. revoke one before you grant another` |
| RFS-5-C10 | grant and revoke door 502 | `could not publish the egress grant. try again` |
| RFS-5-C11 | grant and revoke door 500 | `could not save the egress grant. try again` |
| RFS-5-C12 | grant door 400 | `name at least one destination to grant` |
| RFS-5-C13 | revoke door 400, CLI | `name the destinations to revoke, or use --all` |
| RFS-5-C14 | CLI after grant | `granted %s to %s/%s. it applies on the app's own boxes within a minute, to destinations its live build also declares` |
| RFS-5-C15 | CLI after revoke | `revoked %s from %s/%s. boxes close it within a minute` |
| RFS-5-C16 | CLI, revoke of nothing granted | `%s/%s had none of those destinations. nothing to revoke` |
| RFS-5-C17 | CLI show | `granted: %s` |
| RFS-5-C18 | CLI show | `nothing granted` |
| RFS-5-C19 | CLI show | `applied: %s (%d address ranges on this instance)` |
| RFS-5-C20 | CLI show | `not applied: %s` |
| RFS-5-C21 | reason `not-own-box`, `box` | `egress applies only on the customer's own boxes, and this box is not one` |
| RFS-5-C22 | reason `not-nested` | `the instance is not nested on this box` |
| RFS-5-C23 | reason `manifest-unreadable` | `the box could not read the live build's manifest` |
| RFS-5-C24 | reason `not-declared` | `the live build does not declare egress` |
| RFS-5-C25 | reason `not-granted` | `nothing it declares is granted` |
| RFS-5-C26 | reason `record-unreadable` | `the box has not read the grant yet` |
| RFS-5-C27 | reason `record-expired` | `the grant on this box has expired. the console renews it, so check that the console is running` |
| RFS-5-C28 | reason `local-addrs` | `the box could not list its own addresses, so it opened nothing` |
| RFS-5-C29 | reason `forbidden` | `a destination named an address egress never opens` |
| RFS-5-C30 | reason `too-many` | `more than %d address ranges after resolution` |
| RFS-5-C31 | reason `malformed` | `a destination was not a valid range` |
| RFS-5-C32 | reason `systemctl`, `control-unreachable` | `the box's instance control service did not apply it. it retries within seconds` |
| RFS-5-C33 | CLI show, per name | `%s did not resolve` |
| RFS-5-C34 | CLI show, stale box | `this box has not reported since %s` |
| RFS-5-C35 | CLI show, operator | `box %s` |
| RFS-5-C36 | CLI usage | `usage: carlos egress grant  --app <a> <destination>...` / `       carlos egress revoke --app <a> (<destination>... \| --all)` / `       carlos egress show   --app <a>` / flags `--account`, `--account-id`, `--console` as in door-key usage / `a destination is an address range such as 10.0.0.0/16, a single address, or a hostname such as db.example.com` / `on a deployment that runs apps for other people, only an owner of the app's account can grant, for an app on one of the account's own fleets, and anyone in the account can revoke. on a deployment run for one customer, only its operators can grant or revoke. anyone in the account can run show` |
| RFS-5-C37 | CLI usage | `an app reaches a destination only when its live build declares it too, and only on the customer's own boxes: a fleet box, or any box of a single-tenant deployment` |
| RFS-5-C38 | CLI usage | `egress opens addresses, not ports. a granted address is reachable on every port, so keep the database's own firewall in place` |
| RFS-5-C39 | CLI usage | `hostnames are looked up every few seconds, and an address stays open for ten minutes after the name stops returning it. for endpoints that return a different address on each lookup, grant the subnet instead` |
| RFS-5-C40 | README, App capabilities | `egress lets a nested instance reach private addresses its build names: a database or cache in the customer's own network. The build declares the destinations as "egress": ["10.0.0.0/16", "db.example.com"], and an owner of the account that owns the fleet grants them to the app with carlos egress grant (on a deployment run for one customer, its operator does). A box opens only what the build names and the account grants, only for nested instances, and only on the customer's own boxes. On a box shared with other customers it opens nothing, because a private range there is the platform's own network. Whatever the list says, egress never opens the cloud metadata service, the box's loopback or the box's own addresses. It opens addresses, not ports: a granted address is reachable on every port, so the database's own firewall stays the port fence.` |
| RFS-5-C42 | grant door 409 (shared deployment; revoke needs no placement, R8) | `%s/%s does not run on a fleet your account owns, so egress cannot be granted to it. place it on one of your fleets first with carlos apps place` |
| RFS-5-C43 | ship refusal (rootfs release), replaces RFS-1-C15 | `a rootfs release can declare only the egress capability` |
| RFS-5-C44 | grant door 403 (shared deployment, a member who is not an owner; R8), printed by the CLI | `only an owner of the account can grant egress. anyone in the account can revoke it` |
| RFS-5-C41 | docs/site/cli.md, `### carlos egress` | `Lets an app's nested instances reach private destinations, such as a managed database in your own network. Your app's build declares the destinations, and an owner of your account grants them to the app for its own fleets (on a deployment run for one customer, the deployment's operator grants them). An instance gets only destinations both the build names and the account grants, and only on your own boxes: a fleet box or any box of a single-tenant deployment.` / `Egress opens addresses, not ports. A granted address is reachable on every port, so keep the database's own firewall in place.` / `Hostnames are looked up every few seconds, and an address stays open for ten minutes after the name stops returning it. For endpoints that return a different address on each lookup, grant the subnet instead.` / `Show lists what is granted and, for each instance, whether its box applied it and why not.` |

String count: **44 IDs** (C04 carries seven class names; C36 and C41 are multi-line blocks). Changed in the Astra R1 round for R8: C36, C40 and C41 (text) and C42 (where it is used); added: C44.

## Self-review notes

- Spec coverage: §5.9 capability (Tasks 1, 2, 2a for rootfs releases), the grant per app with R8's authority (8, 9), delivery (3, 5, 7), slice rendering (4, 7), own boxes only for binary and rootfs rows (7, 4 backstop), shared-box refusal (7, 4), C6 including the box's own addresses, public and global ones too (1, 4, F4, F10, Task 10; the deny itself is Plan 2's), hostnames with re-resolution, bounds, TTL handling and fail-closed (6, F5), port scoping stated (F1, C38, C40), claim-armed boxes (F8, Task 4 S14), §10 provider boundary (F6), §9 docs (2, 9). Plan 2's names consumed through Contract deviation 1.
- Failure handling (finding 4): root's `pending` set and the agent's settle rule are the two halves; neither alone closes a failed revoke (Task 4 steps 3 to 7, Task 7 step 5, S19).
- Types: `egress.Dest`, `egress.Render`, `instancectl.EgressRequest/EgressResult`, `egressgrant.Record`, `status.EgressState` and the reason words are the same in every task that names them.
- Owned by Plan 2, consumed here: the box-own-address deny on `carlos-instances.slice` for every nested instance (F10, Cross-plan changes). Not in this plan: per-port fencing (not possible with this mechanism), standalone sidecar members (their rows carry no socket and do not classify nested), unit-backed routes (their template does not fence private ranges).
