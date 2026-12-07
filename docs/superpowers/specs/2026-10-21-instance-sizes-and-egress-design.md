# Instance sizes and egress allows

Amadan #328 (an isolated instance reaching a private service its operator
runs) and #329 (operator-set CPU and memory per instance). Revision 10, 2026-10-25: Paul's ruling 12 (no live memory change, §5.4).
Revision 9 (with its plan-writer cost notes),
2026-10-25. Revision 9 adds Paul's rulings 9 to 11 (claim-mode
egress deferred, one policy writer per bucket, a request budget, §3a).
Revision 8 folds in what the three plan writers found
against the code (§9). Revisions 2 to 7 answer the builder check, Astra rounds
1 to 6, and Paul's ruling on fleet addresses (`CODEX-FINDINGS-instance-sizes-egress-R<n>.md`); the
dispositions are §9. **Approved by Paul, 2026-10-21.**

Both are the same mechanism: **an operator-set policy for an app and its
instances, kept in one operator-only object, delivered to the box, and
written by root onto each instance's own slice**
(`carlos-instances-<host>.slice`). #329 sets memory and CPU there, as
`sliceTier` already does. #328 sets `IPAddressAllow=` there.

## 0. Rulings (Paul, 2026-10-20/21; do not reopen)

1. **#328 is an operator-granted, per-app egress allow.** Not a platform
   relay, not a doc-engine route (that is #335, separate).
2. **Per app, not per host.** A deliberate exception to the capability
   rule that grants are `--host` only (README "App capabilities",
   `cli.go:695`). An app's instances are created continually, and a
   per-host grant would need a step per new instance. The risk is one
   named private address, not a port or a cloud role.
3. **Address only, never a port.** `IPAddressAllow=` cannot name a port
   and opens the address both ways. The CLI does not accept `:port`.
4. **Named sizes, not free numbers.** A small fixed set, as tiers are
   today.
5. **A size has an app default and a per-instance override**, resolved the
   way `EffectiveUpdates` resolves update settings.
6. **The egress allow is operator-set only.** Never from a manifest,
   never from an app's own credentials. (Sizes are operator-only too, but
   that is my call, §8.)
7. **Provider-neutral.** Nothing here names a cloud; a self-hosted box
   with MinIO and plain hosts gets both features.
8. **Fleet box addresses are checked when an allow is granted and
   reported afterwards, not enforced continuously by root** (2026-10-21,
   §4.2).
9. **Egress under host claims is deferred** (2026-10-25). On a box with
   claims on, root writes no allow and reports `egress: not yet
   supported under claims`. The claim-mode source (root reading and
   verifying the policy itself, a revision floor, an authenticated app
   incarnation, durable verified state across restarts) is built with
   claim activation, as its own thread. Everything in this spec marked
   "under claims" for egress is that follow-up, not this build. Sizes
   under claims are unchanged: a new size waits for the next start.
10. **One policy writer per bucket** (2026-10-25). A console takes a
    writer lease in the bucket before it signs any policy; a second
    console refuses policy writes and names the lease holder. Multi-
    console coordination is follow-up work if a deployment ever needs it.
11. **S3 requests cost money** (2026-10-25). No reader polls the policy on
    its own timer. Policy objects map to the #336 change index's app scope
    (§3a); readers re-read an app's policy only when its generation moves,
    plus the 30-minute backstop. The steady-state budget is in §3a and is
    tested.
12. **No live memory change** (2026-10-25, rev 10). A new size's memory
    takes effect at the instance's next start (a wake, a restart) or swap
    (a deploy); CPU and IO weights still change live. Every hard defect
    the build found in live memory growth (concurrent resizes, a resize
    during a start, a generation's own drop-in undoing a live growth on
    `daemon-reload`) is removed with it, not patched.

## 1. Why

- An isolated instance's unit denies every private range
  (`IPAddressDeny=` in every `carlos-instance*` template, isolated-exec
  spec §11.1). Only the box's DNS resolvers are reopened. An operator
  whose app needs a private service (a document renderer in the same
  network, a database on another host) has no way to reach it except
  putting it on the internet. That is the wrong trade, and isolation is
  blocked on it.
- An isolated instance's size is one of two tiers chosen on the box from
  the build's `children` bit (`internal/host/memtier.go:18`). An operator
  cannot give one instance more room than another of the same app: a
  busy shop more headroom during a sale, a dormant one less.

**Success:** an operator types one command per app to open one private
address for every instance of it, present and future, and one command to
size an app or one instance; neither needs a redeploy; and both can be
seen in force on the running instance, read back from systemd rather
than from intent.

## 2. Goals, non-goals, anti-goals

**Goals**
- `carlos apps set <app> --egress-allow <addr>[,<addr>...]` and
  `--egress-allow ""` to clear; `carlos apps show` lists them.
- `carlos apps set <app> --size <name>` (the app default) and
  `carlos instances set <host> --size <name>|default` (the override).
- Every unit an isolated instance runs as (run, generation, seed,
  sidecar, cmd, and the claim launch path) gets both, because all of
  them sit in the per-host slice.
- Grants and revokes reach running instances within seconds and are
  re-asserted until systemd's read-back matches. Growing a size reaches
  a running instance at once; shrinking memory waits for the next
  generation or start (§4.4).
- Visible: what systemd actually holds for each instance, in
  `carlos status --layout` and `carlos instances list`.

**Non-goals**
- Port scoping (ruling 3). The operator's own firewall decides ports.
- CIDR ranges. Single addresses only (§3.2).
- `carlos-app@` unit-backed routes. They have their own grant model
  (`internal/caps`), and nothing has asked.
- Reservations or bin-packing. A size is a cap, not a reservation; see
  §4.5 for what the console does check.
- Self-service sizes for app owners. That belongs with Carloku's plans
  and caps, which this must not undercut (§8).
- A platform relay to private services, or making doc engines
  fleet-internal: #335.

**Anti-goals (failure even if it works)**
- An app, a build, an instance, or a compromised agent under host claims
  able to open an egress allow. Every address root writes comes from
  operator-written state (§3.4), never from a request, a manifest, or
  an agent-written file once claims are on.
- An allow that reaches another app's instances, the probe, or any unit
  outside the app's own per-host slices.
- An allow that can open loopback, link-local, the metadata service, or
  the box's own addresses; or a grant of an address a fleet box is known
  to hold. (An address another box acquires after the grant is reported,
  not closed: ruling 8, §4.2.)
- A revoke that leaves the address open on a running instance without
  it being re-asserted and reported.
- A size change that OOM-kills a running process.
- Reporting an allow or size as in force because it was requested.

(Sizes carry the trust tiers carry today, not the egress allow's: §4.3.)

## 3. Where the policy lives

One object per app, **`control/app-policy/<sqid>/<app>.json`**, written
only by the console's operator doors (§5.1), compare-and-swap on its
ETag:

    {
      "v": 1,
      "egress_allow": ["10.0.5.20", "fd00:5::20"],
      "default_size": "large",
      "sizes": { "shop-a.example.com": { "size": "xlarge", "created_at": "..." } }
    }

Not on `instances.json` or the instance records: those are rewritten by
member doors, and an older console's read-modify-write drops fields it
does not know (`apiinstances.go:2471`, "recorded debt"), which would
silently erase an operator's policy during a mixed-version roll
(Astra R1-7). A separate object no older binary writes cannot be erased
that way.

- An override is bound to the instance it was set on, not just its host
  name: `"sizes": {"shop-a.example.com": {"size": "xlarge",
  "created_at": "<the record's CreatedAt>"}}` (`provision.go:53`). An
  entry whose `created_at` does not match the host's current record is
  ignored, so a host name reused after a delete (including a delete by an
  older console that never touches this object) does not inherit the old
  instance's size (Astra R2-3). Deleting an instance through a new
  console also removes the entry, for tidiness.
- **The policy is a signed record** (rev 8; plan 1 found it). Under
  claims the agent is treated as compromised, but it holds the box's
  cloud role and can write `control/app-policy/`, so an unsigned object
  read from the store would let it forge an allow. The record follows the
  door-key precedent (`internal/doorkey`, signed in
  `console/apidoorkeys.go:142`, verified offline in
  `edge/doorkeys.go:154`): the console signs it with the release key under
  its own domain separator (`carlos app-policy v1\n`), with a monotonic
  `revision` and a 72-hour lifetime, and re-signs it well inside that
  lifetime on the same loop that re-signs door keys. Every reader verifies
  it: the agent before converging (§4.3 pre-claim), root itself under
  claims. Root keeps a per-app revision floor in its own state and refuses
  a lower revision (an old signed record replayed by the agent), reporting
  `policy replayed`. An expired or unverifiable record is treated as no
  policy for allows (none written, reported `policy expired` or `policy
  unverifiable`) and as no override for sizes (the build's tier, from the
  next start; never a live shrink). A console down for longer than the
  lifetime therefore closes granted addresses, the door keys' trade.
- **[Deferred by ruling 9; kept as the follow-up's starting point.]**
  **Under claims root reads one policy per app**, not per host, at most
  every 30 seconds, as a conditional read on the ETag, so the loop costs
  one small request per app with allows per 30 seconds and nothing when
  unchanged. An app with no policy object is re-read every 5 minutes (and on
  any start or agent nudge), so a first grant reaches running instances
  within 5 minutes even if the agent says nothing.
- **The policy dies with its app** (Astra R5-1). An app's name is freed
  by a purge (`PurgeAppRow`, `internal/console/store.go:1731`: "a later
  app of the same name starts clean"), and the bucket purge already
  sweeps state kept outside the app's prefix for that reason (ledgers,
  promotion records, `internal/release/trash.go:276-295`). The policy
  object joins that sweep, before the tombstone marker, so a purge that
  dies is retried by the next pass; this covers manual and automatic
  purges alike. As a second guard, the console's app-create door deletes
  any policy object still at that key before the name is usable. A new
  app of an old name therefore never inherits an egress grant or a
  default size from its predecessor.
- **Older consoles** (Astra R6, R5-1): a console without this sweep that
  shares the bucket could purge an app and recreate its name while a
  policy exists (its purge, `ownership.go:514`, never touches
  `control/app-policy/`; its create, `server.go:4130`, never clears it).
  Two rails:
  - **Rollout rule** (now enforced by ruling 10's writer lease): no policy is granted until every console that
    writes the deployment's bucket runs this version. A deployment runs
    one console per bucket today (temporary static sites spec, "one
    console per deployment bucket, which is how every deployment runs"),
    so the console that serves the policy door is the one that purges
    and creates; a deployment with more than one upgrades them all first.
    A console downgraded below this version after policies exist must
    delete them first; the release notes and the downgrade runbook say
    so.
  - **[Deferred by ruling 9.]** **With host claims on, the policy is bound to the app's incarnation:**
    it carries the app's `app_id` (`ClaimAppID`, the identity the claim
    purge journal and admissions already use, `hostops/admission.go`),
    and root ignores a policy whose `app_id` is not the current app's,
    reporting `policy for another incarnation`. Any purge and recreate,
    by any console version, then fails safe under claims. (Before claims
    there is no store-visible app incarnation; the rollout rule is the
    rail there.)
- **Precondition the builder must verify and record in the plan:** the
  key is under the store's control boundary (`hostops/mutation_boundary.go`
  and the bucket policy), so no app, build, instance or member
  credential can write it. If that does not hold for `control/` as a
  whole, the plan adds the prefix to the boundary before anything reads
  it.

## 3a. Request budget (ruling 11)

The deployment bucket is the store of record, and every request costs
money (#336: the October bill was polling that scaled apps × boxes ×
passes). This feature must add **no request a box makes per pass when
nothing changed**.

- **Change index scope.** `release.ChangeScope` maps
  `control/app-policy/<sqid>/<app>.json` to the scope `apps/<sqid>/<app>`
  (a new row in its table, pinned by its table test), so every policy
  write bumps the app's generation through the concrete stores' existing
  hook (#336 spec §3.3). The agent re-reads an app's policy only when
  that app's generation moved, or on the 30-minute backstop walk, which
  reads `control/app-policy/` with one LIST and GETs only keys whose ETag
  differs from the last read.
- **Root reads no store at all** for egress (pre-claim source is the
  registry; claim mode is deferred, ruling 9).
- **Console:** the grant check reads `control/edges/` only on a grant;
  the report re-runs on a `control/edges` generation change and on the
  backstop, never on a 15-minute timer. The re-sign pass reads each live
  policy once per 12 hours, as door keys do.
- **Sizes** add no store reads: `mem_total_mib` rides the edges file the
  box already writes, on change only.
- **Budget, stated and tested:** with no operator changes, the added
  steady-state cost per box per day is at most 48 LISTs (the backstop's
  one per 30 minutes) plus, for each live policy the box hosts, the two
  re-reads its 12-hourly re-sign triggers (the re-sign bumps the app's
  scope so boxes pick up the new expiry: 2 GETs and the app's ordinary
  generation re-read, twice a day). Per console per day: 2 GETs per live
  policy (re-sign) plus 48 LISTs, and, on the one console holding the
  writer lease (ruling 10, `internal/lease`, the housekeeper's lock), one
  conditional PUT per 5-minute renewal: 288 PUTs a day, about $0.04 a
  month, independent of apps and boxes. Tests count store calls through a
  counting store wrapper on the agent's reconcile and the console's loops
  and fail on any increase over that. Nothing here grows per pass.
  Amended 2026-12-06 (#1717, Paul): a fleet box, which has no change
  index, makes its backstop due exactly 5 minutes after each listing
  instead (`provision.FleetPolicyBackstop`), so its budget is at most 288
  LISTs a day; the listing runs at the next full pass once due.
- **Stated limits:** a disarmed box (#336) sees a policy change only at
  the backstop, up to about 33 minutes (a fleet box usually within about 6 and at most
  about 11, #1717); the flagship role's `DeleteObject`
  Deny stops a rolled console releasing the lease, so its successor waits
  up to 15 minutes before it can write a policy; bucketless fleet boxes
  publish no memory total, so a fleet account's apps can be sized
  `standard` or below until they do.

## 4. Egress allow (#328)

### 4.1 What is accepted

Validated at the console door and again by root on the box:

- A single IPv4 or IPv6 address. No CIDR, no zone, no port, no hostname.
  IPv4-mapped IPv6 is unmapped first.
- **Must be inside the instance fence's deny list** (RFC 1918, CGNAT,
  ULA, and the other private ranges of `IPAddressDeny=`). A public
  address is already reachable; it is refused as "already reachable, no
  allow needed".
- **Refused anywhere:** loopback, unspecified, all link-local (v4 and
  v6), both metadata addresses (169.254.169.254, fd00:ec2::254),
  multicast, 0.0.0.0/8, 192.0.0.0/24, 198.18.0.0/15, 240.0.0.0/4, the
  NAT64 prefix 64:ff9b::/96 (it maps to any IPv4 address), fec0::/10.
- **Refused if any fleet box holds it** (§4.2).
- At most 8 addresses per app. Duplicates collapse; the list is stored
  sorted.

Reuse `ResolverAllowed`'s refusals and `localPrefixes` where they fit.
The deny-list ranges come from one table shared with the template test
(`internal/host/units_hardening_test.go`), so a range added to the fence
is automatically one an allow must fall inside.

### 4.2 Fleet addresses: checked at the grant, reported after

**Ruling (Paul, 2026-10-21): a grant-time check plus a report, not
continuous enforcement.** Revisions 2 to 4 had root enforce a fleet-wide
address inventory continuously; each round found another way the
inventory could look complete when it was not (fleet-door boxes that
publish nothing, a first publication that failed, a cached verdict with
no expiry), and root failing closed on it would close every allow during
a store outage. What the rail protects is narrow: box-to-box hops are
authenticated with the mesh key (`internal/edge/mesh.go`,
`forwardproof.go`), so a tenant that reaches another box's private
address gets what the internet gets, the edge, which refuses an
unsigned hop. So:

- **Each box publishes its addresses.** Every non-loopback address it
  holds (from the same procfs sources as `localPrefixes`), in a new
  edges-file field `addrs`, part of the write gate (`edgesfile.go:665`)
  so a change of address rewrites the file. No freshness or timed
  refresh is relied on, so it works with region HA off.
- **The grant is checked** at the console door, against every readable
  file under `control/edges/` regardless of age (a retired box's
  retained file keeps excluding its addresses until an operator removes
  it). The door refuses an address any file lists, naming the box. It
  also refuses while any listed file is unreadable or lacks `addrs` (an
  older box). Boxes that publish no edges file at all (bucketless fleet
  boxes, `edgesfile.go:803`) cannot be checked; the grant succeeds and
  its output names them as `not checked`.
- **Root checks only its own box.** Before every write (§4.3) root drops
  any entry that is one of its own addresses (`isLocal`) and reports the
  drop (§4.4). It reads no fleet inventory, so a store outage never
  closes an allow.
- **The report.** The console re-runs the grant check for every app's
  allows on a timer (every 15 minutes) and whenever an edges file
  changes. An allowed address that now appears in a box's `addrs` raises
  an alert through the existing alert path (`internal/alerting`, as the
  no-capacity alert does in `nocapacity.go`), rate-limited per app and
  address, and marks the address `!` in `carlos apps show` and the
  `EGRESS` column. The allow stays in force: the operator decides.
- **Residual, stated:** an operator-allowed address that later lands on
  a fleet box is reachable from that app's instances until the operator
  acts on the alert; what it reaches is what the internet reaches. Boxes
  that publish nothing are never checked.

### 4.3 How it reaches the instance, and who decides

Root (the control service) writes it. It never takes addresses from a
request (`server.go:33`). Its source follows the trust root already has
for `HostApp`, the lookup that decides which build a nested generation
may run (`validateStagedExe`):

- **[Deferred by ruling 9: with claims on, root writes no allow.]**
  **With host claims on**, `HostApp` is store-verified
  (`rootInstallationHostApp`: claim holder, installation, and the record
  root reads from the store). Root then reads
  `control/app-policy/<sqid>/<app>.json` from the store itself, for that
  verified account and app, and validates it (§4.1). The agent is
  treated as possibly compromised there, and nothing it wrote is read.
- **Before claims**, `HostApp` reads the agent-written registry
  (`instanceRegistryHostApp`), so the agent already decides which build
  an isolated instance runs. The agent converges the policy into a
  registry column on each of the app's route rows; root reads that
  column and validates it. This adds no trust the agent does not
  already hold. **One extra rail:** a box whose layout is not wholly nested (any
  flat exec child, which runs as the agent's user and may be able to
  write `registry.db`) gets no allow written at all, and says so. Sidecar
  members (`Kind "sidecar"` rows, outside the layout pass,
  `layoutleg.go:195`) run flat, so a box hosting any counts as not wholly
  nested, and sidecar members themselves get no policy (rev 8).

**Transport.** A box with direct store access reads the policy object
itself. A bucketless fleet box reads through the console's store door
(`openFleetDoorStore`, `internal/host/agent.go:4366`), whose read ACL
(`internal/edge/storedoor.go:431`) does not grant it today, and whose
client reads a refusal as an absent object (`fleetapi.go:127`), which
would silently mean "no policy" (Astra R3-3). So the door's `aclRead`
grants `control/app-policy/<sqid>/<app>.json` for the box's own account
scope only, read-only (`aclWrite` never answers true for it), and a
fleet-door box tells a refusal from an absence for that key: a refusal
is reported as `policy unreadable`, with no allow written and sizes at
the build's tier, never treated as "no policy".

**What root writes:** `systemctl set-property --runtime <slice>
IPAddressAllow=` (reset) then `IPAddressAllow=<a>/32 <b>/128 ...`, the
reset-then-write shape of `allowResolvers`. An empty list writes only
the reset.

**When:** desired state is re-asserted against read-back, not written
once on change (Astra R1-4: a change-triggered write that fails, or an
agent that crashes between the registry write and the call, would
otherwise leave a revoked address open for good):

- on every start path, unconditionally (run, gen, seed, sidecar, cmd,
  claim launch);
- on a `POST /egress?host=` the agent sends after converging a change,
  for promptness;
- and by root's own loop, every 30 seconds (the disk guard's cadence)
  and at control-service start: for every populated per-host slice, read
  back `IPAddressAllow`, compare with the desired list, rewrite on any
  difference, and report a host whose write keeps failing.

**Must be proven before anything is built on it** (a kernel test, the
exception to "CI only"): a slice-level `set-property --runtime` change
both opens and closes the address for a process already running in a
child unit, and the per-host allow combines with the resolver allow on
`carlos-instances.slice` rather than replacing it. If systemd does not
apply a revoke live, a revoke restarts the host's units, and the plan
says so.

A move carries the allow for free: the destination reads the same
policy. Re-isolation picks it up at the next start. A revert to flat
leaves an unused slice; flat instances have no private-range fence.

### 4.4 Seeing it in force

Root reads the slice back (`systemctl show -p IPAddressAllow <slice>`)
after every write and in its loop, and reports per host: `allowed`
(what systemd holds, minus the resolver entries inherited from the
parent), `refused` (entries dropped, with the reason), and `failing`
(desired and held differ after a write). That travels in the box's
status snapshot, and:

- `carlos status --layout` gains an `EGRESS` column: the read-back list,
  `-` for none, `!` plus the reason when it disagrees with the policy.
- `carlos instances list` gains the same, terse.
- `carlos apps show` shows the configured list.

## 5. Sizes (#329)

### 5.1 The vocabulary

One table in `internal/cgroup`, replacing the two `Tier*` variables as
the source of every number:

| size | memory max | CPU quota | CPU weight | IO weight |
|---|---|---|---|---|
| `small` | 256 MiB | 50% | 50 | 50 |
| `standard` | 512 MiB | 100% | 100 | 100 |
| `large` | 1 GiB | 200% | 100 | 100 |
| `xlarge` | 2 GiB | 400% | 200 | 200 |

`MemoryHigh` stays `HighOf(max)` (`cgroup.go:128`, `max / 10 * 9`), the
authoritative figure, so `standard` and `large` are byte-identical to
today's `TierDefault` and `TierChildren` (Astra R1-9). (My call: the
four names and their numbers. `small` halves the weights so a dormant
instance yields under contention; `xlarge` doubles them so a busy one
wins.)

### 5.2 Resolution

    effective = sizes[host], else default_size, else the build's tier

where the build's tier is today's rule (`children` → `large`, else
`standard`). A size below the build's tier is allowed. The operator owns the call;
the platform never silently raises it. (My call. Rev 8 drops the CLI
warning: the console cannot see a build's `children` bit today.)

`EffectiveSize(policy, host, buildTier)` sits beside `EffectiveUpdates`;
the agent converges it into a registry `size` column.

### 5.3 How it reaches the instance, and who decides

- The box's tier source (`ExecBackend.Tier`/`TierOf`, `memtier.go`)
  becomes the effective size for the host, so every caller of the
  `memory_max` parameter (run, sidecar, seed, cmd, parent) and the claim
  snapshot (`internal/activator/claim_snapshot.go:229`) carry it. The
  claim bound-unit path's hard-coded `TierDefault`
  (`claimunit_inputs.go:74`) goes.
- **Every validator takes the shared table** (Astra R1-6):
  `parseRequest`, `prepareStrict` (`internal/cgroup/strict_linux.go:216`)
  and `PrepareGen` (`strict_gen_linux.go:162`) (rev 8),
  `claimLaunchTier` (`claimlaunch_root.go:163`),
  `claimIsolatedPaths` (`claimroleassembly.go:124`), `claimTier`
  (`claimunit.go:67`) and `ValidParentLimit` (one size, or the sum of
  any two: a swap overlap, including one across a resize). `SharesOf`
  maps a memory max back to its row. `small` and `xlarge` are tested
  through the complete claim launch.
- **Trust:** a size travels from the agent, as the tier does today, and
  root checks only that it is one of the four. A compromised agent can
  therefore pick any of the four sizes for any instance: a resource
  question, not an isolation one, and the exposure the two tiers have
  now. Root does not work sizes out for itself. (My call; Astra R1-8
  declined, §9.)
- Flat exec children get the memory half only, as today (`applyLimit`
  writes no CPU). `carlos-app@` is untouched.

### 5.4 Changing a running instance's size

A size is enforced in two places, and a change must account for both:

- the per-host **slice** (`sliceTier`), and
- a running **generation unit's own** `MemoryMax`/`MemoryHigh`/
  `MemorySwapMax`, written into its drop-in at its start (`GenDropIn`,
  `gen.go:40`). Resizing only the slice would leave that cap binding
  (Astra R1-2). The run, seed, sidecar and cmd templates carry no
  memory cap of their own; the slice is theirs.

**Memory never changes while an instance runs** (ruling 12, rev 10).
A new size's memory lands when the host next starts: a wake from
hibernation, a restart the operator asks for, or a swap. Under an
operator size, a swap's successor starts at **the larger of** the
effective size and the incumbent's size, so a deploy applies a growth
and the restore never lowers the parent. The same holds when the
incumbent runs at a size other than its own build's tier (an operator
size since cleared). With no operator size now or at the incumbent's
start, each artifact keeps its own tier as today, so a host with no
policy is byte-identical. A smaller memory size waits for a **cold
start** (the slice empty), because no swap lowers memory.

**CPU and IO change live.** `POST /size?host=&size=` sets the slice's
`CPUWeight`, `CPUQuota` and `IOWeight` to the size's shares and reads
them back; it never writes `MemoryMax`, `MemoryHigh` or `MemorySwapMax`,
and touches no generation unit. These are hierarchical cgroup limits
that kill nothing, and the slice has no drop-in of its own that a
`daemon-reload` could restore over them. The activator sends the call
under the same per-host serialization as swaps, never while a parent is
raised; a failed or lost call is retried on the next sweep. Under host
claims the legacy verbs answer 503, so CPU and IO also wait for the next
start.

Until the memory in force matches, the instance reports `pending` with
the size it will take (§5.6). An operator who needs it now restarts the
instance. No swap ever lowers memory, so today's restore order, the
sidecar replacement and command admission are untouched.
- **Read-back** reports the serving generation unit's `MemoryMax` when
  there is one, else the slice's, and `swap` while the parent is raised.

### 5.5 Capacity

Sizes are caps, not reservations; instances hibernate, and the sum of
caps on a box is routinely above its memory. So the console does not
refuse on a sum. It does:

- **Refuse** a size whose memory max exceeds a quarter of the smallest
  total memory among the boxes the app's instances can be placed on,
  naming the box and its total. (My call: one instance should never be
  able to take a box's whole headroom.) The total cannot come from
  `Headroom`, which is nil with region HA off (`headroom.go:10`, Astra
  R2-2). Each box publishes `mem_total_mib` as its own edges-file field,
  in the write gate like `addrs`. A box whose total is missing or
  unreadable (0) makes the console refuse any size above `standard`,
  naming the box.
- **Report**, on every size change, the box's committed figure: the sum
  of the effective sizes of its awake instances against its total and
  free memory, so the operator sees how much is left. Information, not a
  gate.

Placement (`boxchoice`) is unchanged.

### 5.6 Showing it

`carlos instances list` and `carlos status --layout` gain `SIZE`: the
size in force, read back as §5.4 says, with `>name` when a change is
pending and `swap` during an overlap. `carlos apps show` shows the
default and the overrides.

## 6. Doors and roles

- System operators only, both properties: the `apiSystemRoller` gate
  (owner of the ops account, or listed in `CARLOS_SYSTEM_OPERATORS`),
  with an empty service role set so no service credential reaches them.
- `PUT /api/cli/apps/{account}/{app}/policy`, carrying any of
  `egress_allow`, `default_size`, and `sizes` changes, compare-and-swap
  on the policy object's ETag. The CLI's `apps set --egress-allow`,
  `apps set --size` and `instances set --size` all use it.
- Every change is recorded with `s.audit` (account, app, old and new
  values, operator). For these doors the record is not best-effort: if
  the event cannot be written, the change is refused.

## 7. Rollout and compatibility

- An older box ignores the policy object: no allow (fail closed) and
  today's tiers. An older box also publishes no `addrs`, so the console
  refuses egress grants until every box is upgraded (§4.2).
- An older console cannot erase the policy: it never writes
  `control/app-policy/`.
- Boxes before consoles, dev first (standing roll order).
- No policy is granted until every console writing the bucket runs this
  version (§3, older consoles).
- Root code changes: a census overlay and a #280 ruling before merge.
- Nothing is on by default. With no policy object, every unit, slice and
  probe line is byte-identical to today.

## 8. Calls I made (check these)

- **Sizes are operator-only**, not app-owner. #329 allowed either. On a
  multi-tenant fleet an app owner who could pick `xlarge` would bypass
  Carloku's plan caps. Self-service can come with plans and caps.
- The four sizes and their numbers (§5.1).
- Shrinking below the build's tier is allowed, with no warning (§5.2).
- Memory shrinks wait for a cold start; a swap never lowers memory (§5.4).
- Fleet addresses: checked at the grant, reported after, never enforced
  by root (§4.2; Paul's ruling on my proposal).
- The quarter-of-a-box refusal (§5.5).
- Public addresses are refused as pointless (§4.1).
- The audit write is mandatory for the policy door.
- Before claims, root takes the allow from the agent-written registry,
  and writes none on a box that is not wholly nested; with claims, root
  reads the store itself (§4.3).
- Sizes stay agent-supplied and root-checked against the set (§5.3).
- Rev 8: the policy is signed and expires 72 hours after signing, so a
  console down that long closes granted addresses (§3).
- Rev 8: a box running any flat sidecar member writes no allows before
  claims (§4.3).
- Rev 8: under claims a new size waits for the next start (§5.4).

## 9. Review dispositions

**Builder check (rev 1):** generation units carry their own memory cap,
and the swap owns the slice during an overlap (now §5.4); root must not
take an allow from the agent under claims (now §4.3); `claim_snapshot.go`
does exist, at `internal/activator/`.

**Astra round 1** (REJECT, 5 P1, 4 P2):

| # | Finding | Disposition |
|---|---|---|
| 1 | Start-path resize destroys swap headroom | Accepted: skips kept, resizes serialized with swaps by the activator (§5.4) |
| 2 | Slice resize misses the generation's own cap | Accepted (§5.4) |
| 3 | Shrink check cannot guarantee no OOM | Accepted: memory shrinks never touch a running process (§5.4) |
| 4 | A failed revoke can stay open | Accepted: root re-asserts against read-back on a loop and at start (§4.3) |
| 5 | `private_ip` cannot cover every box address | Accepted: published `addrs` inventory, refusal on an incomplete one, root re-check (§4.2) |
| 6 | Claim validators accept only two tiers | Accepted (§5.3) |
| 7 | An older console can erase size policy | Accepted: policy moved to its own `control/` object (§3) |
| 8 | Size authority comes from request values | Declined: sizes keep the tiers' existing trust; the anti-goal is now worded for the egress allow, which is the isolation boundary (§2, §5.3) |
| 9 | Proposed highs are not byte-identical | Accepted: `HighOf` stays authoritative (§5.1) |

**Astra round 2** (REJECT; R1-1, 4, 6, 7, 8, 9 resolved):

| # | Finding | Disposition |
|---|---|---|
| R1-2 | Captured `Gen.Tier` not updated on growth | Accepted, then superseded by ruling 12: memory never changes live, so the captured tier stays true (§5.4) |
| R1-3 / new 1 | A lowering restore can squeeze the old sidecar | Accepted: a lowering restore waits for the incumbent and old sidecar to be proven stopped (§5.4) |
| R1-5 | Root re-admits an address when a file expires | Accepted: no expiry; age is not absence; root fails closed on an incomplete read (§4.2) |
| new 2 | Freshness and totals depend on region HA | Accepted: `addrs` and `mem_total_mib` are gated fields, no freshness relied on (§4.2, §5.5) |
| new 3 | A reused host name inherits an override | Accepted: overrides bound to the record's `CreatedAt` (§3) |

**Astra round 3** (REJECT; everything else resolved):

| # | Finding | Disposition |
|---|---|---|
| R1-3 / new 1 | `carlos run` commands share the slice through a lowering restore | Accepted as a gate: no swap lowers memory; shrinks land at a cold start only (§5.4) |
| R1-5 | Root keeps old allows through an incomplete read | Accepted: root clears allows while the inventory is incomplete (§4.2) |
| new 2 | `BoxesComplete` is a liveness join, not inventory completeness | Accepted: its own completeness check (§4.2) |
| new 3 | Fleet-door boxes cannot read the policy or the inventory | Accepted: account-scoped door read, a console-computed inventory object, refusal is not absence (§4.2) |

**Astra round 4** (REJECT; R1-3, R2-1, R3-1, R3-3 and the rest resolved):

| # | Finding | Disposition |
|---|---|---|
| R1-5 / R3-2 / new 1 | The inventory can look complete with boxes missing | Superseded: Paul ruled for a grant-time check plus a report; root no longer depends on the inventory (§4.2) |
| new 2 | A cached completeness verdict never expires | Superseded the same way: no cached verdict exists (§4.2) |

**Astra round 5** (REJECT; every earlier finding resolved):

| # | Finding | Disposition |
|---|---|---|
| new 1 | A recreated app of the same name inherits the policy | Accepted: the purge sweeps the policy object, and app creation clears a lingering one (§3) |
| new 2 | A test still required root to enforce other boxes' addresses | Accepted: test and anti-goal reworded to ruling 8 (§2, §11) |

**Astra round 6** (REJECT; everything else resolved, no new findings):

| # | Finding | Disposition |
|---|---|---|
| R5-1 | An older console in a mixed rollout can purge and recreate under a live policy | Accepted: rollout rule (every console upgraded before the first grant), and an `app_id` binding root checks under claims (§3) |

**Plan writers (rev 8):** the policy object is agent-writable under
claims, so it is signed (§3); root reads per app on a 30-second
conditional read (§3); two more validators (`prepareStrict`,
`PrepareGen`, §5.3); the swap max rule is limited to operator-set sizes
to keep no-policy hosts byte-identical (§5.4); no live size change under
claims (§5.4); sidecar members make a box not wholly nested and get no
policy (§4.3); the below-tier CLI warning is dropped (§5.2). Also from
the plans, recorded here so nobody re-derives them: a long host's slice
name is a hash, so root closes the allow on a slice it cannot map to a
host. (Rev 10: no live memory change reaches a generation unit. A
runtime drop-in in `system.control` merges by file name with the
generation's own `50-carlos-generation.conf`, which sorts after it, so a
`daemon-reload` would have undone a live growth: one reason for ruling
12. Root no longer touches a generation's control drop-in directory:
the instance-control unit cannot write `/run/systemd/system.control`
(`ProtectSystem=strict`), so clearing it failed every start once the
directory existed. A stale plan 2 nudge left there, an empty
`IPAddressAllow=` on the unit, is harmless: the slice carries the
allow.)

## 10. Left to the builder

- Column names, the call shapes, and the status snapshot fields.
- Whether `EGRESS`/`SIZE` fit `instances list` or only `status --layout`
  and `instances show`, if the table gets too wide.
- The order of the plan's tasks, provided the kernel test of §4.3 comes
  before anything is built on it.

## 11. Testing

- Validation tables for every refused address class, at the door and in
  root.
- The kernel test of §4.3, with the resolver allow present.
- A production-wired test per start path (run, gen, seed, sidecar, cmd,
  claim) that the slice holds the allow and the size after start, through
  the real control service and units, not fixtures.
- Revoke while running: the address is unreachable from the running
  process afterwards. A revoke whose first write fails is re-asserted by
  root's loop.
- A grant naming another box's address is refused; one naming an address
  another box publishes later raises the report's alert and stays in
  force; one this box acquires later is dropped by root and reported.
- A size change while running moves CPU and IO only, survives a
  `daemon-reload`, and leaves every memory limit alone; a change during
  a swap waits; a swap's successor starts at the larger size; a smaller
  memory size lands at the next cold start (rev 10).
- The grant check refuses another box's address (including one listed
  only in an old edges file) and refuses while a listed file is
  unreadable or lacks `addrs`; a box that publishes nothing is named
  `not checked`.
- The report: an allowed address that a box later publishes raises one
  alert and shows `!`, and the allow stays in force.
- Root with the store unreachable keeps writing the allows it holds;
  only its own addresses are ever dropped.
- A bucketless fleet box receives the policy through the store door,
  cannot write it, and treats a refusal as `policy unreadable`, not as
  absent.
- A host name deleted and recreated does not inherit its override.
- Another app's instance on the same box cannot reach the allowed
  address; the probe cannot either.
- An instance with no policy: units and slice properties byte-identical
  to main.
